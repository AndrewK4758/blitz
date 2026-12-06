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

// Package tiers holds per-session model tiering settings and tier constants
// (.agents/specs/009 TIER-01, TIER-02).
package tiers

import (
	"cmp"
	"slices"
	"strings"

	"github.com/retail-cortex/blitz/pkg/config"
)

// Model complexity tiers (.agents/specs/009 TIER-02).
const (
	// Lightweight is the fast, low-cost tier for extraction, scaffolding,
	// summaries, suggestions, and edge compression.
	Lightweight = "lightweight"
	// Mid is the balanced tier for hub orchestration and core engineering.
	Mid = "mid"
	// Frontier is the highest-capability tier for planning, specs, critique,
	// and escalation diagnosis.
	Frontier = "frontier"
)

// Tiers lists all valid tier names in ascending order of capability.
var Tiers = []string{Lightweight, Mid, Frontier}

// ValidTier reports whether t names a canonical model tier.
func ValidTier(t string) bool { return slices.Contains(Tiers, t) }

// Per-session tier setting names, as status output and the specification
// spell them (.agents/specs/009 TIER-01).
const (
	KeyEnabled               = "tier:enabled"
	KeyLightweight           = "tier:lightweight"
	KeyMid                   = "tier:mid"
	KeyFrontier              = "tier:frontier"
	KeyEscalate              = "tier:escalate"
	KeyEscalateAfterFailures = "tier:escalate_after_failures"
	KeyEscalateBudgetPct     = "tier:escalate_budget_pct"
	KeyEdgeCompress          = "tier:edge_compress"
	KeyEdgeCompressBytes     = "tier:edge_compress_bytes"
	KeyVerifyDiff            = "tier:verify_diff"
	KeyDynamicEffort         = "tier:dynamic_effort"
)

// Settings are a session's model tiering overrides (Implements: TIER-01).
// Unset fields defer to global [tiers] configuration when Resolve is called.
type Settings struct {
	// Enabled overrides [tiers].enabled for this session (tier:enabled).
	Enabled *bool `json:"enabled,omitempty"`
	// Lightweight overrides [tiers].lightweight (tier:lightweight).
	Lightweight string `json:"lightweight,omitempty"`
	// Mid overrides [tiers].mid (tier:mid).
	Mid string `json:"mid,omitempty"`
	// Frontier overrides [tiers].frontier (tier:frontier).
	Frontier string `json:"frontier,omitempty"`
	// Escalate enables/disables waterfall and budget-cap escalation (tier:escalate).
	// Unset defaults to true when tiering is enabled.
	Escalate *bool `json:"escalate,omitempty"`
	// EscalateAfterFailures overrides [tiers].escalate_after_failures.
	EscalateAfterFailures int `json:"escalate_after_failures,omitempty"`
	// EscalateBudgetPct overrides [tiers].escalate_budget_pct.
	EscalateBudgetPct int `json:"escalate_budget_pct,omitempty"`
	// EdgeCompress overrides [tiers].edge_compress (tier:edge_compress).
	EdgeCompress *bool `json:"edge_compress,omitempty"`
	// EdgeCompressBytes overrides [tiers].edge_compress_bytes.
	EdgeCompressBytes int `json:"edge_compress_bytes,omitempty"`
	// VerifyDiff overrides [tiers].verify_diff (tier:verify_diff).
	VerifyDiff *bool `json:"verify_diff,omitempty"`
	// DynamicEffort overrides [tiers].dynamic_effort (tier:dynamic_effort).
	// Unset defaults to true when tiering is enabled (Implements: TIER-12).
	DynamicEffort *bool `json:"dynamic_effort,omitempty"`
}

func boolPtr(v bool) *bool { return &v }

func cloneBool(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// Clone returns a deep copy of s so pointer fields cannot alias across callers.
func (s Settings) Clone() Settings {
	s.Enabled = cloneBool(s.Enabled)
	s.Escalate = cloneBool(s.Escalate)
	s.EdgeCompress = cloneBool(s.EdgeCompress)
	s.VerifyDiff = cloneBool(s.VerifyDiff)
	s.DynamicEffort = cloneBool(s.DynamicEffort)
	return s
}

// Resolve overlays s's per-session overrides onto base ([tiers] config) and
// fills default values for any unset fields (Implements: TIER-01, TIER-12).
func (s Settings) Resolve(base config.TiersConfig) Settings {
	b := base.Resolve()
	out := Settings{
		Enabled:               boolPtr(b.Enabled),
		Lightweight:           cmp.Or(strings.TrimSpace(s.Lightweight), b.Lightweight),
		Mid:                   cmp.Or(strings.TrimSpace(s.Mid), b.Mid),
		Frontier:              cmp.Or(strings.TrimSpace(s.Frontier), b.Frontier),
		Escalate:              boolPtr(true),
		EscalateAfterFailures: b.EscalateAfterFailures,
		EscalateBudgetPct:     b.EscalateBudgetPct,
		EdgeCompress:          boolPtr(b.EdgeCompress),
		EdgeCompressBytes:     b.EdgeCompressBytes,
		VerifyDiff:            boolPtr(b.VerifyDiff),
		DynamicEffort:         boolPtr(b.DynamicEffortEnabled()),
	}
	if s.Enabled != nil {
		out.Enabled = boolPtr(*s.Enabled)
	}
	if s.Escalate != nil {
		out.Escalate = boolPtr(*s.Escalate)
	}
	if s.EscalateAfterFailures > 0 {
		out.EscalateAfterFailures = s.EscalateAfterFailures
	}
	if s.EscalateBudgetPct > 0 && s.EscalateBudgetPct <= 100 {
		out.EscalateBudgetPct = s.EscalateBudgetPct
	}
	if s.EdgeCompress != nil {
		out.EdgeCompress = boolPtr(*s.EdgeCompress)
	}
	if s.EdgeCompressBytes > 0 {
		out.EdgeCompressBytes = s.EdgeCompressBytes
	}
	if s.VerifyDiff != nil {
		out.VerifyDiff = boolPtr(*s.VerifyDiff)
	}
	if s.DynamicEffort != nil {
		out.DynamicEffort = boolPtr(*s.DynamicEffort)
	}
	return out
}

// IsEnabled reports whether model tiering is enabled in s.
func (s Settings) IsEnabled() bool { return s.Enabled != nil && *s.Enabled }

// EscalateEnabled reports whether waterfall/budget escalation is enabled
// (defaults to true when unset).
func (s Settings) EscalateEnabled() bool { return s.Escalate == nil || *s.Escalate }

// EdgeCompressEnabled reports whether edge context compression is enabled.
func (s Settings) EdgeCompressEnabled() bool { return s.EdgeCompress != nil && *s.EdgeCompress }

// VerifyDiffEnabled reports whether asymmetric Frontier diff review is enabled.
func (s Settings) VerifyDiffEnabled() bool { return s.VerifyDiff != nil && *s.VerifyDiff }

// DynamicEffortEnabled reports whether dynamic thinking effort dialing is
// enabled (defaults to true when unset; Implements: TIER-12).
func (s Settings) DynamicEffortEnabled() bool { return s.DynamicEffort == nil || *s.DynamicEffort }

// ModelFor returns the explicit model override configured for tier, or "".
func (s Settings) ModelFor(tier string) string {
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case Lightweight:
		return strings.TrimSpace(s.Lightweight)
	case Mid:
		return strings.TrimSpace(s.Mid)
	case Frontier:
		return strings.TrimSpace(s.Frontier)
	default:
		return ""
	}
}
