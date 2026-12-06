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
	"testing"
	"time"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/redact"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestMetrics(t *testing.T) {
	var nilT *Telemetry
	nilT.StartMetrics(nil) // telemetry off: nothing to do

	tel := NewTelemetry(config.TelemetryConfig{Enabled: true}, "test", redact.New(), tracetest.NewInMemoryExporter(), &memLogExporter{})
	reader := sdkmetric.NewManualReader()
	tel.StartMetrics(reader)
	t.Cleanup(func() { tel.Shutdown(context.Background()) })

	ctx := context.Background()
	RecordSession(ctx, "startup")
	RecordTurn(ctx, "blitz", "ok")
	RecordTurn(ctx, "blitz", "ok")
	RecordTurn(ctx, "qa", "error")
	RecordTokens(ctx, "gemini-3.8-flash", 100, 20, 30, 0.01, true)
	RecordTokens(ctx, "local", 5, 0, 0, 0, false)
	RecordCacheWrite(ctx, "gemini-3.8-flash", 40)
	RecordCacheWrite(ctx, "gemini-3.8-flash", 0) // no-op
	RecordTTFT(ctx, "gemini-3.8-flash", 250*time.Millisecond)
	RecordTTFT(ctx, "gemini-3.8-flash", -time.Second) // no-op
	RecordCacheHitRatio(ctx, "gemini-3.8-flash", 100, 30)
	RecordCacheHitRatio(ctx, "gemini-3.8-flash", 100, 150) // clamped to 1
	RecordCacheHitRatio(ctx, "gemini-3.8-flash", 0, 10)    // no-op
	RecordToolCall(ctx, "read_file", "ok")
	RecordApproval(ctx, "write_file", "rule-allow write(docs/**)")
	RecordApproval(ctx, "write_file", "user")
	RecordOptimized(ctx, "coding", "tool", 1200)
	RecordOptimized(ctx, "coding", "prompt", 0) // nothing saved: not counted
	// Model tiering counters (Implements: TIER-10).
	RecordTierCall(ctx, "mid", "coder", "claude-sonnet-5")
	RecordTierCall(ctx, "", "coder", "claude-sonnet-5") // no-op when tier empty
	RecordTierEscalation(ctx, "mid", "frontier", "failures")
	RecordTierEscalation(ctx, "", "frontier", "failures") // no-op when empty
	RecordTierEscalation(ctx, "mid", "", "budget")        // no-op when empty
	// Cost-per-finished-task histograms (Implements: TIER-13).
	RecordTaskOutcome(ctx, "coder", "mid", false, "ok", 0.042, 3)
	RecordTaskOutcome(ctx, "coder", "mid", false, "ok", 0.018, 2)
	RecordTaskOutcome(ctx, "coder", "mid", true, "error", 0.12, 0) // no-op when calls <= 0

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &rm))
	sums := map[string]map[string]float64{}
	hists := map[string]map[string]metricdata.HistogramDataPoint[float64]{}
	intHists := map[string]map[string]metricdata.HistogramDataPoint[int64]{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			sums[m.Name] = map[string]float64{}
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, p := range d.DataPoints {
					sums[m.Name][key(p.Attributes)] += float64(p.Value)
				}
			case metricdata.Sum[float64]:
				for _, p := range d.DataPoints {
					sums[m.Name][key(p.Attributes)] += p.Value
				}
			case metricdata.Histogram[float64]:
				hists[m.Name] = map[string]metricdata.HistogramDataPoint[float64]{}
				for _, p := range d.DataPoints {
					hists[m.Name][key(p.Attributes)] = p
				}
			case metricdata.Histogram[int64]:
				intHists[m.Name] = map[string]metricdata.HistogramDataPoint[int64]{}
				for _, p := range d.DataPoints {
					intHists[m.Name][key(p.Attributes)] = p
				}
			}
		}
	}
	assert.Equal(t, map[string]float64{"reason=startup": 1}, sums["blitz.session.count"])
	assert.Equal(t, map[string]float64{"agent=blitz,outcome=ok": 2, "agent=qa,outcome=error": 1}, sums["blitz.turn.count"])
	assert.Equal(t, map[string]float64{
		"model=gemini-3.8-flash,type=input": 100, "model=gemini-3.8-flash,type=output": 20,
		"model=gemini-3.8-flash,type=cached_input": 30, "model=gemini-3.8-flash,type=cache_write": 40,
		"model=local,type=input": 5,
	}, sums["blitz.token.usage"])
	assert.InDelta(t, 0.01, sums["blitz.cost.usage"]["model=gemini-3.8-flash"], 1e-9)
	assert.NotContains(t, sums["blitz.cost.usage"], "model=local", "unpriced: no cost")
	assert.Equal(t, map[string]float64{"outcome=ok,tool=read_file": 1}, sums["blitz.tool.calls"])
	assert.Equal(t, map[string]float64{"decision=rule-allow,kind=write_file": 1, "decision=user,kind=write_file": 1}, sums["blitz.approval.decisions"])
	assert.Equal(t, map[string]float64{"kind=tool,mode=coding": 1200}, sums["blitz.optimizer.chars_saved"])
	assert.Equal(t, map[string]float64{"agent=coder,model=claude-sonnet-5,tier=mid": 1}, sums["blitz.tier.calls"])
	assert.Equal(t, map[string]float64{"from_tier=mid,reason=failures,to_tier=frontier": 1}, sums["blitz.tier.escalations"])
	ttftPt := hists["blitz.model.ttft"]["model=gemini-3.8-flash"]
	assert.Equal(t, uint64(1), ttftPt.Count)
	assert.InDelta(t, 0.25, ttftPt.Sum, 1e-9)
	hitPt := hists["blitz.cache.hit_ratio"]["model=gemini-3.8-flash"]
	assert.Equal(t, uint64(2), hitPt.Count)
	assert.InDelta(t, 1.3, hitPt.Sum, 1e-9, "0.3 + clamped 1.0")
	taskKey := "agent=coder,escalated=false,outcome=ok,tier=mid"
	costPt := hists["blitz.task.cost_usd"][taskKey]
	assert.Equal(t, uint64(2), costPt.Count)
	assert.InDelta(t, 0.060, costPt.Sum, 1e-9)
	callsPt := intHists["blitz.task.calls"][taskKey]
	assert.Equal(t, uint64(2), callsPt.Count)
	assert.Equal(t, int64(5), callsPt.Sum)
	require.NoError(t, tel.Flush(ctx))
}

