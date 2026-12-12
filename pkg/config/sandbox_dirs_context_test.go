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

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExternalDirsContextLifecycleAndNeverFromProject(t *testing.T) {
	isolateConfigEnv(t)
	cfgDir := evalDir(t, t.TempDir())
	ws := evalDir(t, t.TempDir())
	globalDir := evalDir(t, t.TempDir())
	wsDir := evalDir(t, t.TempDir())
	filesOnlyDir := evalDir(t, t.TempDir())

	globalTOML := strings.Join([]string{
		"[sandbox]",
		"read_only_paths = " + tomlList([]string{globalDir}),
		"files_only_paths = " + tomlList([]string{globalDir}),
	}, "\n") + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, ".env.toml"), []byte(globalTOML), 0o600))

	// Add with includeContext = true (default) and verify persistence.
	_, canonWS, err := AddExternalDirWithContext(cfgDir, ws, wsDir, ModeReadOnly, true)
	require.NoError(t, err)
	assert.Equal(t, wsDir, canonWS)

	// Add with includeContext = false writes files_only_paths using TOML escaping.
	_, canonFO, err := AddExternalDirWithContext(cfgDir, ws, filesOnlyDir, ModeReadWrite, false)
	require.NoError(t, err)
	assert.Equal(t, filesOnlyDir, canonFO)

	entries, err := EffectiveExternalDirs(cfgDir, ws)
	require.NoError(t, err)
	byPath := map[string]ExternalDirEntry{}
	for _, e := range entries {
		byPath[e.Path] = e
	}
	assert.True(t, byPath[wsDir].IncludeContext)
	assert.False(t, byPath[filesOnlyDir].IncludeContext)
	assert.False(t, byPath[globalDir].IncludeContext)
	assert.Equal(t, ScopeGlobal, byPath[globalDir].Scope)

	// Toggle include_context on workspace dir with Mode empty preserves ModeReadOnly.
	optOut := false
	_, _, err = UpdateExternalDirWithOptions(cfgDir, ws, wsDir, ExternalDirUpdate{IncludeContext: &optOut})
	require.NoError(t, err)
	entries, err = EffectiveExternalDirs(cfgDir, ws)
	require.NoError(t, err)
	byPath = map[string]ExternalDirEntry{}
	for _, e := range entries {
		byPath[e.Path] = e
	}
	assert.Equal(t, ModeReadOnly, byPath[wsDir].Mode)
	assert.False(t, byPath[wsDir].IncludeContext)

	// Empty update and global target mutations fail closed.
	_, _, err = UpdateExternalDirWithOptions(cfgDir, ws, wsDir, ExternalDirUpdate{})
	require.ErrorIs(t, err, ErrInvalidExternalDir)
	_, _, err = UpdateExternalDirWithOptions(cfgDir, ws, globalDir, ExternalDirUpdate{IncludeContext: &optOut})
	require.ErrorIs(t, err, ErrExternalDirGlobalReadOnly)

	// Overlay keeps workspace files_only_paths additive over global config.
	cfg, err := LoadWorkspace(cfgDir, ws)
	require.NoError(t, err)
	cfg.Tools.WorkspaceDir = ws
	resolved := ResolveExternalContext(cfg)
	require.Len(t, resolved, 3)
	assert.Equal(t, ScopeGlobal, resolved[0].Scope, "global entry precedes workspace entries")
	assert.False(t, resolved[0].IncludeContext)

	// RemoveExternalDir prunes stale entry from files_only_paths cleanly.
	_, _, err = RemoveExternalDir(cfgDir, ws, filesOnlyDir)
	require.NoError(t, err)
	foAfter, _, err := ScopeFilesOnlyPaths(cfgDir, ws)
	require.NoError(t, err)
	assert.Equal(t, []string{wsDir}, foAfter)

	// Re-enabling include_context removes wsDir from files_only_paths key in .env.toml.
	optIn := true
	_, _, err = UpdateExternalDirWithOptions(cfgDir, ws, wsDir, ExternalDirUpdate{IncludeContext: &optIn})
	require.NoError(t, err)
	foReEnabled, _, err := ScopeFilesOnlyPaths(cfgDir, ws)
	require.NoError(t, err)
	assert.Empty(t, foReEnabled)
}

