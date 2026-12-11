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
	"iter"
	"sync/atomic"
	"testing"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/agents"
	"github.com/retail-cortex/blitz/pkg/engine/skills"
	"github.com/retail-cortex/blitz/pkg/engine/tiers"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

// TestDefaultTierRefs verifies the provider-aware same-provider tier map
// (Implements: TIER-04).
func TestDefaultTierRefs(t *testing.T) {
	cases := []struct {
		provider    string
		lightweight string
		mid         string
		frontier    string
	}{
		{"gemini", "gemini-3.8-flash", "gemini-4-hydrogen", "gemini-4-neon"},
		{"anthropic", "claude-haiku-4-5", "claude-sonnet-5", "claude-opus-5"},
		{"vertex-anthropic", "claude-haiku-4-5", "claude-sonnet-5", "claude-opus-5"},
		{"openai", "gpt-5-mini", "gpt-5", "gpt-5.4-pro"},
		{"antigravity", "gemini-4-hydrogen-low", "claude-sonnet-4-6", "claude-opus-4-6-thinking"},
		{"claude-acp", "claude-haiku-4-5", "claude-sonnet-5", "claude-opus-5"},
		{"bedrock", "", "", ""},
		{"azure", "", "", ""},
		{"api", "", "", ""},
		{"enterprise", "", "", ""},
		{"ollama", "", "", ""},
		{"unknown", "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.provider, func(t *testing.T) {
			l, m, f := DefaultTierRefs(tc.provider)
			assert.Equal(t, tc.lightweight, l)
			assert.Equal(t, tc.mid, m)
			assert.Equal(t, tc.frontier, f)
		})
	}
}

// TestMatchListedTier verifies gateway model matching for api/enterprise
// providers (Implements: TIER-04).
func TestMatchListedTier(t *testing.T) {
	gatewayModels := []string{
		"corp/claude-haiku-4-5",
		"corp/claude-sonnet-5",
		"corp/claude-opus-5",
	}
	openaiGateway := []string{
		"gpt-5-mini",
		"gpt-5",
		"gpt-5.4-pro",
	}
	geminiGateway := []string{
		"gemini-4-hydrogen",
		"gemini-4-neon",
		"gemini-4-carbon",
	}
	geminiFlashGateway := []string{
		"gemini-3.8-flash",
		"gemini-4-hydrogen",
		"gemini-4-neon",
	}

	cases := []struct {
		name   string
		listed []string
		tier   string
		want   string
	}{
		{"claude lightweight", gatewayModels, tiers.Lightweight, "corp/claude-haiku-4-5"},
		{"claude mid", gatewayModels, tiers.Mid, "corp/claude-sonnet-5"},
		{"claude frontier", gatewayModels, tiers.Frontier, "corp/claude-opus-5"},
		{"openai lightweight", openaiGateway, tiers.Lightweight, "gpt-5-mini"},
		{"openai mid", openaiGateway, tiers.Mid, "gpt-5"},
		{"openai frontier", openaiGateway, tiers.Frontier, "gpt-5.4-pro"},
		{"gemini lightweight", geminiGateway, tiers.Lightweight, "gemini-4-hydrogen"},
		{"gemini mid", geminiGateway, tiers.Mid, "gemini-4-neon"},
		{"gemini frontier", geminiGateway, tiers.Frontier, "gemini-4-carbon"},
		{"gemini flash lightweight", geminiFlashGateway, tiers.Lightweight, "gemini-3.8-flash"},
		{"gemini flash mid", geminiFlashGateway, tiers.Mid, "gemini-4-hydrogen"},
		{"gemini flash frontier", geminiFlashGateway, tiers.Frontier, "gemini-4-neon"},
		{"empty list", nil, tiers.Lightweight, ""},
		{"invalid tier", gatewayModels, "unknown", ""},
		{"no match", []string{"custom-v1"}, tiers.Frontier, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, MatchListedTier(tc.listed, tc.tier))
		})
	}
}

