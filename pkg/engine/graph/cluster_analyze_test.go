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
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func buildRichTestGraph(t *testing.T, allowed AllowedFunc) *Index {
	t.Helper()
	ctx := context.Background()
	idx, err := Open(t.TempDir(), allowed)
	require.NoError(t, err)
	t.Cleanup(func() { _ = idx.Close() })

	docs := []DocInput{
		{
			Source: "files",
			Ref:    "pkg/auth/auth.go",
			Text: `package auth
// Implements: AUTH-01
type TokenValidator interface { Validate() error }
type Service struct { TokenValidator }
func NewService() *Service { return &Service{} }
func (s *Service) Login() error { return s.Validate() }
`,
			Hash: "1",
		},
		{
			Source: "files",
			Ref:    "pkg/api/handler.go",
			Text: `package api
import "pkg/auth"
func HandleLogin() { auth.NewService() }
`,
			Hash: "2",
		},
		{
			Source: "files",
			Ref:    "docs/auth.md",
			Text: `# Auth Architecture
Implements AUTH-01 using ` + "`NewService`" + ` and ` + "`TokenValidator`" + `.
See [API](../pkg/api/handler.go).
`,
			Hash: "3",
		},
		{
			Source: "files",
			Ref:    "db/users.sql",
			Text:   `CREATE TABLE users (id INT PRIMARY KEY);`,
			Hash:   "4",
		},
	}
	require.NoError(t, idx.Sync(ctx, docs))
	return idx
}

func TestClusteringHubsBridgesSurprises(t *testing.T) {
	idx := buildRichTestGraph(t, nil)

	st := idx.Stats()
	assert.Equal(t, 4, st.Docs)
	assert.Greater(t, st.Nodes, 5)
	assert.Greater(t, st.Edges, 5)
	assert.GreaterOrEqual(t, st.Communities, 1)

	comm, members, ok := idx.Community(0)
	require.True(t, ok)
	assert.Equal(t, 0, comm.ID)
	assert.NotEmpty(t, comm.Label)
	assert.Equal(t, len(members), comm.Size)
	assert.GreaterOrEqual(t, comm.Cohesion, 0.0)
	assert.LessOrEqual(t, comm.Cohesion, 1.0)

	_, _, missing := idx.Community(9999)
	assert.False(t, missing)

	hubs := idx.Hubs(5)
	require.NotEmpty(t, hubs)
	for _, h := range hubs {
		assert.NotEqual(t, KindFile, h.Node.Kind)
	}

	bridges := idx.Bridges(5)
	require.NotEmpty(t, bridges)
	assert.Greater(t, bridges[0].Betweenness, 0.0)

	surprises := idx.Surprises(5)
	require.NotEmpty(t, surprises)
	assert.Greater(t, surprises[0].Score, 0.0)
}

func TestNeighborhoodShortestPathAndResolveSeeds(t *testing.T) {
	ctx := context.Background()
	idx := buildRichTestGraph(t, nil)

	// BFS with generous budget.
	bfs := idx.Neighborhood([]string{"file:docs/auth.md"}, "bfs", 2, 2000)
	assert.NotEmpty(t, bfs.Nodes)
	assert.NotEmpty(t, bfs.Edges)
	assert.False(t, bfs.Truncated)
	assert.Contains(t, bfs.Text, "Nodes:")

	// DFS with tiny token budget triggers truncation.
	dfs := idx.Neighborhood([]string{"file:docs/auth.md"}, "dfs", 3, 20)
	assert.True(t, dfs.Truncated)
	assert.LessOrEqual(t, len(dfs.Text), 20*4+100)

	// ShortestPath from docs/auth.md to HandleLogin.
	pr, err := idx.ShortestPath("docs/auth.md", "HandleLogin", 6)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, pr.Hops, 1)
	assert.Equal(t, pr.Hops+1, len(pr.Nodes))

	// No path to isolated table.
	_, err = idx.ShortestPath("docs/auth.md", "users", 6)
	assert.ErrorIs(t, err, ErrNoPath)

	// ResolveSeeds fuses SearchNodes and hintRefs.
	seeds := idx.ResolveSeeds(ctx, "TokenValidator", []string{"db/users.sql"}, 10)
	assert.Contains(t, seeds, "sym:auth.TokenValidator")
	assert.Contains(t, seeds, "table:users")
}

