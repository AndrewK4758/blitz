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

package lsp

import (
	"bytes"
	"context"
	"encoding/json"
)

// maxOutlineNodes caps total returned symbols across the tree so huge
// files don't blow up context.
const maxOutlineNodes = 500

// DocumentSymbol is a symbol in a file's AST / outline tree, with
// 1-based line numbers.
type DocumentSymbol struct {
	Name          string           `json:"name"`
	Detail        string           `json:"detail,omitempty"`
	Kind          string           `json:"kind"`
	StartLine     int              `json:"start_line"`
	EndLine       int              `json:"end_line"`
	SelectionLine int              `json:"selection_line,omitempty"`
	Children      []DocumentSymbol `json:"children,omitempty"`
}

type wireDocumentSymbol struct {
	Name           string               `json:"name"`
	Detail         string               `json:"detail,omitempty"`
	Kind           int                  `json:"kind"`
	Range          wireRange            `json:"range"`
	SelectionRange wireRange            `json:"selectionRange"`
	Children       []wireDocumentSymbol `json:"children,omitempty"`
}

type wireSymbolInformation struct {
	Name          string       `json:"name"`
	Kind          int          `json:"kind"`
	ContainerName string       `json:"containerName,omitempty"`
	Location      wireLocation `json:"location"`
}

// DocumentSymbols returns the symbol tree (outline) for path.
func (m *Manager) DocumentSymbols(ctx context.Context, path string) ([]DocumentSymbol, error) {
	s, err := m.For(ctx, path)
	if err != nil {
		return nil, err
	}
	if _, err := s.sync(path); err != nil {
		return nil, err
	}
	var raw json.RawMessage
	if err := s.c.call(ctx, "textDocument/documentSymbol", map[string]any{"textDocument": map[string]any{"uri": fileURI(path)}}, &raw); err != nil {
		return nil, err
	}
	return decodeDocumentSymbols(raw)
}

func decodeDocumentSymbols(raw json.RawMessage) ([]DocumentSymbol, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var probe []struct {
		Range    *wireRange    `json:"range"`
		Location *wireLocation `json:"location"`
	}
	if err := json.Unmarshal(trimmed, &probe); err != nil {
		return nil, err
	}
	if len(probe) == 0 {
		return nil, nil
	}
	if probe[0].Range == nil && probe[0].Location != nil {
		var flat []wireSymbolInformation
		if err := json.Unmarshal(trimmed, &flat); err != nil {
			return nil, err
		}
		out := make([]DocumentSymbol, 0, min(len(flat), maxOutlineNodes))
		for _, item := range flat {
			if len(out) >= maxOutlineNodes {
				break
			}
			out = append(out, DocumentSymbol{
				Name:      item.Name,
				Detail:    item.ContainerName,
				Kind:      symbolKind(item.Kind),
				StartLine: item.Location.Range.Start.Line + 1,
				EndLine:   item.Location.Range.End.Line + 1,
			})
		}
		return out, nil
	}
	var tree []wireDocumentSymbol
	if err := json.Unmarshal(trimmed, &tree); err != nil {
		return nil, err
	}
	count := 0
	return convertDocumentSymbols(tree, &count), nil
}

func convertDocumentSymbols(items []wireDocumentSymbol, count *int) []DocumentSymbol {
	var out []DocumentSymbol
	for _, item := range items {
		if *count >= maxOutlineNodes {
			break
		}
		*count++
		ds := DocumentSymbol{
			Name:          item.Name,
			Detail:        item.Detail,
			Kind:          symbolKind(item.Kind),
			StartLine:     item.Range.Start.Line + 1,
			EndLine:       item.Range.End.Line + 1,
			SelectionLine: item.SelectionRange.Start.Line + 1,
		}
		if len(item.Children) > 0 && *count < maxOutlineNodes {
			ds.Children = convertDocumentSymbols(item.Children, count)
		}
		out = append(out, ds)
	}
	return out
}

func symbolKind(k int) string {
	if k > 0 && k < len(symbolKinds) {
		return symbolKinds[k]
	}
	return ""
}
