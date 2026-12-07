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
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractGo(t *testing.T) {
	src := `package auth

import (
	"context"
	"github.com/retail-cortex/blitz/pkg/store"
)

// Authenticator validates tokens.
// Implements: AUTH-01
type Authenticator interface {
	Verify(ctx context.Context, tok string) error
}

type Service struct {
	Authenticator
	db *store.DB
}

func NewService(db *store.DB) *Service {
	return &Service{db: db}
}

func (s *Service) Login(ctx context.Context) error {
	return s.db.Ping(ctx)
}
`
	nodes, edges := ExtractDoc(DocInput{
		Source: "files",
		Ref:    "pkg/auth/service.go",
		Text:   src,
		Hash:   "h1",
	})

	nodeIDs := make(map[string]Node, len(nodes))
	for _, n := range nodes {
		nodeIDs[n.ID] = n
	}

	assert.Contains(t, nodeIDs, "file:pkg/auth/service.go")
	assert.Contains(t, nodeIDs, "pkg:pkg/auth")
	assert.Equal(t, KindInterface, nodeIDs["sym:auth.Authenticator"].Kind)
	assert.Equal(t, KindType, nodeIDs["sym:auth.Service"].Kind)
	assert.Equal(t, KindFunc, nodeIDs["sym:auth.NewService"].Kind)
	assert.Equal(t, KindMethod, nodeIDs["sym:auth.Service.Login"].Kind)
	assert.Equal(t, KindSpec, nodeIDs["spec:AUTH-01"].Kind)
	assert.Greater(t, nodeIDs["sym:auth.Service.Login"].Line, 1)

	hasEdge := func(src, tgt string, rel Relation, conf Confidence) bool {
		for _, e := range edges {
			if e.SourceID == src && e.TargetID == tgt && e.Relation == rel && e.Confidence == conf {
				return true
			}
		}
		return false
	}

	assert.True(t, hasEdge("file:pkg/auth/service.go", "pkg:context", RelImports, ConfExtracted))
	assert.True(t, hasEdge("sym:auth.Service", "sym:auth.Authenticator", RelImplements, ConfInferred))
	assert.True(t, hasEdge("file:pkg/auth/service.go", "spec:AUTH-01", RelImplementsSpec, ConfExtracted))
}

func TestExtractMarkdown(t *testing.T) {
	md := `# Authentication Spec

See [Store Design](../store/design.md#overview) and [External](https://example.com).

## Requirements

- AUTH-01: Must call ` + "`NewService`" + ` and verify ` + "`Authenticator`" + `.
`
	nodes, edges := ExtractDoc(DocInput{
		Source: "files",
		Ref:    "docs/auth/spec.md",
		Text:   md,
		Hash:   "h2",
	})

	nodeIDs := make(map[string]Node, len(nodes))
	for _, n := range nodes {
		nodeIDs[n.ID] = n
	}

	assert.Contains(t, nodeIDs, "file:docs/auth/spec.md")
	assert.Contains(t, nodeIDs, "sec:docs/auth/spec.md#authentication-spec")
	assert.Contains(t, nodeIDs, "sec:docs/auth/spec.md#requirements")
	assert.Contains(t, nodeIDs, "spec:AUTH-01")
	assert.Equal(t, 1, nodeIDs["sec:docs/auth/spec.md#authentication-spec"].Line)

	hasEdge := func(tgt string, rel Relation) bool {
		for _, e := range edges {
			if e.SourceID == "file:docs/auth/spec.md" && e.TargetID == tgt && e.Relation == rel {
				return true
			}
		}
		return false
	}

	assert.True(t, hasEdge("file:docs/store/design.md", RelLinksTo))
	assert.True(t, hasEdge("spec:AUTH-01", RelReferences))
	assert.True(t, hasEdge("sym:NewService", RelReferences))
	assert.True(t, hasEdge("sym:Authenticator", RelReferences))
}

