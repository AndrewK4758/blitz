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
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
)

// ErrNoPath is returned by ShortestPath when no path exists within maxHops.
var ErrNoPath = errors.New("no path found")

func (x *Index) getSnap() *memGraph {
	return x.ensureSnap()
}

func (x *Index) nodeAllowed(n Node) bool {
	return x.isAllowed(n.Source, n.Ref)
}

// Stats returns summary counts for the current graph snapshot, respecting allowed.
func (x *Index) Stats() Stats {
	g := x.getSnap()
	nodes := 0
	for _, n := range g.nodes {
		if x.nodeAllowed(n) {
			nodes++
		}
	}
	edges, extracted, inferred, ambiguous := 0, 0, 0, 0
	for _, e := range g.edges {
		sn, ok1 := g.nodes[e.SourceID]
		tn, ok2 := g.nodes[e.TargetID]
		if ok1 && ok2 && x.nodeAllowed(sn) && x.nodeAllowed(tn) {
			edges++
			switch e.Confidence {
			case ConfExtracted:
				extracted++
			case ConfInferred:
				inferred++
			case ConfAmbiguous:
				ambiguous++
			}
		}
	}
	allowedComms := 0
	for cid := range g.communities {
		for _, id := range g.commNodes[cid] {
			if n, ok := g.nodes[id]; ok && x.nodeAllowed(n) {
				allowedComms++
				break
			}
		}
	}
	allowedDocs := 0
	for _, d := range g.docs {
		if x.isAllowed(d.source, d.ref) {
			allowedDocs++
		}
	}
	return Stats{
		Docs:           allowedDocs,
		Nodes:          nodes,
		Edges:          edges,
		Communities:    allowedComms,
		ExtractedEdges: extracted,
		InferredEdges:  inferred,
		AmbiguousEdges: ambiguous,
	}
}

// Hubs returns the topN highest-degree semantic nodes, excluding mechanical
// file nodes.
func (x *Index) Hubs(topN int) []Hub {
	if topN <= 0 {
		topN = 10
	}
	g := x.getSnap()

	g.cacheMu.Lock()
	if !g.hubsOK {
		hubs := make([]Hub, 0, len(g.nodes))
		for _, n := range g.nodes {
			if n.Kind == KindFile || n.Degree == 0 {
				continue
			}
			hubs = append(hubs, Hub{Node: n, Degree: n.Degree})
		}
		sort.Slice(hubs, func(i, j int) bool {
			if hubs[i].Degree != hubs[j].Degree {
				return hubs[i].Degree > hubs[j].Degree
			}
			return hubs[i].Node.ID < hubs[j].Node.ID
		})
		g.hubs = hubs
		g.hubsOK = true
	}
	cached := g.hubs
	g.cacheMu.Unlock()

	out := make([]Hub, 0, min(topN, len(cached)))
	for _, h := range cached {
		if !x.nodeAllowed(h.Node) {
			continue
		}
		out = append(out, h)
		if len(out) >= topN {
			break
		}
	}
	return out
}

// Bridges returns the topN nodes ranked by Brandes betweenness centrality.
func (x *Index) Bridges(topN int) []Bridge {
	return x.BridgesCtx(context.Background(), topN)
}

