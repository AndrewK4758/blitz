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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/retail-cortex/blitz/pkg/config/configtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlanModeRefusesChangesButAllowsReading(t *testing.T) {
	f := newEngineWith(t, fixtureOpts{},
		toolCall("create_file", map[string]any{"path": "new.txt", "content": "x"}),
		toolCall("read_file", map[string]any{"path": "notes.txt"}),
		textContent("1. Do the thing"))
	os.WriteFile(filepath.Join(f.cfg.Tools.WorkspaceDir, "notes.txt"), []byte("existing notes"), 0o600)

	got, err := functionResponses(t, f.eng, "s", PlanPrompt("add a file"), WithPlanOnly())
	require.NoError(t, err)
	e, _ := got["create_file"]["error"].(string)
	require.Contains(t, e, "plan mode", "create_file not refused: %v", got["create_file"])
	_, err = os.Stat(filepath.Join(f.cfg.Tools.WorkspaceDir, "new.txt"))
	require.Error(t, err, "file created in plan mode")
	c, _ := got["read_file"]["content"].(string)
	require.Contains(t, c, "existing notes", "read_file blocked in plan mode: %v", got["read_file"])
}

func TestPlanModeCoversSubagents(t *testing.T) {
	f := newEngineWith(t, fixtureOpts{},
		toolCall("invoke_agent", map[string]any{"agent_name": "qa", "prompt": "write a test"}),
		toolCall("create_file", map[string]any{"path": "sub.txt", "content": "x"}), // the sub-agent tries to write
		textContent("sub-agent done"),
		textContent("plan ready"))
	_, err := functionResponses(t, f.eng, "s", PlanPrompt("tests"), WithPlanOnly())
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(f.cfg.Tools.WorkspaceDir, "sub.txt"))
	require.Error(t, err, "sub-agent wrote a file in plan mode")
	// The sub-agent really ran and was refused (not skipped): its second
	// model call carries the refusal of its create_file.
	refused := false
	for _, req := range f.llm.Requests {
		for _, c := range req.Contents {
			for _, p := range c.Parts {
				if r := p.FunctionResponse; r != nil && r.Name == "create_file" {
					e, _ := r.Response["error"].(string)
					refused = refused || strings.Contains(e, "plan mode")
				}
			}
		}
	}
	require.True(t, refused, "sub-agent's create_file was never attempted and refused")
}

func TestWithoutPlanModeToolsRunNormally(t *testing.T) {
	f := newEngineWith(t, fixtureOpts{cfg: configtest.RunTools},
		toolCall("create_file", map[string]any{"path": "new.txt", "content": "x"}),
		textContent("done"))
	_, err := functionResponses(t, f.eng, "s", "add a file")
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(f.cfg.Tools.WorkspaceDir, "new.txt"))
	require.NoError(t, err, "create_file did not run outside plan mode")
}

// Every primary agent has the workflow tools, whatever its tool list;
// sub-agents don't.
func TestPrimaryAgentsHaveWorkflowTools(t *testing.T) {
	f := newEngineWith(t, fixtureOpts{})
	require.NoError(t, f.eng.SetActiveAgent(context.Background(), "qa"))
	_, err := collect(t, f.eng, "s", "hi")
	require.NoError(t, err)
	var names []string
	for _, tl := range f.llm.Requests[0].Config.Tools {
		for _, d := range tl.FunctionDeclarations {
			names = append(names, d.Name)
		}
	}
	for _, want := range []string{"todo", "exit_plan_mode", "enter_plan_mode", "read_file"} {
		t.Run(want, func(t *testing.T) {
			assert.Contains(t, names, want, "qa lacks %s: %v", want, names)
		})
	}
	assert.NotContains(t, names, "apply_patch", "qa got a tool its list doesn't have")
}

// A turn whose agent entered plan mode refuses tools that change things.
func TestPlanGateRefusesWrites(t *testing.T) {
	assert.NotNil(t, planRefusal(&runState{}, true, "create_file", nil), "create_file allowed while planning")
	assert.Nil(t, planRefusal(&runState{}, true, "todo", nil), "todo refused while planning")
	assert.Nil(t, planRefusal(&runState{}, true, "graph_workspace", nil), "graph_workspace refused while planning")
	assert.True(t, PlanAllows("graph_workspace"))
	assert.Nil(t, planRefusal(&runState{}, false, "create_file", nil), "create_file refused outside plan mode")
	// The blitz tool's commands that read or open run while planning; those
	// that change don't (spec_060 DRV-70).
	assert.Nil(t, planRefusal(&runState{}, true, "blitz", map[string]any{"command": "connector list"}))
	assert.Nil(t, planRefusal(&runState{}, true, "blitz", map[string]any{"command": "open file"}))
	assert.Contains(t, planRefusal(&runState{}, true, "blitz", map[string]any{"command": "connector save"})["error"], "blitz connector save is disabled")
}

