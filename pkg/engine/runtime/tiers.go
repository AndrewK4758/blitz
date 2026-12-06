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
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/agents"
	"github.com/retail-cortex/blitz/pkg/engine/tiers"
	"google.golang.org/adk/v2/model"
)

type activeTierKey struct{}

// withActiveTier tags ctx with the resolved model tier for cache-key isolation
// and observability (Implements: TIER-09).
func withActiveTier(ctx context.Context, tier string) context.Context {
	if tier == "" {
		return ctx
	}
	return context.WithValue(ctx, activeTierKey{}, tier)
}

// activeTierFrom returns the active model tier attached to ctx, or "".
func activeTierFrom(ctx context.Context) string {
	t, _ := ctx.Value(activeTierKey{}).(string)
	return t
}

// DefaultTierRefs returns the same-provider default model references for
// lightweight, mid, and frontier tiers. Providers with deployment-specific or
// local model names (bedrock, azure, api, enterprise, ollama) return empty
// strings so resolution falls back to explicit overrides, listed-model
// matching, or the active model (Implements: TIER-04).
func DefaultTierRefs(provider string) (lightweight, mid, frontier string) {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "gemini":
		return "gemini-3.8-flash", "gemini-4-hydrogen", "gemini-4-neon"
	case "anthropic", "vertex-anthropic":
		return "claude-haiku-4-5", "claude-sonnet-5", "claude-opus-5"
	case "openai":
		return "gpt-5-mini", "gpt-5", "gpt-5.4-pro"
	case "antigravity":
		return "gemini-4-hydrogen-low", "claude-sonnet-4-6", "claude-opus-4-6-thinking"
	case "claude-acp":
		return "claude-haiku-4-5", "claude-sonnet-5", "claude-opus-5"
	default:
		return "", "", ""
	}
}

// defaultTierRefFor returns the single provider default for tier.
func defaultTierRefFor(provider, tier string) string {
	l, m, f := DefaultTierRefs(provider)
	switch tier {
	case tiers.Lightweight:
		return l
	case tiers.Mid:
		return m
	case tiers.Frontier:
		return f
	default:
		return ""
	}
}

// modelTokens splits a model ID on common delimiters (-, _, /, :, ., space)
// into lowercase tokens so substring collisions like "gemini" vs "mini" cannot
// happen.
func modelTokens(id string) []string {
	return strings.FieldsFunc(strings.ToLower(strings.TrimSpace(id)), func(r rune) bool {
		return r == '-' || r == '_' || r == '/' || r == ':' || r == '.' || r == ' '
	})
}

func hasToken(tokens []string, want string) bool {
	for _, t := range tokens {
		if t == want {
			return true
		}
	}
	return false
}

// MatchListedTier selects a model ID from a gateway's listed models (such as
// api or enterprise) matching the requested complexity tier, or "" when none
// match (Implements: TIER-04).
func MatchListedTier(listed []string, tier string) string {
	tier = strings.ToLower(strings.TrimSpace(tier))
	if len(listed) == 0 || !tiers.ValidTier(tier) {
		return ""
	}
	var patterns []string
	switch tier {
	case tiers.Lightweight:
		patterns = []string{"haiku", "mini", "flash", "nano", "lite", "hydrogen"}
	case tiers.Mid:
		patterns = []string{"sonnet", "hydrogen", "neon", "standard"}
	case tiers.Frontier:
		patterns = []string{"opus", "carbon", "pro", "thinking", "ultra", "neon"}
	}
	for _, pat := range patterns {
		for _, id := range listed {
			trimmed := strings.TrimSpace(id)
			if trimmed == "" {
				continue
			}
			toks := modelTokens(trimmed)
			if !hasToken(toks, pat) {
				continue
			}
			if tier == tiers.Mid && pat == "hydrogen" && MatchListedTier(listed, tiers.Lightweight) == trimmed {
				continue
			}
			if tier == tiers.Frontier && (hasToken(toks, "mini") || hasToken(toks, "lite") || hasToken(toks, "nano")) {
				continue
			}
			return trimmed
		}
	}
	// Secondary fallback for mid-tier OpenAI-style base models (e.g. gpt-5 / gpt-4o without mini/nano/pro).
	if tier == tiers.Mid {
		for _, id := range listed {
			trimmed := strings.TrimSpace(id)
			low := strings.ToLower(trimmed)
			toks := modelTokens(trimmed)
			if (strings.Contains(low, "gpt-5") || strings.Contains(low, "gpt-4o")) &&
				!hasToken(toks, "mini") && !hasToken(toks, "nano") && !hasToken(toks, "pro") {
				return trimmed
			}
		}
	}
	return ""
}