func TestQueryTimeAllowedFiltering(t *testing.T) {
	var blockAPI atomic.Bool
	idx := buildRichTestGraph(t, func(_, ref string) bool {
		if blockAPI.Load() && ref == "pkg/api/handler.go" {
			return false
		}
		return true
	})

	// Before blocking: path exists.
	_, err := idx.ShortestPath("docs/auth.md", "HandleLogin", 6)
	require.NoError(t, err)

	// Block pkg/api/handler.go at query time.
	blockAPI.Store(true)
	_, err = idx.ShortestPath("docs/auth.md", "HandleLogin", 6)
	assert.ErrorIs(t, err, ErrNoPath)

	sub := idx.Neighborhood([]string{"file:docs/auth.md"}, "bfs", 3, 2000)
	for _, n := range sub.Nodes {
		assert.NotEqual(t, "pkg/api/handler.go", n.Ref)
	}
}

func TestLouvainOversizedSplitAndSampledBrandes(t *testing.T) {
	// Construct a synthetic memGraph with > 1000 nodes to test both
	// oversized community splitting and sampled k=256 Brandes betweenness.
	idx, err := Open(t.TempDir(), nil)
	require.NoError(t, err)
	defer idx.Close()

	g := newMemGraph()
	const n = 1050
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("concept:%04d", i)
		g.nodes[id] = Node{
			ID:     id,
			Label:  fmt.Sprintf("Node%04d", i),
			Kind:   KindConcept,
			Source: "test",
			Ref:    fmt.Sprintf("dir%d/doc.md", i%5),
		}
	}
	// Connect into a chain + two dense clusters to exercise splitting & bridges.
	for i := 0; i < n-1; i++ {
		u := fmt.Sprintf("concept:%04d", i)
		v := fmt.Sprintf("concept:%04d", i+1)
		e := Edge{SourceID: u, TargetID: v, Relation: RelRelatedTo, Confidence: ConfExtracted, Weight: 1.0}
		eIdx := int32(len(g.edges))
		g.edges = append(g.edges, e)
		g.out[u] = append(g.out[u], eIdx)
		g.in[v] = append(g.in[v], eIdx)
	}
	for id, node := range g.nodes {
		node.Degree = len(g.out[id]) + len(g.in[id])
		g.nodes[id] = node
	}

	clusterSnapshot(g)
	idx.mu.Lock()
	idx.snap = g
	idx.mu.Unlock()

	bridges := idx.Bridges(5)
	require.NotEmpty(t, bridges)
	assert.Greater(t, bridges[0].Betweenness, 0.0)
	assert.Greater(t, len(g.communities), 1)
}