// TestResolveTierRef verifies override precedence, provider defaults,
// cross-provider refs, org policy enforcement, and graceful fallback
// (Implements: TIER-04).
func TestResolveTierRef(t *testing.T) {
	cases := []struct {
		name        string
		cfg         *config.Config
		session     tiers.Settings
		provider    string
		activeModel string
		tier        string
		listed      []string
		want        string
	}{
		{
			name:        "provider default for openai lightweight",
			cfg:         config.DefaultConfig(),
			provider:    "openai",
			activeModel: "gpt-5",
			tier:        tiers.Lightweight,
			want:        "gpt-5-mini",
		},
		{
			name: "global override wins over provider default (cross-provider)",
			cfg: func() *config.Config {
				c := config.DefaultConfig()
				c.Tiers.Frontier = "anthropic/claude-opus-5"
				return c
			}(),
			provider:    "openai",
			activeModel: "gpt-5",
			tier:        tiers.Frontier,
			want:        "anthropic/claude-opus-5",
		},
		{
			name: "session override wins over global override",
			cfg: func() *config.Config {
				c := config.DefaultConfig()
				c.Tiers.Lightweight = "gpt-5-mini"
				return c
			}(),
			session:     tiers.Settings{Lightweight: "gemini/gemini-4-hydrogen"},
			provider:    "openai",
			activeModel: "gpt-5",
			tier:        tiers.Lightweight,
			want:        "gemini/gemini-4-hydrogen",
		},
		{
			name:        "bedrock falls back to active deployment when unset",
			cfg:         config.DefaultConfig(),
			provider:    "bedrock",
			activeModel: "us.anthropic.claude-sonnet-4-5-v1:0",
			tier:        tiers.Lightweight,
			want:        "us.anthropic.claude-sonnet-4-5-v1:0",
		},
		{
			name:        "api matches from gateway listed models",
			cfg:         config.DefaultConfig(),
			provider:    "api",
			activeModel: "gw/default",
			tier:        tiers.Frontier,
			listed:      []string{"gw/gpt-5-mini", "gw/claude-opus-5"},
			want:        "gw/claude-opus-5",
		},
		{
			name:        "ollama falls back to active local model",
			cfg:         config.DefaultConfig(),
			provider:    "ollama",
			activeModel: "qwen3:32b",
			tier:        tiers.Frontier,
			want:        "qwen3:32b",
		},
		{
			name: "org policy blocks provider default and falls back to active model",
			cfg: func() *config.Config {
				c := config.DefaultConfig()
				c.Org.Policy.Models.Own = map[string]config.OwnProvider{
					"anthropic": {Allowed: true, Models: []string{"claude-sonnet-*"}},
				}
				return c
			}(),
			provider:    "anthropic",
			activeModel: "claude-sonnet-5",
			tier:        tiers.Frontier,
			want:        "claude-sonnet-5",
		},
		{
			name: "enterprise blocks non-local own provider override and falls back to listed enterprise model",
			cfg: func() *config.Config {
				c := config.DefaultConfig()
				c.Enterprise.URL = "https://blitz.corp.example"
				return c
			}(),
			session:     tiers.Settings{Frontier: "openai/gpt-5.4-pro"},
			provider:    "enterprise",
			activeModel: "corp-default",
			tier:        tiers.Frontier,
			listed:      []string{"corp-claude-opus-5"},
			want:        "corp-claude-opus-5",
		},
		{
			name:        "unknown tier returns active model",
			cfg:         config.DefaultConfig(),
			provider:    "openai",
			activeModel: "gpt-5",
			tier:        "unknown",
			want:        "gpt-5",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveTierRef(tc.cfg, tc.session, tc.provider, tc.activeModel, tc.tier, tc.listed)
			assert.Equal(t, tc.want, got)
		})
	}
}

// recordingLLM wraps a name and records the active tier seen in ctx when
// GenerateContent is called.
type recordingLLM struct {
	name     string
	seenTier *string
	calls    *atomic.Int32
}

func (r *recordingLLM) Name() string                     { return r.name }
func (r *recordingLLM) Capabilities() model.Capabilities { return model.Capabilities{} }

func (r *recordingLLM) GenerateContent(ctx context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	if r.calls != nil {
		r.calls.Add(1)
	}
	if r.seenTier != nil {
		*r.seenTier = activeTierFrom(ctx)
	}
	return func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{
			Content:      genai.NewContentFromText("from:"+r.name, genai.RoleModel),
			ModelVersion: r.name,
			TurnComplete: true,
		}, nil)
	}
}

