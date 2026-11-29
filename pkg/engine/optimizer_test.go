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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A conversation's optimizer is kept with it and applied to its turns
// only; other conversations send their prompts as written
// (.agents/specs/008 OPT-01, OPT-09).
func TestSessionOptimizer(t *testing.T) {
	w, llm := openTestWith(t, func(*config.Config) {})
	ctx := context.Background()
	on, err := w.NewSession()
	require.NoError(t, err)

	o, err := w.SessionOptimizer(ctx, on.ID)
	require.NoError(t, err)
	assert.Equal(t, api.OptimizerSettings{Mode: "general", MaxToolTokens: 2000, StripFiller: true}, o, "off, with the defaults")

	o, err = w.SetSessionOptimizer(ctx, on.ID, api.OptimizerSettings{Enabled: true, Mode: "coding", StripFiller: true})
	require.NoError(t, err)
	assert.Equal(t, api.OptimizerSettings{Enabled: true, Mode: "coding", MaxToolTokens: 2000, StripFiller: true}, o, "returned resolved")

	_, err = w.Run(ctx, on.ID, api.Turn{Text: "Please fix the build.   "}, func(api.Event) {})
	require.NoError(t, err)
	assert.Equal(t, "fix the build.", lastUserText(llm))

	off, err := w.NewSession()
	require.NoError(t, err)
	_, err = w.Run(ctx, off.ID, api.Turn{Text: "Please fix the build.   "}, func(api.Event) {})
	require.NoError(t, err)
	assert.Equal(t, "Please fix the build.   ", lastUserText(llm), "another conversation is untouched")

	got, err := w.SessionOptimizer(ctx, on.ID)
	require.NoError(t, err)
	assert.True(t, got.Enabled, "kept with its conversation")

	_, err = w.SetSessionOptimizer(ctx, on.ID, api.OptimizerSettings{Mode: "telegraphic"})
	var invalid *api.InvalidSettingError
	assert.ErrorAs(t, err, &invalid)
	_, err = w.SetSessionOptimizer(ctx, on.ID, api.OptimizerSettings{MaxToolTokens: -1})
	assert.ErrorAs(t, err, &invalid)
	_, err = w.SetSessionOptimizer(ctx, "../bad", api.OptimizerSettings{})
	assert.ErrorIs(t, err, api.ErrSessionNotFound)
	_, err = w.SessionOptimizer(ctx, "session-20200101-000000-00000000")
	assert.ErrorIs(t, err, api.ErrSessionNotFound)
}
