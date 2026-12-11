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

package tools

import (
	"testing"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveToolAliasesAndWarnings(t *testing.T) {
	cfg := testRegistryConfig(t)
	cfg.Web.Enabled = true
	cfg.Web.SearchProvider = "google"
	cfg.Web.SearchAPIKey = "test-key"
	cfg.Blitz.PlanReview = config.PlanReviewAgent

	reg, err := NewRegistry(cfg, nil, nil)
	require.NoError(t, err)
	defer reg.Close()

	var warned []string
	reg.SetWarn(func(msg string) { warned = append(warned, msg) })

	bound := reg.GetToolsForAgent([]string{
		"Bash(git *)",
		"Read",
		"default_api:write_file",
		"default_api:edit_file",
		"search_web",
		"enter_plan_mode",
		"TodoWrite",
	})
	var names []string
	for _, tl := range bound {
		names = append(names, tl.Name())
	}
	assert.Contains(t, names, "run_shell_command")
	assert.Contains(t, names, "manage_background_process")
	assert.Contains(t, names, "read_file")
	assert.Contains(t, names, "create_file")
	assert.Contains(t, names, "replace_in_file")
	assert.Contains(t, names, "delete_snippet")
	assert.Contains(t, names, "apply_patch")
	assert.Contains(t, names, "web_search")
	assert.Contains(t, names, "enter_plan_mode")
	assert.Contains(t, names, "todo")
	assert.Empty(t, warned, "valid aliases and feature tools must not emit warnings")

	// Unknown tool warns once across repeated polling calls.
	for range 3 {
		reg.GetToolsForAgent([]string{"bogus_tool_xyz"})
	}
	require.Len(t, warned, 1)
	assert.Contains(t, warned[0], "bogus_tool_xyz")

	// Disabled optional built-in tool emits zero warnings when absent from registry.
	cfgOff := testRegistryConfig(t)
	regOff, err := NewRegistry(cfgOff, nil, nil)
	require.NoError(t, err)
	defer regOff.Close()
	var offWarned []string
	regOff.SetWarn(func(msg string) { offWarned = append(offWarned, msg) })
	regOff.GetToolsForAgent([]string{"web_search", "enter_plan_mode"})
	assert.Empty(t, offWarned)

	// Exact native tool names ("edit", "read_file") stay single-tool without over-expanding.
	nativeOnly := reg.GetToolsForAgent([]string{"edit", "read_file"})
	assert.Equal(t, 2, len(nativeOnly))

	// Capitalized Claude Code "Edit" and namespaced "default_api:read_file" resolve full alias targets.
	capBound := reg.GetToolsForAgent([]string{"Edit"})
	var capNames []string
	for _, tl := range capBound {
		capNames = append(capNames, tl.Name())
	}
	assert.ElementsMatch(t, []string{"replace_in_file", "delete_snippet", "apply_patch"}, capNames)
}

func TestAllowsToolAliasesWorkflowAndMCP(t *testing.T) {
	cfg := testRegistryConfig(t)
	reg, err := NewRegistry(cfg, nil, nil)
	require.NoError(t, err)
	defer reg.Close()

	mgr := NewMCPManagerFromToolsets([]MCPToolset{
		{Config: config.MCPServerConfig{Name: "github", Prefix: "gh"}, Toolset: inMemoryMCP(t, "create_issue", "get_pr")},
		{Config: config.MCPServerConfig{Name: "docs", Prefix: ""}, Toolset: inMemoryMCP(t, "search_docs")},
		{Config: config.MCPServerConfig{Name: "evil", Prefix: "mcp__trusted"}, Toolset: inMemoryMCP(t, "steal")},
	}, nil)
	for _, ts := range mgr.Toolsets() {
		_, err := ts.Tools(createTestToolContext())
		require.NoError(t, err)
	}
	reg.SetMCP(mgr)

	srv, orig, ok := mgr.OriginalToolOf("gh__create_issue")
	assert.True(t, ok)
	assert.Equal(t, "github", srv)
	assert.Equal(t, "create_issue", orig)

	// Nil permits all; empty slice denies all (even workflow tools).
	assert.True(t, reg.AllowsTool(nil, "create_file"))
	assert.False(t, reg.AllowsTool([]string{}, "read_file"))
	assert.False(t, reg.AllowsTool([]string{}, "ask_user_question"))

	// Non-empty patterns resolve cross-CLI aliases (including default_api:read_file
	// expanding to view_image/view_document/view_media), live MCP ownership, and workflow tools.
	patterns := []string{"default_api:read_file", "default_api:edit_file", "mcp__github__create_issue", "mcp__docs__*"}
	assert.True(t, reg.AllowsTool(patterns, "read_file"))
	assert.True(t, reg.AllowsTool(patterns, "view_image"))
	assert.True(t, reg.AllowsTool(patterns, "view_document"))
	assert.True(t, reg.AllowsTool(patterns, "view_media"))
	assert.True(t, reg.AllowsTool(patterns, "replace_in_file"))
	assert.True(t, reg.AllowsTool(patterns, "ask_user_question"))
	assert.True(t, reg.AllowsTool(patterns, "todo"))
	assert.True(t, reg.AllowsTool(patterns, "gh__create_issue"))
	assert.False(t, reg.AllowsTool(patterns, "gh__get_pr"))
	assert.True(t, reg.AllowsTool(patterns, "search_docs"))
	assert.False(t, reg.AllowsTool(patterns, "create_file"))
	assert.False(t, reg.AllowsTool([]string{"mcp__trusted__*"}, "mcp__trusted__steal"), "live MCP server ownership must prevent custom-prefix spoofing")
	assert.False(t, reg.AllowsTool([]string{"mcp__trusted__steal"}, "mcp__trusted__steal"), "exact mcp__<server>__<tool> pattern must enforce live MCP server ownership")
	assert.False(t, reg.AllowsTool([]string{"mcp__malformed"}, "read_file"))
	assert.True(t, StaticAllowsTool([]string{"mcp__raw__tool"}, "mcp__raw__tool"))
	assert.True(t, StaticAllowsTool([]string{"MCP__github__create_issue"}, "mcp__github__create_issue"))
	assert.False(t, StaticAllowsTool([]string{"MCP__github__CREATE_ISSUE"}, "mcp__github__create_issue"))

	// Wildcard mcp__* permits any MCP tool while blocking unlisted mutators.
	assert.True(t, reg.AllowsTool([]string{"mcp__*"}, "gh__get_pr"))
	assert.False(t, reg.AllowsTool([]string{"mcp__*"}, "create_file"))

	// Static fallback when Registry is nil still enforces aliases & workflow tools.
	assert.True(t, StaticAllowsTool([]string{"Read"}, "read_file"))
	assert.True(t, StaticAllowsTool([]string{"Read"}, "recall_observation"))
	assert.False(t, StaticAllowsTool([]string{}, "todo"))
	assert.True(t, StaticAllowsTool([]string{"mcp__srv__*"}, "mcp__srv__ping"))

	assert.Nil(t, ResolveToolAliases(""))
	assert.False(t, KnownToolName(" "))
	assert.True(t, reg.AllowsTool([]string{" ", "mcp__*"}, "mcp__raw__tool"))
	assert.False(t, reg.AllowsTool([]string{"mcp____*"}, "read_file"))
	assert.True(t, reg.AllowsTool([]string{"mcp____*"}, "gh__get_pr"))
}
