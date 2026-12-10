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
	"strings"
	"testing"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExternalGraphIsolationAndOpenPurge(t *testing.T) {
	ctx := context.Background()
	parent := t.TempDir()
	extRO := filepath.Join(parent, ".hidden-parent", "build", "ext-ro")
	require.NoError(t, os.MkdirAll(filepath.Join(extRO, "pkg", "svc"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(extRO, "docs"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, ".env"), []byte("SECRET_GRAPH_TOKEN=leaked\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, "pkg", "svc", "svc.go"), []byte("package svc\n\nfunc SharedFunc() {}\nfunc CallShared() { SharedFunc() }\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, "docs", "notes.md"), []byte("# Notes\nSee [table](../data/table.csv) and `SharedFunc`.\n"), 0o644))

	wsDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(wsDir, "pkg", "svc"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(wsDir, "vendor-ro"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wsDir, "pkg", "svc", "svc.go"), []byte("package svc\n\nfunc SharedFunc() {}\nfunc CallShared() { SharedFunc() }\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(wsDir, "vendor-ro", "lib.go"), []byte("package vendorro\n\nfunc VendorOnly() {}\nfunc CallVendor() { VendorOnly() }\n"), 0o644))

	cfg := config.DefaultConfig()
	cfg.Tools.WorkspaceDir = wsDir
	cfg.Session.StorageDir = t.TempDir()
	cfg.Tools.ApprovalsFile = filepath.Join(t.TempDir(), "approvals.json")
	cfg.Blitz.PermissionMode = "default"
	cfg.Search.Enabled = true
	cfg.Search.Graph = true
	cfg.Search.Enrich = false
	cfg.Sandbox.BlockedPaths = []string{"**/.env"}
	cfg.Sandbox.ReadOnlyPaths = []string{extRO, "vendor-ro"}

	w, err := Open(ctx, cfg, Options{})
	require.NoError(t, err)

	extReal, _ := filepath.EvalSymlinks(extRO)
	extSlash := filepath.ToSlash(extReal)
	wantPrimarySym := "sym:svc.SharedFunc"
	wantExtSym := "sym:ext:" + extSlash + "::svc.SharedFunc"
	wantExtStub := "file:" + extSlash + "/data/table.csv"

	var lastOverview api.GraphResult
	require.Eventually(t, func() bool {
		res, qErr := w.QueryGraph(ctx, api.GraphQuery{Operation: "overview"})
		if qErr != nil || res.Stats == nil {
			return false
		}
		lastOverview = res
		return res.Stats.Docs >= 4
	}, 10*time.Second, 25*time.Millisecond, "last overview: %+v", lastOverview)

	// SharedFunc appears as two distinct isolated nodes with zero cross-root edges.
	qRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "query", Query: "SharedFunc", Depth: 2})
	require.NoError(t, err)
	nodeMap := make(map[string]api.GraphNode, len(qRes.Nodes))
	for _, n := range qRes.Nodes {
		nodeMap[n.ID] = n
	}
	assert.Contains(t, nodeMap, wantPrimarySym)
	assert.Contains(t, nodeMap, wantExtSym)
	for _, e := range qRes.Edges {
		srcExt := strings.Contains(e.Source, extSlash)
		tgtExt := strings.Contains(e.Target, extSlash)
		assert.Equal(t, srcExt, tgtExt, "cross-root edge not allowed: %+v", e)
	}

	// Unindexed stub referenced by external notes.md exists; blocked .env is absent.
	stubRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "query", Query: "table.csv"})
	require.NoError(t, err)
	stubIDs := make([]string, 0, len(stubRes.Nodes))
	for _, n := range stubRes.Nodes {
		stubIDs = append(stubIDs, n.ID)
	}
	assert.Contains(t, stubIDs, wantExtStub)

	envRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "query", Query: ".env"})
	require.NoError(t, err)
	for _, n := range envRes.Nodes {
		assert.NotContains(t, n.Ref, ".env")
	}

	// Nested RO indexed once under relative path.
	vRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "query", Query: "VendorOnly"})
	require.NoError(t, err)
	vendorRefs := 0
	for _, n := range vRes.Nodes {
		if n.ID == "sym:vendorro.VendorOnly" {
			vendorRefs++
			assert.Equal(t, "vendor-ro/lib.go", n.Ref)
		}
		assert.NotContains(t, n.ID, "ext:")
	}
	assert.Equal(t, 1, vendorRefs)
	require.NoError(t, w.Close())

	// Reopen with extRO removed: zero nodes/edges/stubs remain for extRO immediately.
	cfg.Sandbox.ReadOnlyPaths = []string{"vendor-ro"}
	w2, err := Open(ctx, cfg, Options{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = w2.Close() })

	ov2, err := w2.QueryGraph(ctx, api.GraphQuery{Operation: "overview"})
	require.NoError(t, err)
	require.NotNil(t, ov2.Stats)
	assert.Equal(t, 2, ov2.Stats.Docs, "only primary docs remain immediately after Open")

	extCheck, err := w2.QueryGraph(ctx, api.GraphQuery{Operation: "query", Query: "table.csv"})
	require.NoError(t, err)
	for _, n := range extCheck.Nodes {
		assert.NotContains(t, n.Ref, extSlash)
		assert.NotContains(t, n.ID, extSlash)
	}
	sharedAfter, err := w2.QueryGraph(ctx, api.GraphQuery{Operation: "query", Query: "SharedFunc"})
	require.NoError(t, err)
	afterIDs := make(map[string]bool, len(sharedAfter.Nodes))
	for _, n := range sharedAfter.Nodes {
		afterIDs[n.ID] = true
		assert.NotContains(t, n.Ref, extSlash)
	}
	assert.True(t, afterIDs[wantPrimarySym])
	assert.False(t, afterIDs[wantExtSym])
}
