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
	"time"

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
	assert.Equal(t, 2, idx2.Stats().Docs)
}

func TestExternalGraphHelperAndLifecycleEdgeCases(t *testing.T) {
	// roots.go helpers across POSIX, Windows case-folding, empty/slash inputs, and fallbacks.
	assert.Equal(t, "", cleanExtRoot(""))
	assert.Equal(t, "", cleanExtRoot("/"))
	assert.Equal(t, "C:/Ext/Dir", cleanExtRoot(`  C:\Ext\Dir\  `))

	assert.False(t, matchExtPrefix("/a/b", ""))
	assert.True(t, matchExtPrefix("c:/ext/dir", "C:/Ext/Dir"))
	assert.True(t, matchExtPrefix("c:/ext/dir/sub/f.go", "C:/Ext/Dir"))
	assert.False(t, matchExtPrefix("c:/ext/dir-other/f.go", "C:/Ext/Dir"))
	assert.True(t, inAnyExtRoot("/ext/ro/a.go", []string{"/ext/ro"}))
	assert.False(t, inAnyExtRoot("/other/a.go", []string{"/ext/ro"}))

	rScope, sName, ok := splitScopedSymTarget("not-a-sym")
	assert.False(t, ok)
	assert.Empty(t, rScope)
	assert.Empty(t, sName)
	rScope, sName, ok = splitScopedSymTarget("sym:ext:/ext/ro::Serve")
	assert.True(t, ok)
	assert.Equal(t, "/ext/ro", rScope)
	assert.Equal(t, "Serve", sName)
	rScope, sName, ok = splitScopedSymTarget("sym:Serve")
	assert.True(t, ok)
	assert.Empty(t, rScope)
	assert.Equal(t, "Serve", sName)

	assert.Equal(t, "", extRootFromID("no_colon"))
	assert.Equal(t, "", extRootFromID("sym:Serve"))
	assert.Equal(t, "", extRootFromID("sym:ext:missing_sep"))
	assert.Equal(t, "/ext/ro", extRootFromID("sym:ext:/ext/ro::Serve"))

	assert.Equal(t, "sub/a.go", docRelPath(DocInput{RootDir: "/ext/ro", Ref: "/ext/ro/sub/a.go"}, nil))
	assert.Equal(t, "sub/b.go", docRelPath(DocInput{Ref: "/ext/rw/sub/b.go"}, []string{"/ext/rw"}))

	// snapshot.go lifecycle: ReleaseMemory, EvictIfIdle (disabled / fresh / expired), and Close.
	dir := t.TempDir()
	ws1 := t.TempDir()
	idx, err := Open(dir, nil, WithWorkspaceDir(ws1), WithIdleTTL(0))
	require.NoError(t, err)
	require.NoError(t, idx.Sync(context.Background(), []DocInput{
		{Source: "files", Ref: "a.go", Hash: "h1", Text: "package a\nfunc Alpha() {}\n"},
	}))
	_ = idx.Stats()
	assert.True(t, idx.isSnapLoaded())
	assert.False(t, idx.EvictIfIdle())
	idx.ReleaseMemory()
	assert.False(t, idx.isSnapLoaded())

	_ = idx.Stats()
	assert.True(t, idx.isSnapLoaded())
	idx.idleTTL = 10 * time.Second
	assert.False(t, idx.EvictIfIdle())
	idx.lastUsed.Store(time.Now().Add(-time.Minute).UnixNano())
	assert.True(t, idx.EvictIfIdle())
	assert.False(t, idx.isSnapLoaded())

	// Cancelled context aborts Sync cleanly.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.ErrorIs(t, idx.Sync(cctx, []DocInput{{Source: "files", Ref: "b.go", Hash: "h2", Text: "package a"}}), context.Canceled)
	require.NoError(t, idx.Close())
	// ensureSnap on closed index stays empty safely.
	assert.Empty(t, idx.ensureSnap().nodes)

	// Reopening without matching workspace_dir triggers clean schema rebuild, and backfills empty workspace_dir.
	ws2 := t.TempDir()
	idx2, err := Open(dir, nil, WithWorkspaceDir(ws2))
	require.NoError(t, err)
	assert.Zero(t, idx2.Stats().Docs)
	_, _ = idx2.db.Exec(`DELETE FROM meta WHERE key = 'workspace_dir'`)
	require.NoError(t, idx2.Close())
	idx3, err := Open(dir, nil, WithWorkspaceDir(ws2))
	require.NoError(t, err)
	require.NoError(t, idx3.Close())
}

