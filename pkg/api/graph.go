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

package api

import "errors"

// ErrGraphDisabled reports the workspace knowledge graph turned off.
var ErrGraphDisabled = errors.New("workspace knowledge graph is off (search.enabled = false or search.graph = false)")

// GraphQuery asks the workspace knowledge graph for a subgraph, neighbors,
// a shortest path, a structural overview, or a community's members.
type GraphQuery struct {
	// Operation is one of "query", "neighbors", "path", "overview", or
	// "community". Empty defaults to "query" when Query is set, else
	// "overview".
	Operation string
	// Query is the search text, seed node, or path source query.
	Query string
	// Target is the destination node query for "path", or fallback seed for
	// "neighbors".
	Target string
	// Relation optionally filters edges by relation name (for "neighbors").
	Relation string
	// Mode is the traversal strategy for "query": "bfs" (default) or "dfs".
	Mode string
	// Depth bounds traversal hops (default 2 for "query", 1 for "neighbors",
	// 6 for "path").
	Depth int
	// CommunityID selects the community for "community".
	CommunityID int
	// TokenBudget bounds the rendered response text (default 1000).
	TokenBudget int
}

// GraphNode is one entity in a knowledge graph result.
type GraphNode struct {
	ID        string
	Label     string
	Kind      string
	Source    string
	Ref       string
	Line      int
	EndLine   int
	Lines     string
	Community int
	Degree    int
}

// GraphEdge is a directed relationship between two graph nodes.
type GraphEdge struct {
	Source     string
	Target     string
	Relation   string
	Confidence string
	Weight     float64
}

// GraphHub is a high-degree semantic node in the workspace knowledge graph.
type GraphHub struct {
	ID        string
	Label     string
	Kind      string
	Ref       string
	Line      int
	Lines     string
	Degree    int
	Community int
}

// GraphBridge is a node with high betweenness centrality connecting
// communities.
type GraphBridge struct {
	ID        string
	Label     string
	Kind      string
	Ref       string
	Line      int
	Lines     string
	Score     float64
	Community int
}

// GraphSurprise is an unexpected cross-boundary edge in the knowledge graph.
type GraphSurprise struct {
	Source     string
	Target     string
	Relation   string
	Confidence string
	Why        string
	Score      float64
}

// GraphCommunity is a densely connected cluster of nodes in the graph.
type GraphCommunity struct {
	ID       int
	Label    string
	Cohesion float64
	Size     int
	TopNodes []string
}

// GraphStats summarizes the size and edge-confidence breakdown of the graph.
type GraphStats struct {
	Nodes          int
	Edges          int
	Communities    int
	Docs           int
	ExtractedEdges int
	InferredEdges  int
	AmbiguousEdges int
}

// GraphResult is the outcome of querying the workspace knowledge graph.
type GraphResult struct {
	Operation   string
	Summary     string
	Text        string
	Nodes       []GraphNode
	Edges       []GraphEdge
	Hubs        []GraphHub
	Bridges     []GraphBridge
	Surprises   []GraphSurprise
	Communities []GraphCommunity
	Stats       *GraphStats
	Truncated   bool
}
