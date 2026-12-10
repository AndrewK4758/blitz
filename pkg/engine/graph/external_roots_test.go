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

package graph

import (
	"context"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func extSlashPrefix(root string) string {
	return strings.Join([]string{root, ""}, "/")
}

func TestExternalGraphRootIsolationAndConfinement(t *testing.T) {
	ctx := context.Background()
	dbDir := t.TempDir()
	extRoot := filepath.ToSlash(filepath.Join(t.TempDir(), "ext-ro"))
	extPrefix := extSlashPrefix(extRoot)

	idx, err := Open(dbDir, nil, WithExternalRoots([]string{extRoot}))
	require.NoError(t, err)
	defer idx.Close()

	err = idx.Sync(ctx, []DocInput{
		{
			Source: "files",
			Ref:    "pkg/a/a.go",
			Hash:   "p1",
			Text:   "package a\n\nfunc Helper() {}\nfunc PrimaryOnly() {}\nfunc Run() { Helper(); PrimaryOnly() }\n",
		},
		{
			Source:  "files",
			RootDir: extRoot,
			RelPath: "pkg/a/a.go",
			Ref:     path.Join(extRoot, "pkg", "a", "a.go"),
			Hash:    "e1",
			Text:    "package a\n\nfunc Helper() {}\nfunc Run() { Helper() }\n",
		},
		{
			Source:  "files",
			RootDir: extRoot,
			RelPath: "docs/other.md",
			Ref:     path.Join(extRoot, "docs", "other.md"),
			Hash:    "e2",
			Text:    "# Other\nHello.\n",
		},
		{
			Source:  "files",
			RootDir: extRoot,
			RelPath: "docs/readme.md",
			Ref:     path.Join(extRoot, "docs", "readme.md"),
			Hash:    "e3",
			Text:    "# Readme\nSee [other](other.md), [escape](../../escape.md), [sales](../data/sales.csv), `Helper`, and `PrimaryOnly`.\n",
		},
		{
			Source:  "files",
			RootDir: extRoot,
			RelPath: "web/util.ts",
			Ref:     path.Join(extRoot, "web", "util.ts"),
			Hash:    "e4",
			Text:    "export function utilHelper() {}\n",
		},
		{
			Source:  "files",
			RootDir: extRoot,
			RelPath: "web/app.ts",
			Ref:     path.Join(extRoot, "web", "app.ts"),
			Hash:    "e5",
			Text:    "import { utilHelper } from \"./util\"\nimport { bad } from \"../../escape\"\nexport function appInit() {}\n",
		},
	})
	require.NoError(t, err)

	// Both primary and scoped external symbols exist without colliding.
	helperNodes, err := idx.SearchNodes(ctx, "Helper", 10)
	require.NoError(t, err)
	helperIDs := make(map[string]bool, len(helperNodes))
	for _, n := range helperNodes {
		helperIDs[n.ID] = true
	}
	assert.True(t, helperIDs["sym:a.Helper"])
	assert.True(t, helperIDs["sym:ext:"+extRoot+"::a.Helper"])

	escapedNodes, err := idx.SearchNodes(ctx, "escape", 10)
	require.NoError(t, err)
	assert.Empty(t, escapedNodes)

	sub := idx.Neighborhood([]string{"file:" + path.Join(extRoot, "docs", "readme.md")}, "bfs", 2, 2000)
	nodeIDs := make(map[string]bool, len(sub.Nodes))
	for _, n := range sub.Nodes {
		nodeIDs[n.ID] = true
		assert.NotContains(t, n.ID, "escape")
		if n.Ref != "" {
			assert.True(t, strings.HasPrefix(n.Ref, extPrefix), "primary ref leaked into external subgraph: %s", n.Ref)
		}
	}
	assert.True(t, nodeIDs["file:"+path.Join(extRoot, "docs", "other.md")], "relative link within external root resolves")
	assert.True(t, nodeIDs["file:"+path.Join(extRoot, "data", "sales.csv")], "relative unindexed file stub resolves in external root")
	assert.True(t, nodeIDs["sym:ext:"+extRoot+"::a.Helper"], "backtick symbol resolves inside external root")
	assert.False(t, nodeIDs["sym:a.Helper"], "primary Helper must not leak into external neighborhood")
	assert.False(t, nodeIDs["sym:a.PrimaryOnly"], "primary-only symbol must not resolve from external doc")

	primSub := idx.Neighborhood([]string{"file:pkg/a/a.go"}, "bfs", 2, 2000)
	for _, n := range primSub.Nodes {
		assert.False(t, strings.HasPrefix(n.Ref, extPrefix), "external node leaked into primary subgraph: %s", n.ID)
	}

	appSub := idx.Neighborhood([]string{"file:" + path.Join(extRoot, "web", "app.ts")}, "bfs", 1, 2000)
	appIDs := make(map[string]bool, len(appSub.Nodes))
	for _, n := range appSub.Nodes {
		appIDs[n.ID] = true
		assert.NotContains(t, n.ID, "escape")
	}
	assert.True(t, appIDs["file:"+path.Join(extRoot, "web", "util.ts")], "external relative TS import stays rooted in extRoot")
}

func TestExternalGraphRootRelativeSkipAndOpenPurge(t *testing.T) {
	ctx := context.Background()
	dbDir := t.TempDir()
	extRoot := filepath.ToSlash(filepath.Join(t.TempDir(), ".hidden-parent", "build", "ext-ro"))
	mainRef := path.Join(extRoot, "main.go")
	vendorRef := path.Join(extRoot, "node_modules", "a.js")
	salesRef := path.Join(extRoot, "data", "sales.csv")

	idx, err := Open(dbDir, nil, WithExternalRoots([]string{extRoot}))
	require.NoError(t, err)

	err = idx.Sync(ctx, []DocInput{
		{
			Source: "files",
			Ref:    "primary.go",
			Hash:   "p1",
			Text:   "package p\n\nfunc Primary() {}\n",
		},
		{
			Source:  "files",
			RootDir: extRoot,
			RelPath: "main.go",
			Ref:     mainRef,
			Hash:    "e1",
			Text:    "package main\n\nfunc ExtMain() {}\n",
		},
		{
			Source:  "files",
			RootDir: extRoot,
			RelPath: "node_modules/a.js",
			Ref:     vendorRef,
			Hash:    "e2",
			Text:    "export function skippedVendor() {}\n",
		},
		{
			Source:  "files",
			RootDir: extRoot,
			RelPath: "docs/readme.md",
			Ref:     path.Join(extRoot, "docs", "readme.md"),
			Hash:    "e3",
			Text:    "See [sales](../data/sales.csv)\n",
		},
	})
	require.NoError(t, err)

	extMainSub := idx.Neighborhood([]string{"file:" + mainRef}, "bfs", 1, 500)
	require.NotEmpty(t, extMainSub.Nodes, "ancestor .hidden-parent/build must not trigger SkipForGraph")

	vendorHits, err := idx.SearchNodes(ctx, "skippedVendor", 5)
	require.NoError(t, err)
	assert.Empty(t, vendorHits, "root-relative node_modules must still be skipped")

	readmeSub := idx.Neighborhood([]string{"file:" + path.Join(extRoot, "docs", "readme.md")}, "bfs", 1, 500)
	var hasSales bool
	for _, n := range readmeSub.Nodes {
		if n.ID == "file:"+salesRef {
			hasSales = true
		}
	}
	assert.True(t, hasSales, "orphan-candidate stub exists while root mounted")
	require.NoError(t, idx.Close())

	// Reopen with external root removed WITHOUT Sync: Open must purge removed docs,
	// nodes, nodes_fts, edges, communities, and orphan KindFile stubs.
	idx2, err := Open(dbDir, nil, WithExternalRoots(nil))
	require.NoError(t, err)
	defer idx2.Close()

	extLike := extSlashPrefix(extRoot) + "%"
	fileLike := "file:" + extLike
	scopedLike := "%ext:" + extLike
	for _, q := range []struct {
		name string
		sql  string
		args []any
	}{
		{"graph_docs", `SELECT count(*) FROM graph_docs WHERE ref LIKE ?`, []any{extLike}},
		{"nodes", `SELECT count(*) FROM nodes WHERE ref LIKE ? OR id LIKE ? OR id LIKE ?`, []any{extLike, fileLike, scopedLike}},
		{"nodes_fts", `SELECT count(*) FROM nodes_fts WHERE ref LIKE ? OR id LIKE ? OR id LIKE ?`, []any{extLike, fileLike, scopedLike}},
		{"edges", `SELECT count(*) FROM edges WHERE doc_ref LIKE ? OR src_id LIKE ? OR tgt_id LIKE ?`, []any{extLike, "%" + extLike, "%" + extLike}},
	} {
		var cnt int
		require.NoError(t, idx2.db.QueryRow(q.sql, q.args...).Scan(&cnt), q.name)
		assert.Zero(t, cnt, "%s must have 0 rows for removed external root", q.name)
	}

	st := idx2.Stats()
	assert.Equal(t, 1, st.Docs)
	assert.Greater(t, st.Nodes, 0)
	comms := idx2.Communities(12)
	assert.Equal(t, st.Communities, len(comms))
}

func TestExternalGraphCommunityFiltering(t *testing.T) {
	ctx := context.Background()
	dbDir := t.TempDir()

	idx, err := Open(dbDir, nil)
	require.NoError(t, err)
	err = idx.Sync(ctx, []DocInput{
		{Source: "files", Ref: "denied/x.go", Hash: "1", Text: "package dx\nfunc XOne() { XTwo() }\nfunc XTwo() {}\n"},
		{Source: "files", Ref: "denied/readme.md", Hash: "2", Text: "# D\nSee [x](x.go) and `XOne`.\n"},
		{Source: "files", Ref: "kept/a.go", Hash: "3", Text: "package ka\nfunc KOne() { KTwo() }\nfunc KTwo() {}\n"},
		{Source: "files", Ref: "kept/readme.md", Hash: "4", Text: "# K\nSee [a](a.go) and `KOne`.\n"},
	})
	require.NoError(t, err)

	deniedCIDs := make(map[int]bool)
	keptCIDs := make(map[int]bool)
	for _, c := range idx.Communities(12) {
		_, members, ok := idx.Community(c.ID)
		require.True(t, ok)
		for _, n := range members {
			if strings.HasPrefix(n.Ref, "denied/") {
				deniedCIDs[c.ID] = true
			} else if strings.HasPrefix(n.Ref, "kept/") {
				keptCIDs[c.ID] = true
			}
		}
	}
	require.NotEmpty(t, deniedCIDs)
	require.NotEmpty(t, keptCIDs)
	for cid := range deniedCIDs {
		assert.False(t, keptCIDs[cid], "denied and kept files should be in disjoint communities")
	}
	require.NoError(t, idx.Close())

	allowed := func(_, ref string) bool {
		return !strings.HasPrefix(ref, "denied/")
	}
	idx2, err := Open(dbDir, allowed)
	require.NoError(t, err)
	defer idx2.Close()

	for cid := range deniedCIDs {
		_, _, ok := idx2.Community(cid)
		assert.False(t, ok, "denied community %d must return ok=false", cid)
	}

	gotCIDs := make(map[int]bool)
	for _, c := range idx2.Communities(12) {
		gotCIDs[c.ID] = true
		kc, knodes, ok := idx2.Community(c.ID)
		require.True(t, ok)
		assert.NotEmpty(t, knodes)
		assert.Equal(t, len(knodes), kc.Size)
		for _, n := range knodes {
			assert.False(t, strings.HasPrefix(n.Ref, "denied/"))
		}
	}
	assert.Equal(t, keptCIDs, gotCIDs)
	assert.Equal(t, len(keptCIDs), idx2.Stats().Communities)
	assert.Equal(t, 2, idx2.Stats().Docs)
}

func TestExternalGraphLifecycleAndCrossOSRoots(t *testing.T) {
	ctx := context.Background()

	t.Run("snapshot_idle_eviction_and_workspace_reset", func(t *testing.T) {
		dir := t.TempDir()
		ws1 := t.TempDir()

		idxNoTTL, err := Open(dir, nil, WithWorkspaceDir(ws1), WithIdleTTL(0))
		require.NoError(t, err)
		require.NoError(t, idxNoTTL.Sync(ctx, []DocInput{
			{Source: "files", Ref: "a.go", Hash: "h1", Text: "package a\nfunc Alpha() {}\n"},
		}))
		assert.Equal(t, 1, idxNoTTL.Stats().Docs)
		assert.False(t, idxNoTTL.EvictIfIdle())
		idxNoTTL.ReleaseMemory()
		assert.False(t, idxNoTTL.EvictIfIdle())
		require.NoError(t, idxNoTTL.Close())

		idxTTL, err := Open(dir, nil, WithWorkspaceDir(ws1), WithIdleTTL(15*time.Millisecond))
		require.NoError(t, err)
		_ = idxTTL.Stats()
		assert.False(t, idxTTL.EvictIfIdle(), "snapshot should remain live before TTL elapses")
		time.Sleep(25 * time.Millisecond)
		assert.True(t, idxTTL.EvictIfIdle(), "idle snapshot must evict after TTL")
		assert.False(t, idxTTL.EvictIfIdle(), "evicting again after clear returns false")

		cctx, cancel := context.WithCancel(ctx)
		cancel()
		assert.ErrorIs(t, idxTTL.Sync(cctx, []DocInput{{Source: "files", Ref: "b.go", Hash: "h2", Text: "package a"}}), context.Canceled)
		require.NoError(t, idxTTL.Close())
		assert.Zero(t, idxTTL.Stats().Docs, "closed index safely returns empty stats")

		ws2 := t.TempDir()
		idxReset, err := Open(dir, nil, WithWorkspaceDir(ws2))
		require.NoError(t, err)
		assert.Zero(t, idxReset.Stats().Docs, "workspace mismatch rebuilds schema cleanly")
		require.NoError(t, idxReset.Close())
	})

	t.Run("windows_and_backslash_root_normalization", func(t *testing.T) {
		dir := t.TempDir()
		winRoot := "C:/Ext/Dir"
		idx, err := Open(dir, nil, WithExternalRoots([]string{`  C:\Ext\Dir\  `, "/", ""}))
		require.NoError(t, err)

		require.NoError(t, idx.Sync(ctx, []DocInput{
			{
				Source:  "files",
				RootDir: winRoot,
				Ref:     path.Join(winRoot, "sub", "a.go"),
				Hash:    "w1",
				Text:    "package sub\nfunc WinHelper() {}\n",
			},
			{
				Source:  "files",
				RootDir: winRoot,
				RelPath: "sub/readme.md",
				Ref:     path.Join(winRoot, "sub", "readme.md"),
				Hash:    "w2",
				Text:    "# Win\nSee [a](a.go) and `WinHelper`.\n",
			},
			{
				Source: "files",
				Ref:    "c:/ext/dir/sub/note.md",
				Hash:   "w3",
				Text:   "# Case folded Windows note\n",
			},
		}))

		sub := idx.Neighborhood([]string{"file:" + path.Join(winRoot, "sub", "readme.md")}, "bfs", 2, 1000)
		ids := make(map[string]bool, len(sub.Nodes))
		for _, n := range sub.Nodes {
			ids[n.ID] = true
		}
		assert.True(t, ids["sym:ext:C:/Ext/Dir::sub.WinHelper"], "Windows root should scope symbol under canonical root")
		assert.True(t, ids["file:"+path.Join(winRoot, "sub", "a.go")])
		require.NoError(t, idx.Close())

		idxPurged, err := Open(dir, nil, WithExternalRoots(nil))
		require.NoError(t, err)
		defer idxPurged.Close()
		assert.Zero(t, idxPurged.Stats().Docs, "removing normalized Windows root purges both original and case-folded docs on Open")
	})
}

func TestExternalGraphExtractAndStore(t *testing.T) {
	ctx := context.Background()
	extRoot := filepath.ToSlash(filepath.Join(t.TempDir(), "ext-ro"))

	t.Run("extract_doc_formats_and_confinement", func(t *testing.T) {
		cases := []struct {
			name     string
			input    DocInput
			wantEdge *Edge
			forbid   string
		}{
			{
				name:  "malformed_toml",
				input: DocInput{Source: "files", Ref: "bad.toml", Text: "not = [valid"},
			},
			{
				name: "external_toml_refs",
				input: DocInput{
					Source:  "files",
					Ref:     path.Join(extRoot, "sub", "cfg.toml"),
					RootDir: extRoot,
					RelPath: "sub/cfg.toml",
					Text:    "\"!!!\" = [\"../guide.md\", \"FIL-01\"]\n[nested]\nref = \"guide.md\"\n",
				},
				wantEdge: &Edge{
					SourceID:   "file:" + path.Join(extRoot, "sub", "cfg.toml"),
					TargetID:   "file:" + path.Join(extRoot, "guide.md"),
					Relation:   RelReferences,
					Confidence: ConfExtracted,
					Weight:     1.0,
					DocRef:     path.Join(extRoot, "sub", "cfg.toml"),
				},
			},
			{
				name:  "malformed_yaml",
				input: DocInput{Source: "files", Ref: "bad.yaml", Text: "a: [unclosed"},
			},
			{
				name: "external_yaml_list",
				input: DocInput{
					Source:  "files",
					Ref:     path.Join(extRoot, "sub", "list.yml"),
					RootDir: extRoot,
					RelPath: "sub/list.yml",
					Text:    "- \"../guide.md\"\n- \"FIL-02\"\n",
				},
				wantEdge: &Edge{
					SourceID:   "file:" + path.Join(extRoot, "sub", "list.yml"),
					TargetID:   "file:" + path.Join(extRoot, "guide.md"),
					Relation:   RelReferences,
					Confidence: ConfExtracted,
					Weight:     1.0,
					DocRef:     path.Join(extRoot, "sub", "list.yml"),
				},
			},
			{
				name: "go_range_loop",
				input: DocInput{
					Source:  "files",
					Ref:     path.Join(extRoot, "loop.go"),
					RootDir: extRoot,
					RelPath: "loop.go",
					Text:    "package main\nfunc helper() {}\nfunc run(items []string) {\n\tfor k, v := range items {\n\t\t_ = k\n\t\t_ = v\n\t\thelper()\n\t}\n}\n",
				},
			},
			{
				name: "proto_external_relative_and_escape",
				input: DocInput{
					Source:  "files",
					Ref:     path.Join(extRoot, "api", "svc.proto"),
					RootDir: extRoot,
					RelPath: "api/svc.proto",
					Text:    "syntax = \"proto3\";\npackage acme.v1;\nimport \"common.proto\";\nimport \"../../outside.proto\";\nservice Echo {\n  rpc Ping (Req) returns (Resp);\n}\n",
				},
				wantEdge: &Edge{
					SourceID:   "file:" + path.Join(extRoot, "api", "svc.proto"),
					TargetID:   "file:" + path.Join(extRoot, "common.proto"),
					Relation:   RelImports,
					Confidence: ConfExtracted,
					Weight:     1.0,
					DocRef:     path.Join(extRoot, "api", "svc.proto"),
				},
				forbid: "outside.proto",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				nodes, edges := ExtractDoc(tc.input)
				assert.NotEmpty(t, nodes)
				if tc.wantEdge != nil {
					assert.Contains(t, edges, *tc.wantEdge)
				}
				if tc.forbid != "" {
					for _, ed := range edges {
						assert.NotContains(t, ed.TargetID, tc.forbid)
					}
				}
			})
		}
	})

	t.Run("put_drop_search_and_reopen", func(t *testing.T) {
		dir := t.TempDir()
		liveExt := filepath.ToSlash(filepath.Join(t.TempDir(), "ext-live"))
		idx, err := Open(dir, nil, WithExternalRoots([]string{liveExt}))
		require.NoError(t, err)

		require.NoError(t, idx.PutDoc(ctx, DocInput{
			Source:  "files",
			Ref:     "main.go",
			RelPath: "main.go",
			Text:    "package main\nfunc Alpha() {}\nfunc Beta() { Alpha() }\n",
			Hash:    "h1",
		}))
		require.NoError(t, idx.PutDoc(ctx, DocInput{
			Source:  "files",
			Ref:     "main.go",
			RelPath: "main.go",
			Text:    "package main\nfunc Alpha() {}\nfunc Beta() { Alpha() }\nfunc Gamma() { Beta() }\n",
			Hash:    "h2",
		}))
		require.NoError(t, idx.PutDoc(ctx, DocInput{
			Source:  "files",
			Ref:     "temp.go",
			RelPath: "temp.go",
			Text:    "package main\nfunc Ephemeral() {}\n",
			Hash:    "h3",
		}))
		require.NoError(t, idx.DropDoc(ctx, "files", "temp.go"))
		require.NoError(t, idx.PutDoc(ctx, DocInput{
			Source:  "files",
			RootDir: liveExt,
			RelPath: "ext.go",
			Ref:     path.Join(liveExt, "ext.go"),
			Text:    "package ext\nfunc ExtOnly() {}\n",
			Hash:    "h4",
		}))

		st := idx.Stats()
		assert.Equal(t, 2, st.Docs)
		comms := idx.Communities(10)
		if len(comms) > 0 {
			c, mems, ok := idx.Community(comms[0].ID)
			assert.True(t, ok)
			assert.Equal(t, comms[0].ID, c.ID)
			assert.NotEmpty(t, mems)
		}
		hits, err := idx.SearchNodes(ctx, "amm", 5)
		require.NoError(t, err)
		assert.NotEmpty(t, hits)
		ephemeralHits, err := idx.SearchNodes(ctx, "Ephemeral", 5)
		require.NoError(t, err)
		assert.Empty(t, ephemeralHits)
		require.NoError(t, idx.Close())

		idxReopened, err := Open(dir, nil, WithExternalRoots(nil))
		require.NoError(t, err)
		defer idxReopened.Close()
		assert.Equal(t, 1, idxReopened.Stats().Docs)
		_ = idxReopened.Communities(5)
		extHits, err := idxReopened.SearchNodes(ctx, "ExtOnly", 5)
		require.NoError(t, err)
		assert.Empty(t, extHits)
	})

	t.Run("spec_nodes_isolated_per_root_and_survive_external_removal", func(t *testing.T) {
		dir := t.TempDir()
		extRootA := filepath.ToSlash(filepath.Join(t.TempDir(), "ext-a"))
		primaryDoc := DocInput{
			Source: "files",
			Ref:    "docs/auth.md",
			Hash:   "p-spec-1",
			Text:   "# Primary Spec\nImplements AUTH-01.\n",
		}
		primaryGo := DocInput{
			Source: "files",
			Ref:    "pkg/auth.go",
			Hash:   "p-go-1",
			Text:   "// Implements: AUTH-01\npackage auth\nfunc PrimaryAuth() {}\n",
		}
		extDoc := DocInput{
			Source:  "files",
			RootDir: extRootA,
			RelPath: "notes/spec.txt",
			Ref:     path.Join(extRootA, "notes", "spec.txt"),
			Hash:    "e-spec-1",
			Text:    "External notes also mention AUTH-01.\n",
		}
		extMD := DocInput{
			Source:  "files",
			RootDir: extRootA,
			RelPath: "docs/ext.md",
			Ref:     path.Join(extRootA, "docs", "ext.md"),
			Hash:    "e-md-1",
			Text:    "# Ext Spec\nCovers AUTH-01.\n",
		}

		idx, err := Open(dir, nil, WithExternalRoots([]string{extRootA}))
		require.NoError(t, err)
		require.NoError(t, idx.Sync(ctx, []DocInput{primaryDoc, primaryGo, extDoc, extMD}))

		// Primary and external docs sharing AUTH-01 must never bridge.
		_, pathErr := idx.ShortestPath("file:docs/auth.md", "file:"+path.Join(extRootA, "docs", "ext.md"), 6)
		assert.ErrorIs(t, pathErr, ErrNoPath)

		pSub := idx.Neighborhood([]string{"file:docs/auth.md"}, "bfs", 2, 100)
		pIDs := make(map[string]bool, len(pSub.Nodes))
		for _, n := range pSub.Nodes {
			pIDs[n.ID] = true
		}
		assert.True(t, pIDs["spec:AUTH-01"])
		assert.True(t, pIDs["file:pkg/auth.go"])
		assert.False(t, pIDs["file:"+path.Join(extRootA, "notes", "spec.txt")])
		require.NoError(t, idx.Close())

		// Removing external root must purge external spec node while leaving primary spec:AUTH-01 intact.
		idxAfter, err := Open(dir, nil, WithExternalRoots(nil))
		require.NoError(t, err)
		defer idxAfter.Close()

		pAfter := idxAfter.Neighborhood([]string{"file:docs/auth.md"}, "bfs", 2, 100)
		pAfterIDs := make(map[string]bool, len(pAfter.Nodes))
		for _, n := range pAfter.Nodes {
			pAfterIDs[n.ID] = true
		}
		assert.True(t, pAfterIDs["spec:AUTH-01"])
		assert.True(t, pAfterIDs["file:pkg/auth.go"])

		// Syncing again with unchanged primary hashes must preserve primary spec:AUTH-01.
		require.NoError(t, idxAfter.Sync(ctx, []DocInput{primaryDoc, primaryGo}))
		pSynced := idxAfter.Neighborhood([]string{"file:docs/auth.md"}, "bfs", 2, 100)
		foundPrimarySpec := false
		for _, n := range pSynced.Nodes {
			if n.ID == "spec:AUTH-01" {
				foundPrimarySpec = true
			}
		}
		assert.True(t, foundPrimarySpec)
	})

	t.Run("nested_external_root_purge_and_rescope", func(t *testing.T) {
		dir := t.TempDir()
		parentRoot := filepath.ToSlash(filepath.Join(t.TempDir(), "ext"))
		childRoot := parentRoot + "/sub"
		subGoRef := path.Join(childRoot, "svc.go")
		subText := "// Implements: NEST-01\npackage sub\nfunc NestedWork() {}\n"

		idx, err := Open(dir, nil, WithExternalRoots([]string{parentRoot, childRoot}))
		require.NoError(t, err)
		require.NoError(t, idx.Sync(ctx, []DocInput{{
			Source:  "files",
			RootDir: childRoot,
			RelPath: "svc.go",
			Ref:     subGoRef,
			Hash:    "same-hash",
			Text:    subText,
		}}))
		hits1, err := idx.SearchNodes(ctx, "NestedWork", 10)
		require.NoError(t, err)
		require.NotEmpty(t, hits1)
		assert.Equal(t, "sym:ext:"+childRoot+"::sub.NestedWork", hits1[0].ID)
		require.NoError(t, idx.Close())

		// Removing childRoot while parentRoot remains mounted must purge child-scoped IDs immediately
		// and re-extract under parentRoot even if the file's hash did not change.
		idx2, err := Open(dir, nil, WithExternalRoots([]string{parentRoot}))
		require.NoError(t, err)
		hitsPurged, err := idx2.SearchNodes(ctx, "NestedWork", 10)
		require.NoError(t, err)
		assert.Empty(t, hitsPurged)

		require.NoError(t, idx2.Sync(ctx, []DocInput{{
			Source:  "files",
			RootDir: parentRoot,
			RelPath: "sub/svc.go",
			Ref:     subGoRef,
			Hash:    "same-hash",
			Text:    subText,
		}}))
		hits2, err := idx2.SearchNodes(ctx, "NestedWork", 10)
		require.NoError(t, err)
		require.NotEmpty(t, hits2)
		assert.Equal(t, "sym:ext:"+parentRoot+"::sub.NestedWork", hits2[0].ID)
		require.NoError(t, idx2.Close())

		// Re-mounting childRoot with unchanged Hash must re-extract back to childRoot scope.
		idx3, err := Open(dir, nil, WithExternalRoots([]string{parentRoot, childRoot}))
		require.NoError(t, err)
		defer idx3.Close()
		require.NoError(t, idx3.Sync(ctx, []DocInput{{
			Source:  "files",
			RootDir: childRoot,
			RelPath: "svc.go",
			Ref:     subGoRef,
			Hash:    "same-hash",
			Text:    subText,
		}}))
		hits3, err := idx3.SearchNodes(ctx, "NestedWork", 10)
		require.NoError(t, err)
		require.NotEmpty(t, hits3)
		assert.Equal(t, "sym:ext:"+childRoot+"::sub.NestedWork", hits3[0].ID)

		// Windows case-folded nested root purge and re-scope check.
		winDB := t.TempDir()
		winParent := "C:/Ext/Dir"
		winChild := winParent + "/Sub"
		winRef := path.Join(winChild, "win.go")
		winIdx, err := Open(winDB, nil, WithExternalRoots([]string{winParent, winChild, ""}))
		require.NoError(t, err)
		require.NoError(t, winIdx.Sync(ctx, []DocInput{{
			Source:  "files",
			RootDir: winChild,
			RelPath: "win.go",
			Ref:     winRef,
			Hash:    "wh1",
			Text:    "package win\nfunc WinNested() {}\n",
		}}))
		require.NoError(t, winIdx.Close())

		winIdx2, err := Open(winDB, nil, WithExternalRoots([]string{"c:/ext/dir", ""}))
		require.NoError(t, err)
		defer winIdx2.Close()
		wHitsPurged, err := winIdx2.SearchNodes(ctx, "WinNested", 10)
		require.NoError(t, err)
		assert.Empty(t, wHitsPurged)
		require.NoError(t, winIdx2.Sync(ctx, []DocInput{{
			Source:  "files",
			RootDir: "C:/Ext/Dir",
			RelPath: "Sub/win.go",
			Ref:     winRef,
			Hash:    "wh1",
			Text:    "package win\nfunc WinNested() {}\n",
		}}))
		wHitsRescoped, err := winIdx2.SearchNodes(ctx, "WinNested", 10)
		require.NoError(t, err)
		require.NotEmpty(t, wHitsRescoped)
		assert.Equal(t, "sym:ext:C:/Ext/Dir::win.WinNested", wHitsRescoped[0].ID)
	})

	t.Run("filtered_community_redacts_disallowed_top_nodes_and_label", func(t *testing.T) {
		dir := t.TempDir()
		extRoot := filepath.ToSlash(filepath.Join(t.TempDir(), "ext-filter"))

		idx, err := Open(dir, nil, WithExternalRoots([]string{extRoot}))
		require.NoError(t, err)
		require.NoError(t, idx.Sync(ctx, []DocInput{
			{
				Source:  "files",
				RootDir: extRoot,
				RelPath: "secret/secret.go",
				Ref:     path.Join(extRoot, "secret", "secret.go"),
				Hash:    "s1",
				Text:    "package sec\nfunc HiddenHub() {}\nfunc H1() { HiddenHub() }\nfunc H2() { HiddenHub() }\n",
			},
			{
				Source:  "files",
				RootDir: extRoot,
				RelPath: "public/pub.go",
				Ref:     path.Join(extRoot, "public", "pub.go"),
				Hash:    "p1",
				Text:    "package pub\nimport \"secret\"\nfunc Pub1() { sec.HiddenHub(); Pub2() }\nfunc Pub2() { Pub3() }\nfunc Pub3() { Pub4() }\nfunc Pub4() { Pub5() }\nfunc Pub5() { Pub6() }\nfunc Pub6() {}\n",
			},
		}))
		require.NoError(t, idx.Close())

		allowed := func(_, ref string) bool {
			return !strings.Contains(ref, "/secret/")
		}
		idxFiltered, err := Open(dir, allowed, WithExternalRoots([]string{extRoot}))
		require.NoError(t, err)
		defer idxFiltered.Close()

		comms := idxFiltered.Communities(10)
		require.NotEmpty(t, comms)
		for _, c := range comms {
			assert.NotContains(t, c.Label, "HiddenHub")
			assert.NotContains(t, c.Label, "/secret")
			for _, id := range c.TopNodes {
				assert.NotContains(t, id, "HiddenHub")
				assert.NotContains(t, id, "/secret")
			}
			fullC, mems, ok := idxFiltered.Community(c.ID)
			require.True(t, ok)
			assert.Equal(t, len(mems), fullC.Size)
			assert.LessOrEqual(t, len(fullC.TopNodes), 5)
			assert.NotContains(t, fullC.Label, "HiddenHub")
			assert.NotContains(t, fullC.Label, "/secret")
		}
	})
}
