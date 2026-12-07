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

package tools

import (
	"context"
	"errors"
	"testing"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGraphWorkspaceTool(t *testing.T) {
	t.Run("disabled without grapher", func(t *testing.T) {
		r := &Registry{}
		out := runTool(t, toolOf(t)(NewGraphWorkspaceTool(r)), map[string]any{"operation": "overview"})
		assert.Equal(t, api.ErrGraphDisabled.Error(), out["error"])
	})

	t.Run("forwards query and maps result", func(t *testing.T) {
		r := &Registry{}
		var gotQuery api.GraphQuery
		r.SetGrapher(func(_ context.Context, q api.GraphQuery) (api.GraphResult, error) {
			gotQuery = q
			return api.GraphResult{
				Operation: "query",
				Summary:   "Found 1 node",
				Text:      "Graph: 1 node",
				Nodes: []api.GraphNode{
					{ID: "n1", Label: "Open", Kind: "func", Source: "code", Ref: "pkg/a.go", Line: 10, EndLine: 20, Lines: "10-20", Community: 1, Degree: 3},
				},
				Edges: []api.GraphEdge{
					{Source: "n1", Target: "n2", Relation: "calls", Confidence: "EXTRACTED", Weight: 1.0},
				},
				Hubs:        []api.GraphHub{{ID: "n1", Label: "Open", Degree: 3}},
				Bridges:     []api.GraphBridge{{ID: "n1", Label: "Open", Score: 0.5}},
				Surprises:   []api.GraphSurprise{{Source: "n1", Target: "n2", Why: "cross-community", Score: 0.9}},
				Communities: []api.GraphCommunity{{ID: 1, Label: "core", Cohesion: 0.8, Size: 2, TopNodes: []string{"Open"}}},
				Stats:       &api.GraphStats{Nodes: 2, Edges: 1, Communities: 1, Docs: 1, ExtractedEdges: 1},
				Truncated:   true,
			}, nil
		})
		out := runTool(t, toolOf(t)(NewGraphWorkspaceTool(r)), map[string]any{
			"operation":    "query",
			"query":        "Open",
			"target":       "Close",
			"relation":     "calls",
			"mode":         "dfs",
			"depth":        3,
			"community_id": 1,
			"token_budget": 1500,
		})
		assert.Empty(t, errOf(out))
		assert.Equal(t, api.GraphQuery{
			Operation:   "query",
			Query:       "Open",
			Target:      "Close",
			Relation:    "calls",
			Mode:        "dfs",
			Depth:       3,
			CommunityID: 1,
			TokenBudget: 1500,
		}, gotQuery)
		assert.Equal(t, "query", out["operation"])
		assert.Equal(t, "Found 1 node", out["summary"])
		assert.Equal(t, "Graph: 1 node", out["text"])
		assert.Equal(t, true, out["truncated"])
		nodes, ok := out["nodes"].([]any)
		require.True(t, ok)
		require.Len(t, nodes, 1)
		edges, ok := out["edges"].([]any)
		require.True(t, ok)
		require.Len(t, edges, 1)
	})

	t.Run("grapher error returned in output", func(t *testing.T) {
		r := &Registry{}
		r.SetGrapher(func(context.Context, api.GraphQuery) (api.GraphResult, error) {
			return api.GraphResult{}, errors.New("boom")
		})
		out := runTool(t, toolOf(t)(NewGraphWorkspaceTool(r)), map[string]any{"operation": "overview"})
		assert.Equal(t, "boom", out["error"])
	})
}