func TestClusterEdgeCases(t *testing.T) {
	t.Run("empty graph", func(t *testing.T) {
		g := newMemGraph()
		clusterSnapshot(g)
		assert.Empty(t, g.communities)
	})

	t.Run("isolates self-loops missing-endpoints and oversized split", func(t *testing.T) {
		g := newMemGraph()
		// Add a 15-node single clique (stays as 1 community > maxSize=max(10, 0.25*N))
		// to trigger second-pass splitting, plus 15 nodes in 5 triangles, plus isolates.
		addEdge := func(u, v string, w float64) {
			e := Edge{SourceID: u, TargetID: v, Relation: RelRelatedTo, Confidence: ConfExtracted, Weight: w}
			eIdx := int32(len(g.edges))
			g.edges = append(g.edges, e)
			g.out[u] = append(g.out[u], eIdx)
			g.in[v] = append(g.in[v], eIdx)
		}

		for i := 0; i < 15; i++ {
			id := fmt.Sprintf("c:%02d", i)
			g.nodes[id] = Node{ID: id, Label: fmt.Sprintf("C%02d", i), Kind: KindConcept, Ref: "big/doc.md"}
		}
		for i := 0; i < 15; i++ {
			for j := i + 1; j < 15; j++ {
				w := 1.0
				if i == 0 && j == 1 {
					w = 0 // weight <= 0 defaults to 1.0
				}
				addEdge(fmt.Sprintf("c:%02d", i), fmt.Sprintf("c:%02d", j), w)
			}
		}

		for i := 0; i < 10; i++ {
			u := fmt.Sprintf("p:%02da", i)
			v := fmt.Sprintf("p:%02db", i)
			g.nodes[u] = Node{ID: u, Label: u, Kind: KindConcept, Ref: fmt.Sprintf("p%d/a.md", i)}
			g.nodes[v] = Node{ID: v, Label: v, Kind: KindConcept, Ref: fmt.Sprintf("p%d/b.md", i)}
			addEdge(u, v, 1.0)
		}

		// Isolated nodes (including one with empty Ref and empty Label).
		g.nodes["iso:1"] = Node{ID: "iso:1", Label: "Iso1", Kind: KindConcept, Ref: "iso/a.md"}
		g.nodes["iso:2"] = Node{ID: "iso:2", Label: "", Kind: KindConcept, Ref: ""}

		// Self-loop and dangling edges should be ignored without panicking.
		g.edges = append(g.edges,
			Edge{SourceID: "iso:1", TargetID: "iso:1", Weight: 1.0},
			Edge{SourceID: "missing:src", TargetID: "iso:1", Weight: 1.0},
			Edge{SourceID: "iso:1", TargetID: "missing:tgt", Weight: 1.0},
		)

		for id, n := range g.nodes {
			n.Degree = len(g.out[id]) + len(g.in[id])
			g.nodes[id] = n
		}

		clusterSnapshot(g)
		assert.GreaterOrEqual(t, len(g.communities), 13)
		// TopNodes capped at 5 for large communities.
		for _, c := range g.communities {
			assert.LessOrEqual(t, len(c.TopNodes), 5)
		}
	})
}

