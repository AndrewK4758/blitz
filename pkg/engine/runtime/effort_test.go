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
	"iter"
	"strings"
	"testing"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/tiers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// TestDynamicEffortForCurve verifies the dynamic thinking effort curve across
// lightweight, mid, and frontier tiers, failures, escalation, turns, and
// prompt size, as well as opt-in and model-capability guards (Implements: TIER-12).
func TestDynamicEffortForCurve(t *testing.T) {
	on, off := true, false
	effortModel := ModelInfo{Name: "claude-opus-5", Effort: true}
	geminiEffortModel := ModelInfo{API: "gemini", Name: "gemini-3.8-flash", Effort: true}
	noEffortModel := ModelInfo{Name: "claude-haiku-4-5", Effort: false}

	reqOfTokens := func(tokens int) *model.LLMRequest {
		if tokens <= 0 {
			return &model.LLMRequest{}
		}
		return &model.LLMRequest{
			Contents: []*genai.Content{genai.NewContentFromText(strings.Repeat("a", tokens*4), genai.RoleUser)},
		}
	}

	cases := []struct {
		name      string
		info      ModelInfo
		req       *model.LLMRequest
		tier      string
		enabled   bool
		dynEffort bool
		turns     int64
		fails     int64
		escalated bool
		noState   bool
		want      string
	}{
		{"nil request", effortModel, nil, tiers.Mid, true, true, 1, 0, false, false, ""},
		{"no run state", effortModel, reqOfTokens(100), tiers.Mid, true, true, 1, 0, false, true, ""},
		{"model without effort support", noEffortModel, reqOfTokens(100), tiers.Mid, true, true, 1, 0, false, false, ""},
		{"tiering disabled", effortModel, reqOfTokens(100), tiers.Mid, false, true, 1, 0, false, false, ""},
		{"dynamic_effort disabled", effortModel, reqOfTokens(100), tiers.Mid, true, false, 1, 0, false, false, ""},
		{"invalid active tier", effortModel, reqOfTokens(100), "", true, true, 1, 0, false, false, ""},
		// Lightweight curve
		{"lightweight small clean -> minimal", effortModel, reqOfTokens(1000), tiers.Lightweight, true, true, 1, 0, false, false, "minimal"},
		{"lightweight gemini small clean -> low", geminiEffortModel, reqOfTokens(1000), tiers.Lightweight, true, true, 1, 0, false, false, "low"},
		{"lightweight large prompt -> low", effortModel, reqOfTokens(9000), tiers.Lightweight, true, true, 1, 0, false, false, "low"},
		{"lightweight with failure -> low", effortModel, reqOfTokens(500), tiers.Lightweight, true, true, 1, 1, false, false, "low"},
		// Mid curve
		{"mid initial turn -> medium", effortModel, reqOfTokens(4000), tiers.Mid, true, true, 1, 0, false, false, "medium"},
		{"mid routine continuation -> low", effortModel, reqOfTokens(4000), tiers.Mid, true, true, 2, 0, false, false, "low"},
		{"mid moderate continuation >= 32k -> medium", effortModel, reqOfTokens(40000), tiers.Mid, true, true, 3, 0, false, false, "medium"},
		{"mid large context >= 64k -> high", effortModel, reqOfTokens(65000), tiers.Mid, true, true, 3, 0, false, false, "high"},
		{"mid with failure -> high", effortModel, reqOfTokens(1000), tiers.Mid, true, true, 2, 1, false, false, "high"},
		// Frontier curve
		{"frontier clean -> high", effortModel, reqOfTokens(4000), tiers.Frontier, true, true, 1, 0, false, false, "high"},
		{"frontier with failure -> xhigh", effortModel, reqOfTokens(4000), tiers.Frontier, true, true, 2, 1, false, false, "xhigh"},
		{"frontier after escalation -> xhigh", effortModel, reqOfTokens(4000), tiers.Frontier, true, true, 2, 0, true, false, "xhigh"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := withActiveTier(context.Background(), tc.tier)
			if !tc.noState {
				en, de := &off, &off
				if tc.enabled {
					en = &on
				}
				if tc.dynEffort {
					de = &on
				}
				st := &runState{
					tiers: tiers.Settings{Enabled: en, DynamicEffort: de},
				}
				st.turns.Store(tc.turns)
				st.tierFailures.Store(tc.fails)
				st.tierEscalated.Store(tc.escalated)
				ctx = context.WithValue(ctx, runStateKey{}, st)
			}
			assert.Equal(t, tc.want, dynamicEffortFor(ctx, tc.info, tc.req))
		})
	}
}

// TestEstimateRequestTokens verifies cheap token estimation across text,
// tool calls, tool responses, nested maps/slices, and nil entries
// (Implements: TIER-12).
func TestEstimateRequestTokens(t *testing.T) {
	assert.Equal(t, 0, estimateRequestTokens(nil))
	req := &model.LLMRequest{
		Contents: []*genai.Content{
			nil,
			{
				Role: genai.RoleUser,
				Parts: []*genai.Part{
					nil,
					{Text: strings.Repeat("x", 40)},
					{FunctionCall: &genai.FunctionCall{
						Name: "run_shell_command",
						Args: map[string]any{
							"command": "bazel test //...",
							"flags":   []any{"--race", 42, nil},
						},
					}},
					{FunctionResponse: &genai.FunctionResponse{
						Name: "run_shell_command",
						Response: map[string]any{
							"output": strings.Repeat("y", 80),
							"nested": map[string]any{"k": "val"},
						},
					}},
				},
			},
		},
	}
	got := estimateRequestTokens(req)
	assert.Greater(t, got, 30)
}