// key is a point's attributes, sorted, as text.
func key(set attribute.Set) string {
	s := ""
	for i, kv := range set.ToSlice() {
		if i > 0 {
			s += ","
		}
		s += string(kv.Key) + "=" + kv.Value.String()
	}
	return s
}

// Metric attributes that may carry content are dropped before export: an
// error.type holding an error's text (as the in-process Toolbox records
// it), and any string the redactor would mask. Names stay.
func TestMetricAttributesFiltered(t *testing.T) {
	tel := NewTelemetry(config.TelemetryConfig{Enabled: true}, "test", redact.New("db-password-1234"), tracetest.NewInMemoryExporter(), &memLogExporter{})
	reader := sdkmetric.NewManualReader()
	tel.StartMetrics(reader)
	t.Cleanup(func() { tel.Shutdown(context.Background()) })
	ctx := context.Background()
	c, err := tel.mp.Meter("toolbox").Int64Counter("toolbox.calls")
	require.NoError(t, err)
	cases := []struct {
		name string
		kv   attribute.KeyValue
		kept bool
	}{
		{"a name", attribute.String("tool", "list_tables"), true},
		{"an error's type", attribute.String("error.type", "*pgconn.PgError"), true},
		{"an error's text", attribute.String("error.type", `ERROR: relation "customers" does not exist`), false},
		{"a configured secret", attribute.String("dsn", "postgres://app:db-password-1234@host/db"), false},
		{"a key by its format", attribute.String("note", "sk-ant-TESTSECRET0123456789abcdef"), false}, // blitz:allow-secret (a made-up key)
		{"a number", attribute.Int("rows", 3), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.kept, tel.safeAttribute(tc.kv))
		})
	}
	c.Add(ctx, 1, metric.WithAttributes(attribute.String("tool", "q"), attribute.String("error.type", "pq: password authentication failed for user app")))
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &rm))
	var got []string
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if d, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == "toolbox.calls" {
				for _, p := range d.DataPoints {
					got = append(got, key(p.Attributes))
				}
			}
		}
	}
	assert.Equal(t, []string{"tool=q"}, got, "the error's text is dropped before export")
}
