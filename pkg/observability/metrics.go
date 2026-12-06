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

package observability

import (
	"context"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Metrics (spec_027_parity PAR-MOD-07): counters of what Blitz does,
// exported with traces and logs when telemetry is on. Without it the global
// meter does nothing, so recording costs next to nothing.

var (
	metricsOnce sync.Once
	instruments struct {
		sessions        metric.Int64Counter
		turns           metric.Int64Counter
		tokens          metric.Int64Counter
		cost            metric.Float64Counter
		toolCalls       metric.Int64Counter
		approvals       metric.Int64Counter
		optimized       metric.Int64Counter
		tierCalls       metric.Int64Counter
		tierEscalations metric.Int64Counter
		ttft            metric.Float64Histogram
		cacheHitRatio   metric.Float64Histogram
		taskCost        metric.Float64Histogram
		taskCalls       metric.Int64Histogram
	}
)

// meter makes the instruments on first use, from the global meter
// provider then in place.
func meter() {
	metricsOnce.Do(func() {
		m := otel.Meter(ServiceName)
		instruments.sessions, _ = m.Int64Counter("blitz.session.count", metric.WithDescription("Sessions started or resumed"), metric.WithUnit("{session}"))
		instruments.turns, _ = m.Int64Counter("blitz.turn.count", metric.WithDescription("Prompts run, by agent and outcome"), metric.WithUnit("{turn}"))
		instruments.tokens, _ = m.Int64Counter("blitz.token.usage", metric.WithDescription("Model tokens, by model and type"), metric.WithUnit("{token}"))
		instruments.cost, _ = m.Float64Counter("blitz.cost.usage", metric.WithDescription("Estimated model cost, by model"), metric.WithUnit("USD"))
		instruments.toolCalls, _ = m.Int64Counter("blitz.tool.calls", metric.WithDescription("Tool calls, by tool and outcome"), metric.WithUnit("{call}"))
		instruments.optimized, _ = m.Int64Counter("blitz.optimizer.chars_saved", metric.WithDescription("Characters the session optimizer kept out of model requests, by mode and kind"), metric.WithUnit("{char}"))
		instruments.tierCalls, _ = m.Int64Counter("blitz.tier.calls", metric.WithDescription("Model calls routed by complexity tier, agent, and model"), metric.WithUnit("{call}"))
		instruments.tierEscalations, _ = m.Int64Counter("blitz.tier.escalations", metric.WithDescription("Model tier escalations, by source tier, target tier, and reason"), metric.WithUnit("{escalation}"))
		instruments.approvals, _ = m.Int64Counter("blitz.approval.decisions", metric.WithDescription("Approval decisions, by action kind and how they were made"), metric.WithUnit("{decision}"))
		instruments.ttft, _ = m.Float64Histogram("blitz.model.ttft", metric.WithDescription("Time to first token from model calls, by model"), metric.WithUnit("s"))
		instruments.cacheHitRatio, _ = m.Float64Histogram("blitz.cache.hit_ratio", metric.WithDescription("Fraction of input tokens served from prompt cache, by model"), metric.WithUnit("1"))
		instruments.taskCost, _ = m.Float64Histogram("blitz.task.cost_usd", metric.WithDescription("End-to-end estimated USD cost per finished turn or sub-agent task"), metric.WithUnit("USD"))
		instruments.taskCalls, _ = m.Int64Histogram("blitz.task.calls", metric.WithDescription("Model calls per finished turn or sub-agent task"), metric.WithUnit("{call}"))
	})
}

// RecordSession counts a session started (reason: startup, new, resume…).
func RecordSession(ctx context.Context, reason string) {
	meter()
	instruments.sessions.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", reason)))
}

// RecordTurn counts a prompt run by agent: ok, error, blocked or limit.
func RecordTurn(ctx context.Context, agent, outcome string) {
	meter()
	instruments.turns.Add(ctx, 1, metric.WithAttributes(attribute.String("agent", agent), attribute.String("outcome", outcome)))
}

// RecordTokens counts a model call's tokens (input, output, cached input)
// and its estimated cost (when priced).
func RecordTokens(ctx context.Context, model string, input, output, cached int64, costUSD float64, priced bool) {
	meter()
	for _, t := range []struct {
		kind string
		n    int64
	}{{"input", input}, {"output", output}, {"cached_input", cached}} {
		if t.n > 0 {
			instruments.tokens.Add(ctx, t.n, metric.WithAttributes(attribute.String("model", model), attribute.String("type", t.kind)))
		}
	}
	if priced && costUSD > 0 {
		instruments.cost.Add(ctx, costUSD, metric.WithAttributes(attribute.String("model", model)))
	}
}

// RecordCacheWrite counts prompt tokens written to the prompt cache for model.
func RecordCacheWrite(ctx context.Context, model string, tokens int64) {
	if tokens <= 0 {
		return
	}
	meter()
	instruments.tokens.Add(ctx, tokens, metric.WithAttributes(attribute.String("model", model), attribute.String("type", "cache_write")))
}

// RecordTTFT records the time to first token for a model call, by model.
func RecordTTFT(ctx context.Context, model string, d time.Duration) {
	if d < 0 {
		return
	}
	meter()
	instruments.ttft.Record(ctx, d.Seconds(), metric.WithAttributes(attribute.String("model", model)))
}

// RecordCacheHitRatio records the fraction of input tokens served from prompt
// cache, clamped to [0, 1], when input > 0.
func RecordCacheHitRatio(ctx context.Context, model string, input, cached int64) {
	if input <= 0 {
		return
	}
	ratio := min(max(float64(cached)/float64(input), 0), 1)
	meter()
	instruments.cacheHitRatio.Record(ctx, ratio, metric.WithAttributes(attribute.String("model", model)))
}

// RecordToolCall counts a tool call: ok or error.
func RecordToolCall(ctx context.Context, tool, outcome string) {
	meter()
	instruments.toolCalls.Add(ctx, 1, metric.WithAttributes(attribute.String("tool", tool), attribute.String("outcome", outcome)))
}

// RecordOptimized counts the characters the session optimizer saved from a
// model request, by mode (general, coding) and kind (prompt, tool)
// (.agents/specs/008 OPT-08).
func RecordOptimized(ctx context.Context, mode, kind string, chars int64) {
	if chars <= 0 {
		return
	}
	meter()
	instruments.optimized.Add(ctx, chars, metric.WithAttributes(attribute.String("mode", mode), attribute.String("kind", kind)))
}

// RecordApproval counts an approval decision by action kind and how it was
// made (its first word: user, rule-allow, mode-bypass, hook-deny…).
func RecordApproval(ctx context.Context, kind, decision string) {
	meter()
	how, _, _ := strings.Cut(decision, " ")
	instruments.approvals.Add(ctx, 1, metric.WithAttributes(attribute.String("kind", kind), attribute.String("decision", how)))
}

// RecordTierCall counts a model call routed under complexity tier, agent, and
// serving model (.agents/specs/009 TIER-10).
func RecordTierCall(ctx context.Context, tier, agent, model string) {
	if tier == "" {
		return
	}
	meter()
	instruments.tierCalls.Add(ctx, 1, metric.WithAttributes(
		attribute.String("tier", tier),
		attribute.String("agent", agent),
		attribute.String("model", model),
	))
}

// RecordTierEscalation counts an escalation from fromTier to toTier for reason
// ("failures" or "budget") (.agents/specs/009 TIER-10).
func RecordTierEscalation(ctx context.Context, fromTier, toTier, reason string) {
	if fromTier == "" || toTier == "" {
		return
	}
	meter()
	instruments.tierEscalations.Add(ctx, 1, metric.WithAttributes(
		attribute.String("from_tier", fromTier),
		attribute.String("to_tier", toTier),
		attribute.String("reason", reason),
	))
}

// RecordTaskOutcome records the end-to-end cost and model-call count of a
// finished turn or sub-agent task (.agents/specs/009 TIER-13).
func RecordTaskOutcome(ctx context.Context, agent, tier string, escalated bool, outcome string, costUSD float64, calls int64) {
	if calls <= 0 {
		return
	}
	meter()
	attrs := metric.WithAttributes(
		attribute.String("agent", agent),
		attribute.String("tier", tier),
		attribute.Bool("escalated", escalated),
		attribute.String("outcome", outcome),
	)
	if costUSD >= 0 {
		instruments.taskCost.Record(ctx, costUSD, attrs)
	}
	instruments.taskCalls.Record(ctx, calls, attrs)
}