// effortCaptureLLM records the ThinkingConfig and exact effortKey from ctx.
type effortCaptureLLM struct {
	name       string
	lastEffort string
	lastLevel  genai.ThinkingLevel
	lastBudget *int32
}

func (c *effortCaptureLLM) Name() string                     { return c.name }
func (c *effortCaptureLLM) Capabilities() model.Capabilities { return model.Capabilities{} }

func (c *effortCaptureLLM) GenerateContent(ctx context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	c.lastEffort = effortFrom(ctx)
	c.lastLevel = ""
	c.lastBudget = nil
	if req != nil && req.Config != nil && req.Config.ThinkingConfig != nil {
		c.lastLevel = req.Config.ThinkingConfig.ThinkingLevel
		c.lastBudget = req.Config.ThinkingConfig.ThinkingBudget
	}
	return func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{
			Content:      genai.NewContentFromText("ok", genai.RoleModel),
			ModelVersion: c.name,
			TurnComplete: true,
		}, nil)
	}
}

// TestSettingsModelDynamicEffortIntegration verifies settingsModel applies
// dynamic effort (preserving xhigh in effortKey, mapping xhigh->High in genai
// ThinkingLevel, emitting effort.dynamic span event), never overrides explicit
// /effort, [model_settings], agent frontmatter, or thinking_budget, and never
// mutates ThinkingBudget mid-conversation (Implements: TIER-12).
func TestSettingsModelDynamicEffortIntegration(t *testing.T) {
	on := true
	req := func() *model.LLMRequest {
		return &model.LLMRequest{
			Contents: []*genai.Content{genai.NewContentFromText("plan the refactor", genai.RoleUser)},
		}
	}

	t.Run("applies xhigh on escalated frontier and emits span event", func(t *testing.T) {
		exp := tracetest.NewInMemoryExporter()
		tp := trace.NewTracerProvider(trace.WithSyncer(exp))
		t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

		inner := &effortCaptureLLM{name: "claude-opus-5"}
		sm := &settingsModel{inner: inner, provider: "anthropic", configured: "anthropic"}

		st := &runState{tiers: tiers.Settings{Enabled: &on}}
		st.tierEscalated.Store(true)
		spanCtx, span := tp.Tracer("test").Start(context.Background(), "turn")
		ctx := withActiveTier(context.WithValue(spanCtx, runStateKey{}, st), tiers.Frontier)

		for _, err := range sm.GenerateContent(ctx, req(), false) {
			require.NoError(t, err)
		}
		span.End()

		assert.Equal(t, "xhigh", inner.lastEffort, "exact xhigh preserved in effortKey{}")
		assert.Equal(t, genai.ThinkingLevelHigh, inner.lastLevel, "genai level maps xhigh -> High")
		assert.Nil(t, inner.lastBudget, "must never mutate ThinkingBudget")

		spans := exp.GetSpans()
		require.NotEmpty(t, spans)
		found := false
		for _, ev := range spans[0].Events {
			if ev.Name == "effort.dynamic" {
				found = true
			}
		}
		assert.True(t, found, "expected effort.dynamic span event")
	})

	t.Run("explicit /effort, model_settings, agent frontmatter, and thinking_budget win over dynamic effort", func(t *testing.T) {
		low := "low"
		med := "medium"
		budget := 4096
		cases := []struct {
			name       string
			lookup     settingsLookup
			agentOwn   *config.ModelSettings
			wantEffort string
			wantBudget *int32
		}{
			{
				name:       "explicit model_settings or /effort wins",
				lookup:     func(string) (config.ModelSettings, bool) { return config.ModelSettings{ReasoningEffort: &low}, true },
				wantEffort: "low",
			},
			{
				name:       "explicit agent frontmatter effort wins",
				agentOwn:   &config.ModelSettings{ReasoningEffort: &med},
				wantEffort: "medium",
			},
			{
				name:       "explicit thinking_budget is preserved without dynamic effort override",
				lookup:     func(string) (config.ModelSettings, bool) { return config.ModelSettings{ThinkingBudget: &budget}, true },
				wantEffort: "",
				wantBudget: genai.Ptr[int32](4096),
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				inner := &effortCaptureLLM{name: "claude-opus-5"}
				sm := &settingsModel{inner: inner, provider: "anthropic", configured: "anthropic"}
				st := &runState{tiers: tiers.Settings{Enabled: &on}}
				st.tierEscalated.Store(true)
				ctx := withActiveTier(context.WithValue(context.Background(), runStateKey{}, st), tiers.Frontier)
				if tc.lookup != nil {
					ctx = withSettingsLookup(ctx, tc.lookup)
				}
				if tc.agentOwn != nil {
					ctx = context.WithValue(ctx, agentSettingsKey{}, *tc.agentOwn)
				}
				for _, err := range sm.GenerateContent(ctx, req(), false) {
					require.NoError(t, err)
				}
				assert.Equal(t, tc.wantEffort, inner.lastEffort)
				if tc.wantBudget == nil {
					assert.Nil(t, inner.lastBudget)
				} else {
					require.NotNil(t, inner.lastBudget)
					assert.Equal(t, *tc.wantBudget, *inner.lastBudget)
				}
			})
		}
	})
}
