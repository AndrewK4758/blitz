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

package api

// TierSettings are a conversation's resolved model tiering settings: unset
// thresholds and flags read as their resolved defaults (.agents/specs/009
// TIER-01, TIER-10).
type TierSettings struct {
	// Enabled is the master opt-in switch (tier:enabled).
	Enabled bool
	// Lightweight is the optional model override for the Lightweight tier (tier:lightweight).
	Lightweight string
	// Mid is the optional model override for the Mid-Tier (tier:mid).
	Mid string
	// Frontier is the optional model override for the Frontier tier (tier:frontier).
	Frontier string
	// Escalate enables waterfall and budget-cap escalation (tier:escalate).
	Escalate bool
	// EscalateAfterFailures is the number of deterministic failures before
	// escalating to Frontier (tier:escalate_after_failures).
	EscalateAfterFailures int
	// EscalateBudgetPct is the percentage (1-100) of turn/cost budget burned
	// with unresolved failures before escalating (tier:escalate_budget_pct).
	EscalateBudgetPct int
	// EdgeCompress enables Lightweight extraction of oversized noisy tool
	// outputs before Mid/Frontier context (tier:edge_compress).
	EdgeCompress bool
	// EdgeCompressBytes is the byte threshold above which eligible tool outputs
	// are edge-compressed (tier:edge_compress_bytes).
	EdgeCompressBytes int
	// VerifyDiff enables asymmetric Frontier diff review after Mid-Tier edits
	// (tier:verify_diff).
	VerifyDiff bool
	// DynamicEffort enables dynamic thinking effort dialing when tiering is
	// enabled (tier:dynamic_effort; Implements: TIER-12).
	DynamicEffort bool
}
