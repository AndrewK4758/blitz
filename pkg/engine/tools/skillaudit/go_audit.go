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
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
)

func runGoAudit(ctx context.Context, ws WorkspaceReader, opts auditOptions) (Report, error) {
	files, err := collectFiles(ctx, ws, opts.root, ".go")
	if err != nil {
		return Report{}, err
	}
	rep := Report{Analyzer: "go.audit", Root: opts.root}
	var fc findingCollector
	lits := newLiteralTracker()

	for _, rel := range files {
		if ctx.Err() != nil {
			return Report{}, ctx.Err()
		}
		if strings.HasSuffix(rel, ".pb.go") {
			continue
		}
		src, skipped, err := readLimited(ws, rel)
		if err != nil || skipped {
			continue
		}
		rep.FilesScanned++

		isTest := strings.HasSuffix(rel, "_test.go")
		maxLines := 500
		if isTest {
			maxLines = 800
		}
		if opts.maxLines > 0 {
			maxLines = opts.maxLines
		}
		if lines := countLines(src); lines > maxLines {
			fc.add(Finding{
				File:     rel,
				Line:     1,
				Rule:     "monolithic-file",
				Severity: "warn",
				Message:  fmt.Sprintf("file has %d lines (limit %d); consider splitting by responsibility", lines, maxLines),
			})
		}

		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		auditGoAST(fset, file, rel, isTest, &fc, lits)
	}

	lits.emit(&fc)
	rep.Findings = fc.findings
	rep.Truncated = fc.truncated
	return rep, nil
}

func auditGoAST(fset *token.FileSet, file *ast.File, rel string, isTest bool, fc *findingCollector, lits *literalTracker) {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		startLine := fset.Position(fn.Pos()).Line
		endLine := fset.Position(fn.End()).Line
		fnLines := endLine - startLine + 1
		if fnLines > 80 {
			fc.add(Finding{
				File:     rel,
				Line:     startLine,
				Rule:     "long-function",
				Severity: "warn",
				Message:  fmt.Sprintf("function %s is %d lines (limit 80)", fn.Name.Name, fnLines),
			})
		}
		if cc := goComplexity(fn.Body); cc > 12 {
			fc.add(Finding{
				File:     rel,
				Line:     startLine,
				Rule:     "high-complexity",
				Severity: "warn",
				Message:  fmt.Sprintf("function %s has cyclomatic complexity %d (limit 12)", fn.Name.Name, cc),
			})
		}
		if isTest {
			auditGoTestFunc(fset, fn, rel, fc)
		}
	}

	// Track string literals, skipping import paths and struct tags in one pass.
	tagLits := map[*ast.BasicLit]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.Field:
			if x.Tag != nil {
				tagLits[x.Tag] = true
			}
		case *ast.BasicLit:
			if x.Kind != token.STRING || tagLits[x] {
				return true
			}
			val, err := strconv.Unquote(x.Value)
			if err != nil {
				return true
			}
			lits.record(val, rel, fset.Position(x.Pos()).Line)
		}
		return true
	})
}

func goComplexity(body *ast.BlockStmt) int {
	cc := 1
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt, *ast.CaseClause, *ast.CommClause:
			cc++
		case *ast.BinaryExpr:
			if x.Op == token.LAND || x.Op == token.LOR {
				cc++
			}
		}
		return true
	})
	return cc
}

func auditGoTestFunc(fset *token.FileSet, fn *ast.FuncDecl, rel string, fc *findingCollector) {
	name := fn.Name.Name
	isTopTest := strings.HasPrefix(name, "Test") ||
		strings.HasPrefix(name, "Benchmark") ||
		strings.HasPrefix(name, "Fuzz") ||
		strings.HasPrefix(name, "Example")

	if !isTopTest && takesTestingTB(fn.Type) && !callsHelper(fn.Body) {
		fc.add(Finding{
			File:     rel,
			Line:     fset.Position(fn.Pos()).Line,
			Rule:     "test-helper-missing",
			Severity: "info",
			Message:  fmt.Sprintf("test helper %s takes *testing.T/testing.TB without calling .Helper()", name),
		})
	}

	// Check for if/else branching inside for loops or t.Run callbacks.
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ForStmt:
			if line := findIfElse(fset, x.Body); line > 0 {
				fc.add(Finding{
					File:     rel,
					Line:     line,
					Rule:     "test-branching-in-loop",
					Severity: "info",
					Message:  "if/else branching inside test loop; consider declarative table fields or assertion callbacks",
				})
				return false
			}
		case *ast.RangeStmt:
			if line := findIfElse(fset, x.Body); line > 0 {
				fc.add(Finding{
					File:     rel,
					Line:     line,
					Rule:     "test-branching-in-loop",
					Severity: "info",
					Message:  "if/else branching inside test loop; consider declarative table fields or assertion callbacks",
				})
				return false
			}
		case *ast.CallExpr:
			if isTRunCall(x) && len(x.Args) >= 2 {
				if lit, ok := x.Args[1].(*ast.FuncLit); ok {
					if line := findIfElse(fset, lit.Body); line > 0 {
						fc.add(Finding{
							File:     rel,
							Line:     line,
							Rule:     "test-branching-in-loop",
							Severity: "info",
							Message:  "if/else branching inside t.Run callback; consider declarative table fields or assertion callbacks",
						})
						return false
					}
				}
			}
		}
		return true
	})
}

func takesTestingTB(ft *ast.FuncType) bool {
	if ft.Params == nil {
		return false
	}
	for _, field := range ft.Params.List {
		t := field.Type
		if star, ok := t.(*ast.StarExpr); ok {
			t = star.X
		}
		if sel, ok := t.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "testing" && (sel.Sel.Name == "T" || sel.Sel.Name == "TB" || sel.Sel.Name == "B") {
				return true
			}
		}
	}
	return false
}

func callsHelper(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Helper" && len(call.Args) == 0 {
			found = true
			return false
		}
		return true
	})
	return found
}

func isTRunCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Run"
}

func findIfElse(fset *token.FileSet, body *ast.BlockStmt) int {
	if body == nil {
		return 0
	}
	line := 0
	ast.Inspect(body, func(n ast.Node) bool {
		if line > 0 {
			return false
		}
		if ifStmt, ok := n.(*ast.IfStmt); ok && ifStmt.Else != nil {
			line = fset.Position(ifStmt.Pos()).Line
			return false
		}
		return true
	})
	return line
}
