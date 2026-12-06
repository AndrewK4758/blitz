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
	"log/slog"

	"github.com/retail-cortex/blitz/pkg/engine/optimizer"
	"github.com/retail-cortex/blitz/pkg/observability"
	"github.com/retail-cortex/blitz/pkg/textutil"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/genai"
)

// applyOptimizer is optimizer.Apply, swapped in tests.
var applyOptimizer = optimizer.Apply

// optimize is contents as the run's optimizer settings shrink them
// (.agents/specs/008), contents itself when they are off. It runs before
// secrets are put in, so no secret's value passes through it. What it saved
// is counted and noted on the turn's span; when it fails, the contents go
// out as they were (OPT-07).
func (e *Engine) optimize(ctx context.Context, contents []*genai.Content) []*genai.Content {
	st := stateFrom(ctx)
	if st == nil || !st.optimizer.Enabled {
		return contents
	}
	s := st.optimizer.Resolve()
	out, stats, err := applyOptimizer(contents, s, e.prunable)
	if err != nil {
		slog.WarnContext(ctx, "optimizer failed; sending the request unchanged", "session", st.sessionID, "error", err)
		return contents
	}
	observability.RecordOptimized(ctx, s.Mode, "prompt", int64(stats.PromptChars))
	observability.RecordOptimized(ctx, s.Mode, "tool", int64(stats.ToolChars))
	trace.SpanFromContext(ctx).AddEvent("optimizer", trace.WithAttributes(
		attribute.Bool("opt.enabled", true),
		attribute.String("opt.mode", s.Mode),
		attribute.Int("opt.chars_saved", stats.Total()),
		attribute.Int("opt.tokens_saved_est", textutil.EstimateTokensN(stats.Total())),
	))
	return out
}

// prunable reports whether tool name's results may be pruned: the noisy
// built-in tools, and every MCP server's tools.
func (e *Engine) prunable(name string) bool {
	if optimizer.Prunable(name) {
		return true
	}
	if e.toolReg == nil {
		return false
	}
	_, _, ok := e.toolReg.MCP().Lookup(name)
	return ok
}