// TestEngineTierRoutingAndPrecedence verifies TIER-01, TIER-03, TIER-04, and
// TIER-09 end-to-end through Engine.InvokeSubagent: opt-in gating, role
// routing, invoke_agent tier hint, [agent_models] pin precedence, lazy pool
// caching + SetModel invalidation, fail-open on builder error, and active tier
// context tagging.
func TestEngineTierRoutingAndPrecedence(t *testing.T) {
	newTestEngine := func(t *testing.T, cfg *config.Config, base model.LLM, opts ...Option) *Engine {
		t.Helper()
		agentReg, err := agents.NewRegistry()
		require.NoError(t, err)
		skillProv, err := skills.NewProvider()
		require.NoError(t, err)
		toolReg, err := tools.NewRegistry(cfg, agentReg, skillProv)
		require.NoError(t, err)
		eng, err := NewEngine(context.Background(), cfg, agentReg, skillProv, toolReg, base, opts...)
		require.NoError(t, err)
		return eng
	}

	t.Run("inert when tiering is disabled", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.LLM.Provider = "openai"
		cfg.Tiers.Enabled = false

		var seenTier string
		var builderCalls atomic.Int32
		base := &recordingLLM{name: "gpt-5", seenTier: &seenTier}
		eng := newTestEngine(t, cfg, base, WithTierBuilder(func(_ context.Context, ref string) (model.LLM, error) {
			builderCalls.Add(1)
			return &recordingLLM{name: ref}, nil
		}))

		ctx := tools.WithInvokeTier(context.Background(), tiers.Frontier)
		out, err := eng.InvokeSubagent(ctx, "web-retriever", "fetch docs")
		require.NoError(t, err)
		assert.Equal(t, "from:gpt-5", out)
		assert.Equal(t, int32(0), builderCalls.Load(), "tierBuilder not called when disabled")
		assert.Empty(t, seenTier, "no active tier tagged when disabled")
	})

	t.Run("routes by frontmatter tier, invoke_agent hint, and pin precedence", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.LLM.Provider = "openai"
		cfg.Tiers.Enabled = true

		var lastTier string
		var builderCalls atomic.Int32
		base := &recordingLLM{name: "gpt-5", seenTier: &lastTier}
		pinned := &recordingLLM{name: "pinned-model", seenTier: &lastTier}

		eng := newTestEngine(t, cfg, base,
			WithAgentModel("qa", pinned),
			WithTierBuilder(func(_ context.Context, ref string) (model.LLM, error) {
				builderCalls.Add(1)
				return &recordingLLM{name: ref, seenTier: &lastTier}, nil
			}),
		)

		// 1. web-retriever has frontmatter tier: lightweight -> gpt-5-mini.
		out, err := eng.InvokeSubagent(context.Background(), "web-retriever", "crawl")
		require.NoError(t, err)
		assert.Equal(t, "from:gpt-5-mini", out)
		assert.Equal(t, tiers.Lightweight, lastTier)
		assert.Equal(t, int32(1), builderCalls.Load())

		// Second call reuses lazy cache without rebuilding.
		out, err = eng.InvokeSubagent(context.Background(), "agent-creator", "scaffold")
		require.NoError(t, err)
		assert.Equal(t, "from:gpt-5-mini", out)
		assert.Equal(t, int32(1), builderCalls.Load(), "lazy cache hit")

		// 2. planning-agent has frontmatter tier: frontier -> gpt-5.4-pro.
		out, err = eng.InvokeSubagent(context.Background(), "planning-agent", "plan")
		require.NoError(t, err)
		assert.Equal(t, "from:gpt-5.4-pro", out)
		assert.Equal(t, tiers.Frontier, lastTier)

		// 3. Explicit invoke_agent tier hint overrides frontmatter tier (TIER-03).
		hintCtx := tools.WithInvokeTier(context.Background(), tiers.Frontier)
		out, err = eng.InvokeSubagent(hintCtx, "web-retriever", "hard research")
		require.NoError(t, err)
		assert.Equal(t, "from:gpt-5.4-pro", out)
		assert.Equal(t, tiers.Frontier, lastTier)

		// 4. [agent_models] pin beats both invoke_agent tier hint and frontmatter (TIER-03).
		out, err = eng.InvokeSubagent(hintCtx, "qa", "write tests")
		require.NoError(t, err)
		assert.Equal(t, "from:pinned-model", out)
		assert.Empty(t, lastTier)

		// 5. WithConversationModel still allows tier routing for unpinned sub-agents.
		convLLM := &settingsModel{inner: &recordingLLM{name: "claude-sonnet-5"}, provider: "anthropic", configured: "anthropic"}
		convCtx := context.WithValue(context.Background(), runStateKey{}, &runState{
			sessionID:         "sess-conv",
			conversationModel: convLLM,
		})
		out, err = eng.InvokeSubagent(convCtx, "web-retriever", "fetch")
		require.NoError(t, err)
		assert.Equal(t, "from:anthropic/claude-haiku-4-5", out)
		assert.Equal(t, tiers.Lightweight, lastTier)

		// 6. WithModel run override wins over tiering.
		runOverride := &recordingLLM{name: "worker-fixed", seenTier: &lastTier}
		runCtx := context.WithValue(context.Background(), runStateKey{}, &runState{
			sessionID: "sess-worker",
			model:     runOverride,
		})
		out, err = eng.InvokeSubagent(runCtx, "web-retriever", "fetch")
		require.NoError(t, err)
		assert.Equal(t, "from:worker-fixed", out)

		// 7. Session override disabling tiering turns it off even when global is on (TIER-01).
		off := false
		offCtx := context.WithValue(context.Background(), runStateKey{}, &runState{
			sessionID: "sess-off",
			tiers:     tiers.Settings{Enabled: &off},
		})
		out, err = eng.InvokeSubagent(offCtx, "web-retriever", "fetch")
		require.NoError(t, err)
		assert.Equal(t, "from:gpt-5", out)
		assert.Empty(t, lastTier)

		// 8. SetModel clears lazy tier cache.
		prevCalls := builderCalls.Load()
		require.NoError(t, eng.SetModel(context.Background(), &recordingLLM{name: "gpt-5"}))
		out, err = eng.InvokeSubagent(context.Background(), "web-retriever", "crawl again")
		require.NoError(t, err)
		assert.Equal(t, "from:gpt-5-mini", out)
		assert.Equal(t, prevCalls+1, builderCalls.Load(), "SetModel cleared lazy tier cache")
	})

	t.Run("fails open to active model when tierBuilder errors", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.LLM.Provider = "openai"
		cfg.Tiers.Enabled = true

		var lastTier string
		base := &recordingLLM{name: "gpt-5", seenTier: &lastTier}
		eng := newTestEngine(t, cfg, base, WithTierBuilder(func(_ context.Context, _ string) (model.LLM, error) {
			return nil, errors.New("missing key")
		}))

		out, err := eng.InvokeSubagent(context.Background(), "web-retriever", "crawl")
		require.NoError(t, err)
		assert.Equal(t, "from:gpt-5", out)
		assert.Equal(t, tiers.Lightweight, lastTier)
	})

	t.Run("runState.child propagates tier settings", func(t *testing.T) {
		on := true
		parent := &runState{
			sessionID: "sess-1",
			tiers:     tiers.Settings{Enabled: &on, Frontier: "claude-opus-5"},
		}
		child := parent.child(10)
		assert.True(t, child.tiers.IsEnabled())
		assert.Equal(t, "claude-opus-5", child.tiers.Frontier)
		// Mutating child pointer does not affect parent.
		*child.tiers.Enabled = false
		assert.True(t, parent.tiers.IsEnabled())
	})
}

