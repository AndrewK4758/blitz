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
	"path"
	"regexp"
	"strings"
)

const maxRegexLineBytes = 4096

var (
	pyClassRe  = regexp.MustCompile(`^class\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?:\(([^)]*)\))?:`)
	pyDefRe    = regexp.MustCompile(`^(?:async\s+)?def\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	pyImportRe = regexp.MustCompile(`^(?:from\s+([A-Za-z0-9_.]+)\s+import|import\s+([A-Za-z0-9_.]+))`)

	tsExportClassRe = regexp.MustCompile(`^(?:export\s+(?:default\s+)?)?(?:abstract\s+)?class\s+([A-Za-z_$][A-Za-z0-9_$]*)(?:\s+(?:extends|implements)\s+([A-Za-z0-9_$,\s]+))?`)
	tsIfaceTypeRe   = regexp.MustCompile(`^(?:export\s+)?(interface|type)\s+([A-Za-z_$][A-Za-z0-9_$]*)`)
	tsFuncRe        = regexp.MustCompile(`^(?:export\s+(?:default\s+)?)?(?:async\s+)?function\s+([A-Za-z_$][A-Za-z0-9_$]*)\s*\(`)
	tsImportRe      = regexp.MustCompile(`^import\s+.*?\s+from\s+['"]([^'"]+)['"]`)

	sqlTableRe = regexp.MustCompile(`(?i)^\s*CREATE\s+(?:OR\s+REPLACE\s+)?(?:TEMP\s+|TEMPORARY\s+)?(?:TABLE|VIEW)\s+(?:IF\s+NOT\s+EXISTS\s+)?([A-Za-z0-9_."` + "`" + `]+)`)
	sqlRefRe   = regexp.MustCompile(`(?i)\b(?:REFERENCES|JOIN|FROM)\s+([A-Za-z0-9_."` + "`" + `]+)`)

	protoPkgRe     = regexp.MustCompile(`^package\s+([A-Za-z0-9_.]+)\s*;`)
	protoImportRe  = regexp.MustCompile(`^import\s+(?:public\s+)?"([^"]+)"\s*;`)
	protoServiceRe = regexp.MustCompile(`^service\s+([A-Za-z_][A-Za-z0-9_]*)\s*\{`)
	protoMessageRe = regexp.MustCompile(`^message\s+([A-Za-z_][A-Za-z0-9_]*)\s*\{`)
	protoRPCRe     = regexp.MustCompile(`^\s*rpc\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(\s*(?:stream\s+)?([A-Za-z0-9_.]+)\s*\)\s+returns\s+\(\s*(?:stream\s+)?([A-Za-z0-9_.]+)\s*\)`)
)

// ExtractDoc extracts structural nodes and edges from d based on its file
// extension, and appends any pre-extracted concept entities and relations.
func ExtractDoc(d DocInput) ([]Node, []Edge) {
	ext := strings.ToLower(path.Ext(d.Ref))
	var nodes []Node
	var edges []Edge

	switch ext {
	case ".go":
		nodes, edges = extractGo(d)
	case ".md", ".markdown", ".docx":
		nodes, edges = extractMarkdown(d)
	case ".pdf":
		nodes, edges = extractPDF(d)
	case ".ipynb":
		nodes, edges = extractNotebook(d)
	case ".toml":
		nodes, edges = extractTOML(d)
	case ".yaml", ".yml":
		nodes, edges = extractYAML(d)
	case ".txt":
		nodes, edges = extractText(d)
	case ".py":
		nodes, edges = extractPython(d)
	case ".ts", ".tsx", ".js", ".jsx", ".mjs":
		nodes, edges = extractTSJS(d)
	case ".sql":
		nodes, edges = extractSQL(d)
	case ".proto":
		nodes, edges = extractProto(d)
	default:
		nodes = []Node{{
			ID:     "file:" + d.Ref,
			Label:  path.Base(d.Ref),
			Kind:   KindFile,
			Source: d.Source,
			Ref:    d.Ref,
			Line:   1,
		}}
	}

	// Append optional LLM-extracted concept entities & relations.
	for _, ent := range d.Entities {
		if ent.ID == "" {
			continue
		}
		kind := ent.Kind
		if kind == "" {
			kind = KindConcept
		}
		nodes = append(nodes, Node{
			ID:     ent.ID,
			Label:  ent.Label,
			Kind:   kind,
			Source: d.Source,
			Ref:    d.Ref,
			Line:   ent.Line,
		})
	}
	for _, rel := range d.Relations {
		if rel.SourceID == "" || rel.TargetID == "" {
			continue
		}
		conf := rel.Confidence
		if conf != ConfInferred && conf != ConfAmbiguous {
			conf = ConfInferred
		}
		w := rel.Weight
		if w <= 0 {
			w = 0.6
		}
		edges = append(edges, Edge{
			SourceID:   rel.SourceID,
			TargetID:   rel.TargetID,
			Relation:   rel.Relation,
			Confidence: conf,
			Weight:     w,
			DocRef:     d.Ref,
		})
	}

	if len(nodes) > maxNodesPerDoc {
		nodes = nodes[:maxNodesPerDoc]
	}
	if len(edges) > maxEdgesPerDoc {
		edges = edges[:maxEdgesPerDoc]
	}

	return nodes, edges
}

