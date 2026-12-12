// Copyright 2026 Retail Cortex
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package memory

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func evalTempDir(t *testing.T) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return real
}

func TestExternalMemoryScopeOrderDedupeAndRender(t *testing.T) {
	base := evalTempDir(t)
	home := filepath.Join(base, "home")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	// Put .git in an ancestor above extSub to prove external loading does NOT climb ancestors.
	extParent := filepath.Join(base, "ext-monorepo")
	require.NoError(t, os.MkdirAll(filepath.Join(extParent, ".git"), 0o755))
	write(t, filepath.Join(extParent, "AGENTS.md"), "ancestor should never load")

	extSub := filepath.Join(extParent, "specs")
	write(t, filepath.Join(extSub, "AGENTS.md"), "external specs instructions")
	write(t, filepath.Join(extSub, "SHARED.md"), "identical body")

	extSecond := filepath.Join(base, "ext-second")
	write(t, filepath.Join(extSecond, "AGENTS.md"), "second external instructions")
	write(t, filepath.Join(extSecond, "SHARED.md"), "identical body")

	extFilesOnly := filepath.Join(base, "ext-files-only")
	write(t, filepath.Join(extFilesOnly, "AGENTS.md"), "files only should skip")

	primary := filepath.Join(base, "primary")
	write(t, filepath.Join(primary, "AGENTS.md"), "primary instructions")
	write(t, filepath.Join(primary, "SHARED.md"), "identical body")

	global := filepath.Join(home, ".blitz", "BLITZ.md")
	write(t, global, "global instructions")

	cfg := config.MemoryConfig{
		Enabled: true,
		Files:   []string{"AGENTS.md", "SHARED.md"},
		Global:  global,
	}
	loaded := LoadAll(primary, cfg, Options{
		RootPrimary: primary,
		ExternalDirs: []config.ExternalDirState{
			{Dir: extSub, Writable: false},
			{Dir: extSecond, Writable: true},
			{Dir: extFilesOnly, Writable: true, FilesOnly: true},
		},
	})

	var contents []string
	var docMap = map[string]Doc{}
	for _, d := range loaded.Docs {
		contents = append(contents, d.Content)
		docMap[d.Content] = d
	}

	// Global first, then external in reverse config order (higher precedence later), primary last.
	// Identical SHARED.md must keep primary's copy (OriginRoot == "").
	assert.Equal(t, []string{
		"global instructions",
		"second external instructions",
		"external specs instructions",
		"primary instructions",
		"identical body",
	}, contents)

	assert.Equal(t, extSub, docMap["external specs instructions"].OriginRoot)
	assert.Equal(t, config.ModeReadOnly, docMap["external specs instructions"].Mode)
	assert.Equal(t, extSecond, docMap["second external instructions"].OriginRoot)
	assert.Equal(t, config.ModeReadWrite, docMap["second external instructions"].Mode)
	assert.Empty(t, docMap["identical body"].OriginRoot)

	rendered := Render(loaded.Docs)
	assert.Contains(t, rendered, "[external: "+extSub+", ro]")
	assert.Contains(t, rendered, "[external: "+extSecond+", rw]")
	assert.NotContains(t, rendered, "ancestor should never load")
	assert.NotContains(t, rendered, "files only should skip")
}

