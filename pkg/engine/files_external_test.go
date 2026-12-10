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

package engine

import (
	"archive/zip"
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/lsp"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/retail-cortex/blitz/pkg/ostrash"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func slashJoin(parts ...string) string {
	return filepath.ToSlash(filepath.Join(parts...))
}

func TestExternalRootsFileServiceAndCallers(t *testing.T) {
	baseBuild := t.TempDir()
	extRO := filepath.Join(baseBuild, "build", "ext-ro")
	extRW := filepath.Join(baseBuild, "ext-rw")
	outside := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(extRO, ".GIT"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(extRW, ".git"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, ".env"), []byte("TOPSECRET=1"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, "readme.md"), []byte("# RO\n![ok](img/a.png)\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(extRO, "img"), 0o755))
	var pic bytes.Buffer
	require.NoError(t, png.Encode(&pic, image.NewGray(image.Rect(0, 0, 4, 4))))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, "img", "a.png"), pic.Bytes(), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(extRW, "leak.png"), pic.Bytes(), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, "data.csv"), []byte("a,b\n1,2\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(extRW, "main.go"), []byte("package main\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(extRW, "notes.md"), []byte("# Notes\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("leak"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(extRW, "escape.txt")))

	w, _ := openTestWith(t, func(c *config.Config) {
		c.Sandbox.AllowedPaths = []string{extRW}
		c.Sandbox.ReadOnlyPaths = []string{extRO, "vendor-ro"}
		c.Sandbox.BlockedPaths = []string{"**/.env"}
		write(t, c.Tools.WorkspaceDir, "vendor-ro/lib.go", "package vendor\n")
		write(t, c.Tools.WorkspaceDir, "vendor-ro/.env", "NESTED=1")
		write(t, c.Tools.WorkspaceDir, "local.go", "package local\n")
	})

	ctx := context.Background()
	extROReal, _ := filepath.EvalSymlinks(extRO)
	extRWReal, _ := filepath.EvalSymlinks(extRW)
	extROSlash := filepath.ToSlash(extROReal)
	extRWSlash := filepath.ToSlash(extRWReal)

	t.Run("ListDir external roots, ReadOnly flags, case-insensitive .git", func(t *testing.T) {
		rootList, err := w.ListDir(ctx, "", false)
		require.NoError(t, err)
		assert.Len(t, rootList.ExternalRoots, 2)
		for _, ext := range rootList.ExternalRoots {
			assert.NotContains(t, filepath.ToSlash(ext.Dir), "vendor-ro")
		}

		roList, err := w.ListDir(ctx, extROSlash, true)
		require.NoError(t, err)
		assert.True(t, roList.ReadOnly)
		assert.False(t, roList.Repo)
		byName := map[string]FileEntry{}
		for _, e := range roList.Entries {
			byName[e.Name] = e
		}
		assert.NotContains(t, byName, ".GIT", "top-level .git hidden case-insensitively")
		assert.Equal(t, "blocked", byName[".env"].AgentRule)
		assert.True(t, byName["readme.md"].ReadOnly)

		// Even a blocked hidden file inside RO root carries ReadOnly=true independently of AgentRule.
		envContent, err := w.ReadFile(slashJoin(extROReal, ".env"))
		require.NoError(t, err)
		assert.Equal(t, "blocked", envContent.AgentRule)
		assert.True(t, envContent.ReadOnly)
	})

	t.Run("RO mutations refused and RW mutations + Upload + Copy succeed", func(t *testing.T) {
		_, err := w.WriteFile(ctx, slashJoin(extROReal, "readme.md"), "hack", "")
		assert.ErrorIs(t, err, tools.ErrReadOnlyPath)
		_, err = w.WriteFile(ctx, filepath.ToSlash(filepath.Join("vendor-ro", "lib.go")), "hack", "")
		assert.ErrorIs(t, err, tools.ErrReadOnlyPath)

		rwNote := slashJoin(extRWReal, "created.md")
		ver, err := w.WriteFile(ctx, rwNote, "hello\n", "")
		require.NoError(t, err)
		assert.NotEmpty(t, ver)
		require.NoError(t, w.CreateFolder(slashJoin(extRWReal, "sub")))
		require.NoError(t, w.RenameFile(ctx, rwNote, slashJoin(extRWReal, "sub", "renamed.md")))

		upSlash := slashJoin(extRWReal, "up.txt")
		id, _, err := w.UploadFile(ctx, upSlash, "", []byte("part1-"), false, false)
		require.NoError(t, err)
		_, _, err = w.UploadFile(ctx, upSlash, id, []byte("part2"), true, false)
		require.NoError(t, err)
		gotUp, err := w.ReadFile(upSlash)
		require.NoError(t, err)
		assert.Equal(t, "part1-part2", gotUp.Text)

		copiedSlash := slashJoin(extRWReal, "copied-readme.md")
		require.NoError(t, w.CopyFile(ctx, slashJoin(extROReal, "readme.md"), copiedSlash))
		assert.FileExists(t, filepath.Join(extRWReal, "copied-readme.md"))
		assert.ErrorIs(t, w.RenameFile(ctx, copiedSlash, "moved.md"), tools.ErrCrossRootMove)
	})

	t.Run("ReadTable, RenderDocx, OpenDocument StateNone, OpenTerminal, and primary-only Git", func(t *testing.T) {
		page, err := w.ReadTable(ctx, TableQuery{Path: slashJoin(extROReal, "data.csv")})
		require.NoError(t, err)
		assert.Equal(t, 1, page.Total)

		// Valid in-root and canonical cross-root primary images embed in RenderDocx while escape / missing / cross-root-relative images are omitted.
		require.NoError(t, os.WriteFile(filepath.Join(w.Dir(), "primary.png"), pic.Bytes(), 0o644))
		primaryLink := filepath.ToSlash(filepath.Join(w.Dir(), "primary.png"))
		docxBytes, err := w.RenderDocx(slashJoin(extROReal, "readme.md"), "# Hi\n\n![ok](img/a.png) ![root](/img/a.png) ![primary]("+primaryLink+") ![missing](missing.png) ![escape](../../../../etc/passwd) ![cross](../ext-rw/leak.png)\n", nil)
		require.NoError(t, err)
		zr, err := zip.NewReader(bytes.NewReader(docxBytes), int64(len(docxBytes)))
		require.NoError(t, err)
		var mediaNames []string
		for _, f := range zr.File {
			if strings.HasPrefix(f.Name, "word/media/") {
				mediaNames = append(mediaNames, f.Name)
			}
		}
		assert.Equal(t, []string{"word/media/image1.png", "word/media/image2.png", "word/media/image3.png"}, mediaNames)

		mainSlash := slashJoin(extRWReal, "main.go")
		info, err := w.OpenDocument(ctx, "tab1", mainSlash, "package main\n", 1, nil)
		require.NoError(t, err)
		assert.Equal(t, lsp.StateNone, info.State)

		term, err := w.OpenTerminal(extRWSlash, 80, 24, "1.0")
		if err == nil {
			assert.NotEmpty(t, term.Info().Shell)
			w.Terminals().CloseAll()
		}

		assert.ErrorIs(t, w.GitFileAction(ctx, mainSlash, GitStage), ErrBadPath)
		_, _, err = w.History(ctx, mainSlash, 5, 0)
		assert.ErrorIs(t, err, ErrBadPath)
		_, err = w.ResolveConflict(ctx, mainSlash, KeepMine)
		assert.ErrorIs(t, err, ErrBadPath)
	})

	t.Run("TrashFile EXDEV safety on external root", func(t *testing.T) {
		target := filepath.Join(extRWReal, "temp-trash.txt")
		require.NoError(t, os.WriteFile(target, []byte("bye"), 0o644))
		_, err := w.TrashFile(ctx, filepath.ToSlash(target))
		assert.ErrorIs(t, err, ostrash.ErrUnavailable)
		assert.NoDirExists(t, filepath.Join(extRWReal, ".blitz"))
		assert.FileExists(t, target)

		sys := t.TempDir()
		defer ostrash.Fake(sys)()
		id, err := w.TrashFile(ctx, filepath.ToSlash(target))
		require.NoError(t, err)
		assert.NoFileExists(t, target)
		require.NoError(t, w.RestoreFile(ctx, id, filepath.ToSlash(target)))
		assert.FileExists(t, target)
	})

	t.Run("FindPaths enumerates external roots and bounds withFolders", func(t *testing.T) {
		all, err := w.FindPaths(ctx, "", 200, true)
		require.NoError(t, err)
		assert.Contains(t, all, slashJoin(extROReal, "readme.md"))
		assert.Contains(t, all, extROSlash+"/")
		assert.Contains(t, all, slashJoin(extRWReal, "main.go"))
		assert.NotContains(t, all, slashJoin(extROReal, ".env"))
		assert.NotContains(t, all, slashJoin(extRWReal, "escape.txt"))
		assert.NotContains(t, all, filepath.ToSlash(filepath.VolumeName(extROReal)+string(filepath.Separator)), "withFolders must stop at external root boundary")
		assert.NotContains(t, all, filepath.ToSlash(baseBuild)+"/", "parent build dir must not leak as folder")
		for _, p := range all {
			assert.False(t, strings.Contains(p, "vendor-ro") && tools.IsAbsExternalPath(p), "nested RO root must not duplicate with abs path: %s", p)
		}
	})

	t.Run("withMentions tilde expansion, bare @/ guard, and mentionFolder symlink exclusion", func(t *testing.T) {
		home := t.TempDir()
		extHome := filepath.Join(home, "ext-docs")
		require.NoError(t, os.MkdirAll(extHome, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(extHome, "guide.md"), []byte("# Guide\n"), 0o644))
		require.NoError(t, os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(extHome, "bad-link.txt")))

		wm, _ := openTestWith(t, func(c *config.Config) {
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			c.Sandbox.AllowedPaths = []string{extHome}
		})
		extHomeReal, _ := filepath.EvalSymlinks(extHome)
		got := wm.withMentions(ctx, "P", "look at @~/ext-docs/guide.md and @"+filepath.ToSlash(extHomeReal)+"/ and @/")
		assert.Contains(t, got, "guide.md")
		assert.Contains(t, got, "# Guide")
		assert.NotContains(t, got, "bad-link.txt")
		assert.NotContains(t, got, `<folder path=".">`)
	})

	t.Run("DeleteFile and StatFiles", func(t *testing.T) {
		roReadme := slashJoin(extROReal, "readme.md")
		rwMissing := slashJoin(extRWReal, "missing.txt")
		unconfiguredMissing := slashJoin(outside, "missing.txt")
		assert.ErrorIs(t, w.DeleteFile(ctx, roReadme), tools.ErrReadOnlyPath)
		assert.Error(t, w.DeleteFile(ctx, unconfiguredMissing))

		delTarget := filepath.Join(extRWReal, "delete-me.txt")
		require.NoError(t, os.WriteFile(delTarget, []byte("bye"), 0o644))
		require.NoError(t, w.DeleteFile(ctx, filepath.ToSlash(delTarget)))
		assert.NoFileExists(t, delTarget)

		stats := w.StatFiles([]string{roReadme, rwMissing, unconfiguredMissing})
		assert.NotEmpty(t, stats[roReadme])
		assert.Contains(t, stats, rwMissing)
		assert.Equal(t, "", stats[rwMissing])
		assert.NotContains(t, stats, unconfiguredMissing)
	})
}

func TestExternalRootsListFilesCappedAndUnreadable(t *testing.T) {
	ctx := context.Background()
	capExt := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(capExt, "e1.txt"), []byte("1"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(capExt, "e2.txt"), []byte("2"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(capExt, "e3.txt"), []byte("3"), 0o644))
	wCap, _ := openTestWith(t, func(c *config.Config) {
		c.Search.Enabled = false
		c.Sandbox.AllowedPaths = []string{capExt}
		write(t, c.Tools.WorkspaceDir, "local.txt", "ok\n")
	})

	prev := maxWalked
	maxWalked = 2
	t.Cleanup(func() { maxWalked = prev })
	capped, err := wCap.FindPaths(ctx, "", 20, false)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(capped), 2)
	assert.Contains(t, capped, "local.txt")

	// Unreadable/removed external root logs warning without failing primary listing.
	maxWalked = prev
	wMissing, _ := openTestWith(t, func(c *config.Config) {
		c.Search.Enabled = false
		c.Sandbox.AllowedPaths = []string{capExt}
		write(t, c.Tools.WorkspaceDir, "local.txt", "ok\n")
	})
	require.NoError(t, os.RemoveAll(capExt))
	listed, err := wMissing.FindPaths(ctx, "", 20, false)
	require.NoError(t, err)
	assert.Contains(t, listed, "local.txt")
}

func TestExternalRootsWorkspaceTrashROAndNestedExtFindPathsDedup(t *testing.T) {
	ctx := context.Background()
	outer := t.TempDir()
	nestedRW := filepath.Join(outer, "sub-rw")
	require.NoError(t, os.MkdirAll(nestedRW, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(outer, "outer.md"), []byte("outer\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(nestedRW, "inner.md"), []byte("inner\n"), 0o644))

	w, _ := openTestWith(t, func(c *config.Config) {
		c.Search.Enabled = false
		c.Tools.Trash = config.TrashWorkspace
		c.Sandbox.AllowedPaths = []string{nestedRW}
		c.Sandbox.ReadOnlyPaths = []string{outer, "parent/vendor-ro"}
		write(t, c.Tools.WorkspaceDir, "parent/vendor-ro/dep.txt", "locked\n")
	})

	outerReal, _ := filepath.EvalSymlinks(outer)

	// Workspace-trash mode must refuse RO targets with ErrReadOnlyPath without .blitz/trash side effects.
	_, err := w.TrashFile(ctx, slashJoin(outerReal, "outer.md"))
	assert.ErrorIs(t, err, tools.ErrReadOnlyPath)
	_, err = w.TrashFile(ctx, filepath.ToSlash(filepath.Join("parent", "vendor-ro", "dep.txt")))
	assert.ErrorIs(t, err, tools.ErrReadOnlyPath)
	_, err = w.TrashFile(ctx, "parent")
	assert.ErrorIs(t, err, tools.ErrReadOnlyPath)
	assert.NoDirExists(t, filepath.Join(w.Dir(), ".blitz", "trash"))

	// Nested external roots must not duplicate entries in FindPaths.
	paths, err := w.FindPaths(ctx, "inner.md", 100, false)
	require.NoError(t, err)
	innerPath := slashJoin(outerReal, "sub-rw", "inner.md")
	count := 0
	for _, p := range paths {
		if p == innerPath {
			count++
		}
	}
	assert.Equal(t, 1, count, "FindPaths returned duplicate nested external path: %v", paths)
}
