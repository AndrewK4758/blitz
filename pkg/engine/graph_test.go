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
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-pdf/fpdf"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/docx"
	"github.com/retail-cortex/blitz/pkg/engine/graph"
	"github.com/retail-cortex/blitz/pkg/engine/memory"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/retail-cortex/blitz/pkg/engine/search"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

func waitGraph(t *testing.T, w *Workspace, check func(api.GraphResult) bool) api.GraphResult {
	t.Helper()
	var got api.GraphResult
	require.Eventually(t, func() bool {
		res, err := w.QueryGraph(context.Background(), api.GraphQuery{Operation: "overview"})
		if err != nil {
			return false
		}
		got = res
		return check(res)
	}, 20*time.Second, 20*time.Millisecond)
	return got
}

func TestWorkspaceQueryGraphEndToEnd(t *testing.T) {
	ctx := context.Background()
	w, _ := openTestWith(t, func(c *config.Config) {
		dir := c.Tools.WorkspaceDir
		c.Search.IncludeIgnored = true // graph must still exclude gitignored / clutter / logs / profiles / csv

		write(t, dir, ".gitignore", "ignored_dir/\n*.log\n")
		write(t, dir, ".env", "API_SECRET=top-secret-value\n")
		write(t, dir, "node_modules/pkg/index.js", "export function depIgnored() {}\n")
		write(t, dir, "bazel-bin/out.go", "package main\nfunc BazelOut() {}\n")
		write(t, dir, "app.log", "ERROR failed connection\n")
		write(t, dir, "cpu.pprof", "profile bytes\n")
		write(t, dir, "data.csv", "id,name\n1,alice\n")
		write(t, dir, "ignored_dir/secret.go", "package ignored\nfunc GitIgnoredFunc() {}\n")

		// Multi-language workspace: Go + Markdown + Python + TS + SQL.
		write(t, dir, "pkg/auth/token.go", `package auth
// Implements: AUTH-01
// Handles zeppelin oauth handshake validation.
type TokenValidator interface { Validate() error }
type Service struct { TokenValidator }
func NewService() *Service { return &Service{} }
func (s *Service) Login() error { return s.Validate() }
`)
		write(t, dir, "pkg/api/handler.go", `package api
import "pkg/auth"
func HandleLogin() { auth.NewService() }
`)
		write(t, dir, "docs/architecture.md", `# Auth Design
Uses `+"`NewService`"+` and `+"`TokenValidator`"+` for AUTH-01.
See [Handler](../pkg/api/handler.go).
`)
		write(t, dir, "scripts/worker.py", `from pkg.auth import Service
class SyncWorker:
    def run(self):
        return True
`)
		write(t, dir, "web/client.ts", `import { api } from './api';
export function loginClient(): void {}
`)
		write(t, dir, "db/schema.sql", `CREATE TABLE users (id INT PRIMARY KEY);
CREATE TABLE sessions (id INT PRIMARY KEY, user_id INT REFERENCES users(id));
`)
		if _, err := exec.LookPath("git"); err == nil {
			gitRepo(t, dir)
		}
	})

	ov := waitGraph(t, w, func(r api.GraphResult) bool {
		return r.Stats != nil && r.Stats.Docs >= 6 && r.Stats.Nodes > 10
	})
	assert.Equal(t, "overview", ov.Operation)
	assert.NotNil(t, ov.Stats)
	assert.Greater(t, ov.Stats.ExtractedEdges, 0)
	assert.Greater(t, ov.Stats.Communities, 0)
	assert.NotEmpty(t, ov.Hubs)
	assert.NotEmpty(t, ov.Communities)
	assert.Contains(t, ov.Text, "Graph:")

	// Verify blocked/ignored/clutter/log/pprof/csv files are never in the graph.
	for _, excluded := range []string{".env", "depIgnored", "BazelOut", "app.log", "cpu.pprof", "data.csv", "GitIgnoredFunc"} {
		res, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "query", Query: excluded})
		require.NoError(t, err)
		for _, n := range res.Nodes {
			assert.NotContains(t, n.Ref, ".env")
			assert.NotContains(t, n.Ref, "node_modules")
			assert.NotContains(t, n.Ref, "bazel-bin")
			assert.NotContains(t, n.Ref, "app.log")
			assert.NotContains(t, n.Ref, "cpu.pprof")
			assert.NotContains(t, n.Ref, "data.csv")
			assert.NotContains(t, n.Ref, "ignored_dir")
		}
	}

	// Hybrid GraphRAG: "handshake" only appears in a comment inside pkg/auth/token.go,
	// so search.Index finds pkg/auth/token.go as a hintRef and ResolveSeeds expands it.
	waitScanned(t, w, time.Time{})
	hyb, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "query", Query: "handshake", Depth: 2, TokenBudget: 2000})
	require.NoError(t, err)
	assert.Equal(t, "query", hyb.Operation)
	require.NotEmpty(t, hyb.Nodes)
	var sawAuthFile, sawLines bool
	for _, n := range hyb.Nodes {
		if n.Ref == "pkg/auth/token.go" {
			sawAuthFile = true
			if n.Line > 0 {
				assert.NotEmpty(t, n.Lines, "SRCH-41a lines window attached")
				sawLines = true
			}
		}
	}
	assert.True(t, sawAuthFile, "hybrid search seeded pkg/auth/token.go into graph traversal")
	assert.True(t, sawLines)

	// Neighbors operation + Relation filter.
	nbr, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "neighbors", Query: "HandleLogin", Relation: "defines"})
	require.NoError(t, err)
	assert.Equal(t, "neighbors", nbr.Operation)
	for _, e := range nbr.Edges {
		assert.Equal(t, "defines", e.Relation)
	}

	// ShortestPath operation.
	pathRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "path", Query: "docs/architecture.md", Target: "HandleLogin", Depth: 6})
	require.NoError(t, err)
	assert.Equal(t, "path", pathRes.Operation)
	assert.NotEmpty(t, pathRes.Nodes)
	assert.NotEmpty(t, pathRes.Edges)

	// Community operation.
	commRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "community", CommunityID: 0})
	require.NoError(t, err)
	assert.Equal(t, "community", commRes.Operation)
	assert.NotEmpty(t, commRes.Nodes)
	assert.Len(t, commRes.Communities, 1)

	// ReloadSearch toggling search.graph off and back on.
	withGraph := func(enabled, graphOn bool) *config.Config {
		cfg := *w.cfg
		cfg.Search.Enabled = enabled
		cfg.Search.Graph = graphOn
		return &cfg
	}

	w.ReloadSearch(withGraph(true, false))
	_, err = w.QueryGraph(ctx, api.GraphQuery{Operation: "overview"})
	assert.ErrorIs(t, err, api.ErrGraphDisabled)

	w.ReloadSearch(withGraph(true, true))
	reloaded := waitGraph(t, w, func(r api.GraphResult) bool {
		return r.Stats != nil && r.Stats.Docs >= 6
	})
	assert.Greater(t, reloaded.Stats.Nodes, 10)

	w.ReloadSearch(withGraph(false, true))
	_, err = w.QueryGraph(ctx, api.GraphQuery{Operation: "overview"})
	assert.ErrorIs(t, err, api.ErrGraphDisabled)
}