func baseFileNode(d DocInput) Node {
	return Node{
		ID:     "file:" + d.Ref,
		Label:  path.Base(d.Ref),
		Kind:   KindFile,
		Source: d.Source,
		Ref:    d.Ref,
		Line:   1,
	}
}

func extractPython(d DocInput) ([]Node, []Edge) {
	fileNode := baseFileNode(d)
	nodes := []Node{fileNode}
	var edges []Edge
	seenEdges := make(map[string]bool)
	seenTargetNodes := make(map[string]bool)

	lines := strings.Split(d.Text, "\n")
	for i, raw := range lines {
		if len(raw) > maxRegexLineBytes {
			continue
		}
		lineNo := i + 1
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		extractPathRefsFromLine(d, fileNode.ID, raw, RelReferences, seenEdges, seenTargetNodes, &nodes, &edges)
		if m := pyImportRe.FindStringSubmatch(trimmed); m != nil {
			mod := m[1]
			if mod == "" {
				mod = m[2]
			}
			edges = append(edges, Edge{
				SourceID:   fileNode.ID,
				TargetID:   scopedID("pkg:", d.RootDir, mod),
				Relation:   RelImports,
				Confidence: ConfExtracted,
				Weight:     1.0,
				DocRef:     d.Ref,
			})
			continue
		}
		if m := pyClassRe.FindStringSubmatch(trimmed); m != nil {
			symID := scopedID("sym:", d.RootDir, m[1])
			nodes = append(nodes, Node{
				ID:     symID,
				Label:  m[1],
				Kind:   KindType,
				Source: d.Source,
				Ref:    d.Ref,
				Line:   lineNo,
			})
			edges = append(edges, Edge{
				SourceID:   fileNode.ID,
				TargetID:   symID,
				Relation:   RelDefines,
				Confidence: ConfExtracted,
				Weight:     1.0,
				DocRef:     d.Ref,
			})
			if m[2] != "" {
				for _, base := range strings.Split(m[2], ",") {
					base = strings.TrimSpace(base)
					if base != "" && base != "object" {
						edges = append(edges, Edge{
							SourceID:   symID,
							TargetID:   scopedID("sym:", d.RootDir, base),
							Relation:   RelImplements,
							Confidence: ConfInferred,
							Weight:     0.8,
							DocRef:     d.Ref,
						})
					}
				}
			}
			continue
		}
		if m := pyDefRe.FindStringSubmatch(trimmed); m != nil {
			symID := scopedID("sym:", d.RootDir, m[1])
			nodes = append(nodes, Node{
				ID:     symID,
				Label:  m[1],
				Kind:   KindFunc,
				Source: d.Source,
				Ref:    d.Ref,
				Line:   lineNo,
			})
			edges = append(edges, Edge{
				SourceID:   fileNode.ID,
				TargetID:   symID,
				Relation:   RelDefines,
				Confidence: ConfExtracted,
				Weight:     1.0,
				DocRef:     d.Ref,
			})
		}
	}
	return nodes, edges
}

