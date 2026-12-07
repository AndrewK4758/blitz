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
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDecodeDocumentSymbols(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    []DocumentSymbol
		wantErr bool
	}{
		{
			name: "hierarchical",
			raw: `[{
				"name": "Server",
				"detail": "struct",
				"kind": 23,
				"range": {"start": {"line": 9, "character": 0}, "end": {"line": 20, "character": 1}},
				"selectionRange": {"start": {"line": 9, "character": 5}, "end": {"line": 9, "character": 11}},
				"children": [{
					"name": "Start",
					"detail": "(ctx context.Context) error",
					"kind": 6,
					"range": {"start": {"line": 12, "character": 0}, "end": {"line": 18, "character": 1}},
					"selectionRange": {"start": {"line": 12, "character": 16}, "end": {"line": 12, "character": 21}}
				}]
			}]`,
			want: []DocumentSymbol{{
				Name:          "Server",
				Detail:        "struct",
				Kind:          "struct",
				StartLine:     10,
				EndLine:       21,
				SelectionLine: 10,
				Children: []DocumentSymbol{{
					Name:          "Start",
					Detail:        "(ctx context.Context) error",
					Kind:          "method",
					StartLine:     13,
					EndLine:       19,
					SelectionLine: 13,
				}},
			}},
		},
		{
			name: "flat SymbolInformation fallback",
			raw: `[{
				"name": "Helper",
				"kind": 12,
				"containerName": "pkg",
				"location": {
					"uri": "file:///a.go",
					"range": {"start": {"line": 4, "character": 0}, "end": {"line": 8, "character": 1}}
				}
			}]`,
			want: []DocumentSymbol{{
				Name:      "Helper",
				Detail:    "pkg",
				Kind:      "function",
				StartLine: 5,
				EndLine:   9,
			}},
		},
		{
			name: "empty array",
			raw:  `[]`,
			want: nil,
		},
		{
			name: "null response",
			raw:  `null`,
			want: nil,
		},
		{
			name: "empty raw",
			raw:  ``,
			want: nil,
		},
		{
			name:    "invalid json",
			raw:     `{not-an-array}`,
			wantErr: true,
		},
		{
			name: "unknown kind",
			raw: `[{
				"name": "Weird",
				"kind": 999,
				"range": {"start": {"line": 0, "character": 0}, "end": {"line": 0, "character": 5}},
				"selectionRange": {"start": {"line": 0, "character": 0}, "end": {"line": 0, "character": 5}}
			}]`,
			want: []DocumentSymbol{{
				Name:          "Weird",
				Kind:          "",
				StartLine:     1,
				EndLine:       1,
				SelectionLine: 1,
			}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := decodeDocumentSymbols(json.RawMessage(tt.raw))
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestDecodeDocumentSymbolsCap(t *testing.T) {
	var b strings.Builder
	b.WriteByte('[')
	for i := range maxOutlineNodes + 50 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"name":"S%d","kind":12,"range":{"start":{"line":%d,"character":0},"end":{"line":%d,"character":1}},"selectionRange":{"start":{"line":%d,"character":0},"end":{"line":%d,"character":1}}}`, i, i, i, i, i)
	}
	b.WriteByte(']')
	got, err := decodeDocumentSymbols(json.RawMessage(b.String()))
	require.NoError(t, err)
	assert.Len(t, got, maxOutlineNodes)
}

func TestDocumentSymbolsErrors(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir, []Server{{Language: "go", Command: []string{"fake"}, Extensions: []string{".go"}}}, nil)
	defer m.Close()

	_, err := m.DocumentSymbols(context.Background(), filepath.Join(dir, "notes.txt"))
	assert.ErrorIs(t, err, ErrNoServer)
}
