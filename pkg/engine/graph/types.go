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

// Package graph provides a pure-Go workspace knowledge graph backed by SQLite
// with structural AST/Markdown/language extractors, Louvain community
// clustering, Brandes betweenness centrality, and token-budgeted traversal.
package graph

// Kind identifies the category of a node in the knowledge graph.
type Kind string

const (
	// KindFile represents a source or documentation file.
	KindFile Kind = "file"
	// KindPackage represents a Go or protocol package.
	KindPackage Kind = "package"
	// KindType represents a struct, class, or type definition.
	KindType Kind = "type"
	// KindInterface represents an interface declaration.
	KindInterface Kind = "interface"
	// KindFunc represents a top-level function.
	KindFunc Kind = "func"
	// KindMethod represents a method bound to a type or class.
	KindMethod Kind = "method"
	// KindSection represents a heading section in a Markdown document.
	KindSection Kind = "section"
	// KindSpec represents a specification identifier such as AUTH-01.
	KindSpec Kind = "spec"
	// KindConcept represents an abstract or LLM-extracted concept entity.
	KindConcept Kind = "concept"
	// KindTable represents a SQL table or view.
	KindTable Kind = "table"
	// KindService represents a protobuf or RPC service.
	KindService Kind = "service"
	// KindMessage represents a protobuf message type.
	KindMessage Kind = "message"
	// KindRPC represents an RPC method in a service.
	KindRPC Kind = "rpc"
)

// Relation identifies the semantic relationship between two nodes.
type Relation string

const (
	// RelDefines indicates a file, package, or service defines a child entity.
	RelDefines Relation = "defines"
	// RelImports indicates a file imports a package or module.
	RelImports Relation = "imports"
	// RelCalls indicates a function or method invokes another symbol.
	RelCalls Relation = "calls"
	// RelImplements indicates a type embeds or implements an interface or base class.
	RelImplements Relation = "implements"
	// RelReferences indicates a document or table references another entity.
	RelReferences Relation = "references"
	// RelLinksTo indicates a Markdown document links to another workspace file.
	RelLinksTo Relation = "links_to"
	// RelImplementsSpec indicates code implements a specification requirement ID.
	RelImplementsSpec Relation = "implements_spec"
	// RelRelatedTo indicates a conceptual or LLM-inferred association.
	RelRelatedTo Relation = "related_to"
)

// Confidence indicates how an edge was discovered.
type Confidence string

const (
	// ConfExtracted marks edges parsed directly from syntax or AST structure.
	ConfExtracted Confidence = "EXTRACTED"
	// ConfInferred marks edges resolved heuristically across symbols or files.
	ConfInferred Confidence = "INFERRED"
	// ConfAmbiguous marks edges with low certainty or ambiguous targets.
	ConfAmbiguous Confidence = "AMBIGUOUS"
)

// Node represents a single entity in the workspace knowledge graph.
type Node struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Kind      Kind   `json:"kind"`
	Source    string `json:"source"`
	Ref       string `json:"ref"`
	Line      int    `json:"line,omitempty"`
	EndLine   int    `json:"end_line,omitempty"`
	Community int    `json:"community"`
	Degree    int    `json:"degree"`
}

// Edge represents a directed relationship between two nodes.
type Edge struct {
	SourceID   string     `json:"source_id"`
	TargetID   string     `json:"target_id"`
	Relation   Relation   `json:"relation"`
	Confidence Confidence `json:"confidence"`
	Weight     float64    `json:"weight"`
	DocRef     string     `json:"doc_ref,omitempty"`
}

// ConceptEntity is an optional LLM-extracted entity attached to a DocInput.
type ConceptEntity struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Kind  Kind   `json:"kind"`
	Line  int    `json:"line,omitempty"`
}

// ConceptRelation is an optional LLM-extracted relation attached to a DocInput.
type ConceptRelation struct {
	SourceID   string     `json:"source_id"`
	TargetID   string     `json:"target_id"`
	Relation   Relation   `json:"relation"`
	Confidence Confidence `json:"confidence"`
	Weight     float64    `json:"weight,omitempty"`
}

// DocInput is a workspace document fed into the knowledge graph for indexing.
// When Read is set and Text is empty, Sync calls Read lazily only for new or
// changed documents whose Hash differs from the stored one.
type DocInput struct {
	Source    string                 `json:"source"`
	Ref       string                 `json:"ref"`
	RootDir   string                 `json:"root_dir,omitempty"`
	RelPath   string                 `json:"rel_path,omitempty"`
	Title     string                 `json:"title"`
	Text      string                 `json:"text"`
	Read      func() (string, error) `json:"-"`
	Hash      string                 `json:"hash"`
	Entities  []ConceptEntity        `json:"entities,omitempty"`
	Relations []ConceptRelation      `json:"relations,omitempty"`
}

// Community represents a cluster of densely connected nodes.
type Community struct {
	ID       int      `json:"id"`
	Label    string   `json:"label"`
	Cohesion float64  `json:"cohesion"`
	Size     int      `json:"size"`
	TopNodes []string `json:"top_nodes,omitempty"`
}

// Hub is a high-degree node in the knowledge graph.
type Hub struct {
	Node   Node `json:"node"`
	Degree int  `json:"degree"`
}

// Bridge is a node with high betweenness centrality connecting communities.
type Bridge struct {
	Node        Node    `json:"node"`
	Betweenness float64 `json:"betweenness"`
}

// Surprise is an unexpected cross-boundary edge in the knowledge graph.
type Surprise struct {
	Edge   Edge    `json:"edge"`
	Source Node    `json:"source"`
	Target Node    `json:"target"`
	Score  float64 `json:"score"`
	Reason string  `json:"reason"`
}

// Subgraph is a bounded neighborhood around seed nodes.
type Subgraph struct {
	Nodes     []Node `json:"nodes"`
	Edges     []Edge `json:"edges"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

// PathResult is the shortest path between two queried nodes.
type PathResult struct {
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
	Hops  int    `json:"hops"`
}

// Stats summarizes the current state of the knowledge graph.
type Stats struct {
	Docs           int `json:"docs"`
	Nodes          int `json:"nodes"`
	Edges          int `json:"edges"`
	Communities    int `json:"communities"`
	ExtractedEdges int `json:"extracted_edges"`
	InferredEdges  int `json:"inferred_edges"`
	AmbiguousEdges int `json:"ambiguous_edges"`
}

// AllowedFunc reports whether a document or node from (source, ref) may be
// indexed and returned in queries.
type AllowedFunc func(source, ref string) bool