// BridgesCtx returns the topN nodes ranked by Brandes betweenness centrality,
// aborting early if ctx is cancelled. Uses exact computation for |V| <= 1000,
// deterministic k=128 pivots for 1000 < |V| <= 5000, and k=64 pivots above.
func (x *Index) BridgesCtx(ctx context.Context, topN int) []Bridge {
	if topN <= 0 {
		topN = 10
	}
	g := x.getSnap()

	g.cacheMu.Lock()
	if g.bridgesOK {
		cached := g.bridges
		g.cacheMu.Unlock()
		return x.filterBridges(cached, topN)
	}
	g.cacheMu.Unlock()

	// Collect all node IDs in sorted order.
	nodeIDs := make([]string, 0, len(g.nodes))
	for id := range g.nodes {
		nodeIDs = append(nodeIDs, id)
	}
	sort.Strings(nodeIDs)
	n := len(nodeIDs)
	if n == 0 {
		return nil
	}

	idxOf := make(map[string]int, n)
	for i, id := range nodeIDs {
		idxOf[id] = i
	}

	// Build undirected adjacency list.
	adj := make([][]int, n)
	for _, e := range g.edges {
		u, ok1 := idxOf[e.SourceID]
		v, ok2 := idxOf[e.TargetID]
		if !ok1 || !ok2 || u == v {
			continue
		}
		adj[u] = append(adj[u], v)
		adj[v] = append(adj[v], u)
	}
	for i := range adj {
		sort.Ints(adj[i])
		adj[i] = dedupSortedInts(adj[i])
	}

	// Select pivots: all nodes if <= 1000, k=128 for <= 5000, k=64 above.
	var pivots []int
	switch {
	case n <= 1000:
		pivots = make([]int, n)
		for i := 0; i < n; i++ {
			pivots[i] = i
		}
	case n <= 5000:
		const k = 128
		pivots = make([]int, k)
		for i := 0; i < k; i++ {
			pivots[i] = (i * n) / k
		}
	default:
		const k = 64
		pivots = make([]int, k)
		for i := 0; i < k; i++ {
			pivots[i] = (i * n) / k
		}
	}

	cb := make([]float64, n)
	stack := make([]int, 0, n)
	pred := make([][]int, n)
	sigma := make([]float64, n)
	dist := make([]int, n)
	delta := make([]float64, n)
	queue := make([]int, 0, n)

	for _, s := range pivots {
		if ctx.Err() != nil {
			return nil
		}
		stack = stack[:0]
		for i := 0; i < n; i++ {
			pred[i] = pred[i][:0]
			sigma[i] = 0
			dist[i] = -1
			delta[i] = 0
		}
		sigma[s] = 1
		dist[s] = 0
		queue = append(queue[:0], s)

		for head := 0; head < len(queue); head++ {
			v := queue[head]
			stack = append(stack, v)
			for _, w := range adj[v] {
				if dist[w] < 0 {
					queue = append(queue, w)
					dist[w] = dist[v] + 1
				}
				if dist[w] == dist[v]+1 {
					sigma[w] += sigma[v]
					pred[w] = append(pred[w], v)
				}
			}
		}

		for i := len(stack) - 1; i >= 0; i-- {
			w := stack[i]
			for _, v := range pred[w] {
				if sigma[w] > 0 {
					delta[v] += (sigma[v] / sigma[w]) * (1.0 + delta[w])
				}
			}
			if w != s {
				cb[w] += delta[w]
			}
		}
	}

	scale := 1.0
	if len(pivots) < n && len(pivots) > 0 {
		scale = float64(n) / float64(len(pivots))
	}

	all := make([]Bridge, 0, n)
	for i, id := range nodeIDs {
		score := (cb[i] * scale) / 2.0
		if score > 0 {
			all = append(all, Bridge{
				Node:        g.nodes[id],
				Betweenness: score,
			})
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Betweenness != all[j].Betweenness {
			return all[i].Betweenness > all[j].Betweenness
		}
		return all[i].Node.ID < all[j].Node.ID
	})

	g.cacheMu.Lock()
	g.bridges = all
	g.bridgesOK = true
	g.cacheMu.Unlock()

	return x.filterBridges(all, topN)
}

func (x *Index) filterBridges(all []Bridge, topN int) []Bridge {
	out := make([]Bridge, 0, min(topN, len(all)))
	for _, b := range all {
		if !x.nodeAllowed(b.Node) {
			continue
		}
		out = append(out, b)
		if len(out) >= topN {
			break
		}
	}
	return out
}

func dedupSortedInts(a []int) []int {
	if len(a) <= 1 {
		return a
	}
	j := 0
	for i := 1; i < len(a); i++ {
		if a[i] != a[j] {
			j++
			a[j] = a[i]
		}
	}
	return a[:j+1]
}

