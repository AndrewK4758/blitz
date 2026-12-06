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

package config

import "strings"

// Defaults for [tiers] thresholds (.agents/specs/009 TIER-01, TIER-05, TIER-06, TIER-07).
const (
	// DefaultEscalateAfterFailures is the number of deterministic tool/test
	// failures before a lower-tier worker escalates to Frontier.
	DefaultEscalateAfterFailures = 2
	// DefaultEscalateBudgetPct is the percentage of max_turns or task cost
	// budget burned with unresolved failures before escalating to Frontier.
	DefaultEscalateBudgetPct = 60
	// DefaultEdgeCompressBytes is the raw tool-output byte threshold above
	// which eligible outputs are compressed via the Lightweight tier.
	DefaultEdgeCompressBytes = 16384
)

// TiersConfig configures opt-in complexity-based model tiering and
// Hub-and-Spoke escalation (.agents/specs/009 TIER-01).
type TiersConfig struct {
	// Enabled turns model tiering on globally (default: false).
	Enabled bool `toml:"enabled"`
	// Lightweight overrides the Lightweight tier model ("model" or "provider/model").
	Lightweight string `toml:"lightweight"`
	// Mid overrides the Mid-Tier model ("model" or "provider/model").
	Mid string `toml:"mid"`
	// Frontier overrides the Frontier tier model ("model" or "provider/model").
	Frontier string `toml:"frontier"`
	// EscalateAfterFailures is the deterministic failure threshold before
	// waterfall escalation to Frontier (<= 0 uses DefaultEscalateAfterFailures).
	EscalateAfterFailures int `toml:"escalate_after_failures"`
	// EscalateBudgetPct is the budget burn percentage (1-100) before
	// budget-cap escalation to Frontier (<= 0 uses DefaultEscalateBudgetPct).
	EscalateBudgetPct int `toml:"escalate_budget_pct"`
	// EdgeCompress routes oversized noisy tool outputs through the
	// Lightweight tier before entering Mid/Frontier context (default: false).
	EdgeCompress bool `toml:"edge_compress"`
	// EdgeCompressBytes is the byte threshold for edge compression
	// (<= 0 uses DefaultEdgeCompressBytes).
	EdgeCompressBytes int `toml:"edge_compress_bytes"`
	// VerifyDiff runs an output-capped Frontier diff critique after a
	// Mid-Tier coder modifies files (default: false).
	VerifyDiff bool `toml:"verify_diff"`
	// DynamicEffort dials reasoning_effort automatically by tier, failures,
	// and prompt size when tiering is enabled (default: true when nil;
	// Implements: TIER-12).
	DynamicEffort *bool `toml:"dynamic_effort"`
}

// DynamicEffortEnabled reports whether dynamic thinking effort dialing is
// enabled (defaults to true when unset; Implements: TIER-12).
func (c TiersConfig) DynamicEffortEnabled() bool {
	return c.DynamicEffort == nil || *c.DynamicEffort
}

// Resolve returns c with defaults filled in for unset or non-positive
// thresholds and trimmed model references (Implements: TIER-01).
func (c TiersConfig) Resolve() TiersConfig {
	c.Lightweight = strings.TrimSpace(c.Lightweight)
	c.Mid = strings.TrimSpace(c.Mid)
	c.Frontier = strings.TrimSpace(c.Frontier)
	if c.EscalateAfterFailures <= 0 {
		c.EscalateAfterFailures = DefaultEscalateAfterFailures
	}
	if c.EscalateBudgetPct <= 0 {
		c.EscalateBudgetPct = DefaultEscalateBudgetPct
	}
	if c.EdgeCompressBytes <= 0 {
		c.EdgeCompressBytes = DefaultEdgeCompressBytes
	}
	return c
}