func TestProjectNeverFromProjectFilesOnlyPaths(t *testing.T) {
	ext := evalDir(t, t.TempDir())
	ws := projectWorkspace(t, map[string]string{
		".blitz/settings.toml": fmt.Sprintf("[sandbox]\nfiles_only_paths = %s\n", tomlList([]string{ext})),
	})
	isolateConfigEnv(t)
	cfgDir := evalDir(t, t.TempDir())

	cfg, err := LoadWorkspace(cfgDir, ws)
	require.NoError(t, err)
	assert.Empty(t, cfg.Sandbox.FilesOnlyPaths)
	require.NotNil(t, cfg.Project)
	it, ok := item(cfg.Project.Ignored, ProjectSetting, "sandbox.files_only_paths", "")
	require.True(t, ok, "sandbox.files_only_paths missing from Project.Ignored")
	assert.Equal(t, ReasonNever, it.Reason)
}

func TestExternalMountsVsDirsEqualityAndSummary(t *testing.T) {
	base := evalDir(t, t.TempDir())
	rwDir := filepath.Join(base, "rw")
	roDir := filepath.Join(base, "ro")

	a := []ExternalDirState{{Dir: rwDir, Writable: true, FilesOnly: false}, {Dir: roDir, Writable: false, FilesOnly: false}}
	b := []ExternalDirState{{Dir: roDir, Writable: false, FilesOnly: true}, {Dir: rwDir, Writable: true, FilesOnly: false}}
	assert.True(t, ExternalMountsEqual(a, b), "files-only toggle must not change mount equality")
	assert.False(t, ExternalDirsEqual(a, b), "files-only toggle must change full external dir equality")

	caps := map[string]ExternalCapabilitiesSummary{
		CanonicalSandboxKey("", rwDir): {Skills: 2, Agents: 1, Specs: 3},
	}
	xml := FormatExternalDirsSummary(b, caps)
	assert.Contains(t, xml, fmt.Sprintf(`<directory path=%q mode="rw" />`, rwDir))
	assert.Contains(t, xml, fmt.Sprintf(`<directory path=%q mode="ro" files-only="true" />`, roDir))
	assert.Contains(t, xml, fmt.Sprintf(`<imported-capabilities path=%q skills="2" agents="1" specs="3" />`, rwDir))

	// Valid TOML round-trip with backslash-heavy Windows-style paths.
	cfgDir := evalDir(t, t.TempDir())
	winPaths := []string{`C:\Users\dev\specs`, `\\server\share\governance`}
	winTOML := fmt.Sprintf("[sandbox]\nfiles_only_paths = [%s, %s]\n", strconv.Quote(winPaths[0]), strconv.Quote(winPaths[1]))
	require.NoError(t, os.MkdirAll(ConfigDir(cfgDir), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(ConfigDir(cfgDir), ".env.toml"), []byte(winTOML), 0o600))
	gotFO, _, err := ScopeFilesOnlyPaths(cfgDir, "")
	require.NoError(t, err)
	assert.Equal(t, winPaths, gotFO)
}

