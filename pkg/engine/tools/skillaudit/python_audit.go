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

package skillaudit

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"strings"
)

var (
	pyDefRE        = regexp.MustCompile(`^(\s*)(?:async\s+)?def\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	pyBareExceptRE = regexp.MustCompile(`^\s*except\s*:`)
	pyMainGuardRE  = regexp.MustCompile(`^if\s+__name__\s*==\s*["']__main__["']\s*:`)
	pyPrintRE      = regexp.MustCompile(`\bprint\s*\(`)
	pyQuotedRE     = regexp.MustCompile(`"([^"\\]|\\.)*"|'([^'\\]|\\.)*'`)
)

func runPythonAudit(ctx context.Context, ws WorkspaceReader, opts auditOptions) (Report, error) {
	files, err := collectFiles(ctx, ws, opts.root, ".py")
	if err != nil {
		return Report{}, err
	}
	rep := Report{Analyzer: "python.audit", Root: opts.root}
	var fc findingCollector
	lits := newLiteralTracker()

	for _, rel := range files {
		if ctx.Err() != nil {
			return Report{}, ctx.Err()
		}
		src, skipped, err := readLimited(ws, rel)
		if err != nil || skipped {
			continue
		}
		rep.FilesScanned++
		auditPythonFile(rel, string(src), opts, &fc, lits)
	}

	lits.emit(&fc)
	rep.Findings = fc.findings
	rep.Truncated = fc.truncated
	return rep, nil
}

func auditPythonFile(rel, src string, opts auditOptions, fc *findingCollector, lits *literalTracker) {
	lines := strings.Split(src, "\n")
	maxLines := 450
	if opts.maxLines > 0 {
		maxLines = opts.maxLines
	}
	if len(lines) > maxLines {
		fc.add(Finding{
			File:     rel,
			Line:     1,
			Rule:     "monolithic-file",
			Severity: "warn",
			Message:  fmt.Sprintf("file has %d lines (limit %d); consider splitting into modules", len(lines), maxLines),
		})
	}

	base := path.Base(rel)
	isTestFile := strings.HasPrefix(base, "test_") || strings.HasSuffix(base, "_test.py") ||
		strings.Contains(rel, "/tests/") || strings.HasPrefix(rel, "tests/")

	type fnScope struct {
		name      string
		startLine int
		indent    int
		deepFound bool
		testBr    bool
	}
	var curFn *fnScope
	inMainGuard := false

	closeFn := func(endLine int) {
		if curFn == nil {
			return
		}
		if length := endLine - curFn.startLine + 1; length > 70 {
			fc.add(Finding{
				File:     rel,
				Line:     curFn.startLine,
				Rule:     "long-function",
				Severity: "warn",
				Message:  fmt.Sprintf("function %s is %d lines (limit 70)", curFn.name, length),
			})
		}
		curFn = nil
	}

	for idx, raw := range lines {
		lineNum := idx + 1
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := pyIndent(raw)
		if indent == 0 {
			inMainGuard = pyMainGuardRE.MatchString(trimmed)
		}
		if curFn != nil && indent <= curFn.indent && !pyDefRE.MatchString(raw) {
			closeFn(lineNum - 1)
		}

		if m := pyDefRE.FindStringSubmatch(raw); m != nil {
			closeFn(lineNum - 1)
			curFn = &fnScope{
				name:      m[2],
				startLine: lineNum,
				indent:    len(m[1]),
			}
			continue
		}

		if curFn != nil {
			relDepth := (indent - curFn.indent) / 4
			if relDepth >= 5 && !curFn.deepFound {
				curFn.deepFound = true
				fc.add(Finding{
					File:     rel,
					Line:     lineNum,
					Rule:     "deep-nesting",
					Severity: "warn",
					Message:  fmt.Sprintf("function %s has nesting depth >= 5 levels; consider early returns or helpers", curFn.name),
				})
			}
			if isTestFile && strings.HasPrefix(curFn.name, "test_") && !curFn.testBr {
				if strings.HasPrefix(trimmed, "if ") || strings.HasPrefix(trimmed, "else:") ||
					strings.HasPrefix(trimmed, "try:") || strings.HasPrefix(trimmed, "except") {
					curFn.testBr = true
					fc.add(Finding{
						File:     rel,
						Line:     lineNum,
						Rule:     "test-branching",
						Severity: "info",
						Message:  fmt.Sprintf("branching inside %s; consider @pytest.mark.parametrize or pytest.raises", curFn.name),
					})
				}
			}
		}

		if pyBareExceptRE.MatchString(raw) {
			fc.add(Finding{
				File:     rel,
				Line:     lineNum,
				Rule:     "bare-except",
				Severity: "warn",
				Message:  "bare `except:` catches SystemExit/KeyboardInterrupt; catch a specific exception",
			})
		}
		if !isTestFile && !inMainGuard && pyPrintRE.MatchString(raw) {
			fc.add(Finding{
				File:     rel,
				Line:     lineNum,
				Rule:     "library-print",
				Severity: "info",
				Message:  "print() in library code outside __main__; use logging or return structured values",
			})
		}

		for _, m := range pyQuotedRE.FindAllString(raw, -1) {
			if len(m) >= 2 {
				lits.record(m[1:len(m)-1], rel, lineNum)
			}
		}
	}
	closeFn(len(lines))
}

func pyIndent(line string) int {
	n := 0
	for _, r := range line {
		if r == ' ' {
			n++
		} else if r == '\t' {
			n += 4
		} else {
			break
		}
	}
	return n
}