func TestWorkspaceGraphEnrichmentConcepts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MODENV_PREFIX", "")
	t.Chdir(t.TempDir())
	cfg := config.DefaultConfig()
	cfg.Tools.WorkspaceDir = t.TempDir()
	cfg.Session.StorageDir = t.TempDir()
	cfg.Tools.ApprovalsFile = filepath.Join(t.TempDir(), "a.json")
	cfg.Search.Enrich = true
	cfg.Search.EnrichModel = "describer"

	write(t, cfg.Tools.WorkspaceDir, "docs/overview.md", "# Overview\nDescribes the billing pipeline.\n")
	reply := `{"summary": "Billing overview.", "tags": ["billing"], "entities": [{"name": "BillingPipeline", "kind": "concept"}, {"name": "InvoiceLedger", "kind": "concept"}], "relations": [{"source": "BillingPipeline", "target": "InvoiceLedger", "relation": "related_to", "confidence": "INFERRED"}]}`
	describerLLM := runtime.NewMockLLM("describer", genai.NewContentFromText(reply, genai.RoleModel))

	w, err := Open(context.Background(), cfg, Options{
		Model: runtime.NewMockLLM("gemini-3.8-flash"),
		NewModel: func(_ context.Context, _ *config.Config, ref string) (model.LLM, error) {
			if ref == "describer" {
				return describerLLM, nil
			}
			return runtime.NewMockLLM(ref), nil
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { w.Close() })

	// First scan populates enrichment; trigger a second scan so syncGraph sees the new conceptDigest.
	waitScanned(t, w, time.Time{})
	require.Equal(t, 1, w.SearchStatus().Enriched)
	require.NoError(t, w.Reindex())

	res := waitGraph(t, w, func(r api.GraphResult) bool {
		return r.Stats != nil && r.Stats.InferredEdges > 0
	})
	assert.Greater(t, res.Stats.InferredEdges, 0)

	q, err := w.QueryGraph(context.Background(), api.GraphQuery{Operation: "query", Query: "BillingPipeline"})
	require.NoError(t, err)
	var labels []string
	for _, n := range q.Nodes {
		labels = append(labels, n.Label)
	}
	assert.Contains(t, labels, "BillingPipeline")
	assert.Contains(t, labels, "InvoiceLedger")
}

func TestWorkspaceQueryGraphOperationsAndSources(t *testing.T) {
	ctx := context.Background()
	nb, err := json.Marshal(map[string]any{
		"nbformat": 4, "nbformat_minor": 5, "metadata": map[string]any{},
		"cells": []any{
			map[string]any{"cell_type": "markdown", "metadata": map[string]any{}, "source": "# Notebook Title\nExplains `ComputeLoss`."},
		},
	})
	require.NoError(t, err)

	var noteRef string
	w, _ := openTestWith(t, func(c *config.Config) {
		dir := c.Tools.WorkspaceDir
		write(t, dir, "pkg/math/loss.go", "package math\nfunc ComputeLoss() int { return 1 }\n")
		write(t, dir, "pkg/isolated/solo.go", "package isolated\nfunc SoloFn() {}\n")
		write(t, dir, "docs/plan.md", "# Migration Plan\nUses `ComputeLoss`.\n")
		require.NoError(t, os.WriteFile(filepath.Join(dir, "analysis.ipynb"), nb, 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "report.pdf"), searchPDF(t, "Architecture", "Uses ComputeLoss"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "blob.dat2"), []byte{0, 1, 2, 3}, 0o644))
		n, err := memory.SaveNote(memory.NotesDir(dir), "fact", "Notes on ComputeLoss design.")
		require.NoError(t, err)
		noteRef = n.Name
	})

	ov := waitGraph(t, w, func(r api.GraphResult) bool {
		return r.Stats != nil && r.Stats.Docs >= 6
	})
	assert.Equal(t, "overview", ov.Operation)

	cases := []struct {
		name        string
		q           api.GraphQuery
		wantErr     bool
		wantOp      string
		wantSummary string
	}{
		{
			name:   "empty operation with query defaults to query",
			q:      api.GraphQuery{Query: "ComputeLoss"},
			wantOp: "query",
		},
		{
			name:   "empty operation without query defaults to overview",
			q:      api.GraphQuery{},
			wantOp: "overview",
		},
		{
			name:    "unknown operation returns error",
			q:       api.GraphQuery{Operation: "bogus"},
			wantErr: true,
		},
		{
			name:        "query with no matching nodes",
			q:           api.GraphQuery{Operation: "query", Query: "NonExistentSymbolXYZ"},
			wantOp:      "query",
			wantSummary: "no matching nodes found",
		},
		{
			name:        "neighbors with no matching seed",
			q:           api.GraphQuery{Operation: "neighbors", Query: "NonExistentSeedXYZ"},
			wantOp:      "neighbors",
			wantSummary: "no matching seed node found",
		},
		{
			name:   "neighbors falls back to target",
			q:      api.GraphQuery{Operation: "neighbors", Target: "ComputeLoss"},
			wantOp: "neighbors",
		},
		{
			name:        "path with no path returns summary without error",
			q:           api.GraphQuery{Operation: "path", Query: "ComputeLoss", Target: "SoloFn"},
			wantOp:      "path",
			wantSummary: "no path found",
		},
		{
			name:   "path found with default depth",
			q:      api.GraphQuery{Operation: "path", Query: "docs/plan.md", Target: "ComputeLoss"},
			wantOp: "path",
		},
		{
			name:        "community not found",
			q:           api.GraphQuery{Operation: "community", CommunityID: 9999},
			wantOp:      "community",
			wantSummary: "community 9999 not found",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := w.QueryGraph(ctx, tc.q)
			if tc.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantOp, res.Operation)
			if tc.wantSummary != "" {
				assert.Equal(t, tc.wantSummary, res.Summary)
			}
		})
	}

	// Verify document (PDF/notebook) and note sources were synced into the graph.
	for _, ref := range []string{"analysis.ipynb", "report.pdf", noteRef} {
		res, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "neighbors", Query: ref})
		require.NoError(t, err)
		assert.NotEmpty(t, res.Nodes, "expected %s in graph", ref)
	}

	// Disabled graph returns ErrGraphDisabled.
	disabledCfg := *w.cfg
	disabledCfg.Search.Graph = false
	w.ReloadSearch(&disabledCfg)
	_, err = w.QueryGraph(ctx, api.GraphQuery{Operation: "overview"})
	assert.ErrorIs(t, err, api.ErrGraphDisabled)
}