// TestWithListedModelsAndTierOverride verifies TIER-04 and TIER-11: cached
// gateway listed models feed ResolveTierRef in modelForAgent and
// resolveTierLLM, and WithTierOverride routes unpinned root turns (/plan ->
// Frontier, CarryOutPrompt -> Mid) while respecting pins, WithModel, and
// fail-open behavior.
func TestWithListedModelsAndTierOverride(t *testing.T) {
	newEng := func(t *testing.T, cfg *config.Config, base model.LLM, opts ...Option) *Engine {
		t.Helper()
		agentReg, err := agents.NewRegistry()
		require.NoError(t, err)
		skillProv, err := skills.NewProvider()
		require.NoError(t, err)
		toolReg, err := tools.NewRegistry(cfg, agentReg, skillProv)
		require.NoError(t, err)
		eng, err := NewEngine(context.Background(), cfg, agentReg, skillProv, toolReg, base, opts...)
		require.NoError(t, err)
		return eng
	}

	t.Run("WithListedModels matches gateway api models for sub-agents and resolveTierLLM", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.LLM.Provider = "api"
		cfg.Tiers.Enabled = true

		var lastTier string
		base := &recordingLLM{name: "gw/default", seenTier: &lastTier}
		eng := newEng(t, cfg, base,
			WithListedModels(func() []string {
				return []string{"gw/claude-haiku-4-5", "gw/claude-sonnet-5", "gw/claude-opus-5"}
			}),
			WithTierBuilder(func(_ context.Context, ref string) (model.LLM, error) {
				return &recordingLLM{name: ref, seenTier: &lastTier}, nil
			}),
		)

		out, err := eng.InvokeSubagent(context.Background(), "web-retriever", "fetch")
		require.NoError(t, err)
		assert.Equal(t, "from:gw/claude-haiku-4-5", out)
		assert.Equal(t, tiers.Lightweight, lastTier)

		llm, err := eng.resolveTierLLM(context.Background(), eng.resolvedTiers(nil), tiers.Frontier)
		require.NoError(t, err)
		assert.Equal(t, "gw/claude-opus-5", llm.Name())
	})

	t.Run("WithTierOverride routes /plan to Frontier and CarryOut to Mid, respecting pins and WithModel", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.LLM.Provider = "openai"
		cfg.Tiers.Enabled = true

		var lastModel, lastTier string
		makeRec := func(name string) model.LLM {
			return &recordingLLM{
				name:     name,
				seenTier: &lastTier,
			}
		}
		base := makeRec("gpt-5")
		eng := newEng(t, cfg, base,
			WithTierBuilder(func(_ context.Context, ref string) (model.LLM, error) {
				lastModel = ref
				return makeRec(ref), nil
			}),
		)

		// /plan override -> Frontier (gpt-5.4-pro).
		var replies []string
		err := eng.Execute(context.Background(), "s-plan", "plan this", func(ev *session.Event) error {
			if ev != nil && ev.Content != nil && len(ev.Content.Parts) > 0 && ev.Author != "user" {
				replies = append(replies, ev.Content.Parts[0].Text)
			}
			return nil
		}, WithTierOverride(tiers.Frontier))
		require.NoError(t, err)
		assert.Equal(t, "gpt-5.4-pro", lastModel)
		assert.Equal(t, tiers.Frontier, lastTier)
		assert.Contains(t, replies, "from:gpt-5.4-pro")

		// CarryOut override -> Mid (gpt-5, reuses engine runner cleanly).
		replies = nil
		err = eng.Execute(context.Background(), "s-carry", "carry out", func(ev *session.Event) error {
			if ev != nil && ev.Content != nil && len(ev.Content.Parts) > 0 && ev.Author != "user" {
				replies = append(replies, ev.Content.Parts[0].Text)
			}
			return nil
		}, WithTierOverride(tiers.Mid))
		require.NoError(t, err)
		assert.Equal(t, tiers.Mid, lastTier)
		assert.Contains(t, replies, "from:gpt-5")

		// WithModel explicit override wins over WithTierOverride.
		replies = nil
		explicit := makeRec("explicit-model")
		err = eng.Execute(context.Background(), "s-explicit", "plan", func(ev *session.Event) error {
			if ev != nil && ev.Content != nil && len(ev.Content.Parts) > 0 && ev.Author != "user" {
				replies = append(replies, ev.Content.Parts[0].Text)
			}
			return nil
		}, WithModel(explicit), WithTierOverride(tiers.Frontier))
		require.NoError(t, err)
		assert.Contains(t, replies, "from:explicit-model")

		// Explicit [agent_models] pin wins over WithTierOverride.
		require.NoError(t, eng.PinModel(context.Background(), "blitz", makeRec("pinned-blitz")))
		replies = nil
		err = eng.Execute(context.Background(), "s-pinned", "plan", func(ev *session.Event) error {
			if ev != nil && ev.Content != nil && len(ev.Content.Parts) > 0 && ev.Author != "user" {
				replies = append(replies, ev.Content.Parts[0].Text)
			}
			return nil
		}, WithTierOverride(tiers.Frontier))
		require.NoError(t, err)
		assert.Contains(t, replies, "from:pinned-blitz")
	})

	t.Run("unpinned root turn routes to root agent tier when different from base", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.LLM.Provider = "gemini"
		cfg.Tiers.Enabled = true

		var lastModel, lastTier string
		makeRec := func(name string) model.LLM {
			return &recordingLLM{
				name:     name,
				seenTier: &lastTier,
			}
		}
		base := makeRec("gemini-3.8-flash")
		eng := newEng(t, cfg, base,
			WithTierBuilder(func(_ context.Context, ref string) (model.LLM, error) {
				lastModel = ref
				return makeRec(ref), nil
			}),
		)

		var replies []string
		err := eng.Execute(context.Background(), "s-root-mid", "hello", func(ev *session.Event) error {
			if ev != nil && ev.Content != nil && len(ev.Content.Parts) > 0 && ev.Author != "user" {
				replies = append(replies, ev.Content.Parts[0].Text)
			}
			return nil
		})
		require.NoError(t, err)
		assert.Equal(t, "gemini-4-hydrogen", lastModel)
		assert.Equal(t, tiers.Mid, lastTier)
		assert.Contains(t, replies, "from:gemini-4-hydrogen")
	})

	t.Run("WithTierOverride fails open when tier model builder errors", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.LLM.Provider = "openai"
		cfg.Tiers.Enabled = true

		var lastTier string
		base := &recordingLLM{name: "gpt-5", seenTier: &lastTier}
		eng := newEng(t, cfg, base,
			WithTierBuilder(func(_ context.Context, _ string) (model.LLM, error) {
				return nil, errors.New("gateway down")
			}),
		)
		var reply string
		err := eng.Execute(context.Background(), "s-failopen", "plan", func(ev *session.Event) error {
			if ev != nil && ev.Content != nil && len(ev.Content.Parts) > 0 && ev.Author != "user" {
				reply = ev.Content.Parts[0].Text
			}
			return nil
		}, WithTierOverride(tiers.Frontier))
		require.NoError(t, err)
		assert.Equal(t, "from:gpt-5", reply)
		assert.Equal(t, tiers.Frontier, lastTier)
	})

	t.Run("conversation model on different provider qualifies bare tier refs", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.LLM.Provider = "openai"
		cfg.Tiers.Enabled = true

		var builtRefs []string
		var lastTier string
		base := &settingsModel{inner: &recordingLLM{name: "gpt-4o", seenTier: &lastTier}, provider: "openai", configured: "openai"}
		convGemini := &settingsModel{inner: &recordingLLM{name: "gemini-4-neon", seenTier: &lastTier}, provider: "gemini", configured: "gemini"}

		eng := newEng(t, cfg, base,
			WithTierBuilder(func(_ context.Context, ref string) (model.LLM, error) {
				builtRefs = append(builtRefs, ref)
				return &recordingLLM{name: ref, seenTier: &lastTier}, nil
			}),
		)

		st := &runState{sessionID: "s-conv", conversationModel: convGemini}
		ctx := context.WithValue(context.Background(), runStateKey{}, st)

		// Lightweight on Gemini conversation must pass "gemini/gemini-3.8-flash", not bare "gemini-3.8-flash".
		out, err := eng.InvokeSubagent(ctx, "web-retriever", "fetch")
		require.NoError(t, err)
		assert.Equal(t, "from:gemini/gemini-3.8-flash", out)
		assert.Equal(t, tiers.Lightweight, lastTier)

		// Frontier resolves to the active conversation model ("gemini-4-neon") without rebuilding.
		llm, err := eng.resolveTierLLM(ctx, eng.resolvedTiers(st), tiers.Frontier)
		require.NoError(t, err)
		assert.Equal(t, "gemini-4-neon", llm.Name())

		// Mid via resolveTierLLM must qualify as "gemini/gemini-4-hydrogen".
		mid, err := eng.resolveTierLLM(ctx, eng.resolvedTiers(st), tiers.Mid)
		require.NoError(t, err)
		assert.Equal(t, "gemini/gemini-4-hydrogen", mid.Name())

		assert.Equal(t, []string{"gemini/gemini-3.8-flash", "gemini/gemini-4-hydrogen"}, builtRefs)
		assert.Equal(t, "anthropic/claude-haiku-4-5", qualifyTierRef("gemini", "openai", "anthropic/claude-haiku-4-5"))
		assert.Equal(t, "", qualifyTierRef("gemini", "openai", ""))
	})
}