func TestExtractLanguagesAndConcepts(t *testing.T) {
	tests := []struct {
		name     string
		doc      DocInput
		wantIDs  []string
		wantEdge Edge
	}{
		{
			name: "python",
			doc: DocInput{
				Source: "files",
				Ref:    "scripts/run.py",
				Text:   "from pkg.core import Engine\nclass Runner(BaseRunner):\n    pass\ndef main():\n    pass\n",
			},
			wantIDs: []string{"file:scripts/run.py", "sym:Runner", "sym:main"},
			wantEdge: Edge{
				SourceID:   "sym:Runner",
				TargetID:   "sym:BaseRunner",
				Relation:   RelImplements,
				Confidence: ConfInferred,
			},
		},
		{
			name: "typescript",
			doc: DocInput{
				Source: "files",
				Ref:    "apps/web/app.ts",
				Text:   "import { Client } from './client'\nexport interface Config { url: string }\nexport class App {}\nexport function boot() {}\n",
			},
			wantIDs: []string{"file:apps/web/app.ts", "sym:Config", "sym:App", "sym:boot"},
			wantEdge: Edge{
				SourceID:   "file:apps/web/app.ts",
				TargetID:   "path:apps/web/client",
				Relation:   RelImports,
				Confidence: ConfExtracted,
			},
		},
		{
			name: "sql",
			doc: DocInput{
				Source: "files",
				Ref:    "db/schema.sql",
				Text:   "CREATE TABLE orders (\n  id INT PRIMARY KEY,\n  user_id INT REFERENCES users(id)\n);\n",
			},
			wantIDs: []string{"file:db/schema.sql", "table:orders"},
			wantEdge: Edge{
				SourceID:   "table:orders",
				TargetID:   "table:users",
				Relation:   RelReferences,
				Confidence: ConfInferred,
			},
		},
		{
			name: "proto",
			doc: DocInput{
				Source: "files",
				Ref:    "proto/auth.proto",
				Text:   "package blitz.auth;\nimport \"proto/common.proto\";\nservice AuthService {\n  rpc Login(LoginReq) returns (LoginResp);\n}\nmessage LoginReq {}\n",
			},
			wantIDs: []string{"file:proto/auth.proto", "pkg:blitz.auth", "svc:blitz.auth.AuthService", "rpc:blitz.auth.AuthService.Login", "msg:blitz.auth.LoginReq"},
			wantEdge: Edge{
				SourceID:   "svc:blitz.auth.AuthService",
				TargetID:   "rpc:blitz.auth.AuthService.Login",
				Relation:   RelDefines,
				Confidence: ConfExtracted,
			},
		},
		{
			name: "llm concepts",
			doc: DocInput{
				Source: "notes",
				Ref:    "notes/arch.txt",
				Text:   "architecture note",
				Entities: []ConceptEntity{
					{ID: "concept:zero-trust", Label: "Zero Trust", Kind: KindConcept},
				},
				Relations: []ConceptRelation{
					{SourceID: "file:notes/arch.txt", TargetID: "concept:zero-trust", Relation: RelRelatedTo, Confidence: ConfAmbiguous},
				},
			},
			wantIDs: []string{"file:notes/arch.txt", "concept:zero-trust"},
			wantEdge: Edge{
				SourceID:   "file:notes/arch.txt",
				TargetID:   "concept:zero-trust",
				Relation:   RelRelatedTo,
				Confidence: ConfAmbiguous,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			nodes, edges := ExtractDoc(tc.doc)
			nodeSet := make(map[string]bool, len(nodes))
			for _, n := range nodes {
				nodeSet[n.ID] = true
			}
			for _, id := range tc.wantIDs {
				require.True(t, nodeSet[id], "missing node %s", id)
			}
			found := false
			for _, e := range edges {
				if e.SourceID == tc.wantEdge.SourceID &&
					e.TargetID == tc.wantEdge.TargetID &&
					e.Relation == tc.wantEdge.Relation &&
					e.Confidence == tc.wantEdge.Confidence {
					found = true
					break
				}
			}
			assert.True(t, found, "missing expected edge %+v", tc.wantEdge)
		})
	}
}

