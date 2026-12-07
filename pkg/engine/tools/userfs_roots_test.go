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
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentRule_ExternalAndNestedROBlocked(t *testing.T) {
	wsDir := t.TempDir()
	extRO := t.TempDir()
	extRW := t.TempDir()
	outside := t.TempDir()
	nestedRO := filepath.Join(wsDir, "vendor-ro")

	require.NoError(t, os.MkdirAll(nestedRO, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, ".env"), []byte("SECRET=1"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, "secret.key"), []byte("KEY"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, "notes.md"), []byte("# notes"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(extRO, "secret.key"), filepath.Join(extRO, "link.txt")))

	require.NoError(t, os.WriteFile(filepath.Join(nestedRO, ".env"), []byte("SECRET=2"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(nestedRO, "secret.key"), []byte("KEY2"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(nestedRO, "notes.md"), []byte("ok"), 0o644))

	require.NoError(t, os.WriteFile(filepath.Join(extRW, ".env"), []byte("SECRET=3"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(extRW, "main.go"), []byte("package main"), 0o644))

	ws, err := OpenWorkspace(WorkspaceOptions{
		Dir:           wsDir,
		AllowedPaths:  []string{extRW},
		ReadOnlyPaths: []string{extRO, "vendor-ro"},
		BlockedPaths:  []string{"**/.env"},
		HiddenPaths:   []string{"**/*.key"},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = ws.Close() })

	extROReal := mustEvalSymlinks(t, extRO)
	extRWReal := mustEvalSymlinks(t, extRW)

	cases := map[string]string{
		filepath.Join(extROReal, ".env"):       "blocked",
		filepath.Join(extROReal, "secret.key"): "blocked",
		filepath.Join(extROReal, "link.txt"):   "blocked",
		filepath.Join(extROReal, "notes.md"):   "read_only",
		"vendor-ro/.env":                       "blocked",
		"vendor-ro/secret.key":                 "blocked",
		"vendor-ro/notes.md":                   "read_only",
		filepath.Join(extRWReal, ".env"):       "blocked",
		filepath.Join(extRWReal, "main.go"):    "",
		"../outside":                           "blocked",
		filepath.Join(outside, "other.txt"):    "blocked",
	}
	for p, want := range cases {
		t.Run(p, func(t *testing.T) {
			assert.Equal(t, want, ws.AgentRule(p))
		})
	}
}

func TestWorkspaceRel_TildeExpansion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ext := filepath.Join(home, "ext")
	require.NoError(t, os.MkdirAll(ext, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ext, "a.go"), []byte("package ext"), 0o644))

	ws, _ := newTestWorkspace(t)
	wsExt, err := OpenWorkspace(WorkspaceOptions{
		Dir:          ws.Dir(),
		AllowedPaths: []string{ext},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = wsExt.Close() })

	got, err := wsExt.Rel("~/ext/a.go")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(mustEvalSymlinks(t, ext), "a.go"), got)
}

func mustEvalSymlinks(t *testing.T, p string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(p)
	require.NoError(t, err)
	return real
}

func TestIsAbsExternalPath(t *testing.T) {
	yes := []string{"/ext/file.go", "/", "//server/share/x", "C:/ext/file.go", `C:\ext\file.go`, `\\server\share`}
	for _, p := range yes {
		assert.True(t, IsAbsExternalPath(p), p)
	}
	no := []string{"", ".", "a/b.go", "./a", "../x", "C:rel/file.go", "docs:notes"}
	for _, p := range no {
		assert.False(t, IsAbsExternalPath(p), p)
	}
}

