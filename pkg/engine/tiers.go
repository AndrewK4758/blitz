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
	"cmp"
	"context"
	"fmt"
	"strings"
	"unicode"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/retail-cortex/blitz/pkg/engine/session"
	"github.com/retail-cortex/blitz/pkg/engine/tiers"
)

// SessionTiers returns conversation id's model tiering settings resolved
// against global [tiers] config (.agents/specs/009 TIER-10).
func (w *Workspace) SessionTiers(_ context.Context, id string) (api.TierSettings, error) {
	stored, err := w.storage.Tiers(id)
	if err != nil {
		return api.TierSettings{}, sessionErr(id, err)
	}
	return tiersAPI(stored, w.tiersBase()), nil
}

// SetSessionTiers validates and persists conversation id's model tiering
// settings from its next model call, returning them resolved
// (.agents/specs/009 TIER-01, TIER-10).
func (w *Workspace) SetSessionTiers(_ context.Context, id string, s api.TierSettings) (api.TierSettings, error) {
	if s.EscalateAfterFailures < 0 {
		return api.TierSettings{}, &api.InvalidSettingError{
			Err: fmt.Errorf("tiers.escalate_after_failures must not be negative (got %d)", s.EscalateAfterFailures),
		}
	}
	if s.EscalateBudgetPct < 0 || s.EscalateBudgetPct > 100 {
		return api.TierSettings{}, &api.InvalidSettingError{
			Err: fmt.Errorf("tiers.escalate_budget_pct must be between 0 and 100 (got %d)", s.EscalateBudgetPct),
		}
	}
	if s.EdgeCompressBytes < 0 {
		return api.TierSettings{}, &api.InvalidSettingError{
			Err: fmt.Errorf("tiers.edge_compress_bytes must not be negative (got %d)", s.EdgeCompressBytes),
		}
	}
	for tierName, ref := range map[string]string{
		tiers.Lightweight: s.Lightweight,
		tiers.Mid:         s.Mid,
		tiers.Frontier:    s.Frontier,
	} {
		if err := validateTierModelRef(tierName, ref); err != nil {
			return api.TierSettings{}, &api.InvalidSettingError{Err: err}
		}
	}

	enabled := s.Enabled
	escalate := s.Escalate
	edgeCompress := s.EdgeCompress
	verifyDiff := s.VerifyDiff
	dynamicEffort := s.DynamicEffort
	stored := tiers.Settings{
		Enabled:               &enabled,
		Lightweight:           strings.TrimSpace(s.Lightweight),
		Mid:                   strings.TrimSpace(s.Mid),
		Frontier:              strings.TrimSpace(s.Frontier),
		Escalate:              &escalate,
		EscalateAfterFailures: s.EscalateAfterFailures,
		EscalateBudgetPct:     s.EscalateBudgetPct,
		EdgeCompress:          &edgeCompress,
		EdgeCompressBytes:     s.EdgeCompressBytes,
		VerifyDiff:            &verifyDiff,
		DynamicEffort:         &dynamicEffort,
	}
	if err := w.storage.SetTiers(id, stored); err != nil {
		return api.TierSettings{}, sessionErr(id, err)
	}
	return tiersAPI(stored, w.tiersBase()), nil
}

func (w *Workspace) tiersBase() config.TiersConfig {
	if cfg := w.settings(); cfg != nil {
		return cfg.Tiers
	}
	return config.DefaultConfig().Tiers
}

func validateTierModelRef(tierName, ref string) error {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil
	}
	for _, r := range ref {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("tiers.%s model reference %q must not contain whitespace or control characters", tierName, ref)
		}
	}
	if strings.HasPrefix(ref, "/") || strings.HasSuffix(ref, "/") {
		return fmt.Errorf("tiers.%s model reference %q is malformed", tierName, ref)
	}
	return nil
}

// tiersAPI converts s resolved against base to the API representation.
func tiersAPI(s tiers.Settings, base config.TiersConfig) api.TierSettings {
	r := s.Resolve(base)
	return api.TierSettings{
		Enabled:               r.IsEnabled(),
		Lightweight:           r.Lightweight,
		Mid:                   r.Mid,
		Frontier:              r.Frontier,
		Escalate:              r.EscalateEnabled(),
		EscalateAfterFailures: r.EscalateAfterFailures,
		EscalateBudgetPct:     r.EscalateBudgetPct,
		EdgeCompress:          r.EdgeCompressEnabled(),
		EdgeCompressBytes:     r.EdgeCompressBytes,
		VerifyDiff:            r.VerifyDiffEnabled(),
		DynamicEffort:         r.DynamicEffortEnabled(),
	}
}

// sessionTiers returns the Execute option carrying session id's resolved model
// tiering settings overlaid onto cfg.Tiers (Implements: TIER-01).
func sessionTiers(cfg *config.Config, st *session.Storage, id string) []runtime.ExecOption {
	var s tiers.Settings
	if st != nil && id != "" {
		if stored, err := st.Tiers(id); err == nil {
			s = stored
		}
	}
	var base config.TiersConfig
	if cfg != nil {
		base = cfg.Tiers
	}
	return []runtime.ExecOption{runtime.WithTiers(s.Resolve(base))}
}

// suggestionsModelRef returns the model reference for auxiliary steps
// (welcome suggestions, session handoff summaries): explicit [suggestions] or
// [permissions.auto] model first, else the lightweight tier when [tiers] is
// enabled, else "" for the active model (Implements: TIER-04).
func suggestionsModelRef(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	if ref := cmp.Or(cfg.Suggestions.Model, cfg.Permissions.Auto.Model); ref != "" {
		return ref
	}
	if cfg.Tiers.Enabled {
		return runtime.ResolveTierRef(cfg, tiers.Settings{}, runtime.DefaultProvider(cfg), cfg.ModelName(), tiers.Lightweight, nil)
	}
	return ""
}