// Surprises returns unexpected cross-boundary edges scored by confidence,
// cross-file-type, cross-directory, cross-community, and peripheral-to-hub.
func (x *Index) Surprises(topN int) []Surprise {
	if topN <= 0 {
		topN = 10
	}
	g := x.getSnap()

	g.cacheMu.Lock()
	if !g.surpOK {
		var all []Surprise
		for _, e := range g.edges {
			if e.Relation == RelDefines || e.Relation == RelImports {
				continue
			}
			src, ok1 := g.nodes[e.SourceID]
			tgt, ok2 := g.nodes[e.TargetID]
			if !ok1 || !ok2 {
				continue
			}

			score := 0.0
			var reasons []string

			switch e.Confidence {
			case ConfExtracted:
				score += 1.0
			case ConfInferred:
				score += 0.6
			case ConfAmbiguous:
				score += 0.3
			}

			srcExt := path.Ext(src.Ref)
			tgtExt := path.Ext(tgt.Ref)
			if srcExt != "" && tgtExt != "" && srcExt != tgtExt {
				score += 1.5
				reasons = append(reasons, "cross-type")
			}
			srcDir := path.Dir(src.Ref)
			tgtDir := path.Dir(tgt.Ref)
			if srcDir != "" && tgtDir != "" && srcDir != tgtDir {
				score += 1.0
				reasons = append(reasons, "cross-dir")
			}
			if src.Community >= 0 && tgt.Community >= 0 && src.Community != tgt.Community {
				score += 1.5
				reasons = append(reasons, "cross-community")
			}
			if (src.Degree <= 2 && tgt.Degree >= 5) || (tgt.Degree <= 2 && src.Degree >= 5) {
				score += 0.8
				reasons = append(reasons, "peripheral-to-hub")
			}

			if len(reasons) == 0 {
				continue
			}
			all = append(all, Surprise{
				Edge:   e,
				Source: src,
				Target: tgt,
				Score:  score,
				Reason: strings.Join(reasons, ", "),
			})
		}

		sort.Slice(all, func(i, j int) bool {
			if all[i].Score != all[j].Score {
				return all[i].Score > all[j].Score
			}
			if all[i].Edge.SourceID != all[j].Edge.SourceID {
				return all[i].Edge.SourceID < all[j].Edge.SourceID
			}
			return all[i].Edge.TargetID < all[j].Edge.TargetID
		})
		g.surprises = all
		g.surpOK = true
	}
	cached := g.surprises
	g.cacheMu.Unlock()

	out := make([]Surprise, 0, min(topN, len(cached)))
	for _, s := range cached {
		if !x.nodeAllowed(s.Source) || !x.nodeAllowed(s.Target) {
			continue
		}
		out = append(out, s)
		if len(out) >= topN {
			break
		}
	}
	return out
}

