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
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExternalSearchIsolationFolderAndOpenPurge(t *testing.T) {
	ctx := context.Background()
	parent := t.TempDir()
	hiddenBuild := filepath.Join(parent, ".hidden-parent", "build", "ext-ro")
	homeDir := t.TempDir()
	extTilde := filepath.Join(homeDir, "ext-ro", "docs")
	require.NoError(t, os.MkdirAll(filepath.Join(hiddenBuild, "docs"), 0o755))
	require.NoError(t, os.MkdirAll(extTilde, 0o755))

	// Blocked secrets inside RO external dir & nested RO workspace subdir.
	require.NoError(t, os.WriteFile(filepath.Join(hiddenBuild, ".env"), []byte("EXT_SECRET_TOKEN=leaked"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(hiddenBuild, "docs", "notes.md"), []byte("External Architecture Zebra"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(extTilde, "guide.md"), []byte("Tilde Guide Giraffe"), 0o644))

	wsDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(wsDir, "vendor-ro"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wsDir, "vendor-ro", "lib.go"), []byte("package vendor\n// VendorQuokka\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(wsDir, "vendor-ro", "secret.key"), []byte("NESTED_SECRET_KEY"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(wsDir, "main.go"), []byte("package main\n// PrimaryOctopus\n"), 0o644))

	sessDir := t.TempDir()
	approvalsFile := filepath.Join(t.TempDir(), "approvals.json")
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)

	cfg := config.DefaultConfig()
	cfg.Tools.WorkspaceDir = wsDir
	cfg.Session.StorageDir = sessDir
	cfg.Tools.ApprovalsFile = approvalsFile
	cfg.Blitz.PermissionMode = "default"
	cfg.Search.Enabled = true
	cfg.Sandbox.BlockedPaths = []string{"**/.env"}
	cfg.Sandbox.HiddenPaths = []string{"**/*.key"}
	cfg.Sandbox.ReadOnlyPaths = []string{hiddenBuild, filepath.Join(homeDir, "ext-ro"), "vendor-ro"}

	w, err := Open(ctx, cfg, Options{})
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return !w.SearchStatus().LastScan.IsZero()
	}, 5*time.Second, 20*time.Millisecond)

	// 1. Blocked secrets on RO roots & nested-RO must never be indexed/searchable.
	res, err := w.Search(ctx, api.SearchQuery{Text: "EXT_SECRET_TOKEN", Hidden: true})
	require.NoError(t, err)
	assert.Empty(t, res.Hits)
	res, err = w.Search(ctx, api.SearchQuery{Text: "NESTED_SECRET_KEY", Hidden: true})
	require.NoError(t, err)
	assert.Empty(t, res.Hits)

	// 2. Non-hidden external file under .hidden-parent/build/... is searchable WITHOUT Hidden:true.
	res, err = w.Search(ctx, api.SearchQuery{Text: "Zebra", Hidden: false})
	require.NoError(t, err)
	require.Len(t, res.Hits, 1)
	hiddenReal, _ := filepath.EvalSymlinks(hiddenBuild)
	wantNoteRef := filepath.ToSlash(filepath.Join(hiddenReal, "docs", "notes.md"))
	assert.Equal(t, wantNoteRef, res.Hits[0].Ref)

	// 3. Folder filter works with canonical abs path AND tilde path.
	res, err = w.Search(ctx, api.SearchQuery{Text: "Zebra", Folder: filepath.ToSlash(filepath.Join(hiddenReal, "docs"))})
	require.NoError(t, err)
	require.Len(t, res.Hits, 1)

	res, err = w.Search(ctx, api.SearchQuery{Text: "Giraffe", Folder: "~/ext-ro/docs"})
	require.NoError(t, err)
	require.Len(t, res.Hits, 1)

	// 4. Nested RO file appears once (relative "vendor-ro/lib.go", no duplicate abs ref).
	res, err = w.Search(ctx, api.SearchQuery{Text: "VendorQuokka"})
	require.NoError(t, err)
	require.Len(t, res.Hits, 1)
	assert.Equal(t, "vendor-ro/lib.go", res.Hits[0].Ref)

	// 5. Trailing-slash folder filter preserves canonical external root prefix.
	res, err = w.Search(ctx, api.SearchQuery{Text: "Zebra", Folder: filepath.ToSlash(filepath.Join(hiddenReal, "docs")) + "/"})
	require.NoError(t, err)
	require.Len(t, res.Hits, 1)
	assert.Equal(t, wantNoteRef, res.Hits[0].Ref)

	itemsBefore := w.SearchStatus().Items[api.SearchFiles]
	require.GreaterOrEqual(t, itemsBefore, 4)
	require.NoError(t, w.Close())

	// 6. Reopen with external roots removed: Open deterministically purges removed
	// external docs before any new scan finishes.
	cfg.Sandbox.ReadOnlyPaths = []string{"vendor-ro"}
	w2, err := Open(ctx, cfg, Options{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = w2.Close() })

	assert.Equal(t, 2, w2.SearchStatus().Items[api.SearchFiles])
	res, err = w2.Search(ctx, api.SearchQuery{Text: "Zebra"})
	require.NoError(t, err)
	assert.Empty(t, res.Hits)
}
