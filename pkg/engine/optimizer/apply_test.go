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

package optimizer

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genai"
)

func conversation() []*genai.Content {
	return []*genai.Content{
		{Role: genai.RoleUser, Parts: []*genai.Part{{Text: "Please   run   the tests  "}}},
		{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "Sure,   running."}, {FunctionCall: &genai.FunctionCall{Name: "run_shell_command"}}}},
		{Role: genai.RoleUser, Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{
			Name: "run_shell_command", Response: map[string]any{"output": "\x1b[31mFAIL\x1b[0m\n"},
		}}}},
		{Role: genai.RoleUser, Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{
			Name: "read_file", Response: map[string]any{"content": "\x1b[31mkept\x1b[0m"},
		}}}},
		nil,
	}
}

func TestApplyDisabled(t *testing.T) {
	in := conversation()
	out, st, err := Apply(in, Settings{Mode: ModeCoding}, nil)
	require.NoError(t, err)
	assert.Zero(t, st.Total())
	assert.Same(t, &in[0], &out[0], "off, the very same slice comes back")

	out, _, err = Apply(nil, Settings{Enabled: true}, nil)
	require.NoError(t, err)
	assert.Nil(t, out)
}

func TestApplyGeneral(t *testing.T) {
	in := conversation()
	out, st, err := Apply(in, Settings{Enabled: true}, nil)
	require.NoError(t, err)
	require.Len(t, out, len(in))
	assert.Equal(t, "run the tests", out[0].Parts[0].Text)
	assert.Equal(t, "Sure,   running.", out[1].Parts[0].Text, "model text is not the user's prompt")
	assert.Same(t, in[1], out[1], "unchanged messages are shared, not copied")
	assert.Equal(t, "FAIL\n", out[2].Parts[0].FunctionResponse.Response["output"])
	assert.Same(t, in[3], out[3], "read_file results are left alone")
	assert.Nil(t, out[4])
	assert.Positive(t, st.PromptChars)
	assert.Positive(t, st.ToolChars)
	assert.Equal(t, st.PromptChars+st.ToolChars, st.Total())

	// Nothing in the input changed (OPT-03).
	fresh := conversation()
	for i := range fresh[:4] {
		assert.Equal(t, fresh[i], in[i], "message %d is as it was", i)
	}
}

func TestApplyCoding(t *testing.T) {
	in := []*genai.Content{{Role: genai.RoleUser, Parts: []*genai.Part{
		{Text: "Please fix   \n```go\nx  :=  1   \n```"},
		{Text: "deep thought   ", Thought: true},
	}}}
	out, st, err := Apply(in, Settings{Enabled: true, Mode: ModeCoding}, nil)
	require.NoError(t, err)
	assert.Equal(t, "fix\n```go\nx  :=  1   \n```", out[0].Parts[0].Text)
	assert.Same(t, in[0].Parts[1], out[0].Parts[1], "thoughts are not prompts")
	assert.Equal(t, len("Please fix   \n")-len("fix\n"), st.PromptChars)
}

func TestApplyPrunableHook(t *testing.T) {
	in := []*genai.Content{{Role: genai.RoleUser, Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{
		Name: "mcp_logs", Response: map[string]any{"text": strings.Repeat("x", 100) + "\x1b[0m"},
	}}}}}
	out, st, err := Apply(in, Settings{Enabled: true}, func(name string) bool { return name == "mcp_logs" })
	require.NoError(t, err)
	assert.Equal(t, strings.Repeat("x", 100), out[0].Parts[0].FunctionResponse.Response["text"])
	assert.Equal(t, 4, st.ToolChars)

	nilResp := []*genai.Content{{Role: genai.RoleUser, Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{Name: "web_fetch"}}}}}
	out, _, err = Apply(nilResp, Settings{Enabled: true}, nil)
	require.NoError(t, err)
	assert.Same(t, &nilResp[0], &out[0])
}

func TestApplyRecovers(t *testing.T) {
	in := conversation()
	out, st, err := Apply(in, Settings{Enabled: true}, func(string) bool { panic("boom") })
	require.Error(t, err, "a panic is reported (OPT-07)")
	assert.Contains(t, err.Error(), "boom")
	assert.Zero(t, st.Total())
	assert.Same(t, &in[0], &out[0], "and the contents go out unchanged")
}
