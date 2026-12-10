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
	"bytes"
	"path"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

const (
	maxMDInputBytes   = 256 * 1024
	maxMDRegexLineLen = 4096
)

var (
	mdParser      = goldmark.DefaultParser()
	mdSpecIDRe    = regexp.MustCompile(`\b([A-Z]{2,6}-\d{1,3}[a-z]?)\b`)
	mdIdentRe     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*$`)
	mdLineOffsets = func(src []byte) []int {
		offs := []int{0}
		for i, b := range src {
			if b == '\n' {
				offs = append(offs, i+1)
			}
		}
		return offs
	}
)

func offsetToLine(offs []int, pos int) int {
	lo, hi := 0, len(offs)-1
	for lo <= hi {
		mid := (lo + hi) / 2
		if offs[mid] <= pos {
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return hi + 1
}

func extractMarkdown(d DocInput) ([]Node, []Edge) {
	rawText := d.Text
	if len(rawText) > maxMDInputBytes {
		rawText = rawText[:maxMDInputBytes]
	}
	src := []byte(rawText)
	reader := text.NewReader(src)
	doc := mdParser.Parse(reader)
	lineOffs := mdLineOffsets(src)

	fileID := "file:" + d.Ref
	nodes := []Node{{
		ID:     fileID,
		Label:  path.Base(d.Ref),
		Kind:   KindFile,
		Source: d.Source,
		Ref:    d.Ref,
		Line:   1,
	}}
	var edges []Edge

	seenLinks := make(map[string]bool)
	seenTargetNodes := make(map[string]bool)
	seenSpecs := make(map[string]bool)
	seenSyms := make(map[string]bool)
	dir := docRelDir(d)

	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.Heading:
			if node.Level <= 2 {
				title := extractNodeText(node, src)
				if title != "" {
					line := 1
					if node.Lines().Len() > 0 {
						line = offsetToLine(lineOffs, node.Lines().At(0).Start)
					}
					secID := "sec:" + d.Ref + "#" + slugify(title)
					nodes = append(nodes, Node{
						ID:     secID,
						Label:  title,
						Kind:   KindSection,
						Source: d.Source,
						Ref:    d.Ref,
						Line:   line,
					})
					edges = append(edges, Edge{
						SourceID:   fileID,
						TargetID:   secID,
						Relation:   RelDefines,
						Confidence: ConfExtracted,
						Weight:     1.0,
						DocRef:     d.Ref,
					})
				}
			}

		case *ast.Link:
			if resolved, ok := resolveWorkspaceRef(d.RootDir, dir, string(node.Destination)); ok {
				addFileTargetEdge(d, fileID, resolved, RelLinksTo, ConfExtracted, 1.0, seenLinks, seenTargetNodes, &nodes, &edges)
			}

		case *ast.Image:
			// GRPH-11: Capture image links (![alt](src)) to workspace files.
			if resolved, ok := resolveWorkspaceRef(d.RootDir, dir, string(node.Destination)); ok {
				addFileTargetEdge(d, fileID, resolved, RelLinksTo, ConfExtracted, 1.0, seenLinks, seenTargetNodes, &nodes, &edges)
			}

		case *ast.CodeSpan:
			code := strings.TrimSpace(extractNodeText(node, src))
			if len(code) >= 3 && len(code) <= 80 && mdIdentRe.MatchString(code) {
				symID := scopedID("sym:", d.RootDir, code)
				if !seenSyms[symID] {
					seenSyms[symID] = true
					edges = append(edges, Edge{
						SourceID:   fileID,
						TargetID:   symID,
						Relation:   RelReferences,
						Confidence: ConfInferred,
						Weight:     0.6,
						DocRef:     d.Ref,
					})
				}
			}
		}
		return ast.WalkContinue, nil
	})

	// Extract spec IDs from raw text, skipping overly long lines.
	for _, line := range strings.Split(rawText, "\n") {
		if len(line) > maxMDRegexLineLen {
			continue
		}
		for _, m := range mdSpecIDRe.FindAllStringSubmatch(line, -1) {
			specID := m[1]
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
			})
			edges = append(edges, Edge{
				SourceID:   fileID,
				TargetID:   specNodeID,
				Relation:   RelReferences,
				Confidence: ConfExtracted,
				Weight:     1.0,
				DocRef:     d.Ref,
			})
		}
	}

	return nodes, edges
}

func extractNodeText(n ast.Node, src []byte) string {
	var buf bytes.Buffer
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		if t, ok := c.(*ast.Text); ok {
			buf.Write(t.Segment.Value(src))
		} else if c.HasChildren() {
			buf.WriteString(extractNodeText(c, src))
		}
	}
	return strings.TrimSpace(buf.String())
}

func slugify(s string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}