// ResolveTierRef resolves the model reference to use for tier given global
// config, per-session overrides, active provider/model, and optional gateway
// model list. Resolution order:
//  1. Explicit per-session override in s (if org policy allows)
//  2. Explicit global override in cfg.Tiers (if org policy allows)
//  3. Same-provider default from DefaultTierRefs (if org policy allows)
//  4. Listed gateway model match via MatchListedTier (if org policy allows)
//  5. Graceful fallback to activeModel
//
// It never fails (Implements: TIER-04).
func ResolveTierRef(cfg *config.Config, s tiers.Settings, provider, activeModel, tier string, listed []string) string {
	tier = strings.ToLower(strings.TrimSpace(tier))
	if !tiers.ValidTier(tier) {
		return activeModel
	}
	baseProv := strings.ToLower(strings.TrimSpace(provider))
	if baseProv == "" && cfg != nil {
		baseProv = DefaultProvider(cfg)
	}

	allowed := func(ref string) bool {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			return false
		}
		if cfg == nil {
			return true
		}
		p, modelName := ParseModelRef(ref, baseProv)
		if cfg.Enterprise.URL != "" {
			if p == "enterprise" {
				return true
			}
			ok, patterns := cfg.Org.Policy.OwnProvider(p)
			return ok && config.ModelAllowed(modelName, patterns)
		}
		if own, has := cfg.Org.Policy.Models.Own[p]; has {
			return own.Allowed && config.ModelAllowed(modelName, own.Models)
		}
		return true
	}

	// 1. Explicit per-session override.
	if ref := s.ModelFor(tier); allowed(ref) {
		return ref
	}
	// 2. Explicit global [tiers] override.
	if cfg != nil {
		if ref := (tiers.Settings{}).Resolve(cfg.Tiers).ModelFor(tier); allowed(ref) {
			return ref
		}
	}
	// 3. Same-provider default tier table.
	if ref := defaultTierRefFor(baseProv, tier); allowed(ref) {
		return ref
	}
	// 4. Gateway listed model match (e.g. api, enterprise).
	if ref := MatchListedTier(listed, tier); allowed(ref) {
		return ref
	}
	// 5. Graceful fallback to active model.
	return activeModel
}

// providerForModel extracts the configured provider for m when wrapped in
// settingsModel, falling back to DefaultProvider(cfg).
func providerForModel(m model.LLM, cfg *config.Config) string {
	for m != nil {
		switch w := m.(type) {
		case *imageModel:
			m = w.inner
		case *escalatingModel:
			cur, _ := w.current()
			m = cur
		case *fallbackModel:
			if len(w.chain) == 0 {
				return DefaultProvider(cfg)
			}
			m = w.chain[0]
		case *settingsModel:
			if p := cmp.Or(w.configured, w.provider); p != "" {
				return strings.ToLower(p)
			}
			return DefaultProvider(cfg)
		default:
			return DefaultProvider(cfg)
		}
	}
	return DefaultProvider(cfg)
}

// tierModel returns a cached, image-wrapped model.LLM for ref, building it
// lazily via e.tierBuilder when absent (Implements: TIER-04).
func (e *Engine) tierModel(ctx context.Context, ref string) (model.LLM, error) {
	e.tierMu.Lock()
	if m, ok := e.tierModels[ref]; ok {
		e.tierMu.Unlock()
		return m, nil
	}
	e.tierMu.Unlock()

	if e.tierBuilder == nil {
		return nil, nil
	}
	built, err := e.tierBuilder(ctx, ref)
	if err != nil {
		return nil, err
	}
	wrapped := withImages(built, e.media)

	e.tierMu.Lock()
	if e.tierModels == nil {
		e.tierModels = map[string]model.LLM{}
	}
	// Double-check in case another goroutine built ref concurrently.
	if existing, ok := e.tierModels[ref]; ok {
		e.tierMu.Unlock()
		return existing, nil
	}
	e.tierModels[ref] = wrapped
	e.tierMu.Unlock()
	return wrapped, nil
}

// clearTierCache empties the lazy tier model cache (e.g. after SetModel).
func (e *Engine) clearTierCache() {
	e.tierMu.Lock()
	clear(e.tierModels)
	e.tierMu.Unlock()
}

// resolvedTiers returns st's per-session tier settings overlaid onto global
// [tiers] config with defaults filled in (Implements: TIER-01).
func (e *Engine) resolvedTiers(st *runState) tiers.Settings {
	var base config.TiersConfig
	if e != nil && e.cfg != nil {
		base = e.cfg.Tiers
	}
	var sess tiers.Settings
	if st != nil {
		sess = st.tiers
	}
	return sess.Resolve(base)
}

// listedModelIDs returns cached gateway model IDs if configured (Implements: TIER-04, TIER-11).
func (e *Engine) listedModelIDs() []string {
	if e == nil || e.listedModels == nil {
		return nil
	}
	return e.listedModels()
}

// qualifyTierRef prefixes a bare model reference with provider + "/" when the
// active conversation's provider differs from the workspace's DefaultProvider
// and ref does not already carry a known provider prefix. Without this,
// runtime.NewModel would route a bare tier default (e.g. "gemini-4-hydrogen"
// on a conversation using gemini/gemini-4-neon) through cfg.LLM.Provider.
func qualifyTierRef(provider, defaultProv, ref string) string {
	ref = strings.TrimSpace(ref)
	provider = strings.ToLower(strings.TrimSpace(provider))
	defaultProv = strings.ToLower(strings.TrimSpace(defaultProv))
	if ref == "" || provider == "" || provider == defaultProv {
		return ref
	}
	if p, rest, ok := strings.Cut(ref, "/"); ok && knownProviders[strings.ToLower(p)] && rest != "" {
		return ref
	}
	return provider + "/" + ref
}

