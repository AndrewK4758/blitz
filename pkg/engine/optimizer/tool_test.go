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
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
)

// goTestLog is a long, coloured `go test` run whose failure is at the end.
func goTestLog() string {
	var b strings.Builder
	b.WriteString("\x1b[1m=== RUN   TestEverything\x1b[0m\n")
	for i := range 400 {
		fmt.Fprintf(&b, "\x1b[32m--- PASS: TestCase%03d (0.00s)\x1b[0m\n", i)
	}
	b.WriteString("\n\n\n\n")
	b.WriteString("\x1b[31m--- FAIL: TestRetry (0.01s)\x1b[0m\n")
	b.WriteString("    retry_test.go:42: want 3 attempts, got 2\n")
	b.WriteString("FAIL\nFAIL\tgithub.com/x/retry\t0.012s\n")
	return b.String()
}

func TestPruneTextGoTestLog(t *testing.T) {
	log := goTestLog()
	got := PruneText(log, 2000)
	assert.NotContains(t, got, "\x1b", "ANSI escapes are stripped")
	assert.Contains(t, got, "=== RUN   TestEverything", "the head survives")
	assert.True(t, strings.HasSuffix(got, "--- FAIL: TestRetry (0.01s)\n    retry_test.go:42: want 3 attempts, got 2\nFAIL\nFAIL\tgithub.com/x/retry\t0.012s\n"), "the failure at the end survives")
	assert.Regexp(t, `\[… \d+ chars \(~\d+ tokens\) omitted …\]`, got)
	assert.Less(t, len(got), 2100, "the result is about the budget")
	assert.NotContains(t, got, "\n\n\n\n", "blank-line runs are collapsed")
}

func TestPruneTextSmall(t *testing.T) {
	assert.Equal(t, "ok\n", PruneText("ok\n", 100), "clean output is unchanged")
	assert.Equal(t, "a\n\nb", PruneText("a\n\n\n\nb", 0), "no budget still cleans")
	assert.Equal(t, "100%\r\ndone", PruneText("10%\r50%\r100%\r\ndone", 100), "redraws keep what was shown last")
	shortOver := strings.Repeat("x", 105)
	assert.Equal(t, shortOver, PruneText(shortOver, 100), "truncation is skipped when the marker would make output longer")
}

func TestPruneTextUTF8(t *testing.T) {
	s := strings.Repeat("日本語のテキスト", 500)
	got := PruneText(s, 101)
	assert.True(t, utf8.ValidString(got), "truncation lands on rune boundaries")
}

func TestFoldRepeats(t *testing.T) {
	frame := "    at Recurse (recurse.js:10:5)"
	in := "start\n" + strings.Repeat(frame+"\n", 50) + "end"
	assert.Equal(t, "start\n"+frame+"\n[… previous line repeated 49 more times]\nend", foldRepeats(in))
	assert.Equal(t, "a\na\na\nb", foldRepeats("a\na\na\nb"), "a short run stays when the note would be longer")
	assert.Equal(t, "x\nx\ny", foldRepeats("x\nx\ny"), "two repeats stay")
	assert.Equal(t, "\n\n\n", foldRepeats("\n\n\n"), "blank lines are not folded")
}

func TestPruneToolOutput(t *testing.T) {
	long := strings.Repeat("line of output\n", 1000)
	result := map[string]any{
		"output":      long,
		"error":       long,
		"path":        "/tmp/\x1b[31mx",
		"diagnostics": long,
		"exit_code":   1,
		"empty":       "",
	}
	out, saved := PruneToolOutput(result, 400)
	assert.Positive(t, saved)
	assert.Equal(t, long, result["output"], "the input map is not changed")
	assert.Less(t, len(out["output"].(string)), len(long))
	assert.Equal(t, long, out["error"], "exempt keys stay")
	assert.Equal(t, long, out["diagnostics"])
	assert.Equal(t, "/tmp/\x1b[31mx", out["path"])
	assert.Equal(t, 1, out["exit_code"])

	clean := map[string]any{"output": "fine"}
	out, saved = PruneToolOutput(clean, 400)
	assert.Zero(t, saved)
	assert.Equal(t, clean, out)
}

func TestPrunable(t *testing.T) {
	assert.True(t, Prunable("run_shell_command"))
	assert.True(t, Prunable("web_fetch"))
	assert.True(t, Prunable("manage_background_process"))
	assert.False(t, Prunable("read_file"), "files are edited against")
	assert.False(t, Prunable("grep"))
}
