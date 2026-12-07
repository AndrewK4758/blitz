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
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

// TestMain ensures no test in package graph leaks goroutines.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func TestIdleEvictionAndReload(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	wsDir := t.TempDir()

	idx, err := Open(dir, nil, WithWorkspaceDir(wsDir), WithIdleTTL(15*time.Millisecond))
	require.NoError(t, err)
	defer idx.Close()

	// Lazy snapshot: Open does not eagerly load memGraph.
	idx.mu.RLock()
	assert.Nil(t, idx.snap)
	idx.mu.RUnlock()

	err = idx.Sync(ctx, []DocInput{
		{
			Source: "files",
			Ref:    "a.go",
			Hash:   "h1",
			Text:   "package a\n\nfunc Alpha() { Beta() }\nfunc Beta() {}\n",
		},
	})
	require.NoError(t, err)

	// Querying loads memGraph lazily.
	st := idx.Stats()
	assert.Equal(t, 1, st.Docs)
	assert.GreaterOrEqual(t, st.Nodes, 3)

	// Explicit ReleaseMemory clears snap without losing SQLite state.
	idx.ReleaseMemory()
	idx.mu.RLock()
	assert.Nil(t, idx.snap)
	idx.mu.RUnlock()

	// Subsequent query lazily reloads identically.
	hubs := idx.Hubs(5)
	assert.NotEmpty(t, hubs)

	// Idle eviction drops snap once past idleTTL.
	time.Sleep(25 * time.Millisecond)
	assert.True(t, idx.EvictIfIdle())
	idx.mu.RLock()
	assert.Nil(t, idx.snap)
	idx.mu.RUnlock()
	assert.False(t, idx.EvictIfIdle(), "already evicted")

	// Still queryable after idle eviction.
	sub := idx.Neighborhood([]string{"sym:a.Alpha"}, "bfs", 2, 500)
	assert.NotEmpty(t, sub.Nodes)
}

func TestWorkspaceDirGuardIsolatesDB(t *testing.T) {
	ctx := context.Background()
	dbDir := t.TempDir()
	wsA := t.TempDir()
	wsB := t.TempDir()

	idxA, err := Open(dbDir, nil, WithWorkspaceDir(wsA))
	require.NoError(t, err)
	require.NoError(t, idxA.Sync(ctx, []DocInput{
		{Source: "files", Ref: "main.go", Hash: "h1", Text: "package main\nfunc OnlyInA() {}\n"},
	}))
	assert.Equal(t, 1, idxA.Stats().Docs)
	require.NoError(t, idxA.Close())

	// Opening the same directory with a different workspace_dir triggers clean rebuild.
	idxB, err := Open(dbDir, nil, WithWorkspaceDir(wsB))
	require.NoError(t, err)
	defer idxB.Close()
	assert.Equal(t, 0, idxB.Stats().Docs, "stale workspace A docs must be wiped")
	matches, err := idxB.SearchNodes(ctx, "OnlyInA", 10)
	require.NoError(t, err)
	assert.Empty(t, matches)
}

func TestPerDocAndEdgeCaps(t *testing.T) {
	var b strings.Builder
	b.WriteString("package big\n")
	for i := 0; i < 700; i++ {
		fmt.Fprintf(&b, "func F%03d() { F%03d() }\n", i, (i+1)%700)
	}
	// Plus an oversized single line (>4096 bytes) for TS/MD guards.
	hugeLine := "// " + strings.Repeat("x", 5000) + "\n"
	nodes, edges := ExtractDoc(DocInput{Source: "files", Ref: "big.go", Text: b.String() + hugeLine})
	assert.LessOrEqual(t, len(nodes), maxNodesPerDoc)
	assert.LessOrEqual(t, len(edges), maxEdgesPerDoc)

	tsHuge := "const a = 1; " + strings.Repeat("function F() {} ", 400) + "\nexport function Ok() {}\n"
	tsNodes, _ := ExtractDoc(DocInput{Source: "files", Ref: "huge.ts", Text: tsHuge})
	assert.NotEmpty(t, tsNodes)
}

func TestGoCallResolutionNoFalseCrossPackageEdges(t *testing.T) {
	ctx := context.Background()
	idx, err := Open(t.TempDir(), nil)
	require.NoError(t, err)
	defer idx.Close()

	err = idx.Sync(ctx, []DocInput{
		{
			Source: "files",
			Ref:    "pkg/client/client.go",
			Hash:   "c1",
			Text:   "package client\n\nfunc Release() {}\nfunc t() {}\n",
		},
		{
			Source: "files",
			Ref:    "pkg/engine/graph.go",
			Hash:   "e1",
			Text: `package engine

type Workspace struct{}

func (w *Workspace) acquireSearch() func() { return func() {} }

func (w *Workspace) QueryGraph() {
	release := w.acquireSearch()
	defer release()
	localObj := struct{ t func() }{t: func() {}}
	localObj.t()
}
`,
		},
	})
	require.NoError(t, err)

	sub := idx.Neighborhood([]string{"sym:engine.Workspace.QueryGraph"}, "bfs", 2, 1000)
	nodeIDs := make(map[string]bool, len(sub.Nodes))
	for _, n := range sub.Nodes {
		nodeIDs[n.ID] = true
	}
	assert.True(t, nodeIDs["sym:engine.Workspace.acquireSearch"], "receiver method call should resolve")
	assert.False(t, nodeIDs["sym:client.Release"], "local release() must not link to client.Release")
	assert.False(t, nodeIDs["sym:client.t"], "localObj.t() must not link to client.t")
}
