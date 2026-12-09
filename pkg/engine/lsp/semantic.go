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
	"strings"
)

// Semantic tokens (spec_037_visual_editor VE-38): the editor colors a file
// it has no grammar for from its language server's tokens.

// semanticTokenTypes and semanticTokenModifiers are LSP's standard names,
// the ones the client says it knows.
var (
	semanticTokenTypes = []string{
		"namespace", "type", "class", "enum", "interface", "struct", "typeParameter",
		"parameter", "variable", "property", "enumMember", "event", "function", "method",
		"macro", "keyword", "modifier", "comment", "string", "number", "regexp", "operator", "decorator",
	}
	semanticTokenModifiers = []string{
		"declaration", "definition", "readonly", "static", "deprecated", "abstract",
		"async", "modification", "documentation", "defaultLibrary",
	}
)

// initializeResult is what's kept of a server's initialize answer. The
// provider is decoded leniently: a shape we don't expect means no
// semantic tokens, never a server that can't start.
type initializeResult struct {
	Capabilities serverCapabilities `json:"capabilities"`
}

type serverCapabilities struct {
	SemanticTokensProvider json.RawMessage `json:"semanticTokensProvider"`
}

// tokenLegend names a server's token types and modifiers by index.
type tokenLegend struct {
	Types     []string `json:"tokenTypes"`
	Modifiers []string `json:"tokenModifiers"`
}

// semanticLegend is the server's legend when it offers semantic tokens for
// whole documents ("full": true, or an object), else nil.
func (c serverCapabilities) semanticLegend() *tokenLegend {
	var p struct {
		Legend tokenLegend     `json:"legend"`
		Full   json.RawMessage `json:"full"`
	}
	if len(c.SemanticTokensProvider) == 0 || json.Unmarshal(c.SemanticTokensProvider, &p) != nil {
		return nil
	}
	full := strings.TrimSpace(string(p.Full))
	if full == "" || full == "false" || full == "null" || len(p.Legend.Types) == 0 {
		return nil
	}
	return &p.Legend
}

// SemanticToken is a colored range of one line: its type and modifiers by
// LSP's names (a type the server's legend doesn't name is "").
type SemanticToken struct {
	Start, End Position
	Type       string
	Modifiers  []string
}

// DocumentSemanticTokens are the editor document's tokens for its text at
// version: none, without an error, when its server doesn't offer them.
// A version the editor has moved past is ErrStale.
func (m *Manager) DocumentSemanticTokens(ctx context.Context, id string, version int64) ([]SemanticToken, error) {
	doc, err := m.document(id)
	if err != nil {
		return nil, err
	}
	m.docs.mu.Lock()
	stale := version != doc.Version
	text, w := serverText(doc)
	m.docs.mu.Unlock()
	if stale {
		return nil, ErrStale
	}
	if err := m.attach(ctx, doc); err != nil {
		return nil, err
	}
	m.docs.mu.Lock()
	s := doc.server
	m.docs.mu.Unlock()
	if s == nil || s.legend == nil {
		return nil, nil
	}
	var r struct {
		Data []int `json:"data"`
	}
	if err := m.call(ctx, s, "textDocument/semanticTokens/full", map[string]any{"textDocument": map[string]any{"uri": doc.uri}}, &r); err != nil {
		return nil, err
	}
	return decodeTokens(text, r.Data, *s.legend, w.prefix), nil
}

// decodeTokens turns LSP's relative encoding (deltaLine, deltaStart,
// length, type, modifiers; UTF-16 units) over the server's text into
// tokens in characters on the editor's lines: prefix is how many lines
// the server's text has before the editor's (a wrapped snippet), and
// tokens in them, or past the text, are dropped.
func decodeTokens(text string, data []int, legend tokenLegend, prefix int) []SemanticToken {
	lines := strings.Count(text, "\n") + 1
	var out []SemanticToken
	line, char := 0, 0
	for i := 0; i+4 < len(data); i += 5 {
		if data[i] > 0 {
			line += data[i]
			char = 0
		}
		char += data[i+1]
		length := data[i+2]
		if line >= lines || line < prefix || length <= 0 || char < 0 {
			continue
		}
		start := charPosition(text, wirePosition{Line: line, Character: char})
		end := charPosition(text, wirePosition{Line: line, Character: char + length})
		start.Line -= prefix
		end.Line -= prefix
		out = append(out, SemanticToken{Start: start, End: end, Type: nameAt(legend.Types, data[i+3]), Modifiers: modifierNames(legend.Modifiers, data[i+4])})
	}
	return out
}

func nameAt(names []string, i int) string {
	if i < 0 || i >= len(names) {
		return ""
	}
	return names[i]
}

// modifierNames are the names of bits set in mask.
func modifierNames(names []string, mask int) []string {
	var out []string
	for i, n := range names {
		if mask&(1<<i) != 0 {
			out = append(out, n)
		}
	}
	return out
}
