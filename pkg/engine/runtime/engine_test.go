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
	"strings"
	"testing"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/agents"
	"github.com/retail-cortex/blitz/pkg/engine/skills"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

func TestEngineExecution(t *testing.T) {
	ctx := context.Background()
	cfg := config.DefaultConfig()

	agentReg, err := agents.NewRegistry()
	require.NoError(t, err, "failed to create agent registry")

	skillProv, err := skills.NewProvider()
	require.NoError(t, err, "failed to create skill provider")

	toolReg, err := tools.NewRegistry(cfg, agentReg, skillProv)
	require.NoError(t, err, "failed to create tool registry")

	mockModel := NewMockLLM("mock-model",
		genai.NewContentFromText("Wrote the code.", genai.RoleModel),
	)

	eng, err := NewEngine(ctx, cfg, agentReg, skillProv, toolReg, mockModel)
	require.NoError(t, err, "failed to create engine")

	assert.Equal(t, "blitz", eng.ActiveAgent(), "expected active agent 'blitz', got '%s'", eng.ActiveAgent())

	var observedTexts []string
	err = eng.Execute(ctx, "session-1", "Write a hello world program", func(ev *session.Event) error {
		if ev.Content != nil {
			for _, part := range ev.Content.Parts {
				if part.Text != "" {
					observedTexts = append(observedTexts, part.Text)
				}
			}
		}
		return nil
	})

	require.NoError(t, err, "engine execution failed")

	joined := strings.Join(observedTexts, " ")
	assert.Contains(t, joined, "Wrote the code.", "expected output to contain 'Wrote the code.', got: %s", joined)

	// Test switching agent to helios
	err = eng.SetActiveAgent(ctx, "helios")
	require.NoError(t, err, "failed to switch agent to helios")
	assert.Equal(t, "helios", eng.ActiveAgent(), "expected active agent 'helios', got '%s'", eng.ActiveAgent())
}

// A specialist that loads skills sees the skills offered to it; one that
// can't, sees none (and the primary agent's index is the same list).
func TestSkillIndex(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Skills.Enabled = true
	agentReg, err := agents.NewRegistry()
	require.NoError(t, err)
	skillProv, err := skills.NewProvider()
	require.NoError(t, err)
	toolReg, err := tools.NewRegistry(cfg, agentReg, skillProv)
	require.NoError(t, err)
	eng, err := NewEngine(context.Background(), cfg, agentReg, skillProv, toolReg, NewMockLLM("mock-model"))
	require.NoError(t, err)

	coder, _ := agentReg.Get("coder")
	text := eng.subInstruction(coder)
	assert.Contains(t, text, "## Available Agent Skills:")
	for _, name := range []string{"**go**", "**python**", "**typescript**", "**react**", "**sql**", "**playwright**", "**python-uv**"} {
		assert.Contains(t, text, name)
	}
	qa, _ := agentReg.Get("qa")
	assert.NotContains(t, eng.subInstruction(qa), "## Available Agent Skills:", "qa can't activate skills")
	for _, name := range []string{"**go**", "**typescript**", "**sql**"} {
		assert.Contains(t, eng.skillIndex("blitz"), name)
	}

	cfg.Skills.Enabled = false
	assert.Empty(t, eng.skillIndex("blitz"))
}

func TestRunStateChildInheritsConversationModel(t *testing.T) {
	convLLM := NewMockLLM("conversation-model")
	parent := &runState{
		sessionID:         "sess-1",
		conversationModel: convLLM,
	}
	child := parent.child(10)
	assert.Equal(t, "sess-1", child.sessionID)
	assert.Same(t, convLLM, child.conversationModel)
	assert.Equal(t, 10, child.maxTurns)
}

