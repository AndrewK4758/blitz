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
	"fmt"
	"maps"
	"strings"

	"github.com/retail-cortex/blitz/pkg/textutil"
)

// prunableTools are the built-in tools whose output is noise-prone and never
// edited against (OPT-06). read_file, search, grep, glob and edit results
// are left alone: the agent needs their exact text.
var prunableTools = map[string]bool{
	"run_shell_command":         true,
	"manage_background_process": true,
	"web_fetch":                 true,
}

// exemptKeys are result keys never pruned, whatever the tool.
var exemptKeys = map[string]bool{"error": true, "path": true, "diagnostics": true}

// Prunable reports whether the built-in tool name's output may be pruned.
// The engine adds MCP tools on top.
func Prunable(name string) bool { return prunableTools[name] }

// headShare is how much of a truncated output is kept from its start; the
// rest comes from its end, where errors are.
const headShare = 0.3

// PruneText is tool output s with its noise removed (OPT-06): terminal
// escapes and carriage-return redraws, runs of blank lines, repeated lines,
// and then all but the first 30% and last 70% of maxChars.
func PruneText(s string, maxChars int) string {
	out := lastRedraws(textutil.StripANSI(s))
	out = textutil.CollapseNewlines(out, 2)
	out = foldRepeats(out)
	if maxChars <= 0 || len(out) <= maxChars {
		return out
	}
	head := int(float64(maxChars) * headShare)
	h, t := textutil.HeadTail(out, head, maxChars-head)
	omitted := len(out) - len(h) - len(t)
	pruned := fmt.Sprintf("%s\n\n[… %d chars (~%d tokens) omitted …]\n\n%s", h, omitted, textutil.EstimateTokensN(omitted), t)
	if len(pruned) >= len(out) {
		return out
	}
	return pruned
}

// lastRedraws keeps, of each line a terminal redrew with carriage returns
// (progress bars), what it showed last. CRLF line ends stay.
func lastRedraws(s string) string {
	if !strings.Contains(s, "\r") {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		body, crlf := strings.CutSuffix(l, "\r")
		if j := strings.LastIndexByte(body, '\r'); j >= 0 {
			body = body[j+1:]
		}
		if crlf {
			body += "\r"
		}
		lines[i] = body
	}
	return strings.Join(lines, "\n")
}

// foldRepeats replaces runs of three or more identical non-blank lines with
// the line and a note of how many more there were, when that is shorter.
func foldRepeats(s string) string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); {
		j := i + 1
		for j < len(lines) && lines[j] == lines[i] {
			j++
		}
		n := j - i
		out = append(out, lines[i])
		if n >= 3 && strings.TrimSpace(lines[i]) != "" {
			if note := fmt.Sprintf("[… previous line repeated %d more times]", n-1); (n-1)*(len(lines[i])+1) > len(note)+1 {
				out = append(out, note)
				i = j
				continue
			}
		}
		out = append(out, lines[i+1:j]...)
		i = j
	}
	return strings.Join(out, "\n")
}

// PruneToolOutput is result with each top-level string value pruned to
// maxChars, and how many characters that saved. result itself is never
// changed: a copy is returned when anything was pruned.
func PruneToolOutput(result map[string]any, maxChars int) (map[string]any, int) {
	out, saved := result, 0
	for k, v := range result {
		s, ok := v.(string)
		if !ok || s == "" || exemptKeys[k] {
			continue
		}
		p := PruneText(s, maxChars)
		if len(p) >= len(s) {
			continue
		}
		if saved == 0 {
			out = maps.Clone(result)
		}
		out[k] = p
		saved += len(s) - len(p)
	}
	return out, saved
}