func TestExternalGraphConfigLangSnapshotAndStore(t *testing.T) {
	ctx := context.Background()

	// Config extraction: malformed/edge TOML & YAML, arrays, non-alnum section keys, nil YAML node.
	nBadTOML, eBadTOML := ExtractDoc(DocInput{Source: "files", Ref: "bad.toml", Text: "not = [valid"})
	assert.Len(t, nBadTOML, 1)
	assert.Empty(t, eBadTOML)

	nTOML, eTOML := ExtractDoc(DocInput{
		Source:  "files",
		Ref:     "/ext/ro/sub/cfg.toml",
		RootDir: "/ext/ro",
		RelPath: "sub/cfg.toml",
		Text:    "\"!!!\" = [\"../guide.md\", \"FIL-01\"]\n[nested]\nref = \"guide.md\"\n",
	})
	assert.NotEmpty(t, nTOML)
	assert.NotEmpty(t, eTOML)

	nBadYAML, _ := ExtractDoc(DocInput{Source: "files", Ref: "bad.yaml", Text: "a: [unclosed"})
	assert.Len(t, nBadYAML, 1)

	nListYAML, eListYAML := ExtractDoc(DocInput{
		Source:  "files",
		Ref:     "/ext/ro/sub/list.yml",
		RootDir: "/ext/ro",
		RelPath: "sub/list.yml",
		Text:    "- \"../guide.md\"\n- \"FIL-02\"\n",
	})
	assert.NotEmpty(t, nListYAML)
	assert.NotEmpty(t, eListYAML)

	nKeyYAML, _ := ExtractDoc(DocInput{
		Source:  "files",
		Ref:     "/ext/ro/sub/symkey.yaml",
		RootDir: "/ext/ro",
		RelPath: "sub/symkey.yaml",
		Text:    "\"!!!\": \"guide.md\"\n",
	})
	assert.NotEmpty(t, nKeyYAML)
	walkYAMLNode(DocInput{}, "file:x", "", nil, nil, nil, nil, nil, nil)

	// Go RangeStmt locals + Proto external workspace ref resolution & escape rejection.
	nGo, _ := ExtractDoc(DocInput{
		Source:  "files",
		Ref:     "/ext/ro/loop.go",
		RootDir: "/ext/ro",
		RelPath: "loop.go",
		Text:    "package main\nfunc helper() {}\nfunc run(items []string) {\n\tfor k, v := range items {\n\t\t_ = k\n\t\t_ = v\n\t\thelper()\n\t}\n}\n",
	})
	assert.NotEmpty(t, nGo)

	nProto, eProto := ExtractDoc(DocInput{
		Source:  "files",
		Ref:     "/ext/ro/api/svc.proto",
		RootDir: "/ext/ro",
		RelPath: "api/svc.proto",
		Text:    "syntax = \"proto3\";\npackage acme.v1;\nimport \"common.proto\";\nimport \"../../outside.proto\";\nservice Echo {\n  rpc Ping (Req) returns (Resp);\n}\n",
	})
	assert.NotEmpty(t, nProto)
	assert.Contains(t, eProto, Edge{
		SourceID:   "file:/ext/ro/api/svc.proto",
		TargetID:   "file:/ext/ro/common.proto",
		Relation:   RelImports,
		Confidence: ConfExtracted,
		Weight:     1.0,
		DocRef:     "/ext/ro/api/svc.proto",
	})
	for _, ed := range eProto {
		assert.NotContains(t, ed.TargetID, "outside.proto")
	}

	// Direct resolveTargetID resolution branches (same-dir, qualified pkg.Sym, scoped, path:<rel>).
	existing := map[string]Node{"sym:Known": {ID: "sym:Known"}}
	symByLabel := map[string]string{
		"pkg/a.Local":         "sym:pkg/a.Local",
		"pkg/a.InDir":         "sym:pkg/a.InDir",
		"/ext/ro\x00ScopedFn": "sym:ext:/ext/ro::ScopedFn",
		"UniqueSym":           "sym:UniqueSym",
	}
	fileByRef := map[string]string{
		"ui/app.ts":       "file:ui/app.ts",
		"ui/comp.tsx":     "file:ui/comp.tsx",
		"ui/mod/index.ts": "file:ui/mod/index.ts",
	}
	assert.Equal(t, "sym:Known", resolveTargetID("sym:Known", "pkg/a/f.go", existing, symByLabel, fileByRef))
	assert.Equal(t, "sym:pkg/a.Local", resolveTargetID("sym:Local", "pkg/a/f.go", existing, symByLabel, fileByRef))
	assert.Equal(t, "sym:pkg/a.InDir", resolveTargetID("sym:other.InDir", "pkg/a/f.go", existing, symByLabel, fileByRef))
	assert.Equal(t, "sym:other.Miss", resolveTargetID("sym:other.Miss", "pkg/a/f.go", existing, symByLabel, fileByRef))
	assert.Equal(t, "sym:ext:/ext/ro::ScopedFn", resolveTargetID("sym:ext:/ext/ro::ScopedFn", "root.go", existing, symByLabel, fileByRef))
	assert.Equal(t, "sym:UniqueSym", resolveTargetID("sym:UniqueSym", "root.go", existing, symByLabel, fileByRef))
	assert.Equal(t, "file:ui/app.ts", resolveTargetID("path:ui/app", "ui/entry.ts", existing, symByLabel, fileByRef))
	assert.Equal(t, "file:ui/comp.tsx", resolveTargetID("path:ui/comp", "ui/entry.ts", existing, symByLabel, fileByRef))
	assert.Equal(t, "file:ui/mod/index.ts", resolveTargetID("path:ui/mod", "ui/entry.ts", existing, symByLabel, fileByRef))
	assert.Equal(t, "path:ui/missing", resolveTargetID("path:ui/missing", "ui/entry.ts", existing, symByLabel, fileByRef))

	// Persistence, PutDoc overwrite, DropDoc, SearchNodes substring fallback, loadSnapshot(false),
	// overloaded symCount > 1, and purgeRemovedExternalRoots removedIDs cleanup.
	dir := t.TempDir()
	extDir := "/ext/live"
	idx, err := Open(dir, nil, WithExternalRoots([]string{extDir}))
	require.NoError(t, err)

	require.NoError(t, idx.PutDoc(ctx, DocInput{
		Source:  "files",
		Ref:     "main.go",
		RelPath: "main.go",
		Text:    "package main\nfunc Alpha() {}\nfunc Beta() { Alpha() }\n",
		Hash:    "h1",
	}))
	// Overwrite same doc.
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

	// Trigger clustering & community persistence, then verify Community / Communities / SearchNodes.
	st := idx.Stats()
	assert.NotZero(t, st.Nodes)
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

	// Insert overloaded symbol rows + legacy scoped node with empty ref + referencing edge before reopen.
	_, err = idx.db.Exec(`INSERT INTO nodes(id, label, kind, source, ref, line, end_line, community, degree) VALUES
		('sym:dup1', 'DupName', 'function', 'files', 'main.go', 1, 1, -1, 0),
		('sym:dup2', 'DupName', 'function', 'files', 'main.go', 2, 2, -1, 0),
		('pkg:ext:/old-ext::p', 'oldpkg', 'package', 'files', '', 0, 0, -1, 0)`)
	require.NoError(t, err)
	_, err = idx.db.Exec(`INSERT INTO edges(doc_source, doc_ref, src_id, tgt_id, relation, confidence, weight) VALUES
		('files', 'main.go', 'file:main.go', 'pkg:ext:/old-ext::p', 'imports', 'extracted', 1.0)`)
	require.NoError(t, err)
	require.NoError(t, idx.Close())

	// Reopening with extDir removed purges removedIDs + loads persisted communities via loadSnapshot(false).
	idxReopened, err := Open(dir, nil, WithExternalRoots(nil))
	require.NoError(t, err)
	defer idxReopened.Close()

	var cnt int
	require.NoError(t, idxReopened.db.QueryRow(`SELECT COUNT(*) FROM nodes WHERE id = 'pkg:ext:/old-ext::p'`).Scan(&cnt))
	assert.Zero(t, cnt)
	_ = idxReopened.Stats()
	_ = idxReopened.Communities(5)
	idxReopened.mu.RLock()
	snap := idxReopened.snap
	idxReopened.mu.RUnlock()
	require.NotNil(t, snap)
	assert.Contains(t, snap.nodes, "sym:dup1")
	assert.Contains(t, snap.nodes, "sym:dup2")
}
