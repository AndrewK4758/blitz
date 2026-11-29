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

// optimizerBackend is a workspace with one conversation and its optimizer.
type optimizerBackend struct {
	api.Backend
	session        bool
	o              api.OptimizerSettings
	getErr, setErr error
	sets           int
}

func (b *optimizerBackend) ActiveSession() (api.SessionInfo, bool) {
	return api.SessionInfo{ID: "s1"}, b.session
}

func (b *optimizerBackend) SessionOptimizer(context.Context, string) (api.OptimizerSettings, error) {
	return b.o, b.getErr
}

func (b *optimizerBackend) SetSessionOptimizer(_ context.Context, _ string, o api.OptimizerSettings) (api.OptimizerSettings, error) {
	b.sets++
	if b.setErr != nil {
		return api.OptimizerSettings{}, b.setErr
	}
	b.o = o
	return o, nil
}

func TestParseOptimize(t *testing.T) {
	base := api.OptimizerSettings{Mode: "general", MaxToolTokens: 2000, StripFiller: true}
	cases := []struct {
		args    []string
		want    api.OptimizerSettings
		changed bool
		valid   bool
	}{
		{nil, base, false, true},
		{[]string{"status"}, base, false, true},
		{[]string{"on"}, api.OptimizerSettings{Enabled: true, Mode: "general", MaxToolTokens: 2000, StripFiller: true}, true, true},
		{[]string{"coding"}, api.OptimizerSettings{Enabled: true, Mode: "coding", MaxToolTokens: 2000, StripFiller: true}, true, true},
		{[]string{"general", "tokens", "500", "filler", "off"}, api.OptimizerSettings{Enabled: true, Mode: "general", MaxToolTokens: 500, StripFiller: false}, true, true},
		{[]string{"off"}, base, false, true},
		{[]string{"tokens"}, base, false, false},
		{[]string{"tokens", "-1"}, base, false, false},
		{[]string{"tokens", "x"}, base, false, false},
		{[]string{"filler"}, base, false, false},
		{[]string{"filler", "maybe"}, base, false, false},
		{[]string{"telegraphic"}, base, false, false},
	}
	for _, c := range cases {
		got, changed, valid := parseOptimize(c.args, base)
		assert.Equal(t, c.valid, valid, "%v valid", c.args)
		assert.Equal(t, c.changed, changed, "%v changed", c.args)
		assert.Equal(t, c.want, got, "%v", c.args)
	}
}

func TestCmdOptimize(t *testing.T) {
	ctx := context.Background()
	b := &optimizerBackend{o: api.OptimizerSettings{Mode: "general", MaxToolTokens: 2000, StripFiller: true}}
	app := &App{Workspace: b}

	out := captureStdout(t, func() { cmdOptimize(ctx, []string{"on"}, app) })
	assert.Contains(t, out, "send a prompt", "no conversation yet")
	assert.Zero(t, b.sets)

	b.session = true
	out = captureStdout(t, func() { cmdOptimize(ctx, nil, app) })
	assert.Contains(t, out, "Optimizer: off · mode general")
	assert.Zero(t, b.sets, "showing changes nothing")

	out = captureStdout(t, func() { cmdOptimize(ctx, []string{"coding", "tokens", "1000"}, app) })
	assert.Contains(t, out, "Optimizer: on · mode coding · tool output up to ~1000 tokens · filler on")
	assert.Contains(t, out, "Experimental", "turning it on warns at once")
	assert.Equal(t, 1, b.sets)

	out = captureStdout(t, func() { cmdOptimize(ctx, []string{"tokens", "800"}, app) })
	assert.NotContains(t, out, "Experimental", "already on: no second warning")
	out = captureStdout(t, func() { cmdOptimize(ctx, nil, app) })
	assert.NotContains(t, out, "Experimental", "nor when only showing it")

	out = captureStdout(t, func() { cmdOptimize(ctx, []string{"bogus"}, app) })
	assert.Contains(t, out, "Usage: /optimize")

	b.setErr = errors.New("disk full")
	out = captureStdout(t, func() { cmdOptimize(ctx, []string{"off"}, app) })
	assert.Contains(t, out, "disk full")

	b.getErr = errors.New("no such session")
	out = captureStdout(t, func() { cmdOptimize(ctx, nil, app) })
	assert.Contains(t, out, "no such session")
}
