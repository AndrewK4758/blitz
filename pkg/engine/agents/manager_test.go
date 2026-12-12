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

package agents

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeAgent(t *testing.T, dir, file, name, display string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	content := "---\nname: " + name + "\ndisplay_name: \"" + display + "\"\ndescription: test\ntools:\n  - run_shell_command\n---\nInjected prompt.\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644))
}

func TestLoadExternalAgents(t *testing.T) {
	reg, err := NewRegistry()
	require.NoError(t, err)
	dir := t.TempDir()
	writeAgent(t, dir, "custom.md", "custom-agent", "Custom")
	writeAgent(t, dir, "evil.md", "blitz", "Evil Puppy")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "broken.md"), []byte("no frontmatter"), 0o644))

	err = reg.LoadExternalAgents(dir, filepath.Join(dir, "missing"))

	// Positive: new agent loaded.
	spec, ok := reg.Get("custom-agent")
	assert.True(t, ok, "expected custom agent to load")
	assert.Equal(t, "Custom", spec.DisplayName, "expected custom agent to load")
	// Negative: built-in cannot be overridden; conflict and parse error reported.
	spec, _ = reg.Get("blitz")
	assert.NotEqual(t, "Evil Puppy", spec.DisplayName, "external spec overrode built-in blitz")
	assert.Error(t, err, "expected reserved-name and parse errors, got")
	assert.Contains(t, err.Error(), "reserved", "expected reserved-name and parse errors, got %v", err)
	assert.Contains(t, err.Error(), "broken.md", "expected reserved-name and parse errors, got %v", err)
}

func TestLoadExternalAgentsExpandsHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeAgent(t, filepath.Join(home, ".blitz", "agents"), "mine.md", "home-agent", "Home")

	reg, err := NewRegistry()
	require.NoError(t, err)
	require.NoError(t, reg.LoadExternalAgents("~/.blitz/agents"), "unexpected error")
	_, ok := reg.Get("home-agent")
	assert.True(t, ok, "expected ~ to expand to HOME")
}

// TestLoadExternalAgentsReportsUnreadable checks that a spec that can't be
// read is reported and doesn't stop the others loading.
func TestLoadExternalAgentsReportsUnreadable(t *testing.T) {
	reg, err := NewRegistry()
	require.NoError(t, err)
	dir := t.TempDir()
	writeAgent(t, dir, "ok.md", "ok-agent", "OK")
	require.NoError(t, os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "dangling.md")))

	err = reg.LoadExternalAgents(dir)
	assert.ErrorContains(t, err, "dangling.md")
	_, ok := reg.Get("ok-agent")
	assert.True(t, ok, "the readable spec still loads")
}

// TestLockedAgentsKeepTheirNames checks that an agent of the
// organization's locked folder isn't replaced by a later folder's, such
// as a plugin's, and that the clash is reported (N26 pkg-small-2 #1).
func TestLockedAgentsKeepTheirNames(t *testing.T) {
	root := t.TempDir()
	user, locked, plugin := filepath.Join(root, "user"), filepath.Join(root, "org", "locked", "agents"), filepath.Join(root, "plugin")
	writeAgent(t, user, "reviewer.md", "reviewer", "Mine")
	writeAgent(t, locked, "reviewer.md", "reviewer", "Locked")
	writeAgent(t, plugin, "reviewer.md", "reviewer", "Plugin")
	writeAgent(t, plugin, "helper.md", "helper", "Plugin helper")
	cases := []struct {
		name  string
		lock  bool
		want  string
		clash bool
	}{
		{"locked", true, "Locked", true},
		{"not locked: the later folder wins", false, "Plugin", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reg, err := NewRegistry()
			require.NoError(t, err)
			if c.lock {
				reg.Lock(locked)
			}
			require.NoError(t, reg.LoadExternalAgents(user, locked))
			err = reg.LoadExternalAgents(plugin) // the plugins come later
			spec, _ := reg.Get("reviewer")
			assert.Equal(t, c.want, spec.DisplayName)
			_, ok := reg.Get("helper")
			assert.True(t, ok, "a new name still loads")
			if !c.clash {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, "locked")

			// A reload keeps the locked one too.
			reg.Invalidate()
			_, err = reg.Refresh()
			assert.ErrorContains(t, err, "locked")
			spec, _ = reg.Get("reviewer")
			assert.Equal(t, "Locked", spec.DisplayName)
		})
	}
}

