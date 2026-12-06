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

package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/tiers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// TestEdgeCompress verifies TIER-07: oversized outputs of prunable tools are
// routed through the Lightweight tier on copies, cached deterministically by
// content hash across turns (preserving prompt cache prefixes), exempt tools
// and keys are never touched, and errors fail open to raw output.
func TestEdgeCompress(t *testing.T) {
	bigOutput := strings.Repeat("build step ok\n", 100) + "ERROR: foo.go:42: undefined bar\n"

	makeContents := func(toolName string, resp map[string]any) []*genai.Content {
		return []*genai.Content{
			genai.NewContentFromText("run tests", genai.RoleUser),
			{
				Role: genai.RoleUser,
				Parts: []*genai.Part{{
					FunctionResponse: &genai.FunctionResponse{
						ID:       "call-1",
						Name:     toolName,
						Response: resp,
					},
				}},
			},
		}
	}

	t.Run("compresses oversized prunable output and caches deterministically across turns", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.LLM.Provider = "openai"
		cfg.Tiers.Enabled = true
		cfg.Tiers.EdgeCompress = true
		cfg.Tiers.EdgeCompressBytes = 200

		light := &spyTierLLM{name: "gpt-5-mini", reply: "ERROR: foo.go:42: undefined bar"}
		eng := newEscalationTestEngine(t, cfg, NewMockLLM("gpt-5"),
			WithTierBuilder(func(_ context.Context, ref string) (model.LLM, error) {
				if ref == "gpt-5-mini" {
					return light, nil
				}
				return NewMockLLM(ref), nil
			}),
		)

		st := &runState{sessionID: "s1"}
		ctx := withActiveTier(context.WithValue(context.Background(), runStateKey{}, st), tiers.Mid)
		in := makeContents("run_shell_command", map[string]any{
			"output": bigOutput,
			"error":  strings.Repeat("e", 500), // exempt key: never compressed
		})

		out1 := eng.edgeCompress(ctx, in)
		assert.Equal(t, 1, light.calls)
		assert.Equal(t, tiers.Lightweight, light.lastTier)
		assert.Equal(t, "ERROR: foo.go:42: undefined bar", out1[1].Parts[0].FunctionResponse.Response["output"])
		assert.Equal(t, strings.Repeat("e", 500), out1[1].Parts[0].FunctionResponse.Response["error"], "exempt error key preserved")
		assert.Equal(t, bigOutput, in[1].Parts[0].FunctionResponse.Response["output"], "original stored event must not be mutated")

		// Second turn with same raw output hits deterministic cache with 0 LLM calls.
		out2 := eng.edgeCompress(ctx, in)
		assert.Equal(t, 1, light.calls, "deterministic cache hit avoids extra call")
		assert.Equal(t, out1[1].Parts[0].FunctionResponse.Response["output"], out2[1].Parts[0].FunctionResponse.Response["output"])
	})

	t.Run("skips exempt tools, lightweight tier, short output, and disabled config", func(t *testing.T) {
		cases := []struct {
			name      string
			toolName  string
			active    string
			enabled   bool
			compress  bool
			threshold int
			payload   string
		}{
			{"exempt read_file", "read_file", tiers.Mid, true, true, 100, bigOutput},
			{"exempt replace_in_file", "replace_in_file", tiers.Frontier, true, true, 100, bigOutput},
			{"exempt grep", "grep", tiers.Mid, true, true, 100, bigOutput},
			{"already lightweight tier", "run_shell_command", tiers.Lightweight, true, true, 100, bigOutput},
			{"below byte threshold", "run_shell_command", tiers.Mid, true, true, len(bigOutput) + 10, bigOutput},
			{"edge_compress disabled", "web_fetch", tiers.Mid, true, false, 100, bigOutput},
			{"tiering disabled", "web_fetch", tiers.Mid, false, true, 100, bigOutput},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				cfg := config.DefaultConfig()
				cfg.LLM.Provider = "openai"
				cfg.Tiers.Enabled = tc.enabled
				cfg.Tiers.EdgeCompress = tc.compress
				cfg.Tiers.EdgeCompressBytes = tc.threshold

				light := &spyTierLLM{name: "gpt-5-mini", reply: "short"}
				eng := newEscalationTestEngine(t, cfg, NewMockLLM("gpt-5"),
					WithTierBuilder(func(_ context.Context, _ string) (model.LLM, error) { return light, nil }),
				)
				st := &runState{sessionID: "s1"}
				ctx := withActiveTier(context.WithValue(context.Background(), runStateKey{}, st), tc.active)
				in := makeContents(tc.toolName, map[string]any{"output": tc.payload})

				out := eng.edgeCompress(ctx, in)
				assert.Equal(t, 0, light.calls)
				assert.Equal(t, tc.payload, out[1].Parts[0].FunctionResponse.Response["output"])
			})
		}
	})

	t.Run("fails open on lightweight builder error, model error, or non-shrinking output", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			builderErr error
			modelErr   error
			reply      string
		}{
			{"builder error", errors.New("no key"), nil, ""},
			{"model error", nil, errors.New("timeout"), ""},
			{"empty reply", nil, nil, "   "},
			{"longer than raw", nil, nil, bigOutput + " extra padding"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := config.DefaultConfig()
				cfg.LLM.Provider = "openai"
				cfg.Tiers.Enabled = true
				cfg.Tiers.EdgeCompress = true
				cfg.Tiers.EdgeCompressBytes = 200

				eng := newEscalationTestEngine(t, cfg, NewMockLLM("gpt-5"),
					WithTierBuilder(func(_ context.Context, ref string) (model.LLM, error) {
						if tc.builderErr != nil {
							return nil, tc.builderErr
						}
						return &spyTierLLM{name: ref, err: tc.modelErr, reply: tc.reply}, nil
					}),
				)
				st := &runState{sessionID: "s1"}
				ctx := withActiveTier(context.WithValue(context.Background(), runStateKey{}, st), tiers.Frontier)
				in := makeContents("web_fetch", map[string]any{"content": bigOutput})

				out := eng.edgeCompress(ctx, in)
				require.Len(t, out, 2)
				assert.Equal(t, bigOutput, out[1].Parts[0].FunctionResponse.Response["content"], "must fail open to raw text")
			})
		}
	})
}
