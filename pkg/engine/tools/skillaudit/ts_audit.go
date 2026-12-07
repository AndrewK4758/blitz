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
	tsFnStartRE     = regexp.MustCompile(`(?:^|\s)(?:export\s+)?(?:async\s+)?function\s+([A-Za-z_$][A-Za-z0-9_$]*)\s*\(|(?:const|let)\s+([A-Za-z_$][A-Za-z0-9_$]*)\s*=\s*(?:async\s*)?\([^)]*\)\s*=>\s*\{`)
	tsUnsafeAnyRE   = regexp.MustCompile(`:\s*any\b|\bas\s+any\b`)
	tsSuppressRE    = regexp.MustCompile(`@ts-ignore\b|@ts-expect-error\s*$`)
	tsQuotedRE      = regexp.MustCompile("`([^`\\\\]|\\\\.)*`|\"([^\"\\\\]|\\\\.)*\"|'([^'\\\\]|\\\\.)*'")
	tsTestCallRE    = regexp.MustCompile(`\b(?:it|test)\s*\(`)
	tsIfElseRE      = regexp.MustCompile(`\bif\s*\(|\belse\b`)
	reactIndexKeyRE = regexp.MustCompile(`key\s*=\s*\{\s*(?:index|idx|i)\s*\}`)
	reactClickDivRE = regexp.MustCompile(`<div\b[^>]*\bonClick\b`)
)

func runTSAudit(ctx context.Context, ws WorkspaceReader, opts auditOptions, react bool) (Report, error) {
	exts := []string{".ts", ".tsx"}
	analyzer := "typescript.audit"
	if react {
		exts = append(exts, ".jsx")
		analyzer = "react.audit"
	}
	files, err := collectFiles(ctx, ws, opts.root, exts...)
	if err != nil {
		return Report{}, err
	}
	rep := Report{Analyzer: analyzer, Root: opts.root}
	var fc findingCollector
	lits := newLiteralTracker()

	for _, rel := range files {
		if ctx.Err() != nil {
			return Report{}, ctx.Err()
		}
		if strings.HasSuffix(rel, ".d.ts") {
			continue
		}
		src, skipped, err := readLimited(ws, rel)
		if err != nil || skipped {
			continue
		}
		rep.FilesScanned++
		auditTSFile(rel, string(src), opts, react, &fc, lits)
	}

	lits.emit(&fc)
	rep.Findings = fc.findings
	rep.Truncated = fc.truncated
	return rep, nil
}

func auditTSFile(rel, src string, opts auditOptions, react bool, fc *findingCollector, lits *literalTracker) {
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
			Message:  fmt.Sprintf("file has %d lines (limit %d); consider splitting", len(lines), maxLines),
		})
	}
	ext := strings.ToLower(path.Ext(rel))
	if react && (ext == ".tsx" || ext == ".jsx") && len(lines) > 250 {
		fc.add(Finding{
			File:     rel,
			Line:     1,
			Rule:     "oversized-component",
			Severity: "warn",
			Message:  fmt.Sprintf("component file has %d lines (limit 250); consider extracting sub-components or hooks", len(lines)),
		})
	}

	isTest := strings.Contains(rel, ".test.") || strings.Contains(rel, ".spec.")
	braceDepth := 0
	deepReported := false
	type fnTrack struct {
		name      string
		startLine int
		baseDepth int
	}
	var curFn *fnTrack
	inTestCase := false
	testCaseDepth := 0
	testBranchReported := false

	for idx, raw := range lines {
		lineNum := idx + 1
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}

		if tsSuppressRE.MatchString(trimmed) {
			fc.add(Finding{
				File:     rel,
				Line:     lineNum,
				Rule:     "unsafe-any",
				Severity: "warn",
				Message:  "avoid unexplained `@ts-ignore`/`@ts-expect-error`; fix the type or add a reason",
			})
		}
		if strings.HasPrefix(trimmed, "//") {
			continue
		}
		if tsUnsafeAnyRE.MatchString(raw) {
			fc.add(Finding{
				File:     rel,
				Line:     lineNum,
				Rule:     "unsafe-any",
				Severity: "warn",
				Message:  "avoid `any`; use `unknown` with narrowing or explicit types",
			})
		}

		if react && (ext == ".tsx" || ext == ".jsx") {
			if reactIndexKeyRE.MatchString(raw) {
				fc.add(Finding{
					File:     rel,
					Line:     lineNum,
					Rule:     "react-index-key",
					Severity: "warn",
					Message:  "avoid array index as React key; use a stable unique identifier",
				})
			}
			if reactClickDivRE.MatchString(raw) {
				fc.add(Finding{
					File:     rel,
					Line:     lineNum,
					Rule:     "react-clickable-div",
					Severity: "warn",
					Message:  "clickable <div> lacks keyboard/accessibility semantics; use <button> or add role/tabIndex/onKeyDown",
				})
			}
		}

		if curFn == nil {
			if m := tsFnStartRE.FindStringSubmatch(raw); m != nil {
				name := m[1]
				if name == "" {
					name = m[2]
				}
				curFn = &fnTrack{name: name, startLine: lineNum, baseDepth: braceDepth}
			}
		}

		if isTest && !inTestCase && tsTestCallRE.MatchString(raw) {
			inTestCase = true
			testCaseDepth = braceDepth
			testBranchReported = false
		}
		if isTest && inTestCase && !testBranchReported && tsIfElseRE.MatchString(trimmed) {
			testBranchReported = true
			fc.add(Finding{
				File:     rel,
				Line:     lineNum,
				Rule:     "test-branching",
				Severity: "info",
				Message:  "if/else branching inside test case; consider it.each / test.each for declarative cases",
			})
		}

		for _, m := range tsQuotedRE.FindAllString(raw, -1) {
			if len(m) >= 2 {
				lits.record(m[1:len(m)-1], rel, lineNum)
			}
		}

		braceDepth += strings.Count(raw, "{") - strings.Count(raw, "}")
		if braceDepth < 0 {
			braceDepth = 0
		}
		if braceDepth >= 5 && !deepReported {
			deepReported = true
			fc.add(Finding{
				File:     rel,
				Line:     lineNum,
				Rule:     "deep-nesting",
				Severity: "warn",
				Message:  "brace nesting depth >= 5; consider early returns or helper functions",
			})
		}
		if curFn != nil && braceDepth <= curFn.baseDepth && strings.Contains(raw, "}") {
			if length := lineNum - curFn.startLine + 1; length > 80 {
				fc.add(Finding{
					File:     rel,
					Line:     curFn.startLine,
					Rule:     "long-function",
					Severity: "warn",
					Message:  fmt.Sprintf("function %s is %d lines (limit 80)", curFn.name, length),
				})
			}
			curFn = nil
		}
		if inTestCase && braceDepth <= testCaseDepth && strings.Contains(raw, "}") {
			inTestCase = false
		}
	}
}