func TestReasoningOnlyFinishRecovery(t *testing.T) {
	thoughtOnly := func(s string) *genai.Content {
		return &genai.Content{
			Role:  genai.RoleModel,
			Parts: []*genai.Part{{Text: s, Thought: true}},
		}
	}
	sigOnly := &genai.Content{
		Role:  genai.RoleModel,
		Parts: []*genai.Part{{ThoughtSignature: []byte("sig-only")}},
	}
	thoughtPlusWhitespace := func(s string) *genai.Content {
		return &genai.Content{
			Role: genai.RoleModel,
			Parts: []*genai.Part{
				{Text: s, Thought: true},
				{Text: "   \n"},
			},
		}
	}
	thoughtPlusText := &genai.Content{
		Role: genai.RoleModel,
		Parts: []*genai.Part{
			{Text: "plan", Thought: true},
			{Text: "Final answer."},
		},
	}

	tests := []struct {
		name        string
		responses   []*genai.Content
		maxTurns    int
		wantCalls   int
		wantVisible string
		wantErrIs   error
	}{
		{
			name:        "thought-only finish recovers to visible answer on retry",
			responses:   []*genai.Content{thoughtOnly("thinking..."), textContent("Recovered answer.")},
			wantCalls:   2,
			wantVisible: "Recovered answer.",
		},
		{
			name:        "thought signature only recovers on retry",
			responses:   []*genai.Content{sigOnly, textContent("Visible after sig.")},
			wantCalls:   2,
			wantVisible: "Visible after sig.",
		},
		{
			name:        "thought plus whitespace-only text recovers via Engine guard",
			responses:   []*genai.Content{thoughtPlusWhitespace("thinking..."), textContent("Recovered from whitespace.")},
			wantCalls:   2,
			wantVisible: "Recovered from whitespace.",
		},
		{
			name:        "exhausts maxReasoningRecoveries cleanly without infinite loop",
			responses:   []*genai.Content{thoughtPlusWhitespace("t1"), thoughtPlusWhitespace("t2"), thoughtPlusWhitespace("t3"), textContent("should not reach")},
			wantCalls:   1 + maxReasoningRecoveries,
			wantVisible: "",
		},
		{
			name:      "maxTurns stops recovery",
			responses: []*genai.Content{thoughtOnly("t1"), thoughtOnly("t2"), textContent("should not reach")},
			maxTurns:  2,
			wantCalls: 2,
			wantErrIs: api.ErrMaxTurns,
		},
		{
			name:        "normal visible text does not trigger recovery",
			responses:   []*genai.Content{thoughtPlusText, textContent("extra")},
			wantCalls:   1,
			wantVisible: "Final answer.",
		},
		{
			name: "tool call does not trigger recovery",
			responses: []*genai.Content{
				{
					Role: genai.RoleModel,
					Parts: []*genai.Part{
						{Text: "thinking before tool", Thought: true},
						{FunctionCall: &genai.FunctionCall{Name: "list_files", Args: map[string]any{"path": "."}}},
					},
				},
				textContent("Listed."),
			},
			wantCalls:   2,
			wantVisible: "Listed.",
		},
		{
			name: "tool call followed by thought-only finish recovers to visible answer",
			responses: []*genai.Content{
				{
					Role:  genai.RoleModel,
					Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "list_files", Args: map[string]any{"path": "."}}}},
				},
				thoughtOnly("analyzing tool result..."),
				textContent("All done after tool."),
			},
			wantCalls:   3,
			wantVisible: "All done after tool.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newEngineWith(t, fixtureOpts{}, tt.responses...)
			f.llm.Usage = &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 100, CandidatesTokenCount: 20}
			var opts []ExecOption
			if tt.maxTurns > 0 {
				opts = append(opts, WithMaxTurns(tt.maxTurns))
			}
			var visible []string
			err := f.eng.Execute(context.Background(), "s-rec", "go", func(ev *session.Event) error {
				if ev != nil && ev.Author != "user" && !ev.Partial && ev.Content != nil {
					for _, p := range ev.Content.Parts {
						if p != nil && !p.Thought && strings.TrimSpace(p.Text) != "" {
							visible = append(visible, p.Text)
						}
					}
				}
				return nil
			}, opts...)
			if tt.wantErrIs != nil {
				require.ErrorIs(t, err, tt.wantErrIs)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.wantCalls, f.llm.Calls())
			assert.Equal(t, tt.wantVisible, strings.Join(visible, ""))
			u := f.eng.Usage("s-rec")
			assert.Equal(t, tt.wantCalls, u.Calls, "usage must account for recovery calls too")
		})
	}
}