func TestExtractGoEdgeCases(t *testing.T) {
	cases := []struct {
		name      string
		ref       string
		src       string
		wantIDs   []string
		wantEdges []Edge
	}{
		{
			name:    "partial syntax without package clause falls back cleanly",
			ref:     "bad.go",
			src:     "not go code at all ;;;",
			wantIDs: []string{"file:bad.go", "pkg:"},
		},
		{
			name:    "syntax error after package still extracts valid decls",
			ref:     "partial.go",
			src:     "package p\nfunc Partial() {\n\tif {\n}\n",
			wantIDs: []string{"file:partial.go", "pkg:p", "sym:p.Partial"},
		},
		{
			name: "root package with aliased import, embeddings, generics, variadic, anon call, duplicate spec",
			ref:  "main.go",
			src: `package main

import (
	"fmt"
	alias "example.com/ext"
	_ "example.com/side"
)

// Implements: SPEC-10
// Implements: SPEC-10
type Reader interface { Read() }

type Combined interface {
	Reader
	alias.Writer
}

type Box[T any] struct{}
type Pair[K comparable, V any] struct{}

type Impl struct {
	*Box[int]
	Pair[string, int]
	alias.Base
}

func (b *Box[T]) Get() T {
	var zero T
	return zero
}

func Variadic[T any](items ...T) {
	fmt.Println(items)
	fmt.Println(items)
	func() {}()
	getAnon := func() interface{ Do() } { return nil }
	getAnon().Do()
}
`,
			wantIDs: []string{
				"file:main.go",
				"pkg:main",
				"sym:main.Combined",
				"sym:main.Impl",
				"sym:main.Box.Get",
				"sym:main.Variadic",
				"spec:SPEC-10",
			},
			wantEdges: []Edge{
				{SourceID: "sym:main.Combined", TargetID: "sym:main.Reader", Relation: RelImplements, Confidence: ConfInferred},
				{SourceID: "sym:main.Combined", TargetID: "sym:ext.Writer", Relation: RelImplements, Confidence: ConfInferred},
				{SourceID: "sym:main.Impl", TargetID: "sym:main.Box", Relation: RelImplements, Confidence: ConfInferred},
				{SourceID: "sym:main.Impl", TargetID: "sym:main.Pair", Relation: RelImplements, Confidence: ConfInferred},
				{SourceID: "sym:main.Impl", TargetID: "sym:ext.Base", Relation: RelImplements, Confidence: ConfInferred},
				{SourceID: "sym:main.Variadic", TargetID: "sym:fmt.Println", Relation: RelCalls, Confidence: ConfInferred},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nodes, edges := ExtractDoc(DocInput{
				Source: "files",
				Ref:    tc.ref,
				Text:   tc.src,
				Hash:   "h",
			})
			nodeSet := make(map[string]bool, len(nodes))
			for _, n := range nodes {
				nodeSet[n.ID] = true
			}
			for _, id := range tc.wantIDs {
				assert.True(t, nodeSet[id], "missing node %s", id)
			}
			for _, want := range tc.wantEdges {
				found := false
				for _, e := range edges {
					if e.SourceID == want.SourceID && e.TargetID == want.TargetID && e.Relation == want.Relation && e.Confidence == want.Confidence {
						found = true
						break
					}
				}
				assert.True(t, found, "missing edge %+v", want)
			}
		})
	}
}

func TestExtractLongLinesAndCaps(t *testing.T) {
	// Lines > 4096 bytes are skipped by regex scanners.
	longLine := "def skipped_fn(): " + strings.Repeat("x", 4100)
	nodes, _ := ExtractDoc(DocInput{
		Source: "files",
		Ref:    "scripts/big.py",
		Text:   longLine + "\ndef kept_fn():\n    pass\n",
	})
	nodeIDs := make(map[string]bool, len(nodes))
	for _, n := range nodes {
		nodeIDs[n.ID] = true
	}
	assert.False(t, nodeIDs["sym:skipped_fn"])
	assert.True(t, nodeIDs["sym:kept_fn"])

	// Markdown skips spec regex on lines > 4096 bytes.
	longMD := "AUTH-99 " + strings.Repeat("y", 4100) + "\nAUTH-02\n"
	mdNodes, _ := ExtractDoc(DocInput{
		Source: "files",
		Ref:    "docs/big.md",
		Text:   longMD,
	})
	mdIDs := make(map[string]bool, len(mdNodes))
	for _, n := range mdNodes {
		mdIDs[n.ID] = true
	}
	assert.False(t, mdIDs["spec:AUTH-99"])
	assert.True(t, mdIDs["spec:AUTH-02"])

	// ExtractDoc caps returned nodes at maxNodesPerDoc and edges at maxEdgesPerDoc.
	var sb strings.Builder
	for i := 0; i < 600; i++ {
		fmt.Fprintf(&sb, "def fn_%04d():\n    pass\n", i)
	}
	var rels []ConceptRelation
	for i := 0; i < 2100; i++ {
		rels = append(rels, ConceptRelation{
			SourceID: fmt.Sprintf("sym:fn_%04d", i%600),
			TargetID: fmt.Sprintf("sym:fn_%04d", (i+1)%600),
			Relation: RelCalls,
		})
	}
	capNodes, capEdges := ExtractDoc(DocInput{
		Source:    "files",
		Ref:       "scripts/many.py",
		Text:      sb.String(),
		Relations: rels,
	})
	assert.Len(t, capNodes, maxNodesPerDoc)
	assert.Len(t, capEdges, maxEdgesPerDoc)
}