func TestUserFS_ExternalRootsAndNestedRO(t *testing.T) {
	wsDir := t.TempDir()
	extRO := t.TempDir()
	extRW := t.TempDir()
	outside := t.TempDir()
	nestedRO := filepath.Join(wsDir, "vendor-ro")
	ctx := context.Background()

	require.NoError(t, os.MkdirAll(nestedRO, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wsDir, "primary.txt"), []byte("p"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(nestedRO, "dep.txt"), []byte("dep"), 0o644))
	require.NoError(t, os.Symlink("vendor-ro", filepath.Join(wsDir, "vendor-link")))

	require.NoError(t, os.WriteFile(filepath.Join(extRO, "ro.txt"), []byte("readonly"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(extRO, "sub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, "sub", "data.csv"), []byte("a,b\n1,2\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(extRW, "rw.txt"), []byte("rw"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(extRW, "escape.txt")))
	require.NoError(t, os.MkdirAll(filepath.Join(extRW, ".git"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(extRW, ".git", "config"), []byte("[core]"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, ".git"), []byte("gitdir: ../repo"), 0o644))

	ws, err := OpenWorkspace(WorkspaceOptions{
		Dir:           wsDir,
		AllowedPaths:  []string{extRW},
		ReadOnlyPaths: []string{extRO, "vendor-ro"},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = ws.Close() })

	extROReal := mustEvalSymlinks(t, extRO)
	extRWReal := mustEvalSymlinks(t, extRW)

	t.Run("ResolveUserPath and UserOpen across roots", func(t *testing.T) {
		_, slash, rootDir, external, ro, err := ws.ResolveUserPath(filepath.Join(extROReal, "ro.txt"))
		require.NoError(t, err)
		assert.Equal(t, filepath.ToSlash(filepath.Join(extROReal, "ro.txt")), slash)
		assert.Equal(t, filepath.ToSlash(extROReal), rootDir)
		assert.True(t, external)
		assert.True(t, ro)

		_, slash2, rootDir2, external2, ro2, err := ws.ResolveUserPath("vendor-ro/dep.txt")
		require.NoError(t, err)
		assert.Equal(t, "vendor-ro/dep.txt", slash2)
		assert.Equal(t, "", rootDir2)
		assert.False(t, external2)
		assert.True(t, ro2)

		f, err := ws.UserOpen(filepath.Join(extROReal, "sub", "data.csv"))
		require.NoError(t, err)
		b, err := io.ReadAll(f)
		_ = f.Close()
		require.NoError(t, err)
		assert.Equal(t, "a,b\n1,2\n", string(b))
	})

	t.Run("RW external reads writes upload rename remove and lock serialization", func(t *testing.T) {
		rwFile := filepath.Join(extRWReal, "rw.txt")
		data, info, err := ws.UserReadFile(rwFile, 1<<10)
		require.NoError(t, err)
		assert.Equal(t, "rw", string(data))
		assert.Equal(t, int64(2), info.Size())

		require.NoError(t, ws.UserWriteFile(ctx, filepath.Join(extRWReal, "sub", "made.txt"), []byte("ok"), nil))
		require.NoError(t, ws.UserMkdir(filepath.Join(extRWReal, "dir")))
		require.NoError(t, ws.UserRename(ctx, filepath.Join(extRWReal, "sub", "made.txt"), filepath.Join(extRWReal, "dir", "moved.txt")))
		assert.FileExists(t, filepath.Join(extRWReal, "dir", "moved.txt"))

		tmp, err := ws.UserCreateUpload(filepath.Join(extRWReal, "dir", "up.txt"))
		require.NoError(t, err)
		assert.True(t, filepath.IsAbs(tmp), "external upload temp stays under external root")
		require.NoError(t, ws.UserAppend(tmp, []byte("uploaded")))
		require.NoError(t, ws.UserFinishUpload(ctx, tmp, filepath.Join(extRWReal, "dir", "up.txt"), false))
		gotUp, _, err := ws.UserReadFile(filepath.Join(extRWReal, "dir", "up.txt"), 1<<10)
		require.NoError(t, err)
		assert.Equal(t, "uploaded", string(gotUp))

		unlock, err := ws.lockPaths(ctx, filepath.Join(extRWReal, "dir", "up.txt"))
		require.NoError(t, err)
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		err = ws.UserWriteFile(cctx, filepath.Join(extRWReal, "dir", "up.txt"), []byte("x"), nil)
		unlock()
		assert.ErrorIs(t, err, context.Canceled)

		require.NoError(t, ws.UserRemove(ctx, filepath.Join(extRWReal, "dir")))
		assert.NoDirExists(t, filepath.Join(extRWReal, "dir"))
	})

	t.Run("RO external, nested-RO, and symlink-to-RO refuse all writes", func(t *testing.T) {
		targets := []string{
			filepath.Join(extROReal, "ro.txt"),
			"vendor-ro/dep.txt",
			"vendor-link/dep.txt",
		}
		for _, target := range targets {
			_, _, err := ws.UserReadFile(target, 1<<10)
			require.NoError(t, err, target)

			for name, werr := range map[string]error{
				"write":   ws.UserWriteFile(ctx, target, []byte("x"), nil),
				"mkdir":   ws.UserMkdir(filepath.Join(filepath.Dir(target), "newdir")),
				"rename":  ws.UserRename(ctx, target, filepath.Join(filepath.Dir(target), "r.txt")),
				"copy":    ws.UserCopy(ctx, "primary.txt", filepath.Join(filepath.Dir(target), "c.txt")),
				"remove":  ws.UserRemove(ctx, target),
				"restore": ws.UserRestoreTrashed(ctx, "x", target),
			} {
				assert.ErrorIs(t, werr, ErrReadOnlyPath, "%s on %s", name, target)
			}
			_, uerr := ws.UserCreateUpload(target)
			assert.ErrorIs(t, uerr, ErrReadOnlyPath, "upload on %s", target)
			_, terr := ws.UserTrash(ctx, target)
			assert.ErrorIs(t, terr, ErrReadOnlyPath, "trash on %s", target)
		}
	})

	t.Run("Cross-root rename refused, cross-root copy allowed and safe", func(t *testing.T) {
		err := ws.UserRename(ctx, filepath.Join(extRWReal, "rw.txt"), "moved-into-primary.txt")
		assert.ErrorIs(t, err, ErrCrossRootMove)

		err = ws.UserRename(ctx, "primary.txt", filepath.Join(extRWReal, "moved-into-ext.txt"))
		assert.ErrorIs(t, err, ErrCrossRootMove)

		require.NoError(t, ws.UserCopy(ctx, filepath.Join(extROReal, "sub"), "copied-from-ro"))
		got, _, err := ws.UserReadFile("copied-from-ro/data.csv", 1<<10)
		require.NoError(t, err)
		assert.Equal(t, "a,b\n1,2\n", string(got))

		require.NoError(t, ws.UserCopy(ctx, "primary.txt", filepath.Join(extRWReal, "primary-copy.txt")))
		assert.FileExists(t, filepath.Join(extRWReal, "primary-copy.txt"))

		cctx, cancel := context.WithCancel(ctx)
		cancel()
		err = ws.UserCopy(cctx, filepath.Join(extROReal, "sub"), filepath.Join(extRWReal, "partial-copy"))
		require.Error(t, err)
		assert.NoDirExists(t, filepath.Join(extRWReal, "partial-copy"))
	})

	t.Run("Per-root .git and symlink escape denied fail-closed", func(t *testing.T) {
		for _, bad := range []string{
			filepath.Join(extRWReal, ".git"),
			filepath.Join(extRWReal, ".git", "config"),
			filepath.Join(extRWReal, ".GIT", "config"),
			filepath.Join(extROReal, ".git"),
		} {
			_, _, err := ws.UserReadFile(bad, 1<<10)
			assert.ErrorIs(t, err, ErrGitDir, bad)
		}
		_, _, err := ws.UserReadFile(filepath.Join(extRWReal, "escape.txt"), 1<<10)
		assert.Error(t, err)
		_, err = ws.UserStat(filepath.Join(extRWReal, "escape.txt"))
		assert.Error(t, err)
		assert.Error(t, ws.UserWriteFile(ctx, extRWReal, []byte("x"), nil))
		assert.Error(t, ws.UserRemove(ctx, extRWReal))
	})
}