// Neighborhood explores the graph from seeds using "bfs" or "dfs" up to depth
// hops, prioritizing EXTRACTED > INFERRED > AMBIGUOUS edges and truncating
// cleanly to tokenBudget tokens (approximated as tokenBudget*4 chars).
func (x *Index) Neighborhood(seeds []string, mode string, depth, tokenBudget int) Subgraph {
	if depth <= 0 {
		depth = 2
	}
	if tokenBudget <= 0 {
		tokenBudget = 1000
	}
	charBudget := tokenBudget * 4
	useDFS := strings.EqualFold(mode, "dfs")

	g := x.getSnap()
	visited := make(map[string]bool)
	var nodes []Node
	var edges []Edge

	type item struct {
		id    string
		depth int
	}

	var frontier []item
	sortedSeeds := make([]string, len(seeds))
	copy(sortedSeeds, seeds)
	sort.Strings(sortedSeeds)

	for _, s := range sortedSeeds {
		if n, ok := g.nodes[s]; ok && x.nodeAllowed(n) && !visited[s] {
			visited[s] = true
			nodes = append(nodes, n)
			frontier = append(frontier, item{id: s, depth: 0})
		}
	}

	for len(frontier) > 0 {
		var cur item
		if useDFS {
			cur = frontier[len(frontier)-1]
			frontier = frontier[:len(frontier)-1]
		} else {
			cur = frontier[0]
			frontier = frontier[1:]
		}
		if cur.depth >= depth {
			continue
		}

		// Gather incident edges, sorted deterministically: prioritize higher
		// confidence, then relational edges (calls/imports/implements/links)
		// before broad container "defines" edges so large services/files don't
		// crowd out cross-file edges.
		cand := make([]Edge, 0, len(g.out[cur.id])+len(g.in[cur.id]))
		for _, idx := range g.out[cur.id] {
			cand = append(cand, g.edges[idx])
		}
		for _, idx := range g.in[cur.id] {
			cand = append(cand, g.edges[idx])
		}
		sort.Slice(cand, func(i, j int) bool {
			ci, cj := confRank(cand[i].Confidence), confRank(cand[j].Confidence)
			if ci != cj {
				return ci > cj
			}
			di, dj := cand[i].Relation == RelDefines, cand[j].Relation == RelDefines
			if di != dj {
				return !di
			}
			if cand[i].SourceID != cand[j].SourceID {
				return cand[i].SourceID < cand[j].SourceID
			}
			if cand[i].TargetID != cand[j].TargetID {
				return cand[i].TargetID < cand[j].TargetID
			}
			return cand[i].Relation < cand[j].Relation
		})

		const maxNeighborsPerNode = 15
		expanded := 0
		for _, e := range cand {
			otherID := e.TargetID
			if otherID == cur.id {
				otherID = e.SourceID
			}
			other, ok := g.nodes[otherID]
			if !ok || !x.nodeAllowed(other) {
				continue
			}
			edges = append(edges, e)
			if !visited[otherID] && expanded < maxNeighborsPerNode {
				visited[otherID] = true
				expanded++
				nodes = append(nodes, other)
				frontier = append(frontier, item{id: otherID, depth: cur.depth + 1})
			}
		}
	}

	// Render compact text summary within charBudget, reserving room for Edges
	// so large neighborhoods never crowd out relationship edges.
	nodeBudget := charBudget * 65 / 100
	if len(edges) == 0 {
		nodeBudget = charBudget
	}
	var sb strings.Builder
	truncated := false
	sb.WriteString("Nodes:\n")
	keptNodes := make([]Node, 0, len(nodes))
	for _, n := range nodes {
		line := fmt.Sprintf("- %s [%s] (%s:%d)\n", n.Label, n.Kind, n.Ref, n.Line)
		if sb.Len()+len(line) > nodeBudget {
			truncated = true
			break
		}
		sb.WriteString(line)
		keptNodes = append(keptNodes, n)
	}
	keptSet := make(map[string]bool, len(keptNodes))
	for _, n := range keptNodes {
		keptSet[n.ID] = true
	}

	var keptEdges []Edge
	if len(edges) > 0 {
		sb.WriteString("Edges:\n")
		for _, e := range edges {
			if !keptSet[e.SourceID] || !keptSet[e.TargetID] {
				continue
			}
			line := fmt.Sprintf("- %s -[%s/%s]-> %s\n", e.SourceID, e.Relation, e.Confidence, e.TargetID)
			if sb.Len()+len(line) > charBudget {
				truncated = true
				break
			}
			sb.WriteString(line)
			keptEdges = append(keptEdges, e)
		}
	}

	return Subgraph{
		Nodes:     keptNodes,
		Edges:     keptEdges,
		Text:      sb.String(),
		Truncated: truncated,
	}
}

func confRank(c Confidence) int {
	switch c {
	case ConfExtracted:
		return 3
	case ConfInferred:
		return 2
	case ConfAmbiguous:
		return 1
	default:
		return 0
	}
}

