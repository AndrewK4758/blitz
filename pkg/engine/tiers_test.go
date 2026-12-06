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
	"context"
	"testing"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/retail-cortex/blitz/pkg/engine/session"
	"github.com/retail-cortex/blitz/pkg/engine/tiers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
)

// TestSuggestionsModelRefTiers verifies suggestions and summaries route to the
// lightweight tier when [tiers].enabled is true and no explicit suggestions
// model is configured (Implements: TIER-04).
func TestSuggestionsModelRefTiers(t *testing.T) {
	cases := []struct {
		name string
		cfg  func() *config.Config
		want string
	}{
		{
			name: "nil config",
			cfg:  func() *config.Config { return nil },
			want: "",
		},
		{
			name: "tiering disabled returns empty (active model)",
			cfg: func() *config.Config {
				c := config.DefaultConfig()
				c.LLM.Provider = "openai"
				c.Tiers.Enabled = false
				return c
			},
			want: "",
		},
		{
			name: "tiering enabled resolves provider lightweight tier",
			cfg: func() *config.Config {
				c := config.DefaultConfig()
				c.LLM.Provider = "anthropic"
				c.LLM.Anthropic.Model = "claude-opus-5"
				c.Tiers.Enabled = true
				return c
			},
			want: "claude-haiku-4-5",
		},
		{
			name: "tiering enabled uses explicit tiers.lightweight override",
			cfg: func() *config.Config {
				c := config.DefaultConfig()
				c.LLM.Provider = "openai"
				c.Tiers.Enabled = true
				c.Tiers.Lightweight = "gemini/gemini-4-hydrogen"
				return c
			},
			want: "gemini/gemini-4-hydrogen",
		},
		{
			name: "explicit suggestions.model wins over tiering",
			cfg: func() *config.Config {
				c := config.DefaultConfig()
				c.LLM.Provider = "openai"
				c.Tiers.Enabled = true
				c.Suggestions.Model = "custom-small"
				return c
			},
			want: "custom-small",
		},
		{
			name: "explicit permissions.auto.model wins over tiering",
			cfg: func() *config.Config {
				c := config.DefaultConfig()
				c.LLM.Provider = "openai"
				c.Tiers.Enabled = true
				c.Permissions.Auto.Model = "custom-reviewer"
				return c
			},
			want: "custom-reviewer",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.cfg()
			assert.Equal(t, tc.want, suggestionsModelRef(cfg))
			if cfg != nil {
				var gotRef string
				_, err := suggestionsLLM(context.Background(), cfg, func(_ context.Context, _ *config.Config, name string) (model.LLM, error) {
					gotRef = name
					return runtime.NewMockLLM(name), nil
				})
				require.NoError(t, err)
				assert.Equal(t, tc.want, gotRef)
			}
		})
	}
}

// TestSessionTiersOption verifies sessionTiers overlays stored session settings
// onto global [tiers] config (Implements: TIER-01).
func TestSessionTiersOption(t *testing.T) {
	st, err := session.NewStorage(t.TempDir())
	require.NoError(t, err)
	rec, err := st.CreateSession("sess-tiers", "T", "blitz")
	require.NoError(t, err)
	require.NoError(t, st.AddMessage("user", "hello"))

	on := true
	require.NoError(t, st.SetTiers(rec.ID, tiers.Settings{Enabled: &on, Lightweight: "gpt-5-mini"}))

	cfg := config.DefaultConfig()
	opts := sessionTiers(cfg, st, rec.ID)
	require.Len(t, opts, 1)

	// Missing session still yields resolved global config without error.
	optsMissing := sessionTiers(cfg, st, "does-not-exist")
	require.Len(t, optsMissing, 1)
}

