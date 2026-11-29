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
	"context"
	"errors"
	"testing"

	"github.com/retail-cortex/blitz/pkg/engine/optimizer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

// userTexts are the user prompt texts of a request, in order.
func userTexts(contents []*genai.Content) []string {
	var out []string
	for _, c := range contents {
		if c == nil || c.Role != genai.RoleUser {
			continue
		}
		for _, p := range c.Parts {
			if p != nil && p.Text != "" {
				out = append(out, p.Text)
			}
		}
	}
	return out
}

// The optimizer shrinks what a turn sends, on copies: a later turn with it
// off sends the conversation exactly as stored (.agents/specs/008 OPT-02,
// OPT-03).
func TestOptimizerShrinksRequestsNotHistory(t *testing.T) {
	f := newEngine(t, textContent("one"), textContent("two"), textContent("three"))
	ctx := context.Background()
	drop := func(*session.Event) error { return nil }
	const first = "Hello, could you   check   this  "
	require.NoError(t, f.eng.Execute(ctx, "s", first, drop))
	require.NoError(t, f.eng.Execute(ctx, "s", "and   now   this", drop,
		WithOptimizer(optimizer.Settings{Enabled: true})))
	require.NoError(t, f.eng.Execute(ctx, "s", "done", drop))

	require.Len(t, f.llm.Requests, 3)
	assert.Equal(t, []string{first}, userTexts(f.llm.Requests[0].Contents), "off: unchanged")
	assert.Equal(t, []string{"check this", "and now this"}, userTexts(f.llm.Requests[1].Contents), "on: every prompt compressed")
	assert.Equal(t, []string{first, "and   now   this", "done"}, userTexts(f.llm.Requests[2].Contents), "the stored history kept everything")
}

// A failing optimizer sends the request as it was (OPT-07).
func TestOptimizerFailureSendsUnchanged(t *testing.T) {
	saved := applyOptimizer
	t.Cleanup(func() { applyOptimizer = saved })
	applyOptimizer = func(c []*genai.Content, _ optimizer.Settings, _ func(string) bool) ([]*genai.Content, optimizer.Stats, error) {
		return nil, optimizer.Stats{}, errors.New("boom")
	}
	in := []*genai.Content{genai.NewContentFromText("Please   keep", genai.RoleUser)}
	ctx := context.WithValue(context.Background(), runStateKey{}, &runState{sessionID: "s", optimizer: optimizer.Settings{Enabled: true}})
	e := &Engine{}
	assert.Same(t, &in[0], &e.optimize(ctx, in)[0])
	assert.Same(t, &in[0], &e.optimize(context.Background(), in)[0], "no run state: off")
}

// The optimizer reaches sub-agent runs, and prunes the noisy built-in
// tools and MCP tools only.
func TestOptimizerCarriedAndPrunable(t *testing.T) {
	st := &runState{optimizer: optimizer.Settings{Enabled: true, Mode: optimizer.ModeCoding}}
	assert.Equal(t, st.optimizer, st.child(5).optimizer)

	f := newEngine(t)
	assert.True(t, f.eng.prunable("run_shell_command"))
	assert.False(t, f.eng.prunable("read_file"), "not an MCP tool, not noisy")
	assert.False(t, (&Engine{}).prunable("mcp_tool"), "no tools: nothing from MCP")
}
