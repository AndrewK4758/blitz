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

package graph

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"strings"
)

var goSpecTagRe = regexp.MustCompile(`(?i)\bImplements:\s*([A-Z]{2,6}-\d{1,3}[a-z]?)\b`)

func extractGo(d DocInput) ([]Node, []Edge) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, d.Ref, d.Text, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil && f == nil {
		return nil, nil
	}

	var nodes []Node
	var edges []Edge

	fileID := "file:" + d.Ref
	nodes = append(nodes, Node{
		ID:     fileID,
		Label:  path.Base(d.Ref),
		Kind:   KindFile,
		Source: d.Source,
		Ref:    d.Ref,
		Line:   1,
	})

	pkgDir := path.Dir(docRelPath(d, nil))
	if pkgDir == "." {
		pkgDir = ""
	}
	pkgName := ""
	if f.Name != nil {
		pkgName = f.Name.Name
	}
	pkgID := scopedID("pkg:", d.RootDir, pkgDir)
	if pkgDir == "" && pkgName != "" {
		pkgID = scopedID("pkg:", d.RootDir, pkgName)
	}
	pkgLabel := pkgName
	if pkgLabel == "" {
		pkgLabel = pkgDir
	}
	nodes = append(nodes, Node{
		ID:     pkgID,
		Label:  pkgLabel,
		Kind:   KindPackage,
		Source: d.Source,
		Ref:    d.Ref,
	})
	edges = append(edges, Edge{
		SourceID:   pkgID,
		TargetID:   fileID,
		Relation:   RelDefines,
		Confidence: ConfExtracted,
		Weight:     1.0,
		DocRef:     d.Ref,
	})

	symPrefix := pkgName
	if symPrefix == "" {
		symPrefix = "main"
	}

	// Track imported package base names for call resolution.
	importedPkgs := make(map[string]string)
	for _, imp := range f.Imports {
		impPath := strings.Trim(imp.Path.Value, `"`)
		if impPath == "" {
			continue
		}
		edges = append(edges, Edge{
			SourceID:   fileID,
			TargetID:   scopedID("pkg:", d.RootDir, impPath),
			Relation:   RelImports,
			Confidence: ConfExtracted,
			Weight:     1.0,
			DocRef:     d.Ref,
		})
		alias := path.Base(impPath)
		if imp.Name != nil && imp.Name.Name != "_" && imp.Name.Name != "." {
			alias = imp.Name.Name
		}
		importedPkgs[alias] = path.Base(impPath)
	}

	// Extract declarations.
	for _, decl := range f.Decls {
		switch dt := decl.(type) {
		case *ast.GenDecl:
			if dt.Tok != token.TYPE {
				continue
			}
			for _, spec := range dt.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || ts.Name == nil {
					continue
				}
				kind := KindType
				if _, isIface := ts.Type.(*ast.InterfaceType); isIface {
					kind = KindInterface
				}
				symID := scopedID("sym:", d.RootDir, symPrefix+"."+ts.Name.Name)
				start := fset.Position(ts.Pos()).Line
				end := fset.Position(ts.End()).Line
				nodes = append(nodes, Node{
					ID:      symID,
					Label:   ts.Name.Name,
					Kind:    kind,
					Source:  d.Source,
					Ref:     d.Ref,
					Line:    start,
					EndLine: end,
				})
				edges = append(edges, Edge{
					SourceID:   fileID,
					TargetID:   symID,
					Relation:   RelDefines,
					Confidence: ConfExtracted,
					Weight:     1.0,
					DocRef:     d.Ref,
				})

				// Struct or interface embeddings.
				for _, emb := range embeddedTypeNames(ts.Type) {
					tgt := resolveGoSymbol(d.RootDir, symPrefix, emb, importedPkgs)
					edges = append(edges, Edge{
						SourceID:   symID,
						TargetID:   tgt,
						Relation:   RelImplements,
						Confidence: ConfInferred,
						Weight:     0.8,
						DocRef:     d.Ref,
					})
				}
			}

		case *ast.FuncDecl:
			if dt.Name == nil {
				continue
			}
			kind := KindFunc
			label := dt.Name.Name
			symID := scopedID("sym:", d.RootDir, symPrefix+"."+dt.Name.Name)
			recvVar := ""
			recvType := ""
			if dt.Recv != nil && len(dt.Recv.List) > 0 {
				recvType = exprTypeName(dt.Recv.List[0].Type)
				if len(dt.Recv.List[0].Names) > 0 {
					recvVar = dt.Recv.List[0].Names[0].Name
				}
				if recvType != "" {
					kind = KindMethod
					label = recvType + "." + dt.Name.Name
					symID = scopedID("sym:", d.RootDir, symPrefix+"."+recvType+"."+dt.Name.Name)
				}
			}
			start := fset.Position(dt.Pos()).Line
			end := fset.Position(dt.End()).Line
			nodes = append(nodes, Node{
				ID:      symID,
				Label:   label,
				Kind:    kind,
				Source:  d.Source,
				Ref:     d.Ref,
				Line:    start,
				EndLine: end,
			})
			edges = append(edges, Edge{
				SourceID:   fileID,
				TargetID:   symID,
				Relation:   RelDefines,
				Confidence: ConfExtracted,
				Weight:     1.0,
				DocRef:     d.Ref,
			})

			if dt.Body != nil {
				locals := collectGoLocals(dt, recvVar)
				seenCalls := make(map[string]bool)
				ast.Inspect(dt.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					tgt := resolveGoCallTarget(d.RootDir, call.Fun, symPrefix, recvVar, recvType, locals, importedPkgs)
					if tgt == "" || tgt == symID || seenCalls[tgt] {
						return true
					}
					seenCalls[tgt] = true
					edges = append(edges, Edge{
						SourceID:   symID,
						TargetID:   tgt,
						Relation:   RelCalls,
						Confidence: ConfInferred,
						Weight:     0.7,
						DocRef:     d.Ref,
					})
					return true
				})
			}
		}
	}

	// Extract Implements: SPEC-ID comment tags.
	seenSpecs := make(map[string]bool)
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			for _, m := range goSpecTagRe.FindAllStringSubmatch(c.Text, -1) {
				specID := strings.ToUpper(m[1])
				if seenSpecs[specID] {
					continue
				}
				seenSpecs[specID] = true
				specNodeID := scopedID("spec:", d.RootDir, specID)
				nodes = append(nodes, Node{
					ID:     specNodeID,
					Label:  specID,
					Kind:   KindSpec,
					Source: d.Source,
					Ref:    d.Ref,
					Line:   fset.Position(c.Pos()).Line,
				})
				edges = append(edges, Edge{
					SourceID:   fileID,
					TargetID:   specNodeID,
					Relation:   RelImplementsSpec,
					Confidence: ConfExtracted,
					Weight:     1.0,
					DocRef:     d.Ref,
				})
			}
		}
	}

	return nodes, edges
}