// ShortestPath finds a shortest undirected path between nodes matching srcQuery
// and tgtQuery within maxHops, respecting allowed.
func (x *Index) ShortestPath(srcQuery, tgtQuery string, maxHops int) (PathResult, error) {
	if maxHops <= 0 {
		maxHops = 6
	}
	g := x.getSnap()

	srcID := x.matchNode(g, srcQuery)
	tgtID := x.matchNode(g, tgtQuery)
	if srcID == "" || tgtID == "" {
		return PathResult{}, ErrNoPath
	}
	if srcID == tgtID {
		return PathResult{Nodes: []Node{g.nodes[srcID]}, Hops: 0}, nil
	}

	type prevStep struct {
		nodeID string
		edge   Edge
	}
	parent := make(map[string]prevStep)
	visited := map[string]bool{srcID: true}
	dist := map[string]int{srcID: 0}
	queue := []string{srcID}

	found := false
	for len(queue) > 0 && !found {
		cur := queue[0]
		queue = queue[1:]
		if dist[cur] >= maxHops {
			continue
		}

		cand := make([]Edge, 0, len(g.out[cur])+len(g.in[cur]))
		for _, idx := range g.out[cur] {
			cand = append(cand, g.edges[idx])
		}
		for _, idx := range g.in[cur] {
			cand = append(cand, g.edges[idx])
		}
		sort.Slice(cand, func(i, j int) bool {
			if cand[i].SourceID != cand[j].SourceID {
				return cand[i].SourceID < cand[j].SourceID
			}
			return cand[i].TargetID < cand[j].TargetID
		})

		for _, e := range cand {
			nxt := e.TargetID
			if nxt == cur {
				nxt = e.SourceID
			}
			n, ok := g.nodes[nxt]
			if !ok || !x.nodeAllowed(n) || visited[nxt] {
				continue
			}
			visited[nxt] = true
			dist[nxt] = dist[cur] + 1
			parent[nxt] = prevStep{nodeID: cur, edge: e}
			if nxt == tgtID {
				found = true
				break
			}
			queue = append(queue, nxt)
		}
	}

	if !found {
		return PathResult{}, ErrNoPath
	}

	var pathNodes []Node
	var pathEdges []Edge
	cur := tgtID
	for cur != srcID {
		pathNodes = append(pathNodes, g.nodes[cur])
		p := parent[cur]
		pathEdges = append(pathEdges, p.edge)
		cur = p.nodeID
	}
	pathNodes = append(pathNodes, g.nodes[srcID])

	// Reverse.
	for i, j := 0, len(pathNodes)-1; i < j; i, j = i+1, j-1 {
		pathNodes[i], pathNodes[j] = pathNodes[j], pathNodes[i]
	}
	for i, j := 0, len(pathEdges)-1; i < j; i, j = i+1, j-1 {
		pathEdges[i], pathEdges[j] = pathEdges[j], pathEdges[i]
	}

	return PathResult{
		Nodes: pathNodes,
		Edges: pathEdges,
		Hops:  len(pathEdges),
	}, nil
}

func (x *Index) matchNode(g *memGraph, q string) string {
	if n, ok := g.nodes[q]; ok && x.nodeAllowed(n) {
		return q
	}
	ql := strings.ToLower(strings.TrimSpace(q))
	if ql == "" {
		return ""
	}
	var bestID string
	bestDeg := -1
	for id, n := range g.nodes {
		if !x.nodeAllowed(n) {
			continue
		}
		if strings.ToLower(n.Label) == ql || strings.ToLower(n.Ref) == ql {
			if n.Degree > bestDeg || (n.Degree == bestDeg && id < bestID) {
				bestID = id
				bestDeg = n.Degree
			}
		}
	}
	if bestID != "" {
		return bestID
	}
	for id, n := range g.nodes {
		if !x.nodeAllowed(n) {
			continue
		}
		if strings.Contains(strings.ToLower(n.Label), ql) || strings.Contains(strings.ToLower(n.Ref), ql) {
			if n.Degree > bestDeg || (n.Degree == bestDeg && id < bestID) {
				bestID = id
				bestDeg = n.Degree
			}
		}
	}
	return bestID
}