func extractTSJS(d DocInput) ([]Node, []Edge) {
	fileNode := baseFileNode(d)
	nodes := []Node{fileNode}
	var edges []Edge
	seenEdges := make(map[string]bool)
	seenTargetNodes := make(map[string]bool)
	dir := docRelDir(d)

	lines := strings.Split(d.Text, "\n")
	for i, raw := range lines {
		if len(raw) > maxRegexLineBytes {
			continue
		}
		lineNo := i + 1
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") {
			continue
		}
		extractPathRefsFromLine(d, fileNode.ID, raw, RelReferences, seenEdges, seenTargetNodes, &nodes, &edges)
		if m := tsImportRe.FindStringSubmatch(trimmed); m != nil {
			imp := m[1]
			tgt := scopedID("pkg:", d.RootDir, imp)
			if strings.HasPrefix(imp, ".") {
				resolved, ok := resolveWorkspaceRef(d.RootDir, dir, imp)
				if !ok {
					continue
				}
				tgt = "path:" + resolved
			}
			edges = append(edges, Edge{
				SourceID:   fileNode.ID,
				TargetID:   tgt,
				Relation:   RelImports,
				Confidence: ConfExtracted,
				Weight:     1.0,
				DocRef:     d.Ref,
			})
			continue
		}
		if m := tsExportClassRe.FindStringSubmatch(trimmed); m != nil {
			symID := scopedID("sym:", d.RootDir, m[1])
			nodes = append(nodes, Node{
				ID:     symID,
				Label:  m[1],
				Kind:   KindType,
				Source: d.Source,
				Ref:    d.Ref,
				Line:   lineNo,
			})
			edges = append(edges, Edge{
				SourceID:   fileNode.ID,
				TargetID:   symID,
				Relation:   RelDefines,
				Confidence: ConfExtracted,
				Weight:     1.0,
				DocRef:     d.Ref,
			})
			continue
		}
		if m := tsIfaceTypeRe.FindStringSubmatch(trimmed); m != nil {
			kind := KindType
			if m[1] == "interface" {
				kind = KindInterface
			}
			symID := scopedID("sym:", d.RootDir, m[2])
			nodes = append(nodes, Node{
				ID:     symID,
				Label:  m[2],
				Kind:   kind,
				Source: d.Source,
				Ref:    d.Ref,
				Line:   lineNo,
			})
			edges = append(edges, Edge{
				SourceID:   fileNode.ID,
				TargetID:   symID,
				Relation:   RelDefines,
				Confidence: ConfExtracted,
				Weight:     1.0,
				DocRef:     d.Ref,
			})
			continue
		}
		if m := tsFuncRe.FindStringSubmatch(trimmed); m != nil {
			symID := scopedID("sym:", d.RootDir, m[1])
			nodes = append(nodes, Node{
				ID:     symID,
				Label:  m[1],
				Kind:   KindFunc,
				Source: d.Source,
				Ref:    d.Ref,
				Line:   lineNo,
			})
			edges = append(edges, Edge{
				SourceID:   fileNode.ID,
				TargetID:   symID,
				Relation:   RelDefines,
				Confidence: ConfExtracted,
				Weight:     1.0,
				DocRef:     d.Ref,
			})
		}
	}
	return nodes, edges
}

func extractSQL(d DocInput) ([]Node, []Edge) {
	fileNode := baseFileNode(d)
	nodes := []Node{fileNode}
	var edges []Edge
	seenEdges := make(map[string]bool)
	seenTargetNodes := make(map[string]bool)

	var currentTable string
	lines := strings.Split(d.Text, "\n")
	for i, raw := range lines {
		if len(raw) > maxRegexLineBytes {
			continue
		}
		lineNo := i + 1
		extractPathRefsFromLine(d, fileNode.ID, raw, RelReferences, seenEdges, seenTargetNodes, &nodes, &edges)
		if m := sqlTableRe.FindStringSubmatch(raw); m != nil {
			tbl := strings.Trim(m[1], `"`+"`")
			tblID := scopedID("table:", d.RootDir, tbl)
			currentTable = tblID
			nodes = append(nodes, Node{
				ID:     tblID,
				Label:  tbl,
				Kind:   KindTable,
				Source: d.Source,
				Ref:    d.Ref,
				Line:   lineNo,
			})
			edges = append(edges, Edge{
				SourceID:   fileNode.ID,
				TargetID:   tblID,
				Relation:   RelDefines,
				Confidence: ConfExtracted,
				Weight:     1.0,
				DocRef:     d.Ref,
			})
			continue
		}
		if m := sqlRefRe.FindStringSubmatch(raw); m != nil {
			refTbl := strings.Trim(m[1], `"`+"`")
			src := fileNode.ID
			if currentTable != "" {
				src = currentTable
			}
			tgt := scopedID("table:", d.RootDir, refTbl)
			if src != tgt {
				edges = append(edges, Edge{
					SourceID:   src,
					TargetID:   tgt,
					Relation:   RelReferences,
					Confidence: ConfInferred,
					Weight:     0.7,
					DocRef:     d.Ref,
				})
			}
		}
	}
	return nodes, edges
}

