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

package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Implements: SRV-08

func writeTestLedger(t *testing.T, storageDir, id, workspace string, calls []api.Call) {
	t.Helper()
	require.NoError(t, os.MkdirAll(storageDir, 0o700))
	meta, err := json.Marshal(map[string]any{
		"id":        id,
		"title":     "session " + id,
		"workspace": workspace,
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(storageDir, id+usageMetaSuffix), meta, 0o600))

	f, err := os.OpenFile(filepath.Join(storageDir, id+usageLedgerSuffix), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	require.NoError(t, err)
	defer f.Close()
	for _, c := range calls {
		line, err := json.Marshal(c)
		require.NoError(t, err)
		_, err = f.Write(append(line, '\n'))
		require.NoError(t, err)
	}
}

func TestAggregateUsageWindowsAndMetrics(t *testing.T) {
	storageDir := t.TempDir()
	c, _ := serve(t, func(cfg *config.Config) {
		cfg.Session.StorageDir = storageDir
	})

	fixedNow := time.Date(2026, 12, 11, 18, 0, 0, 0, time.UTC)
	origNow := timeNow
	timeNow = func() time.Time { return fixedNow }
	t.Cleanup(func() { timeNow = origNow })

	wsA, _ := filepath.EvalSymlinks(t.TempDir())
	wsB, _ := filepath.EvalSymlinks(t.TempDir())

	haikuPrice := &api.Price{Input: 1.0, CachedInput: 0.1, CacheWrite: 1.25, Output: 5.0}
	opusPrice := &api.Price{Input: 5.0, CachedInput: 0.5, CacheWrite: 6.25, Output: 25.0}

	// Session 1 in wsA: one call 2h ago (Haiku with 50% cache hit) and one call 3d ago (Opus).
	writeTestLedger(t, storageDir, "s-a1", wsA, []api.Call{
		{
			Time:    fixedNow.Add(-2 * time.Hour),
			Model:   "claude-haiku-4-5",
			Purpose: api.PurposeTurn,
			Price:   haikuPrice,
			Usage: api.Usage{
				Calls:   1,
				Input:   1_000_000,
				Cached:  500_000,
				Output:  100_000,
				CostUSD: (500_000*1.0 + 500_000*0.1 + 100_000*5.0) / 1e6, // $1.05
				Priced:  true,
			},
		},
		{
			Time:    fixedNow.Add(-3 * 24 * time.Hour),
			Model:   "claude-opus-5-5",
			Purpose: api.PurposeReview,
			Price:   opusPrice,
			Usage: api.Usage{
				Calls:   1,
				Input:   200_000,
				Cached:  0,
				Output:  40_000,
				CostUSD: (200_000*5.0 + 40_000*25.0) / 1e6, // $2.00
				Priced:  true,
			},
		},
	})

	// Session 2 in wsA: 20d ago and 60d ago + one outside 90d (120d ago).
	writeTestLedger(t, storageDir, "s-a2", wsA, []api.Call{
		{
			Time:    fixedNow.Add(-20 * 24 * time.Hour),
			Model:   "claude-haiku-4-5",
			Purpose: api.PurposeCompaction,
			Price:   haikuPrice,
			Usage:   api.Usage{Calls: 1, Input: 100_000, Output: 10_000, CostUSD: 0.15, Priced: true},
		},
		{
			Time:    fixedNow.Add(-60 * 24 * time.Hour),
			Model:   "claude-haiku-4-5",
			Purpose: api.PurposeTurn,
			Price:   haikuPrice,
			Usage:   api.Usage{Calls: 1, Input: 100_000, Output: 10_000, CostUSD: 0.15, Priced: true},
		},
		{
			Time:    fixedNow.Add(-120 * 24 * time.Hour),
			Model:   "claude-opus-5-5",
			Purpose: api.PurposeTurn,
			Price:   opusPrice,
			Usage:   api.Usage{Calls: 1, Input: 100_000, Output: 10_000, CostUSD: 0.75, Priced: true},
		},
	})

	// Session 3 in wsB: 1h ago.
	writeTestLedger(t, storageDir, "s-b1", wsB, []api.Call{
		{
			Time:    fixedNow.Add(-1 * time.Hour),
			Model:   "claude-haiku-4-5",
			Purpose: api.PurposeTurn,
			Price:   haikuPrice,
			Usage:   api.Usage{Calls: 1, Input: 500_000, Output: 50_000, CostUSD: 0.75, Priced: true},
		},
	})

	ctx := context.Background()

	cases := []struct {
		window       string
		wantWindow   string
		wantCalls    int32
		wantSessions int32
		wantBuckets  int
	}{
		{"24h", "24h", 1, 1, 1},
		{"", "7d", 2, 1, 2},
		{"7d", "7d", 2, 1, 2},
		{"30d", "30d", 3, 2, 3},
		{"90d", "90d", 4, 2, 4},
	}
	for _, tc := range cases {
		t.Run("window_"+tc.window, func(t *testing.T) {
			resp, err := c.sessions.AggregateUsage(ctx, connect.NewRequest(&pb.AggregateUsageRequest{
				Workspace: wsA,
				Window:    tc.window,
			}))
			require.NoError(t, err)
			msg := resp.Msg
			assert.Equal(t, tc.wantWindow, msg.Window)
			assert.Equal(t, tc.wantCalls, msg.Total.Calls)
			assert.Equal(t, tc.wantSessions, msg.Sessions)
			assert.Len(t, msg.Buckets, tc.wantBuckets)
		})
	}

	// Verify 7d metrics on wsA: cache hit rate, cache savings, and tiering savings.
	resp7d, err := c.sessions.AggregateUsage(ctx, connect.NewRequest(&pb.AggregateUsageRequest{
		Workspace: wsA,
		Window:    "7d",
	}))
	require.NoError(t, err)
	m := resp7d.Msg
	assert.InDelta(t, 3.05, m.Total.CostUsd, 1e-6)
	assert.InDelta(t, 500_000.0/1_200_000.0, m.CacheHitRate, 1e-6)
	// Cached 500k tokens on Haiku saved (1.0 - 0.1) * 0.5 = $0.45.
	assert.InDelta(t, 0.45, m.CacheSavingsUsd, 1e-6)
	// Frontier baseline is Opus: Haiku call (500k uncached, 500k cached, 100k output) on Opus =
	// (500k*5 + 500k*0.5 + 100k*25)/1e6 = $5.25 vs actual $1.05 -> $4.20 saved!
	assert.Equal(t, "claude-opus-5-5", m.FrontierModel)
	assert.InDelta(t, 7.25, m.FrontierBaselineUsd, 1e-6)
	assert.InDelta(t, 4.20, m.TierSavingsUsd, 1e-6)
	assert.Len(t, m.ByModel, 2)
	assert.Len(t, m.ByPurpose, 2)

	// All workspaces (24h) includes wsA and wsB.
	respAll, err := c.sessions.AggregateUsage(ctx, connect.NewRequest(&pb.AggregateUsageRequest{
		Workspace: wsA,
		Window:    "24h",
		All:       true,
	}))
	require.NoError(t, err)
	assert.Equal(t, int32(2), respAll.Msg.Total.Calls)
	assert.Equal(t, int32(2), respAll.Msg.Sessions)
	assert.Contains(t, respAll.Msg.Buckets[0].Label, "T") // hourly bucket for 24h

	// Invalid window returns INVALID_ARGUMENT.
	_, err = c.sessions.AggregateUsage(ctx, connect.NewRequest(&pb.AggregateUsageRequest{
		Workspace: wsA,
		Window:    "2y",
	}))
	code, info := errorReason(t, err)
	assert.Equal(t, connect.CodeInvalidArgument, code)
	assert.Equal(t, "INVALID_ARGUMENT", info.Reason)
}
