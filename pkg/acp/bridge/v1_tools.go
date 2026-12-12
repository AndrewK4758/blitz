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

package bridge

import (
	"fmt"
	"path/filepath"
	"strings"

	acp "github.com/coder/acp-go-sdk"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

func inferToolKind(name string) acp.ToolKind {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "read_file", "view_image", "view_document", "list_files", "read_skill_file", "recall_observation":
		return acp.ToolKindRead
	case "create_file", "replace_in_file", "apply_patch", "notebook_edit", "delete_snippet":
		return acp.ToolKindEdit
	case "delete_file":
		return acp.ToolKindDelete
	case "glob", "grep", "search_workspace", "graph_workspace", "lsp", "list_or_search_skills":
		return acp.ToolKindSearch
	case "run_shell_command", "manage_background_process", "run_skill_script":
		return acp.ToolKindExecute
	case "web_fetch", "browser", "web_search":
		return acp.ToolKindFetch
	case "think", "plan", "todo_write", "todo":
		return acp.ToolKindThink
	default:
		return acp.ToolKindOther
	}
}

func actionKindToToolKind(tool string, kind pb.ActionKind) acp.ToolKind {
	switch kind {
	case pb.ActionKind_ACTION_KIND_COMMAND:
		return acp.ToolKindExecute
	case pb.ActionKind_ACTION_KIND_WRITE:
		return acp.ToolKindEdit
	case pb.ActionKind_ACTION_KIND_DELETE:
		return acp.ToolKindDelete
	case pb.ActionKind_ACTION_KIND_NETWORK:
		return acp.ToolKindFetch
	default:
		return inferToolKind(tool)
	}
}

func formatToolTitle(name string, args map[string]any) string {
	for _, key := range []string{"path", "command", "query", "pattern", "url", "directory"} {
		if s, ok := args[key].(string); ok && strings.TrimSpace(s) != "" {
			val := strings.TrimSpace(s)
			if len(val) > 80 {
				val = val[:77] + "..."
			}
			return fmt.Sprintf("%s: %s", name, val)
		}
	}
	return name
}

func extractToolLocations(cwd string, args map[string]any) []acp.ToolCallLocation {
	pathVal, _ := args["path"].(string)
	if strings.TrimSpace(pathVal) == "" {
		pathVal, _ = args["directory"].(string)
	}
	if strings.TrimSpace(pathVal) == "" {
		return nil
	}
	resolved := resolveLocationPath(cwd, pathVal)
	loc := acp.ToolCallLocation{Path: resolved}
	if line := int64FromAny(args["start_line"]); line > 0 {
		loc.Line = acp.Ptr(line)
	} else if line := int64FromAny(args["line"]); line > 0 {
		loc.Line = acp.Ptr(line)
	}
	return []acp.ToolCallLocation{loc}
}

func resolveLocationPath(cwd, p string) string {
	p = strings.TrimSpace(p)
	if filepath.IsAbs(p) || cwd == "" {
		return filepath.Clean(p)
	}
	return filepath.Join(cwd, p)
}

func isToolError(result map[string]any) bool {
	if result == nil {
		return false
	}
	if errVal, ok := result["error"]; ok && errVal != nil {
		if s, isStr := errVal.(string); !isStr || strings.TrimSpace(s) != "" {
			return true
		}
	}
	if okVal, exists := result["success"]; exists {
		if b, isBool := okVal.(bool); isBool && !b {
			return true
		}
	}
	return false
}

func extractToolResultContent(cwd string, result map[string]any) []acp.ToolCallContent {
	if len(result) == 0 {
		return nil
	}
	if content := extractNewTextDiff(cwd, result); len(content) > 0 {
		return content
	}
	if content := extractUnifiedDiff(cwd, result); len(content) > 0 {
		return content
	}
	for _, key := range []string{"output", "content", "error"} {
		if s, ok := result[key].(string); ok && strings.TrimSpace(s) != "" {
			return []acp.ToolCallContent{acp.ToolContent(acp.TextBlock(s))}
		}
	}
	return nil
}

func extractNewTextDiff(cwd string, result map[string]any) []acp.ToolCallContent {
	pathVal, _ := result["path"].(string)
	newText, hasNew := result["new_text"].(string)
	if pathVal == "" || !hasNew {
		return nil
	}
	resolved := resolveLocationPath(cwd, pathVal)
	if oldText, hasOld := result["old_text"].(string); hasOld {
		return []acp.ToolCallContent{acp.ToolDiffContent(resolved, newText, oldText)}
	}
	return []acp.ToolCallContent{acp.ToolDiffContent(resolved, newText)}
}

func extractUnifiedDiff(cwd string, result map[string]any) []acp.ToolCallContent {
	diffVal, ok := result["diff"].(string)
	if !ok || strings.TrimSpace(diffVal) == "" {
		return nil
	}
	if pathVal, _ := result["path"].(string); pathVal != "" {
		return []acp.ToolCallContent{acp.ToolDiffContent(resolveLocationPath(cwd, pathVal), diffVal)}
	}
	return []acp.ToolCallContent{acp.ToolContent(acp.TextBlock(diffVal))}
}

func buildPermissionToolCall(cwd string, ev ApprovalEvent) acp.ToolCallUpdate {
	title := ev.Tool
	if ev.Detail != "" {
		title = fmt.Sprintf("%s: %s", ev.Tool, ev.Detail)
	}

	var locs []acp.ToolCallLocation
	for _, t := range ev.Targets {
		if strings.HasPrefix(t, "/") || strings.Contains(t, string(filepath.Separator)) {
			locs = append(locs, acp.ToolCallLocation{Path: resolveLocationPath(cwd, t)})
		}
	}

	var content []acp.ToolCallContent
	if strings.TrimSpace(ev.Diff) != "" {
		if len(locs) > 0 {
			content = append(content, acp.ToolDiffContent(locs[0].Path, ev.Diff))
		} else {
			content = append(content, acp.ToolContent(acp.TextBlock(ev.Diff)))
		}
	} else if ev.Detail != "" {
		content = append(content, acp.ToolContent(acp.TextBlock(ev.Detail)))
	}

	tc := acp.ToolCallUpdate{
		ToolCallId: acp.ToolCallId(ev.ToolCallID),
		Title:      acp.PatchSet(title),
		Name:       acp.PatchSet(ev.Tool),
		Kind:       acp.PatchSet(actionKindToToolKind(ev.Tool, ev.Kind)),
		Status:     acp.PatchSet(acp.ToolCallStatusPending),
	}
	if len(locs) > 0 {
		tc.Locations = acp.PatchSet(locs)
	}
	if len(content) > 0 {
		tc.Content = acp.PatchSet(content)
	}
	return tc
}

func int64FromAny(v any) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	default:
		return 0
	}
}