// TestSessionTiers verifies Workspace.SessionTiers and SetSessionTiers
// persistence, resolution against global [tiers], and input validation
// (Implements: TIER-01, TIER-10).
func TestSessionTiers(t *testing.T) {
	w, _ := openTestWith(t, func(cfg *config.Config) {
		cfg.Tiers.Lightweight = "gpt-5-mini"
	})
	ctx := context.Background()
	sess, err := w.NewSession()
	require.NoError(t, err)

	got, err := w.SessionTiers(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, api.TierSettings{
		Enabled:               false,
		Lightweight:           "gpt-5-mini",
		Escalate:              true,
		EscalateAfterFailures: 2,
		EscalateBudgetPct:     60,
		EdgeCompress:          false,
		EdgeCompressBytes:     16384,
		VerifyDiff:            false,
		DynamicEffort:         true,
	}, got)

	updated, err := w.SetSessionTiers(ctx, sess.ID, api.TierSettings{
		Enabled:               true,
		Lightweight:           "anthropic/claude-haiku-4-5",
		Mid:                   "anthropic/claude-sonnet-5",
		Frontier:              "anthropic/claude-opus-5",
		Escalate:              true,
		EscalateAfterFailures: 3,
		EscalateBudgetPct:     75,
		EdgeCompress:          true,
		EdgeCompressBytes:     8192,
		VerifyDiff:            true,
		DynamicEffort:         false,
	})
	require.NoError(t, err)
	assert.True(t, updated.Enabled)
	assert.Equal(t, "anthropic/claude-haiku-4-5", updated.Lightweight)
	assert.Equal(t, "anthropic/claude-sonnet-5", updated.Mid)
	assert.Equal(t, "anthropic/claude-opus-5", updated.Frontier)
	assert.Equal(t, 3, updated.EscalateAfterFailures)
	assert.Equal(t, 75, updated.EscalateBudgetPct)
	assert.True(t, updated.EdgeCompress)
	assert.Equal(t, 8192, updated.EdgeCompressBytes)
	assert.True(t, updated.VerifyDiff)
	assert.False(t, updated.DynamicEffort)

	reloaded, err := w.SessionTiers(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, updated, reloaded)

	// Validation errors -> InvalidSettingError.
	var invalid *api.InvalidSettingError
	for _, bad := range []api.TierSettings{
		{EscalateAfterFailures: -1},
		{EscalateBudgetPct: -1},
		{EscalateBudgetPct: 101},
		{EdgeCompressBytes: -10},
		{Lightweight: "bad model"},
		{Mid: "openai/"},
		{Frontier: "/bad"},
	} {
		_, err = w.SetSessionTiers(ctx, sess.ID, bad)
		assert.ErrorAs(t, err, &invalid, "expected InvalidSettingError for %+v", bad)
	}

	_, err = w.SetSessionTiers(ctx, "../bad", api.TierSettings{})
	assert.ErrorIs(t, err, api.ErrSessionNotFound)
	_, err = w.SessionTiers(ctx, "session-20200101-000000-00000000")
	assert.ErrorIs(t, err, api.ErrSessionNotFound)
}

// TestWorkspaceGatewayListedModelsCache verifies that Workspace caches
// api/enterprise listed model IDs synchronously from config and refreshes
// them via ListModels / ReloadProviders for ResolveTierRef (Implements: TIER-04, TIER-11).
func TestWorkspaceGatewayListedModelsCache(t *testing.T) {
	savedList := listModels
	t.Cleanup(func() { listModels = savedList })
	listModels = func(context.Context, *config.Config, ...string) []runtime.ProviderModels {
		return []runtime.ProviderModels{
			{
				Provider: "api",
				Models: []runtime.ListedModel{
					{ID: "gw/claude-haiku-4-5"},
					{ID: "gw/claude-sonnet-5"},
					{ID: "gw/claude-opus-5"},
				},
			},
		}
	}

	w, _ := openTestWith(t, func(cfg *config.Config) {
		cfg.LLM.Provider = "api"
		cfg.LLM.API = config.APIConfig{
			BaseURL:    "https://gw.example",
			Model:      "gw/claude-sonnet-5",
			Models:     []string{"gw/claude-haiku-4-5", "gw/claude-sonnet-5"},
			ModelsPath: config.NoModelsList,
			Headers:    map[string]string{"Authorization": "Bearer test"},
		}
	})
	assert.Equal(t, []string{"gw/claude-haiku-4-5", "gw/claude-sonnet-5"}, w.listedModelIDs())

	// ListModels updates the cached gateway model IDs for api/enterprise.
	cfg2 := w.settings()
	cfg2.LLM.API.ModelsPath = ""
	cfg2.LLM.API.Models = nil
	w.setSettings(func(c *config.Config) { c.LLM.API = cfg2.LLM.API })
	_, err := w.ListModels(context.Background(), true)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"gw/claude-haiku-4-5", "gw/claude-sonnet-5", "gw/claude-opus-5"}, w.listedModelIDs())

	// Refresh asynchronously via ReloadProviders when api gateway lists models.
	require.NoError(t, w.ReloadProviders(context.Background(), w.settings()))
	assert.Eventually(t, func() bool {
		return len(w.listedModelIDs()) == 3
	}, 2e9, 1e7)

	// Switching away from api/enterprise clears the cached gateway model list.
	nonAPI := w.settings()
	nonAPI.LLM.Provider = "openai"
	require.NoError(t, w.ReloadProviders(context.Background(), nonAPI))
	assert.Empty(t, w.listedModelIDs())
}
