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
	"fmt"
	"regexp"
	"strings"
)

var (
	pdfPageHeadingRe  = regexp.MustCompile(`^---\s+Page\s+(\d+)\s+---$`)
	nbCellHeadingRe   = regexp.MustCompile(`^##\s+Cell\s+(\d+)\s+\[([^\]]+)\]$`)
	nbCodeFenceOpenRe = regexp.MustCompile("^```([A-Za-z0-9_+-]*)$")
)

// extractPDF extracts page sections, spec IDs, and workspace file references
// from pdftext-extracted PDF text (GRPH-10, GRPH-11).
func extractPDF(d DocInput) ([]Node, []Edge) {
	fileNode := baseFileNode(d)
	nodes := []Node{fileNode}
	var edges []Edge

	seenSpecs := make(map[string]bool)
	seenEdges := make(map[string]bool)
	seenTargetNodes := make(map[string]bool)

	for i, raw := range strings.Split(d.Text, "\n") {
		lineNo := i + 1
		trimmed := strings.TrimSpace(raw)
		if m := pdfPageHeadingRe.FindStringSubmatch(trimmed); m != nil {
			secID := fmt.Sprintf("sec:%s#page-%s", d.Ref, m[1])
			nodes = append(nodes, Node{
				ID:     secID,
				Label:  "Page " + m[1],
				Kind:   KindSection,
				Source: d.Source,
				Ref:    d.Ref,
				Line:   lineNo,
			})
			edges = append(edges, Edge{
				SourceID:   fileNode.ID,
				TargetID:   secID,
				Relation:   RelDefines,
				Confidence: ConfExtracted,
				Weight:     1.0,
				DocRef:     d.Ref,
			})
			continue
		}
		extractSpecIDsFromLine(d, fileNode.ID, raw, seenSpecs, &nodes, &edges)
		extractPathRefsFromLine(d, fileNode.ID, raw, RelReferences, seenEdges, seenTargetNodes, &nodes, &edges)
	}
	return nodes, edges
}

// extractNotebook parses tools.NotebookText output (`## Cell N [kind]` with
// fenced code blocks) into cell sections, markdown links/images/specs, and
// language-extracted code symbols/file references with accurate 1-based lines
// (GRPH-10, GRPH-11).
func extractNotebook(d DocInput) ([]Node, []Edge) {
	fileNode := baseFileNode(d)
	nodes := []Node{fileNode}
	var edges []Edge

	seenSpecs := make(map[string]bool)
	seenEdges := make(map[string]bool)
	seenTargetNodes := make(map[string]bool)
	seenSyms := make(map[string]bool)

	lines := strings.Split(d.Text, "\n")
	type cellBlock struct {
		num       string
		kind      string
		startLine int
		lang      string
		bodyLines []string
	}
	var cells []cellBlock
	var cur *cellBlock
	inFence := false

	flushCell := func() {
		if cur != nil {
			cells = append(cells, *cur)
			cur = nil
		}
		inFence = false
	}

	for i, raw := range lines {
		lineNo := i + 1
		trimmed := strings.TrimSpace(raw)
		if !inFence {
			if m := nbCellHeadingRe.FindStringSubmatch(trimmed); m != nil {
				flushCell()
				cur = &cellBlock{
					num:       m[1],
					kind:      strings.ToLower(strings.TrimSpace(m[2])),
					startLine: lineNo + 1,
				}
				secID := fmt.Sprintf("sec:%s#cell-%s", d.Ref, m[1])
				nodes = append(nodes, Node{
					ID:     secID,
					Label:  fmt.Sprintf("Cell %s [%s]", m[1], m[2]),
					Kind:   KindSection,
					Source: d.Source,
					Ref:    d.Ref,
					Line:   lineNo,
				})
				edges = append(edges, Edge{
					SourceID:   fileNode.ID,
					TargetID:   secID,
					Relation:   RelDefines,
					Confidence: ConfExtracted,
					Weight:     1.0,
					DocRef:     d.Ref,
				})
				continue
			}
		}
		if cur == nil {
			continue
		}
		if cur.kind == "code" {
			if !inFence {
				if m := nbCodeFenceOpenRe.FindStringSubmatch(trimmed); m != nil {
					inFence = true
					cur.lang = strings.ToLower(m[1])
					cur.startLine = lineNo + 1
					continue
				}
			} else if trimmed == "```" {
				inFence = false
				continue
			}
		}
		cur.bodyLines = append(cur.bodyLines, raw)
	}
	flushCell()

	for _, c := range cells {
		body := strings.Join(c.bodyLines, "\n")
		if strings.TrimSpace(body) == "" {
			continue
		}
		subDoc := DocInput{
			Source:  d.Source,
			Ref:     d.Ref,
			RootDir: d.RootDir,
			RelPath: d.RelPath,
			Text:    body,
		}
		var subNodes []Node
		var subEdges []Edge
		if c.kind == "markdown" {
			subNodes, subEdges = extractMarkdown(subDoc)
		} else {
			switch c.lang {
			case "ts", "typescript", "js", "javascript":
				subNodes, subEdges = extractTSJS(subDoc)
			case "sql":
				subNodes, subEdges = extractSQL(subDoc)
			default:
				subNodes, subEdges = extractPython(subDoc)
			}
		}
		for _, n := range subNodes {
			if n.ID == fileNode.ID {
				continue
			}
			if n.Kind == KindSpec {
				specID := strings.TrimPrefix(n.ID, "spec:")
				if seenSpecs[specID] {
					continue
				}
				seenSpecs[specID] = true
			}
			if n.Kind == KindFile {
				if seenTargetNodes[n.ID] {
					continue
				}
				seenTargetNodes[n.ID] = true
			} else {
				if n.Line > 0 {
					n.Line += c.startLine - 1
				} else {
					n.Line = c.startLine
				}
				if n.Kind != KindSpec && seenSyms[n.ID] {
					continue
				}
				if n.Kind != KindSpec {
					seenSyms[n.ID] = true
				}
			}
			nodes = append(nodes, n)
		}
		for _, e := range subEdges {
			key := e.SourceID + "->" + string(e.Relation) + "->" + e.TargetID
			if !seenEdges[key] {
				seenEdges[key] = true
				edges = append(edges, e)
			}
		}
	}
	return nodes, edges
}

// extractText extracts spec IDs and relative workspace file-path references
// from plain text files (GRPH-10, GRPH-11).
func extractText(d DocInput) ([]Node, []Edge) {
	fileNode := baseFileNode(d)
	nodes := []Node{fileNode}
	var edges []Edge

	seenSpecs := make(map[string]bool)
	seenEdges := make(map[string]bool)
	seenTargetNodes := make(map[string]bool)

	for _, raw := range strings.Split(d.Text, "\n") {
		extractSpecIDsFromLine(d, fileNode.ID, raw, seenSpecs, &nodes, &edges)
		extractPathRefsFromLine(d, fileNode.ID, raw, RelReferences, seenEdges, seenTargetNodes, &nodes, &edges)
	}
	return nodes, edges
}