// Implements: ENG-30a, MCP-23.
func TestPlanAndAllowedToolsFilterRequestDeclarations(t *testing.T) {
	f := newEngineWith(t, fixtureOpts{},
		textContent("normal done"),
		toolCall("create_file", map[string]any{"path": "blocked.txt", "content": "x"}),
		textContent("plan done"),
		toolCall("read_file", map[string]any{"path": "notes.txt"}),
		textContent("allowed done"),
	)
	declaredNames := func(reqIdx int) []string {
		var names []string
		for _, tl := range f.llm.Requests[reqIdx].Config.Tools {
			for _, d := range tl.FunctionDeclarations {
				names = append(names, d.Name)
			}
		}
		return names
	}

	_, err := functionResponses(t, f.eng, "s-normal", "normal turn")
	require.NoError(t, err)
	require.Len(t, f.llm.Requests, 1)
	normalNames := declaredNames(0)

	// Plan-only mode keeps static tool declarations for prompt cache stability,
	// while beforeTool enforces the write refusal.
	planResp, err := functionResponses(t, f.eng, "s-plan", PlanPrompt("plan it"), WithPlanOnly())
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(f.llm.Requests), 3)
	assert.Equal(t, normalNames, declaredNames(1), "plan-only mode must preserve static tool declarations for prompt caching")
	assert.Contains(t, declaredNames(1), "create_file")
	assert.Contains(t, declaredNames(1), "replace_in_file")
	assert.Contains(t, declaredNames(1), "run_shell_command")
	planErr, _ := planResp["create_file"]["error"].(string)
	assert.Contains(t, planErr, "plan mode", "beforeTool must still refuse disallowed tools in plan-only mode")

	// WithAllowedTools keeps static tool declarations for prompt cache stability,
	// while beforeTool refuses tools outside the allowed list.
	allowedResp, err := functionResponses(t, f.eng, "s-allowed", "just grep", WithAllowedTools([]string{"grep"}))
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(f.llm.Requests), 5)
	assert.Equal(t, normalNames, declaredNames(3), "WithAllowedTools must preserve static tool declarations for prompt caching")
	assert.Contains(t, declaredNames(3), "read_file")
	assert.Contains(t, declaredNames(3), "grep")
	allowedErr, _ := allowedResp["read_file"]["error"].(string)
	assert.Contains(t, allowedErr, "isn't among the tools this command allows", "beforeTool must still refuse tools outside WithAllowedTools")
}

func TestAllowedToolsAliasesWorkflowToolsAndEmptyList(t *testing.T) {
	t.Run("aliases and workflow tools allowed while unlisted mutators refused", func(t *testing.T) {
		f := newEngineWith(t, fixtureOpts{},
			toolCall("read_file", map[string]any{"path": "notes.txt"}),
			toolCall("todo", map[string]any{"action": "list"}),
			toolCall("view_image", map[string]any{"path": "missing.png"}),
			toolCall("create_file", map[string]any{"path": "blocked.txt", "content": "x"}),
			textContent("done"),
		)
		require.NoError(t, os.WriteFile(filepath.Join(f.cfg.Tools.WorkspaceDir, "notes.txt"), []byte("hello"), 0o600))

		resp, err := functionResponses(t, f.eng, "s-alias", "check allowed aliases",
			WithAllowedTools([]string{"default_api:read_file", "ask_question"}))
		require.NoError(t, err)
		readContent, _ := resp["read_file"]["content"].(string)
		assert.Contains(t, readContent, "hello")
		todoErr, _ := resp["todo"]["error"].(string)
		assert.NotContains(t, todoErr, "isn't among the tools")
		imgErr, _ := resp["view_image"]["error"].(string)
		assert.NotContains(t, imgErr, "isn't among the tools", "default_api:read_file should allow view_image")
		createErr, _ := resp["create_file"]["error"].(string)
		assert.Contains(t, createErr, "isn't among the tools")
	})

	t.Run("empty list denies even workflow tools", func(t *testing.T) {
		f := newEngineWith(t, fixtureOpts{},
			toolCall("todo", map[string]any{"action": "list"}),
			textContent("done"),
		)
		resp, err := functionResponses(t, f.eng, "s-empty", "try todo", WithAllowedTools([]string{}))
		require.NoError(t, err)
		todoErr, _ := resp["todo"]["error"].(string)
		assert.Contains(t, todoErr, "allows no tools")
	})

	t.Run("unlisted mcp wildcard refuses native tools with pattern hint", func(t *testing.T) {
		f := newEngineWith(t, fixtureOpts{},
			toolCall("read_file", map[string]any{"path": "notes.txt"}),
			textContent("done"),
		)
		resp, err := functionResponses(t, f.eng, "s-mcp", "try read", WithAllowedTools([]string{"mcp__unlisted__*"}))
		require.NoError(t, err)
		readErr, _ := resp["read_file"]["error"].(string)
		assert.Contains(t, readErr, "mcp__unlisted__*")
	})
}
