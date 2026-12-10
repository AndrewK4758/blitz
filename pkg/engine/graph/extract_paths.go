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

// GRPH-11: Capture link/reference edges to workspace files including unindexed
// data/media targets (.csv, .xlsx, .png, etc.) and materialize stub KindFile nodes.
var quotedPathRe = regexp.MustCompile(`["'\x60]([^"'\x60\s<>|*?]+\.(?:csv|tsv|xlsx|xls|ods|parquet|json|pdf|docx|png|jpg|jpeg|gif|webp|svg|md|markdown|py|go|ts|tsx|js|jsx|sql|sh|yaml|yml|toml|txt|ipynb))["'\x60]`)

func resolveWorkspaceRef(rootDir, baseDir, raw string) (string, bool) {
	dest := strings.TrimSpace(strings.ReplaceAll(raw, `\`, "/"))
	if dest == "" ||
		strings.HasPrefix(dest, "http://") ||
		strings.HasPrefix(dest, "https://") ||
		strings.HasPrefix(dest, "mailto:") ||
		strings.HasPrefix(dest, "data:") ||
		strings.HasPrefix(dest, "#") ||
		strings.HasPrefix(dest, "/") ||
		(len(dest) >= 2 && dest[1] == ':') {
		return "", false
	}
	if idx := strings.IndexAny(dest, "#?"); idx >= 0 {
		dest = dest[:idx]
	}
	if dest == "" {
		return "", false
	}
	resolved := path.Clean(path.Join(baseDir, dest))
	if resolved == "." || resolved == ".." || strings.HasPrefix(resolved, "../") || strings.HasPrefix(resolved, "/") {
		return "", false
	}
	if rootDir != "" {
		return rootDir + "/" + resolved, true
	}
	return resolved, true
}

func addFileTargetEdge(d DocInput, sourceID, resolved string, rel Relation, conf Confidence, weight float64, seenEdges, seenNodes map[string]bool, nodes *[]Node, edges *[]Edge) {
	tgtID := "file:" + resolved
	edgeKey := sourceID + "->" + string(rel) + "->" + tgtID
	if !seenEdges[edgeKey] {
		seenEdges[edgeKey] = true
		*edges = append(*edges, Edge{
			SourceID:   sourceID,
			TargetID:   tgtID,
			Relation:   rel,
			Confidence: conf,
			Weight:     weight,
			DocRef:     d.Ref,
		})
	}
	if resolved != d.Ref && !seenNodes[tgtID] {
		seenNodes[tgtID] = true
		*nodes = append(*nodes, Node{
			ID:     tgtID,
			Label:  path.Base(resolved),
			Kind:   KindFile,
			Source: "files",
			Ref:    resolved,
			Line:   1,
		})
	}
}

func extractPathRefsFromLine(d DocInput, sourceID, line string, rel Relation, seenEdges, seenNodes map[string]bool, nodes *[]Node, edges *[]Edge) {
	if len(line) > maxRegexLineBytes {
		return
	}
	dir := docRelDir(d)
	for _, m := range quotedPathRe.FindAllStringSubmatch(line, -1) {
		if resolved, ok := resolveWorkspaceRef(d.RootDir, dir, m[1]); ok {
			addFileTargetEdge(d, sourceID, resolved, rel, ConfExtracted, 1.0, seenEdges, seenNodes, nodes, edges)
		}
	}
}

func extractSpecIDsFromLine(d DocInput, sourceID, line string, seenSpecs map[string]bool, nodes *[]Node, edges *[]Edge) {
	if len(line) > maxRegexLineBytes {
		return
	}
	for _, m := range mdSpecIDRe.FindAllStringSubmatch(line, -1) {
		specID := m[1]
		if seenSpecs[specID] {
			continue
		}
		seenSpecs[specID] = true
		specNodeID := scopedID("spec:", d.RootDir, specID)
		*nodes = append(*nodes, Node{
			ID:     specNodeID,
			Label:  specID,
			Kind:   KindSpec,
			Source: d.Source,
			Ref:    d.Ref,
		})
		*edges = append(*edges, Edge{
			SourceID:   sourceID,
			TargetID:   specNodeID,
			Relation:   RelReferences,
			Confidence: ConfExtracted,
			Weight:     1.0,
			DocRef:     d.Ref,
		})
	}
}
