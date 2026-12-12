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

package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func tryToolSymlink(t *testing.T, target, link string) bool {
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

func TestWorkspaceExternalContextRootsAndInRootReads(t *testing.T) {
	wsDir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	extCtx, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	extFO, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	outside, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	require.NoError(t, os.MkdirAll(filepath.Join(extCtx, ".agents", "specs"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(extCtx, ".agents", "specs", "001.md"), []byte("# Spec\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(extCtx, ".env"), []byte("SECRET=1\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "leak.md"), []byte("secret"), 0o644))

	cfg := config.DefaultConfig()
	cfg.Tools.WorkspaceDir = wsDir
	cfg.Session.StorageDir = t.TempDir()
	cfg.Images.Dir = t.TempDir()
	cfg.Sandbox.ReadOnlyPaths = []string{extCtx, extFO}
	cfg.Sandbox.FilesOnlyPaths = []string{extFO}

	ws, err := OpenWorkspaceForConfig(cfg)
	require.NoError(t, err)

	assert.Len(t, ws.ExternalRoots(), 2)
	assert.Equal(t, []string{extCtx}, ws.ExternalContextRootDirs())
	assert.Equal(t, []config.ExternalDirState{
		{Dir: extCtx, Writable: false, FilesOnly: false},
		{Dir: extFO, Writable: false, FilesOnly: true},
	}, ws.ExternalDirStates())

	// Toggling context directories in place swaps context membership without reopening roots.
	ws.SetExternalContextDirs([]string{extCtx})
	assert.Equal(t, []string{extFO}, ws.ExternalContextRootDirs())

	// os.Root-confined external reads succeed for regular files and block .git.
	entries, err := ws.ReadDirInRoot(extCtx, filepath.ToSlash(filepath.Join(".agents", "specs")))
	require.NoError(t, err)
	assert.NotEmpty(t, entries)

	got, err := ws.ReadFileInRoot(extCtx, filepath.ToSlash(filepath.Join(".agents", "specs", "001.md")), 0)
	require.NoError(t, err)
	assert.Equal(t, "# Spec\n", string(got))

	_, err = ws.StatInRoot(extCtx, filepath.Join(".git", "config"))
	require.ErrorIs(t, err, ErrGitDir)

	t.Run("symlinks blocked", func(t *testing.T) {
		if !tryToolSymlink(t, filepath.Join(outside, "leak.md"), filepath.Join(extCtx, ".agents", "specs", "escape.md")) {
			t.Skipf("symlinks require elevated privileges on %s", runtime.GOOS)
		}
		require.True(t, tryToolSymlink(t, filepath.Join(extCtx, ".env"), filepath.Join(extCtx, ".agents", "specs", "hidden-link.md")))
		_, err := ws.ReadFileInRoot(extCtx, filepath.ToSlash(filepath.Join(".agents", "specs", "escape.md")), 0)
		require.Error(t, err)
		_, err = ws.ReadFileInRoot(extCtx, filepath.ToSlash(filepath.Join(".agents", "specs", "hidden-link.md")), 0)
		require.Error(t, err)
	})

	// Ownership transfers cleanly through WithWorkspace and closes on Registry.Close.
	reg, err := NewRegistryWithOptions(cfg, nil, nil, WithWorkspace(ws))
	require.NoError(t, err)
	assert.Same(t, ws, reg.Workspace())
	require.NoError(t, reg.Close())
}

func TestWithWorkspaceClosedOnRegistryError(t *testing.T) {
	wsDir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	extDir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	cfg := config.DefaultConfig()
	cfg.Tools.WorkspaceDir = wsDir
	cfg.Sandbox.ReadOnlyPaths = []string{extDir}
	ws, err := OpenWorkspaceForConfig(cfg)
	require.NoError(t, err)

	badCfg := config.DefaultConfig()
	badCfg.Tools.WorkspaceDir = wsDir
	badCfg.Sandbox.ReadOnlyPaths = []string{extDir}
	badCfg.Sandbox.ScrubEnv = []string{"[invalid-glob"}
	_, err = NewRegistryWithOptions(badCfg, nil, nil, WithWorkspace(ws))
	require.Error(t, err)
	// Confirm ws was closed by Registry error path (subsequent StatInRoot returns closed error).
	_, sErr := ws.StatInRoot(extDir, ".")
	require.Error(t, sErr)
}

func TestWorkspaceExternalEdgeCases(t *testing.T) {
	_, err := OpenWorkspaceForConfig(nil)
	require.Error(t, err)

	badCfg := config.DefaultConfig()
	badCfg.Tools.WorkspaceDir = t.TempDir()
	badCfg.Permissions = config.PermissionsConfig{Allow: []string{"invalid("}}
	_, err = OpenWorkspaceForConfig(badCfg)
	require.Error(t, err)

	wsDir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	extDir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	otherDir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	require.NoError(t, os.MkdirAll(filepath.Join(extDir, "nested"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(extDir, "big.txt"), []byte("1234567890"), 0o644))

	cfg := config.DefaultConfig()
	cfg.Tools.WorkspaceDir = wsDir
	wsPlain, err := OpenWorkspaceForConfig(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = wsPlain.Close() })
	assert.Nil(t, wsPlain.ExternalDirStates())
	wsPlain.SetExternalContextDirs([]string{extDir})

	cfg.Sandbox.ReadOnlyPaths = []string{extDir}
	ws, err := OpenWorkspaceForConfig(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ws.Close() })

	entries, err := ws.ReadDirInRoot(extDir, ".")
	require.NoError(t, err)
	assert.NotEmpty(t, entries)

	_, err = ws.StatInRoot(otherDir, ".")
	require.ErrorIs(t, err, ErrOutsideWorkspace)
	_, err = ws.ReadDirInRoot(extDir, "../outside")
	require.ErrorIs(t, err, ErrOutsideWorkspace)
	_, err = ws.ReadDirInRoot(extDir, otherDir)
	require.ErrorIs(t, err, ErrOutsideWorkspace)

	_, err = ws.ReadFileInRoot(extDir, "nested", 1024)
	require.Error(t, err)
	_, err = ws.ReadFileInRoot(extDir, "missing.txt", 1024)
	require.Error(t, err)
	_, err = ws.ReadFileInRoot(extDir, "big.txt", 4)
	require.Error(t, err)

	// Blank and unresolved-prefix FilesOnlyPaths entries normalize without error.
	ws.SetExternalContextDirs([]string{" ", filepath.Join(extDir, "uncreated", "leaf")})

	// Nested .git and symlinks targeting .git are blocked as git internals.
	require.NoError(t, os.MkdirAll(filepath.Join(extDir, "sub", ".git"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(extDir, "sub", ".git", "hooks.md"), []byte("secret"), 0o644))
	_, err = ws.StatInRoot(extDir, filepath.ToSlash(filepath.Join("sub", ".git", "hooks.md")))
	require.ErrorIs(t, err, ErrGitDir)

	t.Run("git symlinks blocked", func(t *testing.T) {
		require.NoError(t, os.MkdirAll(filepath.Join(extDir, ".git"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(extDir, ".git", "config"), []byte("[core]\n"), 0o644))
		if !tryToolSymlink(t, filepath.Join(extDir, ".git"), filepath.Join(extDir, "git-link")) {
			t.Skipf("symlinks require elevated privileges on %s", runtime.GOOS)
		}
		_, err := ws.StatInRoot(extDir, filepath.ToSlash(filepath.Join("git-link", "config")))
		require.Error(t, err)
		require.NoError(t, os.MkdirAll(filepath.Join(extDir, ".agents", "rules"), 0o755))
		require.True(t, tryToolSymlink(t, filepath.Join("..", "..", "sub", ".git"), filepath.Join(extDir, ".agents", "rules", "subgit")))
		_, err = ws.StatInRoot(extDir, filepath.ToSlash(filepath.Join(".agents", "rules", "subgit", "hooks.md")))
		require.ErrorIs(t, err, ErrGitDir)
		_, err = ws.ReadDirInRoot(extDir, filepath.ToSlash(filepath.Join(".agents", "rules", "subgit")))
		require.ErrorIs(t, err, ErrGitDir)
	})
}