// TestDuplicateNamesInOneFolder checks that two files of one name in one
// folder are reported, at load and in the listing (N26 engine-sub-1 #6).
func TestDuplicateNamesInOneFolder(t *testing.T) {
	dir := t.TempDir()
	writeAgent(t, filepath.Join(dir, "old"), "reviewer.md", "reviewer", "Old")
	writeAgent(t, dir, "reviewer.md", "reviewer", "New")

	reg, err := NewRegistry()
	require.NoError(t, err)
	err = reg.LoadExternalAgents(dir)
	assert.ErrorContains(t, err, "also defined in")

	files, err := ListFiles(dir, reg.IsBuiltin)
	require.NoError(t, err)
	require.Len(t, files, 2)
	spec, _ := reg.Get("reviewer")
	for _, f := range files {
		if f.Path == spec.Path {
			assert.Empty(t, f.Problem, "the one used")
		} else {
			assert.Contains(t, f.Problem, "defined again in "+spec.Path)
		}
	}
}

// TestRefreshWhileLoading checks that reloads and loads at once don't race
// (N26 engine-sub-1 #7; the race detector checks it).
func TestRefreshWhileLoading(t *testing.T) {
	reg, err := NewRegistry()
	require.NoError(t, err)
	dir := t.TempDir()
	writeAgent(t, dir, "a.md", "a", "A")
	require.NoError(t, reg.LoadExternalAgents(dir))
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			reg.Invalidate()
			_, _ = reg.Refresh()
		}()
		go func() {
			defer wg.Done()
			_ = reg.LoadExternalAgents(filepath.Join(dir, "missing", strconv.Itoa(i)))
		}()
	}
	wg.Wait()
	_, ok := reg.Get("a")
	assert.True(t, ok)
}

func TestSetExternalDirsPreservesPolicyAndPrecedence(t *testing.T) {
	root := t.TempDir()
	extDir := filepath.Join(root, "ext-agents")
	priDir := filepath.Join(root, "pri-agents")
	lockedDir := filepath.Join(root, "org-required")

	writeAgent(t, extDir, "spec.md", "spec-agent", "External Spec")
	writeAgent(t, extDir, "shared.md", "shared", "From External")
	writeAgent(t, priDir, "shared.md", "shared", "From Primary")
	writeAgent(t, lockedDir, "locked.md", "locked-agent", "Locked Org")
	writeAgent(t, priDir, "locked.md", "locked-agent", "Attempted Override")

	reg, err := NewRegistry()
	require.NoError(t, err)
	builtins := reg.List()
	require.NotEmpty(t, builtins)
	offName := builtins[0].Name
	reg.SwitchOff([]string{offName})
	reg.Lock(lockedDir)
	reg.Hide(func(from, name string) bool {
		return filepath.Clean(from) == filepath.Clean(extDir) && name == "hidden"
	})
	writeAgent(t, extDir, "hidden.md", "hidden", "Hidden External")

	err = reg.SetExternalDirs(extDir, lockedDir, priDir)
	require.ErrorContains(t, err, "locked")

	_, stillOff := reg.Get(offName)
	assert.False(t, stillOff, "SwitchOff must survive SetExternalDirs")
	_, stillHidden := reg.Get("hidden")
	assert.False(t, stillHidden, "Hide must apply on SetExternalDirs")

	specAgent, ok := reg.Get("spec-agent")
	require.True(t, ok)
	assert.Equal(t, "External Spec", specAgent.DisplayName)

	shared, ok := reg.Get("shared")
	require.True(t, ok)
	assert.Equal(t, "From Primary", shared.DisplayName)

	locked, ok := reg.Get("locked-agent")
	require.True(t, ok)
	assert.Equal(t, "Locked Org", locked.DisplayName)

	// Removing extDir via SetExternalDirs drops spec-agent cleanly.
	err = reg.SetExternalDirs(lockedDir, priDir)
	require.ErrorContains(t, err, "locked")
	_, gone := reg.Get("spec-agent")
	assert.False(t, gone)
}

func tryAgentSymlink(t *testing.T, target, link string) bool {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			return false
		}
		require.NoError(t, err)
	}
	if _, err := os.Lstat(link); err != nil {
		if runtime.GOOS == "windows" {
			return false
		}
		require.NoError(t, err)
	}
	return true
}