func TestConvertConceptsAndNodeLines(t *testing.T) {
	t.Run("convertConcepts", func(t *testing.T) {
		cases := []struct {
			name      string
			source    string
			ref       string
			entities  []search.EntityNote
			relations []search.RelationNote
			wantEnts  int
			wantRels  int
			wantEmpty bool
		}{
			{
				name:      "empty inputs",
				source:    "files",
				ref:       "a.md",
				wantEmpty: true,
			},
			{
				name:   "explicit kind, empty kind default, empty slug skipped, source:target, ambiguous and default confidence",
				source: "files",
				ref:    "docs/a.md",
				entities: []search.EntityNote{
					{Name: "AuthService", Kind: "service"},
					{Name: "ZeroTrust", Kind: ""},
					{Name: "---", Kind: "concept"},
				},
				relations: []search.RelationNote{
					{Source: "AuthService", Target: "sym:auth.Login", Relation: "calls", Confidence: "AMBIGUOUS"},
					{Source: "UnlistedConcept", Target: "ZeroTrust", Relation: "", Confidence: "BOGUS"},
					{Source: "---", Target: "ZeroTrust", Relation: "related_to", Confidence: "INFERRED"},
				},
				wantEnts: 2,
				wantRels: 4, // 2 file->concept edges + 2 valid relation edges
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				ents, rels, digest := convertConcepts(tc.source, tc.ref, tc.entities, tc.relations)
				if tc.wantEmpty {
					assert.Empty(t, ents)
					assert.Empty(t, rels)
					assert.Empty(t, digest)
					return
				}
				assert.NotEmpty(t, digest)
				assert.Len(t, ents, tc.wantEnts)
				assert.Len(t, rels, tc.wantRels)
				assert.Equal(t, graph.Kind("service"), ents[0].Kind)
				assert.Equal(t, graph.KindConcept, ents[1].Kind)
				assert.Equal(t, graph.ConfAmbiguous, rels[2].Confidence)
				assert.Equal(t, "sym:auth.Login", rels[2].TargetID)
				assert.Equal(t, "concept:unlistedconcept", rels[3].SourceID)
				assert.Equal(t, graph.RelRelatedTo, rels[3].Relation)
				assert.Equal(t, graph.ConfInferred, rels[3].Confidence)
			})
		}
	})

	t.Run("nodeLines", func(t *testing.T) {
		cases := []struct {
			name string
			node graph.Node
			want string
		}{
			{"zero line", graph.Node{Source: api.SearchFiles, Ref: "a.go", Line: 0}, ""},
			{"empty ref", graph.Node{Source: api.SearchFiles, Ref: "", Line: 10}, ""},
			{"non-file memory note", graph.Node{Source: api.SearchNotes, Ref: "fact", Line: 5}, ""},
			{"saved plan note", graph.Node{Source: api.SearchNotes, Ref: plansDir + "/p.md", Line: 10}, "1-45"},
			{"file node", graph.Node{Source: api.SearchFiles, Ref: "a.go", Line: 30}, "5-65"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				assert.Equal(t, tc.want, nodeLines(tc.node))
			})
		}
	})
}

