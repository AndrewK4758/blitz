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
	"slices"
	"strings"
)

// WorkflowToolNames are the non-mutating coordination tools available to every
// primary agent and permitted whenever allowed-tools names at least one tool.
var WorkflowToolNames = []string{"todo", "ask_user_question", "enter_plan_mode", "exit_plan_mode", "recall_observation"}

// ToolAliases maps Claude Code and Antigravity CLI/IDE tool identifiers
// (lowercase, without default_api: or argument filters) to native Blitz tool names.
var ToolAliases = map[string][]string{
	// Claude Code aliases
	"bash":         {"run_shell_command", "manage_background_process"},
	"read":         {"read_file", "view_image", "view_document", "view_media"},
	"edit":         {"replace_in_file", "delete_snippet", "apply_patch"},
	"multiedit":    {"replace_in_file", "apply_patch"},
	"write":        {"create_file"},
	"grep":         {"grep"},
	"glob":         {"glob"},
	"ls":           {"list_files"},
	"webfetch":     {"web_fetch"},
	"websearch":    {"web_search"},
	"task":         {"invoke_agent", "list_agents"},
	"agent":        {"invoke_agent", "list_agents"},
	"notebookedit": {"notebook_edit"},
	"todowrite":    {"todo"},
	"skill":        {"activate_skill", "read_skill_file"},

	// Antigravity CLI and IDE aliases
	"read_file":                  {"read_file"},
	"view_file":                  {"read_file"},
	"view_file_outline":          {"lsp", "read_file"},
	"view_code_item":             {"lsp", "read_file"},
	"write_file":                 {"create_file"},
	"write_to_file":              {"create_file"},
	"edit_file":                  {"replace_in_file", "delete_snippet", "apply_patch"},
	"replace_file_content":       {"replace_in_file"},
	"multi_replace_file_content": {"replace_in_file", "apply_patch"},
	"run_command":                {"run_shell_command", "manage_background_process"},
	"command_status":             {"manage_background_process", "task_output"},
	"send_command_input":         {"manage_background_process"},
	"read_terminal":              {"manage_background_process"},
	"search_web":                 {"web_search"},
	"web_search":                 {"web_search"},
	"read_url_content":           {"web_fetch"},
	"fetch_url":                  {"web_fetch"},
	"grep_search":                {"grep"},
	"find_by_name":               {"glob", "list_files"},
	"list_dir":                   {"list_files"},
	"invoke_subagent":            {"invoke_agent", "list_agents"},
	"manage_subagents":           {"list_agents", "list_tasks", "stop_task"},
	"define_subagent":            {"list_agents"},
	"manage_task":                {"todo", "list_tasks", "task_output", "stop_task"},
	"update_steps":               {"todo"},
	"ask_question":               {"ask_user_question"},
	"enter_plan_mode":            {"enter_plan_mode"},
	"exit_plan_mode":             {"exit_plan_mode"},
	"recall_observation":         {"recall_observation"},
	"list_resources":             {"list_mcp_resources"},
	"read_resource":              {"read_mcp_resource"},
}

// knownBuiltinTools enumerates valid Blitz tool names (including conditionally
// enabled tools) so GetToolsForAgent avoids false unknown-tool warnings when a
// feature is disabled in configuration.
var knownBuiltinTools = map[string]bool{
	"activate_skill":            true,
	"agent_run_shell_command":   true,
	"apply_patch":               true,
	"ask_user_question":         true,
	"blitz":                     true,
	"browser":                   true,
	"create_file":               true,
	"create_job":                true,
	"delete_file":               true,
	"delete_snippet":            true,
	"edit":                      true,
	"enter_plan_mode":           true,
	"exit_plan_mode":            true,
	"export_docx":               true,
	"export_pdf":                true,
	"generate_audio":            true,
	"generate_image":            true,
	"glob":                      true,
	"graph_workspace":           true,
	"grep":                      true,
	"harness_evidence":          true,
	"harness_propose":           true,
	"install_secret_hook":       true,
	"invoke_agent":              true,
	"list_agents":               true,
	"list_files":                true,
	"list_jobs":                 true,
	"list_mcp_resources":        true,
	"list_or_search_skills":     true,
	"list_tasks":                true,
	"lsp":                       true,
	"manage_background_process": true,
	"notebook_edit":             true,
	"open_file":                 true,
	"open_page":                 true,
	"read_file":                 true,
	"read_mcp_resource":         true,
	"read_skill_file":           true,
	"recall_observation":        true,
	"recall_session":            true,
	"remember":                  true,
	"replace_in_file":           true,
	"run_shell_command":         true,
	"run_skill_script":          true,
	"save_global_experience":    true,
	"search_workspace":          true,
	"stop_task":                 true,
	"task_output":               true,
	"todo":                      true,
	"universal_constructor":     true,
	"view_document":             true,
	"view_image":                true,
	"view_media":                true,
	"web_fetch":                 true,
	"web_search":                true,
}

