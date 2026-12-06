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

package tui

import (
	"context"
	"errors"
	"testing"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/stretchr/testify/assert"
)

type tiersBackend struct {
	api.Backend
	session        bool
	t              api.TierSettings
	getErr, setErr error
	sets           int
}

func (b *tiersBackend) ActiveSession() (api.SessionInfo, bool) {
	return api.SessionInfo{ID: "s1"}, b.session
}

func (b *tiersBackend) SessionTiers(context.Context, string) (api.TierSettings, error) {
	return b.t, b.getErr
}

func (b *tiersBackend) SetSessionTiers(_ context.Context, _ string, t api.TierSettings) (api.TierSettings, error) {
	b.sets++
	if b.setErr != nil {
		return api.TierSettings{}, b.setErr
	}
	b.t = t
	return t, nil
}

// TestParseTiers verifies /tiers argument parsing for all subcommands and
// invalid invocations (Implements: TIER-10, TIER-12).
func TestParseTiers(t *testing.T) {
	base := api.TierSettings{
		Escalate:              true,
		EscalateAfterFailures: 2,
		EscalateBudgetPct:     60,
		EdgeCompressBytes:     16384,
		DynamicEffort:         true,
	}
	cases := []struct {
		name    string
		args    []string
		want    api.TierSettings
		changed bool
		valid   bool
	}{
		{"empty", nil, base, false, true},
		{"status", []string{"status"}, base, false, true},
		{"on", []string{"on"}, api.TierSettings{Enabled: true, Escalate: true, EscalateAfterFailures: 2, EscalateBudgetPct: 60, EdgeCompressBytes: 16384, DynamicEffort: true}, true, true},
		{"off unchanged", []string{"off"}, base, false, true},
		{
			"all overrides and toggles",
			[]string{"on", "lightweight", "gpt-5-mini", "mid", "gpt-5", "frontier", "anthropic/claude-opus-5", "escalate", "off", "compress", "on", "verify", "on", "effort", "off"},
			api.TierSettings{
				Enabled:               true,
				Lightweight:           "gpt-5-mini",
				Mid:                   "gpt-5",
				Frontier:              "anthropic/claude-opus-5",
				Escalate:              false,
				EscalateAfterFailures: 2,
				EscalateBudgetPct:     60,
				EdgeCompress:          true,
				EdgeCompressBytes:     16384,
				VerifyDiff:            true,
				DynamicEffort:         false,
			},
			true,
			true,
		},
		{"clear tier override with auto", []string{"lightweight", "auto"}, base, false, true},
		{"missing lightweight arg", []string{"lightweight"}, base, false, false},
		{"missing mid arg", []string{"mid"}, base, false, false},
		{"missing frontier arg", []string{"frontier"}, base, false, false},
		{"missing escalate arg", []string{"escalate"}, base, false, false},
		{"bad escalate value", []string{"escalate", "maybe"}, base, false, false},
		{"missing compress arg", []string{"compress"}, base, false, false},
		{"bad compress value", []string{"compress", "yes"}, base, false, false},
		{"missing verify arg", []string{"verify"}, base, false, false},
		{"bad verify value", []string{"verify", "1"}, base, false, false},
		{"missing effort arg", []string{"effort"}, base, false, false},
		{"bad effort value", []string{"effort", "high"}, base, false, false},
		{"unknown subcommand", []string{"bogus"}, base, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, changed, valid := parseTiers(tc.args, base)
			assert.Equal(t, tc.valid, valid)
			assert.Equal(t, tc.changed, changed)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestCmdTiers verifies /tiers CLI command output, persistence, and error
// handling (Implements: TIER-10, TIER-12).
func TestCmdTiers(t *testing.T) {
	ctx := context.Background()
	b := &tiersBackend{t: api.TierSettings{Escalate: true, EscalateAfterFailures: 2, EscalateBudgetPct: 60, EdgeCompressBytes: 16384, DynamicEffort: true}}
	app := &App{Workspace: b}

	out := captureStdout(t, func() { cmdTiers(ctx, []string{"on"}, app) })
	assert.Contains(t, out, "send a prompt", "no conversation yet")
	assert.Zero(t, b.sets)

	b.session = true
	out = captureStdout(t, func() { cmdTiers(ctx, nil, app) })
	assert.Contains(t, out, "Tiers: off · lightweight auto · mid auto · frontier auto · escalate on · compress off · verify off · effort on")
	assert.Zero(t, b.sets, "showing changes nothing")

	out = captureStdout(t, func() {
		cmdTiers(ctx, []string{"on", "lightweight", "gpt-5-mini", "compress", "on", "verify", "on", "effort", "off"}, app)
	})
	assert.Contains(t, out, "Tiers: on · lightweight gpt-5-mini · mid auto · frontier auto · escalate on · compress on · verify on · effort off")
	assert.Equal(t, 1, b.sets)

	out = captureStdout(t, func() { cmdTiers(ctx, []string{"lightweight", "default"}, app) })
	assert.Contains(t, out, "lightweight auto")
	assert.Equal(t, 2, b.sets)

	out = captureStdout(t, func() { cmdTiers(ctx, []string{"bogus"}, app) })
	assert.Contains(t, out, "Usage: /tiers")

	b.setErr = errors.New("disk full")
	out = captureStdout(t, func() { cmdTiers(ctx, []string{"off"}, app) })
	assert.Contains(t, out, "disk full")

	b.getErr = errors.New("no such session")
	out = captureStdout(t, func() { cmdTiers(ctx, nil, app) })
	assert.Contains(t, out, "no such session")
}
