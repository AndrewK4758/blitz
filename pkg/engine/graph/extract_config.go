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
	"strings"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"
)

// extractTOML decodes TOML configuration files, emitting top-level keys/tables
// as KindSection nodes and extracting spec IDs and relative workspace file
// references from string values (GRPH-10, GRPH-11).
func extractTOML(d DocInput) ([]Node, []Edge) {
	fileNode := baseFileNode(d)
	nodes := []Node{fileNode}
	var edges []Edge

	var rawMap map[string]any
	if _, err := toml.Decode(d.Text, &rawMap); err != nil {
		return nodes, edges
	}

	seenSpecs := make(map[string]bool)
	seenEdges := make(map[string]bool)
	seenTargetNodes := make(map[string]bool)
	seenSections := make(map[string]bool)
	dir := docRelDir(d)

	for k, v := range rawMap {
		slug := slugify(k)
		if slug == "" {
			slug = k
		}
		secID := "sec:" + d.Ref + "#" + slug
		if !seenSections[secID] {
			seenSections[secID] = true
			nodes = append(nodes, Node{
				ID:     secID,
				Label:  k,
				Kind:   KindSection,
				Source: d.Source,
				Ref:    d.Ref,
				Line:   1,
			})
			edges = append(edges, Edge{
				SourceID:   fileNode.ID,
				TargetID:   secID,
				Relation:   RelDefines,
				Confidence: ConfExtracted,
				Weight:     1.0,
				DocRef:     d.Ref,
			})
		}
		walkConfigValue(d, fileNode.ID, dir, v, seenSpecs, seenEdges, seenTargetNodes, &nodes, &edges)
	}
	return nodes, edges
}

func walkConfigValue(d DocInput, fileID, dir string, v any, seenSpecs, seenEdges, seenTargetNodes map[string]bool, nodes *[]Node, edges *[]Edge) {
	switch val := v.(type) {
	case string:
		extractSpecIDsFromLine(d, fileID, val, seenSpecs, nodes, edges)
		if quotedPathRe.MatchString(`"` + val + `"`) {
			if resolved, ok := resolveWorkspaceRef(d.RootDir, dir, val); ok {
				addFileTargetEdge(d, fileID, resolved, RelReferences, ConfExtracted, 1.0, seenEdges, seenTargetNodes, nodes, edges)
			}
		}
		extractPathRefsFromLine(d, fileID, val, RelReferences, seenEdges, seenTargetNodes, nodes, edges)
	case []any:
		for _, item := range val {
			walkConfigValue(d, fileID, dir, item, seenSpecs, seenEdges, seenTargetNodes, nodes, edges)
		}
	case map[string]any:
		for _, item := range val {
			walkConfigValue(d, fileID, dir, item, seenSpecs, seenEdges, seenTargetNodes, nodes, edges)
		}
	}
}

// extractYAML parses YAML configuration files using yaml.Node to preserve line
// numbers, emitting top-level keys as KindSection nodes and extracting spec IDs
// and relative workspace file references from string scalars (GRPH-10, GRPH-11).
func extractYAML(d DocInput) ([]Node, []Edge) {
	fileNode := baseFileNode(d)
	nodes := []Node{fileNode}
	var edges []Edge

	var root yaml.Node
	if err := yaml.Unmarshal([]byte(d.Text), &root); err != nil {
		return nodes, edges
	}

	seenSpecs := make(map[string]bool)
	seenEdges := make(map[string]bool)
	seenTargetNodes := make(map[string]bool)
	seenSections := make(map[string]bool)
	dir := docRelDir(d)

	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		top := root.Content[0]
		if top.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(top.Content); i += 2 {
				kNode := top.Content[i]
				vNode := top.Content[i+1]
				key := strings.TrimSpace(kNode.Value)
				if key != "" {
					slug := slugify(key)
					if slug == "" {
						slug = key
					}
					secID := "sec:" + d.Ref + "#" + slug
					if !seenSections[secID] {
						seenSections[secID] = true
						line := kNode.Line
						if line <= 0 {
							line = 1
						}
						nodes = append(nodes, Node{
							ID:     secID,
							Label:  key,
							Kind:   KindSection,
							Source: d.Source,
							Ref:    d.Ref,
							Line:   line,
						})
						edges = append(edges, Edge{
							SourceID:   fileNode.ID,
							TargetID:   secID,
							Relation:   RelDefines,
							Confidence: ConfExtracted,
							Weight:     1.0,
							DocRef:     d.Ref,
						})
					}
				}
				walkYAMLNode(d, fileNode.ID, dir, vNode, seenSpecs, seenEdges, seenTargetNodes, &nodes, &edges)
			}
			return nodes, edges
		}
	}
	walkYAMLNode(d, fileNode.ID, dir, &root, seenSpecs, seenEdges, seenTargetNodes, &nodes, &edges)
	return nodes, edges
}

func walkYAMLNode(d DocInput, fileID, dir string, n *yaml.Node, seenSpecs, seenEdges, seenTargetNodes map[string]bool, nodes *[]Node, edges *[]Edge) {
	if n == nil {
		return
	}
	if n.Kind == yaml.ScalarNode && n.Tag == "!!str" {
		val := n.Value
		extractSpecIDsFromLine(d, fileID, val, seenSpecs, nodes, edges)
		if quotedPathRe.MatchString(`"` + val + `"`) {
			if resolved, ok := resolveWorkspaceRef(d.RootDir, dir, val); ok {
				addFileTargetEdge(d, fileID, resolved, RelReferences, ConfExtracted, 1.0, seenEdges, seenTargetNodes, nodes, edges)
			}
		}
		extractPathRefsFromLine(d, fileID, val, RelReferences, seenEdges, seenTargetNodes, nodes, edges)
		return
	}
	for _, c := range n.Content {
		walkYAMLNode(d, fileID, dir, c, seenSpecs, seenEdges, seenTargetNodes, nodes, edges)
	}
}