func TestWorkspaceGraphDocxAndTargetLinks(t *testing.T) {
	assert.True(t, isDocument("docs/report.docx"))
	assert.True(t, isDocument("docs/report.PDF"))
	assert.True(t, isDocument("nb/work.ipynb"))
	assert.False(t, isDocument("data/sales.csv"))

	w, _ := openTestWith(t, func(c *config.Config) {
		dir := c.Tools.WorkspaceDir
		docxBytes, err := docx.Render([]byte("# Spec Summary\n\nImplements GRPH-10.\n"), docx.Options{})
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "docs", "assets"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "data"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "docs", "summary.docx"), docxBytes, 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "data", "sales.csv"), []byte("id,amount\n1,10\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "docs", "assets", "arch.png"), []byte("png"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "docs", "guide.md"), []byte("# Guide\n\nSee [sales](../data/sales.csv) and ![arch](assets/arch.png).\n"), 0o644))
	})

	waitGraph(t, w, func(res api.GraphResult) bool {
		return res.Stats != nil && res.Stats.Nodes >= 4
	})

	// Query neighbors of docs/guide.md and verify unindexed target nodes exist.
	res, err := w.QueryGraph(context.Background(), api.GraphQuery{
		Operation: "neighbors",
		Query:     "docs/guide.md",
		Depth:     1,
	})
	require.NoError(t, err)
	nodeIDs := make(map[string]bool, len(res.Nodes))
	for _, n := range res.Nodes {
		nodeIDs[n.ID] = true
	}
	assert.True(t, nodeIDs["file:data/sales.csv"], "expected materialized target node file:data/sales.csv")
	assert.True(t, nodeIDs["file:docs/assets/arch.png"], "expected materialized target node file:docs/assets/arch.png")

	// Verify .docx document was indexed into the graph.
	docxRes, err := w.QueryGraph(context.Background(), api.GraphQuery{
		Operation: "neighbors",
		Query:     "docs/summary.docx",
		Depth:     1,
	})
	require.NoError(t, err)
	docxIDs := make(map[string]bool, len(docxRes.Nodes))
	for _, n := range docxRes.Nodes {
		docxIDs[n.ID] = true
	}
	assert.True(t, docxIDs["file:docs/summary.docx"])
	assert.True(t, docxIDs["sec:docs/summary.docx#spec-summary"])
	assert.True(t, docxIDs["spec:GRPH-10"])
}