func (x *Index) filterCommunity(g *memGraph, c Community, ids []string) (Community, []Node, bool) {
	nodes := make([]Node, 0, len(ids))
	allowedIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		if n, ok := g.nodes[id]; ok && x.nodeAllowed(n) {
			nodes = append(nodes, n)
			allowedIDs = append(allowedIDs, id)
		}
	}
	if len(nodes) == 0 {
		return Community{}, nil, false
	}
	c.Size = len(nodes)
	if len(nodes) < len(ids) {
		top := make([]string, len(allowedIDs))
		copy(top, allowedIDs)
		sort.Slice(top, func(i, j int) bool {
			di, dj := g.nodes[top[i]].Degree, g.nodes[top[j]].Degree
			if di != dj {
				return di > dj
			}
			return top[i] < top[j]
		})
		if len(top) > 5 {
			top = top[:5]
		}
		c.TopNodes = top
		c.Label = communityLabel(g, allowedIDs, top)
	}
	return c, nodes, true
}

// Community returns the metadata and allowed member nodes for community cid.
func (x *Index) Community(cid int) (Community, []Node, bool) {
	g := x.getSnap()
	c, ok := g.communities[cid]
	if !ok {
		return Community{}, nil, false
	}
	return x.filterCommunity(g, c, g.commNodes[cid])
}

// Communities returns allowed communities sorted by size descending then ID
// ascending, truncated to limit when limit > 0.
func (x *Index) Communities(limit int) []Community {
	g := x.getSnap()
	out := make([]Community, 0, len(g.communities))
	for cid, c := range g.communities {
		fc, _, ok := x.filterCommunity(g, c, g.commNodes[cid])
		if !ok {
			continue
		}
		out = append(out, fc)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Size != out[j].Size {
			return out[i].Size > out[j].Size
		}
		return out[i].ID < out[j].ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// ResolveSeeds fuses SearchNodes matches for query with nodes belonging to
// hintRefs (e.g. from hybrid search), returning up to limit deduplicated node IDs.
func (x *Index) ResolveSeeds(ctx context.Context, query string, hintRefs []string, limit int) []string {
	if limit <= 0 {
		limit = 10
	}
	seen := make(map[string]bool)
	var out []string

	if q := strings.TrimSpace(query); q != "" {
		g := x.getSnap()
		for _, cand := range []string{q, "file:" + q} {
			if n, ok := g.nodes[cand]; ok && x.nodeAllowed(n) && !seen[n.ID] {
				seen[n.ID] = true
				out = append(out, n.ID)
				if len(out) >= limit {
					return out
				}
			}
		}
	}

	matches, err := x.SearchNodes(ctx, query, limit)
	if err == nil {
		for _, n := range matches {
			if !seen[n.ID] {
				seen[n.ID] = true
				out = append(out, n.ID)
				if len(out) >= limit {
					return out
				}
			}
		}
	}

	if len(hintRefs) > 0 {
		hintSet := make(map[string]bool, len(hintRefs))
		for _, r := range hintRefs {
			hintSet[r] = true
		}
		g := x.getSnap()
		var hintNodes []Node
		for _, n := range g.nodes {
			if hintSet[n.Ref] && x.nodeAllowed(n) && !seen[n.ID] {
				hintNodes = append(hintNodes, n)
			}
		}
		sort.Slice(hintNodes, func(i, j int) bool {
			if hintNodes[i].Degree != hintNodes[j].Degree {
				return hintNodes[i].Degree > hintNodes[j].Degree
			}
			return hintNodes[i].ID < hintNodes[j].ID
		})
		for _, n := range hintNodes {
			seen[n.ID] = true
			out = append(out, n.ID)
			if len(out) >= limit {
				break
			}
		}
	}

	return out
}