func TestExternalDirsContextValidationAndMergeEdges(t *testing.T) {
	isolateConfigEnv(t)
	cfgDir := evalDir(t, t.TempDir())
	ws := evalDir(t, t.TempDir())
	cliDir := evalDir(t, t.TempDir())
	globalRO := evalDir(t, t.TempDir())

	// MergeFilesOnlyPaths skips blanks and deduplicates canonical keys.
	merged := MergeFilesOnlyPaths(ws, []string{" ", cliDir}, []string{cliDir, ws + string(filepath.Separator) + "sub"})
	assert.Len(t, merged, 2)

	// ScopeFilesOnlyPaths error paths: no settings dir, and corrupt TOML.
	t.Run("no_settings_dir", func(t *testing.T) {
		t.Setenv("MODENV_PREFIX", "")
		t.Setenv("HOME", "")
		t.Setenv("USERPROFILE", "")
		_, _, err := ScopeFilesOnlyPaths("", "")
		require.Error(t, err)
	})
	require.NoError(t, os.MkdirAll(ConfigDir(cfgDir), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(ConfigDir(cfgDir), ".env.toml"), []byte("[sandbox\nbroken"), 0o600))
	_, _, err := ScopeFilesOnlyPaths(cfgDir, "")
	require.Error(t, err)
	_, _, err = AddExternalDirWithContext(cfgDir, ws, cliDir, ModeReadOnly, true)
	require.Error(t, err)
	_, _, err = UpdateExternalDirWithOptions(cfgDir, ws, cliDir, ExternalDirUpdate{IncludeContext: new(false)})
	require.Error(t, err)

	// Valid global RO + files_only setup for update/resolve/error validation.
	gTOML := fmt.Sprintf("[sandbox]\nread_only_paths = %s\nfiles_only_paths = %s\n", tomlList([]string{globalRO}), tomlList([]string{globalRO}))
	require.NoError(t, os.WriteFile(filepath.Join(ConfigDir(cfgDir), ".env.toml"), []byte(gTOML), 0o600))
	wsExt := evalDir(t, t.TempDir())
	_, _, err = AddExternalDirWithContext(cfgDir, ws, wsExt, ModeReadWrite, true)
	require.NoError(t, err)

	assert.Nil(t, ResolveExternalContext(nil))
	cfg, err := LoadWorkspace(cfgDir, ws)
	require.NoError(t, err)
	cfg.Tools.WorkspaceDir = ws
	// CLI dir appears in both AllowedPaths and ReadOnlyPaths -> RO wins and ScopeCLI applies.
	cfg.Sandbox.AllowedPaths = append(cfg.Sandbox.AllowedPaths, cliDir)
	cfg.Sandbox.ReadOnlyPaths = append(cfg.Sandbox.ReadOnlyPaths, cliDir, "")
	resolved := ResolveExternalContext(cfg)
	var cliEntry ExternalDirEntry
	for _, e := range resolved {
		if e.Path == cliDir {
			cliEntry = e
		}
	}
	assert.Equal(t, ModeReadOnly, cliEntry.Mode)
	assert.Equal(t, ScopeCLI, cliEntry.Scope)

	// Validation & error guards on AddExternalDirWithContext and UpdateExternalDirWithOptions.
	_, _, err = AddExternalDirWithContext(cfgDir, "relative/ws", wsExt, ModeReadOnly, true)
	require.ErrorIs(t, err, ErrInvalidExternalDir)
	_, _, err = AddExternalDirWithContext(cfgDir, ws, globalRO, ModeReadOnly, true)
	require.ErrorIs(t, err, ErrExternalDirExists)

	optTrue := true
	_, _, err = UpdateExternalDirWithOptions(cfgDir, ws, " ", ExternalDirUpdate{IncludeContext: &optTrue})
	require.ErrorIs(t, err, ErrInvalidExternalDir)
	_, _, err = UpdateExternalDirWithOptions(cfgDir, "relative/ws", wsExt, ExternalDirUpdate{IncludeContext: &optTrue})
	require.ErrorIs(t, err, ErrInvalidExternalDir)
	_, _, err = UpdateExternalDirWithOptions(cfgDir, ws, cliDir, ExternalDirUpdate{IncludeContext: &optTrue})
	require.ErrorIs(t, err, ErrExternalDirNotFound)
	_, _, err = UpdateExternalDirWithOptions(cfgDir, ws, globalRO, ExternalDirUpdate{Mode: ModeReadWrite})
	require.ErrorIs(t, err, ErrExternalDirGlobalReadOnly)
	_, _, err = UpdateExternalDirWithOptions(cfgDir, ws, wsExt, ExternalDirUpdate{Mode: ExternalDirMode("bogus")})
	require.ErrorIs(t, err, ErrInvalidExternalDir)

	// Workspace dir shadowed by global files_only_paths cannot re-enable IncludeContext.
	wsInGlobalFO := evalDir(t, t.TempDir())
	_, _, err = AddExternalDirWithContext(cfgDir, ws, wsInGlobalFO, ModeReadOnly, false)
	require.NoError(t, err)
	gWithWsFO := fmt.Sprintf("[sandbox]\nread_only_paths = %s\nfiles_only_paths = %s\n", tomlList([]string{globalRO}), tomlList([]string{globalRO, wsInGlobalFO}))
	require.NoError(t, os.WriteFile(filepath.Join(ConfigDir(cfgDir), ".env.toml"), []byte(gWithWsFO), 0o600))
	_, _, err = UpdateExternalDirWithOptions(cfgDir, ws, wsInGlobalFO, ExternalDirUpdate{IncludeContext: &optTrue})
	require.ErrorIs(t, err, ErrExternalDirGlobalReadOnly)
}

func TestExternalRootPathHelpers(t *testing.T) {
	assert.True(t, HasGitPathComponent(".git/config"))
	assert.True(t, HasGitPathComponent("sub/.GIT/hooks"))
	assert.False(t, HasGitPathComponent(".github/workflows"))

	base := t.TempDir()
	realBase, err := filepath.EvalSymlinks(base)
	require.NoError(t, err)
	sub := filepath.Join(realBase, "sub", "file.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(sub), 0o755))
	require.NoError(t, os.WriteFile(sub, []byte("ok"), 0o644))

	assert.Equal(t, sub, EvalPathOrClean(sub))
	missing := filepath.Join(realBase, "missing", "dir")
	assert.Equal(t, missing, EvalPathOrClean(missing))

	rel, ok := RelWithinRoot(realBase, sub)
	assert.True(t, ok)
	assert.Equal(t, filepath.Join("sub", "file.md"), rel)

	_, ok = RelWithinRoot(realBase, filepath.Dir(realBase))
	assert.False(t, ok)
}