// resolveTierLLM returns the model.LLM for tier given resolved tier settings
// (Implements: TIER-04). It builds and caches non-active tier models lazily
// via e.tierBuilder and returns an error if building fails so callers can
// fail open.
func (e *Engine) resolveTierLLM(ctx context.Context, resolved tiers.Settings, tier string) (model.LLM, error) {
	e.mu.RLock()
	fallback := e.llm
	e.mu.RUnlock()
	if st := stateFrom(ctx); st != nil && st.conversationModel != nil {
		fallback = withImages(st.conversationModel, e.media)
	}
	activeModel := ""
	if fallback != nil {
		activeModel = fallback.Name()
	}
	if activeModel == "" && e.cfg != nil {
		activeModel = e.cfg.ModelName()
	}
	provider := providerForModel(fallback, e.cfg)
	ref := ResolveTierRef(e.cfg, resolved, provider, activeModel, tier, e.listedModelIDs())
	refProv, refModel := ParseModelRef(ref, provider)
	if ref == "" || (fallback != nil && refProv == provider && refModel == activeModel) {
		if fallback == nil {
			return nil, fmt.Errorf("no model available for tier %s", tier)
		}
		return fallback, nil
	}
	if e.tierBuilder == nil {
		if fallback == nil {
			return nil, errors.New("no tier builder configured")
		}
		return fallback, nil
	}
	buildRef := qualifyTierRef(provider, DefaultProvider(e.cfg), ref)
	m, err := e.tierModel(ctx, buildRef)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, fmt.Errorf("tier model %q unavailable", buildRef)
	}
	return m, nil
}

// modelForAgent selects the model and resolved tier name for a delegated
// sub-agent or background task following strict TIER-03 precedence:
//  1. Explicit [agent_models] pin or agent default_model (e.agentModels[spec.Name])
//     (unless a run-wide WithModel replaces the root agent itself)
//  2. Explicit run-wide WithModel override (st.model)
//  3. When tiering is enabled: ResolveTierRef for cmp.Or(explicitTier, spec.Tier),
//     routing even when the conversation has its own model (WithConversationModel)
//  4. Active / conversation model fallback.
//
// It always returns a non-nil model and fails open to the fallback model if
// building a tier model fails (Implements: TIER-03, TIER-04).
func (e *Engine) modelForAgent(ctx context.Context, spec *agents.AgentSpec, explicitTier string) (model.LLM, string) {
	e.mu.RLock()
	pinned, isPinned := e.agentModels[spec.Name]
	baseLLM := e.llm
	activeAgent := e.active
	e.mu.RUnlock()

	st := stateFrom(ctx)

	// 1. Explicit [agent_models] pin or agent default_model wins (TIER-03).
	if isPinned {
		if st != nil && st.model != nil && spec.Name == cmp.Or(st.agent, activeAgent) {
			return withImages(st.model, e.media), ""
		}
		return pinned, ""
	}

	// 2. Run-wide explicit WithModel override (e.g. worker/eval run model).
	if st != nil && st.model != nil {
		return withImages(st.model, e.media), ""
	}

	// Determine the fallback active model (conversation model if set, else engine model).
	fallback := baseLLM
	if st != nil && st.conversationModel != nil {
		fallback = withImages(st.conversationModel, e.media)
	}

	var baseCfg config.TiersConfig
	if e.cfg != nil {
		baseCfg = e.cfg.Tiers
	}
	var sessionCfg tiers.Settings
	if st != nil {
		sessionCfg = st.tiers
	}
	resolved := sessionCfg.Resolve(baseCfg)
	if !resolved.IsEnabled() {
		return fallback, ""
	}

	// 3. Explicit invoke_agent tier hint > agent frontmatter tier (TIER-03).
	tier := cmp.Or(
		strings.ToLower(strings.TrimSpace(explicitTier)),
		strings.ToLower(strings.TrimSpace(spec.Tier)),
	)
	if !tiers.ValidTier(tier) {
		return fallback, ""
	}

	activeModel := ""
	if fallback != nil {
		activeModel = fallback.Name()
	}
	if activeModel == "" && e.cfg != nil {
		activeModel = e.cfg.ModelName()
	}
	provider := providerForModel(fallback, e.cfg)
	ref := ResolveTierRef(e.cfg, resolved, provider, activeModel, tier, e.listedModelIDs())
	refProv, refModel := ParseModelRef(ref, provider)
	if ref == "" || (fallback != nil && refProv == provider && refModel == activeModel) || e.tierBuilder == nil {
		return fallback, tier
	}

	buildRef := qualifyTierRef(provider, DefaultProvider(e.cfg), ref)
	m, err := e.tierModel(ctx, buildRef)
	if err != nil || m == nil {
		if err != nil {
			slog.WarnContext(ctx, "tier model unavailable; falling back to active model",
				"agent", spec.Name, "tier", tier, "ref", buildRef, "error", err)
		}
		return fallback, tier
	}
	return m, tier
}