func makeTestPDF(t *testing.T, pages [][]string, extraPages int) []byte {
	t.Helper()
	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetCompression(false)
	pdf.SetFont("Helvetica", "", 12)
	for _, lines := range pages {
		pdf.AddPage()
		for _, line := range lines {
			pdf.Cell(0, 10, line)
			pdf.Ln(10)
		}
	}
	filler := strings.Repeat("padding-token-for-large-pdf ", 40)
	for i := 0; i < extraPages; i++ {
		pdf.AddPage()
		for j := 0; j < 20; j++ {
			pdf.Cell(0, 10, filler)
			pdf.Ln(10)
		}
	}
	var buf bytes.Buffer
	require.NoError(t, pdf.Output(&buf))
	return buf.Bytes()
}

func TestWorkspaceGraphAllDataTypesEndToEnd(t *testing.T) {
	ctx := context.Background()
	w, _ := openTestWith(t, func(c *config.Config) {
		dir := c.Tools.WorkspaceDir
		c.Search.IncludeIgnored = true // graph must still exclude gitignored / blocked paths
		c.Sandbox.BlockedPaths = append(c.Sandbox.BlockedPaths, "secrets/**")

		write(t, dir, ".gitignore", "ignored_dir/\n")
		write(t, dir, ".env", "SECRET_TOKEN=never-expose\n")
		write(t, dir, "secrets/credentials.json", `{"api_key":"top-secret"}`+"\n")
		write(t, dir, "ignored_dir/secret.csv", "id,secret\n1,hidden\n")

		// 1. Real multi-page .pdf + >256 KiB .pdf on disk.
		smallPDF := makeTestPDF(t, [][]string{
			{"Spec GRPH-10 overview.", `See "../data/metrics.xlsx".`},
			{"Page two details for GRPH-10."},
		}, 0)
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "docs"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "docs", "spec.pdf"), smallPDF, 0o644))

		largePDF := makeTestPDF(t, [][]string{
			{"Large PDF GRPH-13.", "Unique token: gargantua-pdf-payload."},
		}, 12) // uncompressed multi-page valid PDF > 256 KiB maxGraphFileBytes
		require.Greater(t, int64(len(largePDF)), maxGraphFileBytes)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "docs", "large.pdf"), largePDF, 0o644))

		// 2. Real zipped .docx with hyperlink in word/_rels/document.xml.rels.
		docxBytes, err := docx.Render([]byte("# Sales Report\n\nSee [sales](../data/sales.csv) for quarterly figures.\n"), docx.Options{})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "docs", "report.docx"), docxBytes, 0o644))

		// 3. Real .ipynb Jupyter Notebook JSON on disk (Python kernel + SQL kernel).
		nb := map[string]any{
			"nbformat":       4,
			"nbformat_minor": 5,
			"metadata": map[string]any{
				"kernelspec": map[string]any{"language": "python"},
			},
			"cells": []map[string]any{
				{
					"cell_type": "markdown",
					"source":    []string{"# Analysis GRPH-12\n", "See [spec](../docs/spec.pdf) and ![plot](plots/out.png).\n"},
				},
				{
					"cell_type": "code",
					"source":    []string{"import pandas as pd\n", "def load_data():\n", "    return pd.read_csv(\"../data/sales.csv\")\n"},
				},
			},
		}
		nbBytes, err := json.Marshal(nb)
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "notebooks", "plots"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "notebooks", "analysis.ipynb"), nbBytes, 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "notebooks", "plots", "out.png"), []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}, 0o644))

		sqlNB := map[string]any{
			"nbformat":       4,
			"nbformat_minor": 5,
			"metadata": map[string]any{
				"kernelspec": map[string]any{"language": "sql"},
			},
			"cells": []map[string]any{
				{
					"cell_type": "code",
					"source":    []string{"CREATE TABLE metrics_stage (id INT);\n", "COPY metrics_stage FROM '../data/seed.csv';\n"},
				},
			},
		}
		sqlNBBytes, err := json.Marshal(sqlNB)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "notebooks", "queries.ipynb"), sqlNBBytes, 0o644))

		// 4. Real .toml, .yaml, .yml, .txt files referencing scripts and datasets.
		write(t, dir, "config/pipeline.toml", "title = \"Pipeline GRPH-14\"\n\n[dataset]\npath = \"../data/input.parquet\"\n")
		write(t, dir, "workflows/etl.yaml", "name: ETL GRPH-15\nscript: ../scripts/etl.py\noutput: \"../data/sales.csv\"\n")
		write(t, dir, "workflows/deploy.yml", "service: web\nloader: ../web/loader.ts\n")
		write(t, dir, "notes/runbook.txt", "Run GRPH-16 with \"../data/raw.tsv\" and \"../secrets/credentials.json\".\n")

		// 5. Real .py, .ts, .sql scripts referencing datasets.
		write(t, dir, "scripts/etl.py", "def run_etl():\n    return \"../data/sales.csv\"\n")
		write(t, dir, "web/loader.ts", "export function loadInput() { return readFile(\"../data/input.parquet\"); }\n")
		write(t, dir, "db/load.sql", "CREATE TABLE seed_users (id INT);\nCOPY seed_users FROM '../data/seed.csv';\n")

		// 6. Real raw data files on disk (must only appear as stub KindFile nodes, never indexed as docs).
		write(t, dir, "data/sales.csv", "id,row_sentinel\n1,raw_csv_row_sentinel\n")
		write(t, dir, "data/seed.csv", "id,seed_sentinel\n1,raw_seed_row_sentinel\n")
		write(t, dir, "data/metrics.xlsx", "raw_xlsx_binary_sentinel")
		write(t, dir, "data/input.parquet", "raw_parquet_binary_sentinel")
		write(t, dir, "data/raw.tsv", "id\traw_tsv_sentinel\n")

		if _, err := exec.LookPath("git"); err == nil {
			gitRepo(t, dir)
		}
	})

	// 12 indexed docs/configs/scripts (+ .gitignore when tracked):
	// docs/spec.pdf, docs/large.pdf, docs/report.docx, notebooks/analysis.ipynb, notebooks/queries.ipynb,
	// config/pipeline.toml, workflows/etl.yaml, workflows/deploy.yml, notes/runbook.txt,
	// scripts/etl.py, web/loader.ts, db/load.sql.
	ov := waitGraph(t, w, func(r api.GraphResult) bool {
		return r.Stats != nil && r.Stats.Docs >= 12 && r.Stats.Nodes >= 25
	})
	// Raw data files (.csv/.xlsx/.parquet/.tsv = 5) and blocked files (.env, secrets/credentials.json = 2)
	// must never be counted as indexed docs (at most 12 + .gitignore = 13).
	assert.LessOrEqual(t, ov.Stats.Docs, 13, "raw data and blocked files must not be counted as indexed docs")

	// 1. Verify multi-page .pdf nodes and stub target.
	pdfRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "neighbors", Query: "docs/spec.pdf", Depth: 1})
	require.NoError(t, err)
	pdfIDs := nodeIDSet(pdfRes.Nodes)
	assert.True(t, pdfIDs["file:docs/spec.pdf"])
	assert.True(t, pdfIDs["sec:docs/spec.pdf#page-1"])
	assert.True(t, pdfIDs["sec:docs/spec.pdf#page-2"])
	assert.True(t, pdfIDs["spec:GRPH-10"])
	assert.True(t, pdfIDs["file:data/metrics.xlsx"])

	// Verify >256 KiB .pdf was indexed (not skipped by maxGraphFileBytes).
	largeRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "neighbors", Query: "docs/large.pdf", Depth: 1})
	require.NoError(t, err)
	largeIDs := nodeIDSet(largeRes.Nodes)
	assert.True(t, largeIDs["file:docs/large.pdf"])
	assert.True(t, largeIDs["spec:GRPH-13"])

	largeQueryRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "query", Query: "GRPH-13", Depth: 1})
	require.NoError(t, err)
	assert.True(t, nodeIDSet(largeQueryRes.Nodes)["file:docs/large.pdf"])

	// 2. Verify .docx hyperlink edge in QueryGraph AND content in SearchWorkspace.
	docxRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "neighbors", Query: "docs/report.docx", Depth: 1})
	require.NoError(t, err)
	docxIDs := nodeIDSet(docxRes.Nodes)
	assert.True(t, docxIDs["file:docs/report.docx"])
	assert.True(t, docxIDs["sec:docs/report.docx#sales-report"])
	assert.True(t, docxIDs["file:data/sales.csv"])
	var sawDocxLink bool
	for _, e := range docxRes.Edges {
		if e.Source == "file:docs/report.docx" && e.Target == "file:data/sales.csv" && e.Relation == string(graph.RelLinksTo) {
			sawDocxLink = true
		}
	}
	assert.True(t, sawDocxLink, "expected links_to edge from docs/report.docx to file:data/sales.csv")

	waitScanned(t, w, time.Time{})
	searchRes, err := w.Search(ctx, api.SearchQuery{
		Text:    "quarterly figures",
		Sources: []string{api.SearchDocuments},
		Limit:   10,
	})
	require.NoError(t, err)
	var sawDocxSearch bool
	for _, h := range searchRes.Hits {
		if h.Ref == "docs/report.docx" {
			sawDocxSearch = true
			assert.Equal(t, "Sales Report", h.Section)
		}
	}
	assert.True(t, sawDocxSearch, "Search should find docs/report.docx content and section")

	// 3. Verify .ipynb cells, symbols, and file: edges (Python + SQL kernels).
	nbRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "neighbors", Query: "notebooks/analysis.ipynb", Depth: 1})
	require.NoError(t, err)
	nbIDs := nodeIDSet(nbRes.Nodes)
	assert.True(t, nbIDs["file:notebooks/analysis.ipynb"])
	assert.True(t, nbIDs["sec:notebooks/analysis.ipynb#cell-0"])
	assert.True(t, nbIDs["sec:notebooks/analysis.ipynb#cell-1"])
	assert.True(t, nbIDs["spec:GRPH-12"])
	assert.True(t, nbIDs["sym:load_data"])
	assert.True(t, nbIDs["file:docs/spec.pdf"])
	assert.True(t, nbIDs["file:notebooks/plots/out.png"])
	assert.True(t, nbIDs["file:data/sales.csv"])

	sqlNbRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "neighbors", Query: "notebooks/queries.ipynb", Depth: 1})
	require.NoError(t, err)
	sqlNbIDs := nodeIDSet(sqlNbRes.Nodes)
	assert.True(t, sqlNbIDs["file:notebooks/queries.ipynb"])
	assert.True(t, sqlNbIDs["sec:notebooks/queries.ipynb#cell-0"])
	assert.True(t, sqlNbIDs["table:metrics_stage"])
	assert.True(t, sqlNbIDs["file:data/seed.csv"])

	// 4 & 5. Verify .toml, .yaml, .yml, .txt, .ts, .sql and shortest path across layers.
	tomlRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "neighbors", Query: "config/pipeline.toml", Depth: 1})
	require.NoError(t, err)
	tomlIDs := nodeIDSet(tomlRes.Nodes)
	assert.True(t, tomlIDs["sec:config/pipeline.toml#dataset"])
	assert.True(t, tomlIDs["spec:GRPH-14"])
	assert.True(t, tomlIDs["file:data/input.parquet"])

	yamlRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "neighbors", Query: "workflows/etl.yaml", Depth: 1})
	require.NoError(t, err)
	yamlIDs := nodeIDSet(yamlRes.Nodes)
	assert.True(t, yamlIDs["sec:workflows/etl.yaml#script"])
	assert.True(t, yamlIDs["spec:GRPH-15"])
	assert.True(t, yamlIDs["file:scripts/etl.py"])

	txtRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "neighbors", Query: "notes/runbook.txt", Depth: 1})
	require.NoError(t, err)
	txtIDs := nodeIDSet(txtRes.Nodes)
	assert.True(t, txtIDs["spec:GRPH-16"])
	assert.True(t, txtIDs["file:data/raw.tsv"])
	assert.False(t, txtIDs["file:secrets/credentials.json"], "blocked path must never be exposed as stub node in neighbors")

	pathRes, err := w.QueryGraph(ctx, api.GraphQuery{
		Operation: "path",
		Query:     "workflows/deploy.yml",
		Target:    "data/input.parquet",
		Depth:     4,
	})
	require.NoError(t, err)
	pathIDs := nodeIDSet(pathRes.Nodes)
	assert.True(t, pathIDs["file:workflows/deploy.yml"])
	assert.True(t, pathIDs["file:web/loader.ts"])
	assert.True(t, pathIDs["file:data/input.parquet"])

	sqlRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "neighbors", Query: "db/load.sql", Depth: 1})
	require.NoError(t, err)
	sqlIDs := nodeIDSet(sqlRes.Nodes)
	assert.True(t, sqlIDs["table:seed_users"])
	assert.True(t, sqlIDs["file:data/seed.csv"])

	// 6. Negative / safety checks: raw data rows are never indexed, blocked paths never appear as stub nodes.
	for _, forbidden := range []string{"raw_csv_row_sentinel", "raw_seed_row_sentinel", "raw_xlsx_binary_sentinel", "raw_parquet_binary_sentinel", "raw_tsv_sentinel", ".env", "secrets/credentials.json", "credentials.json", "ignored_dir"} {
		qRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "query", Query: forbidden})
		require.NoError(t, err)
		for _, n := range qRes.Nodes {
			assert.NotContains(t, n.Ref, ".env")
			assert.NotContains(t, n.Ref, "secrets/")
			assert.NotContains(t, n.Ref, "ignored_dir")
			assert.NotContains(t, n.Label, "raw_csv_row_sentinel")
		}
	}
	blockedPathRes, err := w.QueryGraph(ctx, api.GraphQuery{Operation: "path", Query: "notes/runbook.txt", Target: "secrets/credentials.json", Depth: 4})
	require.NoError(t, err)
	assert.Empty(t, blockedPathRes.Nodes, "blocked path must not be reachable via path query")
}

func nodeIDSet(nodes []api.GraphNode) map[string]bool {
	out := make(map[string]bool, len(nodes))
	for _, n := range nodes {
		out[n.ID] = true
	}
	return out
}