// cleanToolSpec strips optional parenthesized argument filters ("Bash(git *)")
// and Antigravity "default_api:" namespaces from raw tool declarations, also
// reporting whether an explicit "default_api:" namespace was present.
func cleanToolSpecWithNS(raw string) (clean string, defaultAPI bool) {
	n := raw
	if i := strings.IndexByte(n, '('); i >= 0 {
		n = n[:i]
	}
	n = strings.TrimSpace(n)
	if len(n) >= len("default_api:") && strings.EqualFold(n[:len("default_api:")], "default_api:") {
		n = strings.TrimSpace(n[len("default_api:"):])
		return n, true
	}
	return n, false
}

func cleanToolSpec(raw string) string {
	c, _ := cleanToolSpecWithNS(raw)
	return c
}

// ResolveToolAliases resolves a raw agent tool or SK-82a allowed-tools token to
// candidate native Blitz tool names (or returns the cleaned token when unaliased).
func ResolveToolAliases(raw string) []string {
	clean, isDefaultAPI := cleanToolSpecWithNS(raw)
	if clean == "" {
		return nil
	}
	lower := strings.ToLower(clean)
	if isDefaultAPI && lower == "read_file" {
		return []string{"read_file", "view_image", "view_document", "view_media"}
	}
	if mapped, ok := ToolAliases[lower]; ok {
		return slices.Clone(mapped)
	}
	return []string{clean}
}

// KnownToolName reports whether raw identifies a valid Blitz built-in tool, a
// cross-CLI alias, or an MCP pattern (used to avoid false warnings when a feature is off).
func KnownToolName(raw string) bool {
	clean := cleanToolSpec(raw)
	if clean == "" {
		return false
	}
	lower := strings.ToLower(clean)
	if knownBuiltinTools[lower] || len(ToolAliases[lower]) > 0 {
		return true
	}
	return strings.HasPrefix(lower, "mcp__")
}

// AllowsTool reports whether raw SK-82a patterns permit toolName under this
// Registry, resolving cross-CLI aliases, workflow tools, and live MCP server
// ownership via MCPManager.OriginalToolOf. Nil patterns mean unrestricted; an
// empty non-nil slice denies every tool.
func (r *Registry) AllowsTool(patterns []string, toolName string) bool {
	var mcpMgr *MCPManager
	if r != nil {
		mcpMgr = r.mcp
	}
	return allowsToolWithMCP(mcpMgr, patterns, toolName)
}

// StaticAllowsTool evaluates SK-82a patterns without a live Registry/MCPManager,
// used as fallback when runtime runs with e.toolReg == nil.
func StaticAllowsTool(patterns []string, toolName string) bool {
	return allowsToolWithMCP(nil, patterns, toolName)
}

func allowsToolWithMCP(mcpMgr *MCPManager, patterns []string, toolName string) bool {
	if patterns == nil {
		return true
	}
	if len(patterns) == 0 {
		return false
	}
	if slices.Contains(WorkflowToolNames, toolName) {
		return true
	}
	var mcpServer, mcpOrig string
	var hasMCP bool
	if mcpMgr != nil {
		mcpServer, mcpOrig, hasMCP = mcpMgr.OriginalToolOf(toolName)
	}
	for _, raw := range patterns {
		clean := cleanToolSpec(raw)
		if clean == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(clean), "mcp__") {
			if matchMCPPattern(clean, toolName, hasMCP, mcpServer, mcpOrig) {
				return true
			}
			continue
		}
		if clean == toolName {
			return true
		}
		for _, target := range ResolveToolAliases(raw) {
			if target == toolName {
				return true
			}
		}
	}
	return false
}

func matchMCPPattern(pattern, toolName string, hasMCP bool, server, origTool string) bool {
	if strings.EqualFold(pattern, "mcp__*") || strings.EqualFold(pattern, "mcp__") {
		return hasMCP || strings.HasPrefix(strings.ToLower(toolName), "mcp__")
	}
	rest := pattern[len("mcp__"):]
	if strings.HasSuffix(rest, "__*") {
		srvPat := strings.TrimSuffix(rest, "__*")
		if srvPat == "" {
			return hasMCP || strings.HasPrefix(strings.ToLower(toolName), "mcp__")
		}
		if hasMCP {
			return strings.EqualFold(server, srvPat)
		}
		return strings.HasPrefix(strings.ToLower(toolName), "mcp__"+strings.ToLower(srvPat)+"__")
	}
	if srvPat, toolPat, ok := strings.Cut(rest, "__"); ok && srvPat != "" && toolPat != "" {
		if hasMCP {
			return strings.EqualFold(server, srvPat) && origTool == toolPat
		}
		if !strings.HasPrefix(strings.ToLower(toolName), "mcp__") {
			return false
		}
		tSrv, tTool, ok := strings.Cut(toolName[len("mcp__"):], "__")
		return ok && strings.EqualFold(tSrv, srvPat) && tTool == toolPat
	}
	return false
}