func TestExternalMemoryImportsAndContainment(t *testing.T) {
	base := evalTempDir(t)
	home := filepath.Join(base, "home")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	write(t, filepath.Join(home, ".blitz", "personal.md"), "home personal secret")
	outside := filepath.Join(base, "outside.md")
	write(t, outside, "outside root secret")

	extDir := filepath.Join(base, "ext")
	write(t, filepath.Join(extDir, "docs", "sub.md"), "in-root imported doc")
	write(t, filepath.Join(extDir, "secret.md"), "blocked inside root")
	write(t, filepath.Join(extDir, "AGENTS.md"), "See @docs/sub.md and @../outside.md and @~/personal.md and @secret.md and @escape.md")
	if err := os.Symlink(outside, filepath.Join(extDir, "escape.md")); err != nil && runtime.GOOS != "windows" {
		require.NoError(t, err)
	}

	primary := filepath.Join(base, "primary")
	require.NoError(t, os.MkdirAll(primary, 0o755))

	cfg := config.MemoryConfig{Enabled: true, Files: []string{"AGENTS.md"}}
	loaded := LoadAll(primary, cfg, Options{
		RootPrimary: primary,
		Blocked: func(abs string) bool {
			return filepath.Base(abs) == "secret.md"
		},
		ExternalDirs: []config.ExternalDirState{{Dir: extDir}},
	})

	rendered := Render(loaded.Docs)
	assert.Contains(t, rendered, "in-root imported doc")
	assert.Contains(t, rendered, "(imported by "+filepath.Join(extDir, "AGENTS.md")+") [external: "+extDir+", ro]")
	assert.NotContains(t, rendered, "outside root secret")
	assert.NotContains(t, rendered, "home personal secret")
	assert.NotContains(t, rendered, "blocked inside root")
}

func TestExternalRulesMatchingAndStamp(t *testing.T) {
	base := evalTempDir(t)
	extDir := filepath.Join(base, "ext-specs")
	primary := filepath.Join(base, "primary-app")
	require.NoError(t, os.MkdirAll(primary, 0o755))

	write(t, filepath.Join(extDir, ".blitz", "rules", "always.md"), "unscoped rule content")
	write(t, filepath.Join(extDir, ".blitz", "rules", "specs.md"), "---\npaths: \"docs/*.md\"\n---\nUse specs conventions.")

	cfg := config.MemoryConfig{
		Enabled:  true,
		Files:    []string{"AGENTS.md"},
		RuleDirs: []string{".blitz/rules"},
	}
	opts := Options{
		RootPrimary:  primary,
		ExternalDirs: []config.ExternalDirState{{Dir: extDir}},
	}
	loaded := LoadAll(primary, cfg, opts)

	require.Len(t, loaded.Docs, 1)
	assert.Equal(t, "unscoped rule content", loaded.Docs[0].Content)
	assert.Equal(t, extDir, loaded.Docs[0].OriginRoot)

	require.Len(t, loaded.Rules, 1)
	rule := loaded.Rules[0]
	assert.True(t, rule.Matches(filepath.Join(extDir, "docs", "adr.md")))
	assert.True(t, rule.Matches(filepath.Join(primary, "docs", "design.md")))
	assert.False(t, rule.Matches(filepath.Join(primary, "src", "main.go")))

	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		upperPrimary := strings.ToUpper(primary)
		assert.True(t, rule.Matches(filepath.Join(upperPrimary, "docs", "design.md")))
	}

	s1 := Stamp(primary, cfg, loaded)
	require.NotEmpty(t, s1)
	assert.Equal(t, s1, Stamp(primary, cfg, loaded, opts))

	// Flipping FilesOnly must invalidate Stamp even with no file mtimes changed.
	optsFilesOnly := Options{
		RootPrimary:  primary,
		ExternalDirs: []config.ExternalDirState{{Dir: extDir, FilesOnly: true}},
	}
	assert.NotEqual(t, s1, Stamp(primary, cfg, loaded, optsFilesOnly))

	// Creating a new external rule file must invalidate Stamp via stored externalDirs.
	write(t, filepath.Join(extDir, ".blitz", "rules", "new-rule.md"), "new external rule")
	assert.NotEqual(t, s1, Stamp(primary, cfg, loaded))
}

