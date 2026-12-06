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

package tiers

import (
	"testing"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/stretchr/testify/assert"
)

func TestValidTier(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{Lightweight, true},
		{Mid, true},
		{Frontier, true},
		{"", false},
		{"Mid", false},
		{"fast", false},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			assert.Equal(t, tc.want, ValidTier(tc.in))
		})
	}
}

// TestResolveOverlaysGlobal verifies session settings overlay global [tiers]
// defaults cleanly without mutating or aliasing pointers (Implements: TIER-01).
func TestResolveOverlaysGlobal(t *testing.T) {
	tTrue, tFalse := true, false

	cases := []struct {
		name               string
		base               config.TiersConfig
		override           Settings
		wantEnabled        bool
		wantLightweight    string
		wantMid            string
		wantFrontier       string
		wantEscalate       bool
		wantEscalateFails  int
		wantEscalateBudget int
		wantCompress       bool
		wantCompressBytes  int
		wantVerifyDiff     bool
		wantDynamicEffort  bool
	}{
		{
			name:               "zero base and override use defaults",
			wantEnabled:        false,
			wantEscalate:       true,
			wantEscalateFails:  config.DefaultEscalateAfterFailures,
			wantEscalateBudget: config.DefaultEscalateBudgetPct,
			wantCompress:       false,
			wantCompressBytes:  config.DefaultEdgeCompressBytes,
			wantVerifyDiff:     false,
			wantDynamicEffort:  true,
		},
		{
			name: "session inherits global config when unset",
			base: config.TiersConfig{
				Enabled:               true,
				Lightweight:           "gpt-5-mini",
				Mid:                   "gpt-5",
				Frontier:              "gpt-5.4-pro",
				EscalateAfterFailures: 3,
				EscalateBudgetPct:     70,
				EdgeCompress:          true,
				EdgeCompressBytes:     8192,
				VerifyDiff:            true,
				DynamicEffort:         &tFalse,
			},
			wantEnabled:        true,
			wantLightweight:    "gpt-5-mini",
			wantMid:            "gpt-5",
			wantFrontier:       "gpt-5.4-pro",
			wantEscalate:       true,
			wantEscalateFails:  3,
			wantEscalateBudget: 70,
			wantCompress:       true,
			wantCompressBytes:  8192,
			wantVerifyDiff:     true,
			wantDynamicEffort:  false,
		},
		{
			name: "session disables globally enabled tiering and overrides fields",
			base: config.TiersConfig{
				Enabled:               true,
				Lightweight:           "gpt-5-mini",
				Mid:                   "gpt-5",
				Frontier:              "gpt-5.4-pro",
				EscalateAfterFailures: 2,
				EscalateBudgetPct:     60,
				EdgeCompress:          true,
				EdgeCompressBytes:     16384,
				VerifyDiff:            true,
			},
			override: Settings{
				Enabled:               &tFalse,
				Lightweight:           " anthropic/claude-haiku-4-5 ",
				Escalate:              &tFalse,
				EscalateAfterFailures: 4,
				EscalateBudgetPct:     80,
				EdgeCompress:          &tFalse,
				EdgeCompressBytes:     4096,
				VerifyDiff:            &tFalse,
				DynamicEffort:         &tFalse,
			},
			wantEnabled:        false,
			wantLightweight:    "anthropic/claude-haiku-4-5",
			wantMid:            "gpt-5",
			wantFrontier:       "gpt-5.4-pro",
			wantEscalate:       false,
			wantEscalateFails:  4,
			wantEscalateBudget: 80,
			wantCompress:       false,
			wantCompressBytes:  4096,
			wantVerifyDiff:     false,
			wantDynamicEffort:  false,
		},
		{
			name: "session enables globally disabled tiering; invalid budget falls back",
			base: config.TiersConfig{Enabled: false, EscalateBudgetPct: 55, DynamicEffort: &tFalse},
			override: Settings{
				Enabled:           &tTrue,
				EscalateBudgetPct: 150, // invalid -> keep base
				DynamicEffort:     &tTrue,
			},
			wantEnabled:        true,
			wantEscalate:       true,
			wantEscalateFails:  config.DefaultEscalateAfterFailures,
			wantEscalateBudget: 55,
			wantCompress:       false,
			wantCompressBytes:  config.DefaultEdgeCompressBytes,
			wantVerifyDiff:     false,
			wantDynamicEffort:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.override.Resolve(tc.base)
			assert.Equal(t, tc.wantEnabled, got.IsEnabled())
			assert.Equal(t, tc.wantLightweight, got.ModelFor(Lightweight))
			assert.Equal(t, tc.wantMid, got.ModelFor(Mid))
			assert.Equal(t, tc.wantFrontier, got.ModelFor(Frontier))
			assert.Equal(t, "", got.ModelFor("unknown"))
			assert.Equal(t, tc.wantEscalate, got.EscalateEnabled())
			assert.Equal(t, tc.wantEscalateFails, got.EscalateAfterFailures)
			assert.Equal(t, tc.wantEscalateBudget, got.EscalateBudgetPct)
			assert.Equal(t, tc.wantCompress, got.EdgeCompressEnabled())
			assert.Equal(t, tc.wantCompressBytes, got.EdgeCompressBytes)
			assert.Equal(t, tc.wantVerifyDiff, got.VerifyDiffEnabled())
			assert.Equal(t, tc.wantDynamicEffort, got.DynamicEffortEnabled())
		})
	}
}

func TestCloneDoesNotAlias(t *testing.T) {
	on := true
	orig := Settings{Enabled: &on, Escalate: &on, EdgeCompress: &on, VerifyDiff: &on, DynamicEffort: &on}
	cp := orig.Clone()
	*cp.Enabled = false
	*cp.Escalate = false
	*cp.EdgeCompress = false
	*cp.VerifyDiff = false
	*cp.DynamicEffort = false
	assert.True(t, orig.IsEnabled())
	assert.True(t, orig.EscalateEnabled())
	assert.True(t, orig.EdgeCompressEnabled())
	assert.True(t, orig.VerifyDiffEnabled())
	assert.True(t, orig.DynamicEffortEnabled())
}