// TestExtractDocumentsConfigsAndTargetLinks verifies GRPH-10 and GRPH-11:
// .docx, .pdf, .ipynb, .toml, .yaml/.yml, .txt extraction and target-link
// capture (including unindexed .csv, .xlsx, .png target KindFile nodes).
func TestExtractDocumentsConfigsAndTargetLinks(t *testing.T) {
	tests := []struct {
		name      string
		doc       DocInput
		wantIDs   []string
		wantEdges []Edge
		wantLines map[string]int
	}{
		{
			name: "docx markdown with link and image",
			doc: DocInput{
				Source: "documents",
				Ref:    "docs/report.docx",
				Text:   "# Quarterly Report\n\nImplements GRPH-10.\n\nSee [sales](../data/sales.csv) and ![chart](assets/chart.png).\n",
			},
			wantIDs: []string{
				"file:docs/report.docx",
				"sec:docs/report.docx#quarterly-report",
				"spec:GRPH-10",
				"file:data/sales.csv",
				"file:docs/assets/chart.png",
			},
			wantEdges: []Edge{
				{SourceID: "file:docs/report.docx", TargetID: "file:data/sales.csv", Relation: RelLinksTo, Confidence: ConfExtracted},
				{SourceID: "file:docs/report.docx", TargetID: "file:docs/assets/chart.png", Relation: RelLinksTo, Confidence: ConfExtracted},
				{SourceID: "file:docs/report.docx", TargetID: "spec:GRPH-10", Relation: RelReferences, Confidence: ConfExtracted},
			},
		},
		{
			name: "pdf pages specs and file refs",
			doc: DocInput{
				Source: "documents",
				Ref:    "docs/spec.pdf",
				Text:   "--- Page 1 ---\nImplements GRPH-10.\nSee \"../data/metrics.xlsx\".\n--- Page 2 ---\nFollow up.",
			},
			wantIDs: []string{
				"file:docs/spec.pdf",
				"sec:docs/spec.pdf#page-1",
				"sec:docs/spec.pdf#page-2",
				"spec:GRPH-10",
				"file:data/metrics.xlsx",
			},
			wantEdges: []Edge{
				{SourceID: "file:docs/spec.pdf", TargetID: "sec:docs/spec.pdf#page-1", Relation: RelDefines, Confidence: ConfExtracted},
				{SourceID: "file:docs/spec.pdf", TargetID: "file:data/metrics.xlsx", Relation: RelReferences, Confidence: ConfExtracted},
			},
			wantLines: map[string]int{
				"sec:docs/spec.pdf#page-1": 1,
				"sec:docs/spec.pdf#page-2": 4,
			},
		},
		{
			name: "ipynb cells markdown and python code with line numbers",
			doc: DocInput{
				Source: "documents",
				Ref:    "notebooks/analysis.ipynb",
				Text:   "## Cell 1 [markdown]\nSee [overview](../docs/overview.md) and ![plot](plots/out.png).\n\n## Cell 2 [code]\n```python\nimport pandas as pd\ndef load_data():\n    return pd.read_csv(\"../data/sales.csv\")\n```",
			},
			wantIDs: []string{
				"file:notebooks/analysis.ipynb",
				"sec:notebooks/analysis.ipynb#cell-1",
				"sec:notebooks/analysis.ipynb#cell-2",
				"file:docs/overview.md",
				"file:notebooks/plots/out.png",
				"sym:load_data",
				"file:data/sales.csv",
			},
			wantEdges: []Edge{
				{SourceID: "file:notebooks/analysis.ipynb", TargetID: "file:docs/overview.md", Relation: RelLinksTo, Confidence: ConfExtracted},
				{SourceID: "file:notebooks/analysis.ipynb", TargetID: "file:notebooks/plots/out.png", Relation: RelLinksTo, Confidence: ConfExtracted},
				{SourceID: "file:notebooks/analysis.ipynb", TargetID: "sym:load_data", Relation: RelDefines, Confidence: ConfExtracted},
				{SourceID: "file:notebooks/analysis.ipynb", TargetID: "file:data/sales.csv", Relation: RelReferences, Confidence: ConfExtracted},
			},
			wantLines: map[string]int{
				"sec:notebooks/analysis.ipynb#cell-1": 1,
				"sec:notebooks/analysis.ipynb#cell-2": 4,
				"sym:load_data":                       7,
			},
		},
		{
			name: "toml config sections specs and file refs",
			doc: DocInput{
				Source: "files",
				Ref:    "config/pipeline.toml",
				Text:   "title = \"Pipeline GRPH-10\"\n\n[dataset]\npath = \"../data/input.parquet\"\n",
			},
			wantIDs: []string{
				"file:config/pipeline.toml",
				"sec:config/pipeline.toml#title",
				"sec:config/pipeline.toml#dataset",
				"spec:GRPH-10",
				"file:data/input.parquet",
			},
			wantEdges: []Edge{
				{SourceID: "file:config/pipeline.toml", TargetID: "file:data/input.parquet", Relation: RelReferences, Confidence: ConfExtracted},
				{SourceID: "file:config/pipeline.toml", TargetID: "spec:GRPH-10", Relation: RelReferences, Confidence: ConfExtracted},
			},
		},
		{
			name: "yaml config sections with line numbers and file refs",
			doc: DocInput{
				Source: "files",
				Ref:    "workflows/etl.yaml",
				Text:   "name: ETL GRPH-11\ninputs:\n  - \"../data/orders.csv\"\nscript: scripts/run.py\n",
			},
			wantIDs: []string{
				"file:workflows/etl.yaml",
				"sec:workflows/etl.yaml#name",
				"sec:workflows/etl.yaml#inputs",
				"sec:workflows/etl.yaml#script",
				"spec:GRPH-11",
				"file:data/orders.csv",
				"file:workflows/scripts/run.py",
			},
			wantEdges: []Edge{
				{SourceID: "file:workflows/etl.yaml", TargetID: "file:data/orders.csv", Relation: RelReferences, Confidence: ConfExtracted},
				{SourceID: "file:workflows/etl.yaml", TargetID: "file:workflows/scripts/run.py", Relation: RelReferences, Confidence: ConfExtracted},
			},
			wantLines: map[string]int{
				"sec:workflows/etl.yaml#name":   1,
				"sec:workflows/etl.yaml#inputs": 2,
				"sec:workflows/etl.yaml#script": 4,
			},
		},
		{
			name: "txt specs and file refs",
			doc: DocInput{
				Source: "files",
				Ref:    "notes/todo.txt",
				Text:   "Check GRPH-11 against \"../data/raw.tsv\".\n",
			},
			wantIDs: []string{
				"file:notes/todo.txt",
				"spec:GRPH-11",
				"file:data/raw.tsv",
			},
			wantEdges: []Edge{
				{SourceID: "file:notes/todo.txt", TargetID: "spec:GRPH-11", Relation: RelReferences, Confidence: ConfExtracted},
				{SourceID: "file:notes/todo.txt", TargetID: "file:data/raw.tsv", Relation: RelReferences, Confidence: ConfExtracted},
			},
		},
		{
			name: "python quoted dataset path",
			doc: DocInput{
				Source: "files",
				Ref:    "scripts/etl.py",
				Text:   "df = pd.read_csv(\"../data/sales.csv\")\n",
			},
			wantIDs: []string{
				"file:scripts/etl.py",
				"file:data/sales.csv",
			},
			wantEdges: []Edge{
				{SourceID: "file:scripts/etl.py", TargetID: "file:data/sales.csv", Relation: RelReferences, Confidence: ConfExtracted},
			},
		},
		{
			name: "yml config sections with line numbers and file refs",
			doc: DocInput{
				Source: "files",
				Ref:    "workflows/deploy.yml",
				Text:   "service: api\nseed: \"../data/seed.csv\"\n",
			},
			wantIDs: []string{
				"file:workflows/deploy.yml",
				"sec:workflows/deploy.yml#service",
				"sec:workflows/deploy.yml#seed",
				"file:data/seed.csv",
			},
			wantEdges: []Edge{
				{SourceID: "file:workflows/deploy.yml", TargetID: "file:data/seed.csv", Relation: RelReferences, Confidence: ConfExtracted},
			},
			wantLines: map[string]int{
				"sec:workflows/deploy.yml#service": 1,
				"sec:workflows/deploy.yml#seed":    2,
			},
		},
		{
			name: "typescript quoted workspace path ref",
			doc: DocInput{
				Source: "files",
				Ref:    "web/loader.ts",
				Text:   "export function loadInput() { return readFile(\"../data/input.csv\"); }\n",
			},
			wantIDs: []string{
				"file:web/loader.ts",
				"sym:loadInput",
				"file:data/input.csv",
			},
			wantEdges: []Edge{
				{SourceID: "file:web/loader.ts", TargetID: "sym:loadInput", Relation: RelDefines, Confidence: ConfExtracted},
				{SourceID: "file:web/loader.ts", TargetID: "file:data/input.csv", Relation: RelReferences, Confidence: ConfExtracted},
			},
		},
		{
			name: "sql quoted workspace path ref",
			doc: DocInput{
				Source: "files",
				Ref:    "db/load.sql",
				Text:   "CREATE TABLE seed_users (id INT);\nCOPY seed_users FROM '../data/seed.csv';\n",
			},
			wantIDs: []string{
				"file:db/load.sql",
				"table:seed_users",
				"file:data/seed.csv",
			},
			wantEdges: []Edge{
				{SourceID: "file:db/load.sql", TargetID: "table:seed_users", Relation: RelDefines, Confidence: ConfExtracted},
				{SourceID: "file:db/load.sql", TargetID: "file:data/seed.csv", Relation: RelReferences, Confidence: ConfExtracted},
			},
		},
		{
			name: "ipynb sql code cell",
			doc: DocInput{
				Source: "documents",
				Ref:    "notebooks/query.ipynb",
				Text:   "## Cell 1 [code]\n```sql\nCREATE TABLE metrics_stage (id INT);\nCOPY metrics_stage FROM '../data/metrics.csv';\n```",
			},
			wantIDs: []string{
				"file:notebooks/query.ipynb",
				"sec:notebooks/query.ipynb#cell-1",
				"table:metrics_stage",
				"file:data/metrics.csv",
			},
			wantEdges: []Edge{
				{SourceID: "file:notebooks/query.ipynb", TargetID: "table:metrics_stage", Relation: RelDefines, Confidence: ConfExtracted},
				{SourceID: "file:notebooks/query.ipynb", TargetID: "file:data/metrics.csv", Relation: RelReferences, Confidence: ConfExtracted},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			nodes, edges := ExtractDoc(tc.doc)
			nodeByID := make(map[string]Node, len(nodes))
			for _, n := range nodes {
				nodeByID[n.ID] = n
			}
			for _, id := range tc.wantIDs {
				require.Contains(t, nodeByID, id, "missing node %s", id)
			}
			for id, wantLine := range tc.wantLines {
				assert.Equal(t, wantLine, nodeByID[id].Line, "line mismatch for %s", id)
			}
			for _, want := range tc.wantEdges {
				found := false
				for _, e := range edges {
					if e.SourceID == want.SourceID &&
						e.TargetID == want.TargetID &&
						e.Relation == want.Relation &&
						e.Confidence == want.Confidence {
						found = true
						break
					}
				}
				assert.True(t, found, "missing expected edge %+v", want)
			}
		})
	}
}
