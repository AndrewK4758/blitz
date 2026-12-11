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
	_ = os.Symlink(outside, filepath.Join(extDir, "escape.md")) // may require privilege on some OSes, handled below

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
