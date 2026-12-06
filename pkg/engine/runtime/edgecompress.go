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

package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/retail-cortex/blitz/pkg/engine/tiers"
	"github.com/retail-cortex/blitz/pkg/observability"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

const edgeCompressInstruction = "Extract only the relevant lines, errors, file paths, and key facts from this raw tool output. Preserve exact error messages, line numbers, and identifiers. Be concise."

var edgeCompressTimeout = 20 * time.Second

// edgeExemptKeys are FunctionResponse keys never edge-compressed, matching the
// optimizer's exempt keys so errors, paths, and diagnostics stay exact.
var edgeExemptKeys = map[string]bool{
	"error":       true,
	"path":        true,
	"diagnostics": true,
}

// edgeCompress routes oversized string fields of prunable FunctionResponse
// parts through the Lightweight tier before sending to a Mid/Frontier model
// (Implements: TIER-07).
//
// It operates strictly on copies so stored session events keep full output,
// caches compressed strings by SHA-256 of (tool, key, raw) on Engine so
// subsequent turns produce byte-for-byte identical prompt prefixes (preserving
// prompt cache hits), and fails open to the original text on error.
func (e *Engine) edgeCompress(ctx context.Context, contents []*genai.Content) []*genai.Content {
	st := stateFrom(ctx)
	if st == nil || len(contents) == 0 {
		return contents
	}
	if activeTierFrom(ctx) == tiers.Lightweight {
		return contents
	}
	resolved := e.resolvedTiers(st)
	if !resolved.IsEnabled() || !resolved.EdgeCompressEnabled() {
		return contents
	}
	threshold := resolved.EdgeCompressBytes
	if threshold <= 0 {
		return contents
	}

	var (
		lightLLM     model.LLM
		lightAttempt bool
		out          []*genai.Content
	)
	getLight := func() model.LLM {
		if lightAttempt {
			return lightLLM
		}
		lightAttempt = true
		m, err := e.resolveTierLLM(ctx, resolved, tiers.Lightweight)
		if err != nil {
			slog.WarnContext(ctx, "edge compression skipped; lightweight model unavailable", "error", err)
			return nil
		}
		lightLLM = m
		return lightLLM
	}

	for i, c := range contents {
		var cp *genai.Content
		if c != nil {
			for j, p := range c.Parts {
				q := e.edgeCompressPart(ctx, p, threshold, getLight)
				if q == nil {
					continue
				}
				if cp == nil {
					cp = &genai.Content{Role: c.Role, Parts: append([]*genai.Part(nil), c.Parts...)}
				}
				cp.Parts[j] = q
			}
		}
		if cp == nil {
			if out != nil {
				out = append(out, c)
			}
			continue
		}
		if out == nil {
			out = append(make([]*genai.Content, 0, len(contents)), contents[:i]...)
		}
		out = append(out, cp)
	}
	if out == nil {
		return contents
	}
	return out
}

// edgeCompressPart returns a copy of p with oversized prunable string fields
// edge-compressed, or nil when nothing in p changed.
func (e *Engine) edgeCompressPart(ctx context.Context, p *genai.Part, threshold int, getLight func() model.LLM) *genai.Part {
	if p == nil || p.FunctionResponse == nil {
		return nil
	}
	fr := p.FunctionResponse
	if fr.Response == nil || !e.prunable(fr.Name) {
		return nil
	}
	var cloned map[string]any
	for _, k := range slices.Sorted(maps.Keys(fr.Response)) {
		if edgeExemptKeys[k] {
			continue
		}
		raw, ok := fr.Response[k].(string)
		if !ok || len(raw) <= threshold {
			continue
		}
		compressed, ok := e.compressToolField(ctx, fr.Name, k, raw, getLight)
		if !ok {
			continue
		}
		if cloned == nil {
			cloned = maps.Clone(fr.Response)
		}
		cloned[k] = compressed
	}
	if cloned == nil {
		return nil
	}
	frCopy := *fr
	frCopy.Response = cloned
	pCopy := *p
	pCopy.FunctionResponse = &frCopy
	return &pCopy
}

// compressToolField returns a cached or newly Lightweight-compressed extraction
// of raw, or ("", false) on error / non-shrinking output (fail-open).
func (e *Engine) compressToolField(ctx context.Context, toolName, key, raw string, getLight func() model.LLM) (string, bool) {
	sum := sha256.Sum256([]byte(toolName + "\x00" + key + "\x00" + raw))
	cacheKey := hex.EncodeToString(sum[:])
	if cached, ok := e.edgeCache.Load(cacheKey); ok {
		if s, ok := cached.(string); ok && s != "" {
			return s, true
		}
	}
	llm := getLight()
	if llm == nil {
		return "", false
	}
	cctx, cancel := context.WithTimeout(withActiveTier(ctx, tiers.Lightweight), edgeCompressTimeout)
	defer cancel()
	prompt := fmt.Sprintf("Tool: %s\nField: %s\n\n%s", toolName, key, raw)
	text, err := e.askModelCapped(cctx, llm, edgeCompressInstruction, prompt, 0)
	if err != nil {
		slog.WarnContext(ctx, "edge compression failed; keeping original tool output",
			"tool", toolName, "key", key, "error", err)
		return "", false
	}
	text = strings.TrimSpace(text)
	if text == "" || len(text) >= len(raw) {
		return "", false
	}
	e.edgeCache.Store(cacheKey, text)
	observability.RecordTierCall(ctx, tiers.Lightweight, "edge_compress", llm.Name())
	return text, true
}
