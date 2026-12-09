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
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testLegend = tokenLegend{Types: []string{"keyword", "string", "function"}, Modifiers: []string{"declaration", "readonly"}}

// newTokenManager is a fake .go server offering semantic tokens with
// provider (nil: none) and answering them with data.
func newTokenManager(t *testing.T, provider any, data []int) (*Manager, *textSync, string) {
	t.Helper()
	ts := &textSync{texts: map[string]string{}, opens: map[string]int{}}
	m, _, src := newFakeManager(t, func(_ *fakeServer, method string, params json.RawMessage) (any, string) {
		ts.record(method, params)
		switch method {
		case "initialize":
			caps := map[string]any{}
			if provider != nil {
				caps["semanticTokensProvider"] = provider
			}
			return map[string]any{"capabilities": caps}, ""
		case "textDocument/semanticTokens/full":
			return map[string]any{"data": data}, ""
		}
		return nil, ""
	})
	return m, ts, src
}

// The client offers semantic tokens; a server's tokens come back decoded
// on the editor's lines, in characters, with their legend's names.
func TestDocumentSemanticTokens(t *testing.T) {
	data := []int{
		0, 0, 7, 0, 0, // package: keyword
		0, 8, 4, 2, 1, // main: function, declaration
		1, 8, 5, 1, 2, // "é🚀": string (5 UTF-16 units: quotes, é, 🚀 as 2), readonly
		0, 6, 1, 9, 0, // +: a type the legend doesn't name
		5, 0, 3, 0, 0, // past the text: dropped
	}
	m, ts, src := newTokenManager(t, map[string]any{"legend": testLegend, "full": true}, data)
	id := openReady(t, m, ts, src, "package main\nvar s = \"é🚀\" + x\n", 1)

	got, err := m.DocumentSemanticTokens(context.Background(), id, 1)
	require.NoError(t, err)
	assert.Equal(t, []SemanticToken{
		{Start: Position{1, 1}, End: Position{1, 8}, Type: "keyword"},
		{Start: Position{1, 9}, End: Position{1, 13}, Type: "function", Modifiers: []string{"declaration"}},
		{Start: Position{2, 9}, End: Position{2, 13}, Type: "string", Modifiers: []string{"readonly"}},
		{Start: Position{2, 14}, End: Position{2, 15}, Type: ""},
	}, got)

	_, err = m.DocumentSemanticTokens(context.Background(), id, 2)
	assert.ErrorIs(t, err, ErrStale)
	_, err = m.DocumentSemanticTokens(context.Background(), "doc-404", 1)
	assert.ErrorIs(t, err, ErrUnknownDocument)
}

// A server without semantic tokens, or one whose provider can't be read,
// gives none without an error, and still starts.
func TestDocumentSemanticTokensNotOffered(t *testing.T) {
	for name, provider := range map[string]any{
		"none":       nil,
		"range only": map[string]any{"legend": testLegend, "range": true},
		"no legend":  map[string]any{"full": true},
		"garbage":    "yes please",
	} {
		t.Run(name, func(t *testing.T) {
			m, ts, src := newTokenManager(t, provider, []int{0, 0, 7, 0, 0})
			id := openReady(t, m, ts, src, "package main\n", 1)
			got, err := m.DocumentSemanticTokens(context.Background(), id, 1)
			require.NoError(t, err)
			assert.Empty(t, got)
		})
	}
}

// "full" as an object (delta support) counts as offering whole documents.
func TestSemanticLegendFullObject(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"legend": testLegend, "full": map[string]any{"delta": true}})
	assert.Equal(t, &testLegend, serverCapabilities{SemanticTokensProvider: raw}.semanticLegend())
}

// A wrapped snippet's tokens are on the editor's lines: those in the
// wrapping are dropped.
func TestDecodeTokensPrefix(t *testing.T) {
	text := "package snippet\n\nx := 1\n"
	got := decodeTokens(text, []int{0, 0, 7, 0, 0, 2, 0, 1, 2, 0, 0, 5, 1, 1, 0, 0, 0, -1, 0, 0}, testLegend, 2)
	assert.Equal(t, []SemanticToken{
		{Start: Position{1, 1}, End: Position{1, 2}, Type: "function"},
		{Start: Position{1, 6}, End: Position{1, 7}, Type: "string"},
	}, got)
	assert.Empty(t, decodeTokens(text, []int{0, 0, 1}, testLegend, 0), "an incomplete group")
}

// A slow token request counts toward the server's timeouts (VE-45).
func TestSemanticTokensTimeout(t *testing.T) {
	old := requestTimeout
	requestTimeout = 20 * time.Millisecond
	t.Cleanup(func() { requestTimeout = old })
	ts := &textSync{texts: map[string]string{}, opens: map[string]int{}}
	m, _, src := newFakeManager(t, func(_ *fakeServer, method string, params json.RawMessage) (any, string) {
		ts.record(method, params)
		if method == "initialize" {
			return map[string]any{"capabilities": map[string]any{"semanticTokensProvider": map[string]any{"legend": testLegend, "full": true}}}, ""
		}
		if method == "textDocument/semanticTokens/full" {
			time.Sleep(100 * time.Millisecond)
		}
		return map[string]any{"data": []int{}}, ""
	})
	id := openReady(t, m, ts, src, "package main\n", 1)
	_, err := m.DocumentSemanticTokens(context.Background(), id, 1)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}