func exprTypeName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return exprTypeName(t.X)
	case *ast.IndexExpr:
		return exprTypeName(t.X)
	case *ast.IndexListExpr:
		return exprTypeName(t.X)
	case *ast.SelectorExpr:
		if pkg, ok := t.X.(*ast.Ident); ok {
			return pkg.Name + "." + t.Sel.Name
		}
		return t.Sel.Name
	}
	return ""
}

func embeddedTypeNames(e ast.Expr) []string {
	var out []string
	switch t := e.(type) {
	case *ast.StructType:
		if t.Fields != nil {
			for _, f := range t.Fields.List {
				if len(f.Names) == 0 {
					if name := exprTypeName(f.Type); name != "" {
						out = append(out, name)
					}
				}
			}
		}
	case *ast.InterfaceType:
		if t.Methods != nil {
			for _, m := range t.Methods.List {
				if len(m.Names) == 0 {
					if name := exprTypeName(m.Type); name != "" {
						out = append(out, name)
					}
				}
			}
		}
	}
	return out
}

func collectGoLocals(fn *ast.FuncDecl, recvVar string) map[string]bool {
	locals := make(map[string]bool)
	if recvVar != "" && recvVar != "_" {
		locals[recvVar] = true
	}
	addFields := func(fl *ast.FieldList) {
		if fl == nil {
			return
		}
		for _, f := range fl.List {
			for _, id := range f.Names {
				if id.Name != "_" {
					locals[id.Name] = true
				}
			}
		}
	}
	if fn.Type != nil {
		addFields(fn.Type.Params)
		addFields(fn.Type.Results)
	}
	if fn.Body != nil {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch s := n.(type) {
			case *ast.AssignStmt:
				if s.Tok == token.DEFINE {
					for _, lhs := range s.Lhs {
						if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
							locals[id.Name] = true
						}
					}
				}
			case *ast.RangeStmt:
				if s.Tok == token.DEFINE {
					if id, ok := s.Key.(*ast.Ident); ok && id.Name != "_" {
						locals[id.Name] = true
					}
					if id, ok := s.Value.(*ast.Ident); ok && id.Name != "_" {
						locals[id.Name] = true
					}
				}
			case *ast.ValueSpec:
				for _, id := range s.Names {
					if id.Name != "_" {
						locals[id.Name] = true
					}
				}
			}
			return true
		})
	}
	return locals
}

func resolveGoCallTarget(rootDir string, e ast.Expr, pkgName, recvVar, recvType string, locals map[string]bool, importedPkgs map[string]string) string {
	switch f := e.(type) {
	case *ast.Ident:
		// Bare calls to local variables/parameters/closures (e.g. defer release())
		// are not package-level function calls.
		if locals[f.Name] {
			return ""
		}
		return scopedID("sym:", rootDir, pkgName+"."+f.Name)
	case *ast.SelectorExpr:
		if x, ok := f.X.(*ast.Ident); ok {
			if recvVar != "" && recvType != "" && x.Name == recvVar {
				return scopedID("sym:", rootDir, pkgName+"."+recvType+"."+f.Sel.Name)
			}
			if realPkg, found := importedPkgs[x.Name]; found {
				return scopedID("sym:", rootDir, realPkg+"."+f.Sel.Name)
			}
			// Method call on a local variable or field: don't emit a bogus
			// cross-package call edge unless it's a known import or receiver.
			if locals[x.Name] {
				return ""
			}
		}
		return ""
	}
	return ""
}

func resolveGoSymbol(rootDir, pkgName, name string, importedPkgs map[string]string) string {
	if pkg, sym, ok := strings.Cut(name, "."); ok {
		if realPkg, found := importedPkgs[pkg]; found {
			return scopedID("sym:", rootDir, realPkg+"."+sym)
		}
		return scopedID("sym:", rootDir, pkgName+"."+name)
	}
	return scopedID("sym:", rootDir, pkgName+"."+name)
}