func TestExternalMemoryImportsRulesAndStampEdges(t *testing.T) {
	base := evalTempDir(t)
	outside := filepath.Join(base, "outside.md")
	write(t, outside, "outside root secret")

	extDir := filepath.Join(base, "ext-edge")
	write(t, filepath.Join(extDir, "docs", "abs.md"), "absolute in-root import")
	require.NoError(t, os.MkdirAll(filepath.Join(extDir, "subdir"), 0o755))
	// Chain d1 -> ... -> d7 exceeds maxImportDepth so d7 is never loaded.
	for i := 1; i <= 7; i++ {
		next := ""
		if i < 7 {
			next = " @d" + strconv.Itoa(i+1) + ".md"
		}
		write(t, filepath.Join(extDir, "d"+strconv.Itoa(i)+".md"), "depth-"+strconv.Itoa(i)+next)
	}
	absDoc := filepath.Join(extDir, "docs", "abs.md")
	// Include duplicate @docs/abs.md to verify deduplication via seen map.
	write(t, filepath.Join(extDir, "AGENTS.md"), "Load @"+absDoc+" @docs/abs.md @"+outside+" @subdir @missing.md @d1.md")

	longRule := strings.Repeat("rule sentence. ", 4000)
	write(t, filepath.Join(extDir, ".blitz", "rules", "01-bad-yaml.md"), "---\npaths: [\n---\nbad")
	write(t, filepath.Join(extDir, ".blitz", "rules", "02-gated.md"), "---\nwhen: \"on build\"\n---\ngated rule")
	write(t, filepath.Join(extDir, ".blitz", "rules", "03-disabled.md"), "---\nenabled: false\n---\ndisabled rule")
	write(t, filepath.Join(extDir, ".blitz", "rules", "04-bad-glob.md"), "---\npaths: \"src/*.go\"\n---\n"+longRule)
	write(t, filepath.Join(extDir, ".blitz", "rules", "05-blocked.md"), "---\npaths: \"src/*.go\"\n---\nblocked secret rule")
	write(t, filepath.Join(extDir, ".blitz", "rules", "06-empty.md"), "---\npaths: \"src/*.go\"\n---\n   \n")

	primary := filepath.Join(base, "primary")
	require.NoError(t, os.MkdirAll(primary, 0o755))

	cfg := config.MemoryConfig{
		Enabled:  true,
		Files:    []string{"AGENTS.md"},
		RuleDirs: []string{".blitz/rules", "../escaped"},
	}
	missingExt := filepath.Join(base, "does-not-exist")
	opts := Options{
		RootPrimary: primary,
		Blocked: func(abs string) bool {
			return filepath.Base(abs) == "05-blocked.md"
		},
		ExternalDirs: []config.ExternalDirState{
			{Dir: extDir},
			{Dir: missingExt},
		},
	}
	loaded := LoadAll(primary, cfg, opts)
	rendered := Render(loaded.Docs)
	assert.Contains(t, rendered, "absolute in-root import")
	assert.Contains(t, rendered, "depth-5")
	assert.NotContains(t, rendered, "depth-7")
	assert.NotContains(t, rendered, "outside root secret")
	assert.NotContains(t, rendered, "gated rule")
	assert.NotContains(t, rendered, "disabled rule")
	assert.NotContains(t, rendered, "blocked secret rule")
	assert.NotEmpty(t, loaded.Problems)

	require.Len(t, loaded.Rules, 1)
	assert.Contains(t, loaded.Rules[0].Content, "(truncated)")
	assert.False(t, loaded.Rules[0].Matches(outside))
	assert.True(t, loaded.Rules[0].Matches(filepath.Join(extDir, "src", "app.go")))

	s := Stamp(primary, cfg, loaded, opts)
	assert.NotEmpty(t, s)

	// LoadAll with empty primary derives RootPrimary and skips blank/duplicate external roots cleanly.
	loadedNoPrimary := LoadAll("", config.MemoryConfig{Enabled: true, Files: []string{"AGENTS.md"}}, Options{
		ExternalDirs: []config.ExternalDirState{{Dir: ""}, {Dir: extDir}, {Dir: extDir}},
	})
	assert.NotEmpty(t, loadedNoPrimary.Docs)
}