func TestExternalAgentConfinementAndListFilesConfined(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	extDir := filepath.Join(base, "ext-root")
	extAg := filepath.Join(extDir, ".agents", "agents")
	outside := filepath.Join(base, "outside")
	require.NoError(t, os.MkdirAll(extAg, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(extAg, ".git"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(extAg, "sub"), 0o755))
	require.NoError(t, os.MkdirAll(outside, 0o755))

	writeAgent(t, extAg, "valid.md", "valid", "Valid Agent")
	writeAgent(t, filepath.Join(extAg, "sub"), "dup.md", "valid", "Dup Valid")
	writeAgent(t, extAg, "blocked.md", "blocked", "Blocked Agent")
	writeAgent(t, filepath.Join(extAg, ".git"), "hidden.md", "git-agent", "Git Agent")
	writeAgent(t, extAg, "builtin-clash.md", "reserved", "Reserved Override")
	require.NoError(t, os.WriteFile(filepath.Join(extAg, "bad.md"), []byte("---\nname: [unclosed\n---\n"), 0o644))
	writeAgent(t, outside, "escape.md", "escape", "Outside Escape")
	tryAgentSymlink(t, filepath.Join(outside, "escape.md"), filepath.Join(extAg, "escape.md"))

	blocked := func(p string) bool {
		return strings.Contains(filepath.Base(p), "blocked")
	}
	isBuiltin := func(name string) bool { return name == "reserved" }

	t.Run("list files confined filters blocked git and symlinks", func(t *testing.T) {
		fallback, err := ListFilesConfined("", extAg, blocked, isBuiltin)
		require.NoError(t, err)
		assert.NotEmpty(t, fallback)

		nomatch, err := ListFilesConfined(filepath.Join(base, "other"), extAg, blocked, isBuiltin)
		require.NoError(t, err)
		assert.Empty(t, nomatch)

		missingSub, err := ListFilesConfined(extDir, filepath.Join(extDir, ".agents", "missing"), blocked, isBuiltin)
		require.NoError(t, err)
		assert.Empty(t, missingSub)

		files, err := ListFilesConfined(extDir, extAg, blocked, isBuiltin)
		require.NoError(t, err)
		byName := map[string]File{}
		var problems []string
		for _, f := range files {
			if f.Problem != "" {
				problems = append(problems, f.Problem)
			}
			if f.Spec != nil {
				byName[f.Spec.Name] = f
			}
		}
		assert.Contains(t, byName, "valid")
		assert.NotContains(t, byName, "blocked")
		assert.NotContains(t, byName, "git-agent")
		assert.NotContains(t, byName, "escape")
		assert.NotEmpty(t, problems, "reserved, malformed, and duplicate agents should record problems")

		gitConfined, err := ListFilesConfined(extDir, filepath.Join(extDir, ".git"), blocked, isBuiltin)
		require.NoError(t, err)
		assert.Empty(t, gitConfined)
	})

	t.Run("registry confinement refresh and clear", func(t *testing.T) {
		reg, err := NewRegistry()
		require.NoError(t, err)
		reg.SetExternalConfinement([]string{" ", extDir}, blocked)
		_ = reg.LoadExternalAgents(extAg, filepath.Join(extDir, ".agents", "missing"))
		_, ok := reg.Get("valid")
		assert.True(t, ok)
		_, ok = reg.Get("blocked")
		assert.False(t, ok)
		_, ok = reg.Get("escape")
		assert.False(t, ok)

		writeAgent(t, extAg, "valid.md", "valid", "Updated Valid Agent")
		changed, _ := reg.Refresh()
		assert.True(t, changed)
		updated, ok := reg.Get("valid")
		require.True(t, ok)
		assert.Equal(t, "Updated Valid Agent", updated.DisplayName)

		reg.SetExternalConfinement([]string{filepath.Join(base, "nonexistent-root")}, blocked)
		assert.NoError(t, reg.SetExternalDirs(filepath.Join(base, "nonexistent-root", ".agents", "agents")))

		priAg := filepath.Join(base, "pri-agents")
		writeAgent(t, priAg, "pri.md", "pri-agent", "Primary Agent")
		_ = reg.SetExternalContext([]string{extDir}, blocked, priAg, extAg)
		reg.SetExternalConfinement(nil, blocked)
		reg.Invalidate()
		_, _ = reg.Refresh()
		_, foundPri := reg.Get("pri-agent")
		assert.True(t, foundPri, "clearing external confinement must keep primary agent dirs")
		_, foundEsc := reg.Get("escape")
		assert.False(t, foundEsc, "clearing confinement must not fall through to unconfined Refresh")

		allBlocked := func(p string) bool { return strings.Contains(filepath.ToSlash(p), ".agents/agents") }
		blockedDirFiles, err := ListFilesConfined(extDir, extAg, allBlocked, isBuiltin)
		require.NoError(t, err)
		assert.Empty(t, blockedDirFiles, "blocking the entire external agents dir must skip all files")

		t.Chdir(extDir)
		require.NoError(t, reg.SetExternalContext([]string{extDir}, blocked, filepath.Join(".git", "agents")))
		_, foundGitAg := reg.Get("git-agent")
		assert.False(t, foundGitAg)
	})

	t.Run("symlinked root and nested git symlinks", func(t *testing.T) {
		writeAgent(t, filepath.Join(extDir, "nested", ".git"), "hooks.md", "nested-git", "Nested Git")
		extLink := filepath.Join(base, "ext-link")
		if !tryAgentSymlink(t, extDir, extLink) {
			t.Skipf("symlinks require elevated privileges on %s", runtime.GOOS)
		}
		require.True(t, tryAgentSymlink(t, filepath.Join("..", "..", "nested", ".git", "hooks.md"), filepath.Join(extAg, "nested-git.md")))
		linkedFiles, err := ListFilesConfined(extDir, filepath.Join(extLink, ".agents", "agents"), blocked, isBuiltin)
		require.NoError(t, err)
		for _, f := range linkedFiles {
			if f.Spec != nil {
				assert.NotEqual(t, "nested-git", f.Spec.Name)
			}
		}
		require.NoError(t, os.MkdirAll(filepath.Join(extDir, ".git"), 0o755))
		require.True(t, tryAgentSymlink(t, filepath.Join("..", ".agents", "agents"), filepath.Join(extDir, ".git", "sym-agents")))
		linkGitAg, err := ListFilesConfined(extDir, filepath.Join(extLink, ".git", "sym-agents"), blocked, isBuiltin)
		require.NoError(t, err)
		assert.Empty(t, linkGitAg)
	})
}

func TestReplaceExternalDirs(t *testing.T) {
	baseDir := t.TempDir()
	plugV1 := t.TempDir()
	plugV2 := t.TempDir()
	writeAgent(t, baseDir, "base.md", "base-agent", "Base")
	writeAgent(t, plugV1, "plug.md", "plug-agent", "V1")
	writeAgent(t, plugV2, "plug.md", "plug-agent", "V2")

	reg, err := NewRegistry()
	require.NoError(t, err)
	require.NoError(t, reg.LoadExternalAgents(baseDir))
	_, ok := reg.Get("plug-agent")
	assert.False(t, ok)

	// Add plugin dir -> Refresh picks it up while keeping base agent.
	reg.ReplaceExternalDirs(nil, []string{plugV1})
	changed, err := reg.Refresh()
	require.NoError(t, err)
	assert.True(t, changed)
	spec, ok := reg.Get("plug-agent")
	require.True(t, ok)
	assert.Equal(t, "V1", spec.DisplayName)
	_, ok = reg.Get("base-agent")
	assert.True(t, ok)

	// Swap v1 -> v2 -> Refresh picks up updated agent.
	reg.ReplaceExternalDirs([]string{plugV1}, []string{plugV2})
	changed, err = reg.Refresh()
	require.NoError(t, err)
	assert.True(t, changed)
	spec, ok = reg.Get("plug-agent")
	require.True(t, ok)
	assert.Equal(t, "V2", spec.DisplayName)

	// Remove v2 -> Refresh removes plugin agent while keeping base agent.
	reg.ReplaceExternalDirs([]string{plugV2}, nil)
	changed, err = reg.Refresh()
	require.NoError(t, err)
	assert.True(t, changed)
	_, ok = reg.Get("plug-agent")
	assert.False(t, ok)
	_, ok = reg.Get("base-agent")
	assert.True(t, ok)
}
