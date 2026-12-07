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
	sqlSelectStarRE   = regexp.MustCompile(`(?i)\bSELECT\s+\*`)
	sqlSelectKWRE     = regexp.MustCompile(`(?i)\bSELECT\b`)
	sqlWithKWRE       = regexp.MustCompile(`(?i)\bWITH\b`)
	sqlLimitKWRE      = regexp.MustCompile(`(?i)\bLIMIT\b|\bFETCH\s+FIRST\b|\bTOP\s+\d+`)
	sqlAggregateRE    = regexp.MustCompile(`(?i)\bSELECT\s+(?:COUNT|SUM|AVG|MIN|MAX)\s*\(`)
	sqlImplicitJoinRE = regexp.MustCompile(`(?i)\bFROM\s+[A-Za-z_][A-Za-z0-9_."]*(?:\s+(?:AS\s+)?[A-Za-z_][A-Za-z0-9_]*)?\s*,\s*[A-Za-z_][A-Za-z0-9_."]*`)
	sqlDDLPrefixRE    = regexp.MustCompile(`(?i)^\s*(?:CREATE|ALTER|DROP|INSERT|UPDATE|DELETE|TRUNCATE|BEGIN|COMMIT)\b`)
	sqlInlineConcatRE = regexp.MustCompile(`(?i)(?:"[^"]*\b(?:SELECT|INSERT|UPDATE|DELETE)\b[^"]*"\s*\+|f"[^"]*\b(?:SELECT|INSERT|UPDATE|DELETE)\b[^"]*\{|` + "`" + `[^` + "`" + `]*\b(?:SELECT|INSERT|UPDATE|DELETE)\b[^` + "`" + `]*\$\{)`)
	sqlInlineQueryLit = regexp.MustCompile(`(?i)"([^"]*\b(?:SELECT|INSERT|UPDATE|DELETE)\b[^"]*)"|'([^']*\b(?:SELECT|INSERT|UPDATE|DELETE)\b[^']*)'`)
)

func runSQLAudit(ctx context.Context, ws WorkspaceReader, opts auditOptions) (Report, error) {
	files, err := collectFiles(ctx, ws, opts.root, ".sql", ".go", ".py", ".ts", ".tsx")
	if err != nil {
		return Report{}, err
	}
	rep := Report{Analyzer: "sql.audit", Root: opts.root}
	var fc findingCollector
	queries := newLiteralTracker()

	for _, rel := range files {
		if ctx.Err() != nil {
			return Report{}, ctx.Err()
		}
		src, skipped, err := readLimited(ws, rel)
		if err != nil || skipped {
			continue
		}
		ext := strings.ToLower(path.Ext(rel))
		if ext == ".sql" {
			rep.FilesScanned++
			auditSQLFile(rel, string(src), &fc, queries)
			continue
		}
		if isTestSourceFile(rel) {
			continue
		}
		if auditInlineSQL(rel, string(src), &fc, queries) {
			rep.FilesScanned++
		}
	}

	queries.emit(&fc)
	// Rename dry-repeated-literal emitted from queries to dry-repeated-query.
	for i := range fc.findings {
		if fc.findings[i].Rule == "dry-repeated-literal" {
			fc.findings[i].Rule = "dry-repeated-query"
		}
	}
	rep.Findings = fc.findings
	rep.Truncated = fc.truncated
	return rep, nil
}

func auditSQLFile(rel, src string, fc *findingCollector, queries *literalTracker) {
	// Split into statements by ';' while tracking starting line numbers.
	stmts := splitSQLStatements(src)
	for _, st := range stmts {
		trimmed := strings.TrimSpace(st.text)
		if trimmed == "" {
			continue
		}
		queries.record(normalizeSQLSpace(trimmed), rel, st.line)

		if sqlSelectStarRE.MatchString(trimmed) {
			fc.add(Finding{
				File:     rel,
				Line:     st.line,
				Rule:     "sql-select-star",
				Severity: "warn",
				Message:  "avoid SELECT *; list explicit columns for schema stability and minimal I/O",
			})
		}
		if sqlImplicitJoinRE.MatchString(trimmed) {
			fc.add(Finding{
				File:     rel,
				Line:     st.line,
				Rule:     "sql-implicit-join",
				Severity: "warn",
				Message:  "implicit comma join in FROM clause; use explicit JOIN ... ON ...",
			})
		}
		selectCount := len(sqlSelectKWRE.FindAllString(trimmed, -1))
		if selectCount >= 3 && !sqlWithKWRE.MatchString(trimmed) {
			fc.add(Finding{
				File:     rel,
				Line:     st.line,
				Rule:     "sql-nested-subqueries",
				Severity: "info",
				Message:  fmt.Sprintf("statement has %d nested SELECTs without WITH; consider named CTEs", selectCount),
			})
		}
		if selectCount > 0 && !sqlDDLPrefixRE.MatchString(trimmed) &&
			!sqlLimitKWRE.MatchString(trimmed) && !sqlAggregateRE.MatchString(trimmed) {
			fc.add(Finding{
				File:     rel,
				Line:     st.line,
				Rule:     "sql-unbounded-select",
				Severity: "info",
				Message:  "top-level SELECT has no LIMIT; add a LIMIT or pagination if returning row sets",
			})
		}
	}
}

func auditInlineSQL(rel, src string, fc *findingCollector, queries *literalTracker) bool {
	matched := false
	lines := strings.Split(src, "\n")
	for idx, raw := range lines {
		lineNum := idx + 1
		if sqlInlineConcatRE.MatchString(raw) {
			matched = true
			fc.add(Finding{
				File:     rel,
				Line:     lineNum,
				Rule:     "sql-string-concat",
				Severity: "warn",
				Message:  "SQL constructed with string concatenation/interpolation; use parameterized queries",
			})
		}
		for _, m := range sqlInlineQueryLit.FindAllStringSubmatch(raw, -1) {
			q := m[1]
			if q == "" {
				q = m[2]
			}
			if q != "" {
				matched = true
				queries.record(normalizeSQLSpace(q), rel, lineNum)
			}
		}
	}
	return matched
}

type sqlStmt struct {
	text string
	line int
}

func splitSQLStatements(src string) []sqlStmt {
	var out []sqlStmt
	var cur strings.Builder
	startLine := 1
	curLine := 1
	inSingle := false
	inLineComment := false

	for i := 0; i < len(src); i++ {
		ch := src[i]
		if ch == '\n' {
			curLine++
			inLineComment = false
		}
		if !inSingle && !inLineComment && ch == '-' && i+1 < len(src) && src[i+1] == '-' {
			inLineComment = true
		}
		if !inLineComment && ch == '\'' {
			inSingle = !inSingle
		}
		if !inSingle && !inLineComment && ch == ';' {
			if s := strings.TrimSpace(cur.String()); s != "" {
				out = append(out, sqlStmt{text: s, line: startLine})
			}
			cur.Reset()
			startLine = curLine
			continue
		}
		if cur.Len() == 0 && (ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r') {
			startLine = curLine
			continue
		}
		cur.WriteByte(ch)
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		out = append(out, sqlStmt{text: s, line: startLine})
	}
	return out
}

func isTestSourceFile(rel string) bool {
	base := path.Base(rel)
	return strings.HasSuffix(base, "_test.go") ||
		strings.HasPrefix(base, "test_") ||
		strings.HasSuffix(base, "_test.py") ||
		strings.Contains(base, ".test.") ||
		strings.Contains(base, ".spec.")
}

func normalizeSQLSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
