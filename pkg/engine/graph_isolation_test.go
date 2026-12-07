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

package engine

import (
	"context"
	"sync"
	"testing"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMultiWorkspaceGraphIsolation verifies two concurrently open workspaces
// with identical relative paths and symbol names keep completely isolated
// graphs, survive independent queries, and leave one healthy when the other closes.
func TestMultiWorkspaceGraphIsolation(t *testing.T) {
	ctx := context.Background()

	wA, _ := openTestWith(t, func(c *config.Config) {
		dir := c.Tools.WorkspaceDir
		write(t, dir, "pkg/svc/handler.go", "package svc\n\nfunc Handle() { AlphaOnly() }\nfunc AlphaOnly() {}\n")
	})
	wB, _ := openTestWith(t, func(c *config.Config) {
		dir := c.Tools.WorkspaceDir
		write(t, dir, "pkg/svc/handler.go", "package svc\n\nfunc Handle() { BetaOnly() }\nfunc BetaOnly() {}\n")
	})

	waitGraph(t, wA, func(r api.GraphResult) bool { return r.Stats != nil && r.Stats.Docs >= 1 })
	waitGraph(t, wB, func(r api.GraphResult) bool { return r.Stats != nil && r.Stats.Docs >= 1 })

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			res, err := wA.QueryGraph(ctx, api.GraphQuery{Operation: "query", Query: "AlphaOnly"})
			assert.NoError(t, err)
			assert.Contains(t, res.Text, "AlphaOnly")
			assert.NotContains(t, res.Text, "BetaOnly")

			miss, err := wA.QueryGraph(ctx, api.GraphQuery{Operation: "query", Query: "BetaOnly"})
			assert.NoError(t, err)
			assert.Empty(t, miss.Nodes)
		}()
		go func() {
			defer wg.Done()
			res, err := wB.QueryGraph(ctx, api.GraphQuery{Operation: "query", Query: "BetaOnly"})
			assert.NoError(t, err)
			assert.Contains(t, res.Text, "BetaOnly")
			assert.NotContains(t, res.Text, "AlphaOnly")

			miss, err := wB.QueryGraph(ctx, api.GraphQuery{Operation: "query", Query: "AlphaOnly"})
			assert.NoError(t, err)
			assert.Empty(t, miss.Nodes)
		}()
	}
	wg.Wait()

	// Closing wA must leave wB completely functional.
	require.NoError(t, wA.Close())
	_, err := wA.QueryGraph(ctx, api.GraphQuery{Operation: "overview"})
	assert.ErrorIs(t, err, api.ErrGraphDisabled)

	resB, err := wB.QueryGraph(ctx, api.GraphQuery{Operation: "query", Query: "BetaOnly"})
	require.NoError(t, err)
	assert.Contains(t, resB.Text, "BetaOnly")
}

// TestConcurrentQueryAndReloadSearch hammers QueryGraph, Search, SearchStatus,
// and ReadTable concurrently with ReloadSearch toggling search.graph and
// search.enabled under -race to prove zero use-after-close races.
func TestConcurrentQueryAndReloadSearch(t *testing.T) {
	ctx := context.Background()
	w, _ := openTestWith(t, func(c *config.Config) {
		dir := c.Tools.WorkspaceDir
		write(t, dir, "main.go", "package main\n\nfunc Serve() { Work() }\nfunc Work() {}\n")
		write(t, dir, "data/sample.csv", "a,b\n1,2\n")
	})

	waitGraph(t, w, func(r api.GraphResult) bool { return r.Stats != nil && r.Stats.Docs >= 1 })

	cfgOn := *w.settings()
	cfgGraphOff := cfgOn
	cfgGraphOff.Search.Graph = false
	cfgDisabled := cfgOn
	cfgDisabled.Search.Enabled = false

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				_, _ = w.QueryGraph(ctx, api.GraphQuery{Operation: "query", Query: "Serve"})
				_, _ = w.QueryGraph(ctx, api.GraphQuery{Operation: "overview"})
				_, _ = w.Search(ctx, api.SearchQuery{Text: "Serve"})
				_ = w.SearchStatus()
				_, _ = w.ReadTable(ctx, TableQuery{Path: "data/sample.csv"})
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 6; j++ {
			w.ReloadSearch(&cfgGraphOff)
			w.ReloadSearch(&cfgDisabled)
			w.ReloadSearch(&cfgOn)
		}
	}()
	wg.Wait()
}