func TestAnalyzeEdgeCases(t *testing.T) {
	ctx := context.Background()

	// Empty index defaults.
	emptyIdx, err := Open(t.TempDir(), nil)
	require.NoError(t, err)
	defer emptyIdx.Close()
	assert.Equal(t, 0, emptyIdx.Stats().Nodes)
	assert.Empty(t, emptyIdx.Hubs(0))
	assert.Empty(t, emptyIdx.Bridges(0))
	assert.Empty(t, emptyIdx.Surprises(0))
	emptySub := emptyIdx.Neighborhood(nil, "", 0, 0)
	assert.Empty(t, emptySub.Nodes)
	assert.Empty(t, emptyIdx.ResolveSeeds(ctx, "x", nil, 0))

	// Synthetic graph for Surprises (AMBIGUOUS/INFERRED/skipped), ShortestPath, Neighborhood, ResolveSeeds.
	idx, err := Open(t.TempDir(), func(_, ref string) bool {
		return ref != "blocked/b.go"
	})
	require.NoError(t, err)
	defer idx.Close()

	g := newMemGraph()
	g.nodes["n:a"] = Node{ID: "n:a", Label: "Alpha", Kind: KindConcept, Source: "files", Ref: "dir1/a.go", Line: 1, Community: 0, Degree: 1}
	g.nodes["n:b"] = Node{ID: "n:b", Label: "Beta", Kind: KindConcept, Source: "files", Ref: "dir2/b.md", Line: 2, Community: 1, Degree: 2}
	g.nodes["n:c"] = Node{ID: "n:c", Label: "Gamma", Kind: KindConcept, Source: "files", Ref: "dir2/c.md", Line: 3, Community: 1, Degree: 2}
	g.nodes["n:d"] = Node{ID: "n:d", Label: "Delta", Kind: KindConcept, Source: "files", Ref: "dir2/d.md", Line: 4, Community: 1, Degree: 1}
	g.nodes["n:blk"] = Node{ID: "n:blk", Label: "Blocked", Kind: KindConcept, Source: "files", Ref: "blocked/b.go", Line: 1, Community: 2, Degree: 1}

	edges := []Edge{
		{SourceID: "n:a", TargetID: "n:b", Relation: RelRelatedTo, Confidence: ConfAmbiguous, Weight: 0.5},
		{SourceID: "n:b", TargetID: "n:c", Relation: RelRelatedTo, Confidence: ConfInferred, Weight: 0.6}, // same dir, ext, comm -> no surprise reason
		{SourceID: "n:c", TargetID: "n:d", Relation: RelCalls, Confidence: ConfExtracted, Weight: 1.0},
		{SourceID: "n:a", TargetID: "n:blk", Relation: RelRelatedTo, Confidence: ConfAmbiguous, Weight: 0.5},
		{SourceID: "n:a", TargetID: "n:b", Relation: RelDefines, Confidence: ConfExtracted, Weight: 1.0},
	}
	for _, e := range edges {
		eIdx := int32(len(g.edges))
		g.edges = append(g.edges, e)
		g.out[e.SourceID] = append(g.out[e.SourceID], eIdx)
		g.in[e.TargetID] = append(g.in[e.TargetID], eIdx)
	}
	idx.mu.Lock()
	idx.snap = g
	idx.mu.Unlock()

	st := idx.Stats()
	assert.Equal(t, 1, st.AmbiguousEdges)

	surprises := idx.Surprises(0)
	require.Len(t, surprises, 1)
	assert.Equal(t, "n:a", surprises[0].Edge.SourceID)
	assert.Contains(t, surprises[0].Reason, "cross-type")

	cases := []struct {
		name    string
		src     string
		tgt     string
		maxHops int
		wantErr error
		wantHop int
	}{
		{"exact id self-loop", "n:a", "n:a", 0, nil, 0},
		{"substring match within default hops", "lph", "elt", 0, nil, 3},
		{"exceeds maxHops", "n:a", "n:d", 2, ErrNoPath, 0},
		{"empty query", "", "n:d", 6, ErrNoPath, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pr, err := idx.ShortestPath(tc.src, tc.tgt, tc.maxHops)
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantHop, pr.Hops)
		})
	}

	// Token budget where nodes fit in 65% of charBudget (e.g. 80 tokens = 320 chars),
	// but edges exceed remaining charBudget -> edge-level truncation.
	sub := idx.Neighborhood([]string{"n:a"}, "bfs", 3, 75)
	assert.True(t, sub.Truncated)
	assert.NotEmpty(t, sub.Nodes)

	// ResolveSeeds with hintRefs sorting & limit truncation.
	seeds := idx.ResolveSeeds(ctx, "", []string{"dir2/b.md", "dir2/c.md", "dir2/d.md"}, 2)
	assert.Len(t, seeds, 2)
}

func TestBridgesCtxCancellationAndCacheRefilter(t *testing.T) {
	var blockAuth atomic.Bool
	idx := buildRichTestGraph(t, func(_, ref string) bool {
		if blockAuth.Load() && ref == "pkg/auth/auth.go" {
			return false
		}
		return true
	})

	// Cancelled ctx aborts BridgesCtx without poisoning cache.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.Nil(t, idx.BridgesCtx(cctx, 5))

	// Subsequent uncancelled call computes and caches bridges.
	bridges := idx.BridgesCtx(context.Background(), 10)
	require.NotEmpty(t, bridges)
	hubs := idx.Hubs(10)
	require.NotEmpty(t, hubs)
	surprises := idx.Surprises(10)
	require.NotEmpty(t, surprises)

	// Blocking pkg/auth/auth.go immediately filters cached results on read.
	blockAuth.Store(true)
	for _, b := range idx.Bridges(10) {
		assert.NotEqual(t, "pkg/auth/auth.go", b.Node.Ref)
	}
	for _, h := range idx.Hubs(10) {
		assert.NotEqual(t, "pkg/auth/auth.go", h.Node.Ref)
	}
	for _, s := range idx.Surprises(10) {
		assert.NotEqual(t, "pkg/auth/auth.go", s.Source.Ref)
		assert.NotEqual(t, "pkg/auth/auth.go", s.Target.Ref)
	}
}