func extractProto(d DocInput) ([]Node, []Edge) {
	fileNode := baseFileNode(d)
	nodes := []Node{fileNode}
	var edges []Edge

	var pkgPrefix string
	var curService string
	lines := strings.Split(d.Text, "\n")
	for i, raw := range lines {
		if len(raw) > maxRegexLineBytes {
			continue
		}
		lineNo := i + 1
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") {
			continue
		}
		if m := protoPkgRe.FindStringSubmatch(trimmed); m != nil {
			pkgPrefix = m[1]
			pkgID := scopedID("pkg:", d.RootDir, pkgPrefix)
			nodes = append(nodes, Node{
				ID:     pkgID,
				Label:  pkgPrefix,
				Kind:   KindPackage,
				Source: d.Source,
				Ref:    d.Ref,
				Line:   lineNo,
			})
			edges = append(edges, Edge{
				SourceID:   pkgID,
				TargetID:   fileNode.ID,
				Relation:   RelDefines,
				Confidence: ConfExtracted,
				Weight:     1.0,
				DocRef:     d.Ref,
			})
			continue
		}
		if m := protoImportRe.FindStringSubmatch(trimmed); m != nil {
			tgtRef := m[1]
			if d.RootDir != "" {
				resolved, ok := resolveWorkspaceRef(d.RootDir, "", m[1])
				if !ok {
					continue
				}
				tgtRef = resolved
			}
			edges = append(edges, Edge{
				SourceID:   fileNode.ID,
				TargetID:   "file:" + tgtRef,
				Relation:   RelImports,
				Confidence: ConfExtracted,
				Weight:     1.0,
				DocRef:     d.Ref,
			})
			continue
		}
		if m := protoServiceRe.FindStringSubmatch(trimmed); m != nil {
			svcID := scopedID("svc:", d.RootDir, m[1])
			if pkgPrefix != "" {
				svcID = scopedID("svc:", d.RootDir, pkgPrefix+"."+m[1])
			}
			curService = svcID
			nodes = append(nodes, Node{
				ID:     svcID,
				Label:  m[1],
				Kind:   KindService,
				Source: d.Source,
				Ref:    d.Ref,
				Line:   lineNo,
			})
			edges = append(edges, Edge{
				SourceID:   fileNode.ID,
				TargetID:   svcID,
				Relation:   RelDefines,
				Confidence: ConfExtracted,
				Weight:     1.0,
				DocRef:     d.Ref,
			})
			continue
		}
		if m := protoMessageRe.FindStringSubmatch(trimmed); m != nil {
			msgID := scopedID("msg:", d.RootDir, m[1])
			if pkgPrefix != "" {
				msgID = scopedID("msg:", d.RootDir, pkgPrefix+"."+m[1])
			}
			nodes = append(nodes, Node{
				ID:     msgID,
				Label:  m[1],
				Kind:   KindMessage,
				Source: d.Source,
				Ref:    d.Ref,
				Line:   lineNo,
			})
			edges = append(edges, Edge{
				SourceID:   fileNode.ID,
				TargetID:   msgID,
				Relation:   RelDefines,
				Confidence: ConfExtracted,
				Weight:     1.0,
				DocRef:     d.Ref,
			})
			continue
		}
		if m := protoRPCRe.FindStringSubmatch(trimmed); m != nil {
			rpcID := scopedID("rpc:", d.RootDir, m[1])
			if curService != "" {
				rpcID = "rpc:" + strings.TrimPrefix(curService, "svc:") + "." + m[1]
			}
			nodes = append(nodes, Node{
				ID:     rpcID,
				Label:  m[1],
				Kind:   KindRPC,
				Source: d.Source,
				Ref:    d.Ref,
				Line:   lineNo,
			})
			parent := fileNode.ID
			if curService != "" {
				parent = curService
			}
			edges = append(edges, Edge{
				SourceID:   parent,
				TargetID:   rpcID,
				Relation:   RelDefines,
				Confidence: ConfExtracted,
				Weight:     1.0,
				DocRef:     d.Ref,
			})
		}
	}
	return nodes, edges
}
