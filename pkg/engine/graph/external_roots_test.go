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
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExternalGraphRootIsolationAndConfinement(t *testing.T) {
	ctx := context.Background()
	dbDir := t.TempDir()
	extRoot := "/ext/ro"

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
			Ref:     extRoot + "/pkg/a/a.go",
			Hash:    "e1",
			Text:    "package a\n\nfunc Helper() {}\nfunc Run() { Helper() }\n",
		},
		{
			Source:  "files",
			RootDir: extRoot,
			RelPath: "docs/other.md",
			Ref:     extRoot + "/docs/other.md",
			Hash:    "e2",
			Text:    "# Other\nHello.\n",
		},
		{
			Source:  "files",
			RootDir: extRoot,
			RelPath: "docs/readme.md",
			Ref:     extRoot + "/docs/readme.md",
			Hash:    "e3",
			Text:    "# Readme\nSee [other](other.md), [escape](../../escape.md), [sales](../data/sales.csv), `Helper`, and `PrimaryOnly`.\n",
		},
		{
			Source:  "files",
			RootDir: extRoot,
			RelPath: "web/util.ts",
			Ref:     extRoot + "/web/util.ts",
			Hash:    "e4",
			Text:    "export function utilHelper() {}\n",
		},
		{
			Source:  "files",
			RootDir: extRoot,
			RelPath: "web/app.ts",
			Ref:     extRoot + "/web/app.ts",
			Hash:    "e5",
			Text:    "import { utilHelper } from \"./util\"\nimport { bad } from \"../../escape\"\nexport function appInit() {}\n",
		},
	})
	require.NoError(t, err)

	g := idx.ensureSnap()
	assert.Contains(t, g.nodes, "sym:a.Helper")
	assert.Contains(t, g.nodes, "sym:ext:/ext/ro::a.Helper")
	assert.Contains(t, g.nodes, "pkg:pkg/a")
	assert.Contains(t, g.nodes, "pkg:ext:/ext/ro::pkg/a")
	assert.Contains(t, g.nodes, "file:/ext/ro/data/sales.csv")

	// Zero escaped nodes or cross-root edges.
	for id := range g.nodes {
		assert.NotContains(t, id, "escape")
	}
	for _, e := range g.edges {
		assert.NotContains(t, e.SourceID, "escape")
		assert.NotContains(t, e.TargetID, "escape")
		srcNode := g.nodes[e.SourceID]
		tgtNode := g.nodes[e.TargetID]
		srcExt := strings.HasPrefix(srcNode.Ref, extRoot+"/")
		tgtExt := strings.HasPrefix(tgtNode.Ref, extRoot+"/")
		assert.Equal(t, srcExt, tgtExt, "cross-root edge forbidden: %+v", e)
	}

	sub := idx.Neighborhood([]string{"file:" + extRoot + "/docs/readme.md"}, "bfs", 2, 2000)
	nodeIDs := make(map[string]bool, len(sub.Nodes))
	for _, n := range sub.Nodes {
		nodeIDs[n.ID] = true
	}
	assert.True(t, nodeIDs["file:/ext/ro/docs/other.md"], "relative link within external root resolves")
	assert.True(t, nodeIDs["file:/ext/ro/data/sales.csv"], "relative unindexed file stub resolves in external root")
	assert.True(t, nodeIDs["sym:ext:/ext/ro::a.Helper"], "backtick symbol resolves inside external root")
	assert.False(t, nodeIDs["sym:a.Helper"], "primary Helper must not leak into external neighborhood")
	assert.False(t, nodeIDs["sym:a.PrimaryOnly"], "primary-only symbol must not resolve from external doc")

	appSub := idx.Neighborhood([]string{"file:" + extRoot + "/web/app.ts"}, "bfs", 1, 2000)
	appIDs := make(map[string]bool, len(appSub.Nodes))
	for _, n := range appSub.Nodes {
		appIDs[n.ID] = true
	}
	assert.True(t, appIDs["file:/ext/ro/web/util.ts"], "external relative TS import stays rooted in /ext/ro")
}

func TestExternalGraphRootRelativeSkipAndOpenPurge(t *testing.T) {
	ctx := context.Background()
	dbDir := t.TempDir()
	extRoot := "/home/u/.hidden-parent/build/ext-ro"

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
			Ref:     extRoot + "/main.go",
			Hash:    "e1",
			Text:    "package main\n\nfunc ExtMain() {}\n",
		},
		{
			Source:  "files",
			RootDir: extRoot,
			RelPath: "node_modules/a.js",
			Ref:     extRoot + "/node_modules/a.js",
			Hash:    "e2",
			Text:    "export function skippedVendor() {}\n",
		},
		{
			Source:  "files",
			RootDir: extRoot,
			RelPath: "docs/readme.md",
			Ref:     extRoot + "/docs/readme.md",
			Hash:    "e3",
			Text:    "See [sales](../data/sales.csv)\n",
		},
	})
	require.NoError(t, err)

	g := idx.ensureSnap()
	assert.Contains(t, g.nodes, "file:"+extRoot+"/main.go", "ancestor .hidden-parent/build must not trigger SkipForGraph")
	assert.NotContains(t, g.nodes, "file:"+extRoot+"/node_modules/a.js", "root-relative node_modules must still be skipped")
	assert.Contains(t, g.nodes, "file:"+extRoot+"/data/sales.csv", "orphan-candidate stub exists while root mounted")
	require.NoError(t, idx.Close())

	// Reopen with external root removed WITHOUT Sync: Open must purge removed docs,
	// nodes, nodes_fts, edges, communities, and orphan KindFile stubs.
	idx2, err := Open(dbDir, nil, WithExternalRoots(nil))
	require.NoError(t, err)
	defer idx2.Close()

	for _, q := range []struct {
		name string
		sql  string
	}{
		{"graph_docs", `SELECT count(*) FROM graph_docs WHERE ref LIKE '/home/u/%'`},
		{"nodes", `SELECT count(*) FROM nodes WHERE ref LIKE '/home/u/%' OR id LIKE 'file:/home/u/%' OR id LIKE '%ext:/home/u/%'`},
		{"nodes_fts", `SELECT count(*) FROM nodes_fts WHERE ref LIKE '/home/u/%' OR id LIKE 'file:/home/u/%' OR id LIKE '%ext:/home/u/%'`},
		{"edges", `SELECT count(*) FROM edges WHERE doc_ref LIKE '/home/u/%' OR src_id LIKE '%/home/u/%' OR tgt_id LIKE '%/home/u/%'`},
	} {
		var cnt int
		require.NoError(t, idx2.db.QueryRow(q.sql).Scan(&cnt), q.name)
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
	g := idx.ensureSnap()
	deniedCIDs := make(map[int]bool)
	keptCIDs := make(map[int]bool)
	for cid, ids := range g.commNodes {
		for _, id := range ids {
			if n, ok := g.nodes[id]; ok {
				if strings.HasPrefix(n.Ref, "denied/") {
					deniedCIDs[cid] = true
				} else if strings.HasPrefix(n.Ref, "kept/") {
					keptCIDs[cid] = true
				}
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
}
