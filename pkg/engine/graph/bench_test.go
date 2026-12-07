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

package graph

import (
	"context"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func buildSynthetic500Corpus() []DocInput {
	docs := make([]DocInput, 0, 500)
	for i := 0; i < 400; i++ {
		pkg := fmt.Sprintf("pkg%d", i/20)
		next := (i + 1) % 400
		docs = append(docs, DocInput{
			Source: "files",
			Ref:    fmt.Sprintf("%s/file_%03d.go", pkg, i),
			Text: fmt.Sprintf(`package %s
// Implements: SPEC-%03d
type Service%03d struct{}
func NewService%03d() *Service%03d { return &Service%03d{} }
func (s *Service%03d) Run() { NewService%03d() }
`, pkg, i%25+1, i, i, i, i, i, next),
			Hash: fmt.Sprintf("h-%03d", i),
		})
	}
	for i := 0; i < 100; i++ {
		docs = append(docs, DocInput{
			Source: "files",
			Ref:    fmt.Sprintf("docs/doc_%03d.md", i),
			Text:   fmt.Sprintf("# Guide %03d\nUses `NewService%03d` for SPEC-%03d.\n", i, i*4, i%25+1),
			Hash:   fmt.Sprintf("md-%03d", i),
		})
	}
	return docs
}

func TestGraphBenchmark(t *testing.T) {
	ctx := context.Background()
	docs := buildSynthetic500Corpus()

	idx, err := Open(t.TempDir(), nil)
	require.NoError(t, err)
	defer idx.Close()

	t0 := time.Now()
	require.NoError(t, idx.Sync(ctx, docs))
	syncDur := time.Since(t0)

	t1 := time.Now()
	_ = idx.Hubs(10)
	b0 := time.Now()
	_ = idx.Bridges(10)
	bridgesCold := time.Since(b0)
	b1 := time.Now()
	_ = idx.Bridges(10)
	bridgesCached := time.Since(b1)
	_ = idx.Surprises(10)
	_ = idx.Neighborhood([]string{"file:docs/doc_000.md"}, "bfs", 2, 1000)
	_, _ = idx.SearchNodes(ctx, "Service010", 10)
	queryDur := time.Since(t1)

	st := idx.Stats()
	runtime.GC()
	var mBefore, mAfter runtime.MemStats
	runtime.ReadMemStats(&mBefore)
	idx.ReleaseMemory()
	runtime.GC()
	runtime.ReadMemStats(&mAfter)

	t.Logf("500-file corpus: docs=%d nodes=%d edges=%d communities=%d sync=%s query=%s bridges_cold=%s bridges_cached=%s heap_before=%dKB heap_after=%dKB",
		st.Docs, st.Nodes, st.Edges, st.Communities, syncDur, queryDur, bridgesCold, bridgesCached, mBefore.HeapAlloc>>10, mAfter.HeapAlloc>>10)
	assert.Less(t, bridgesCached, bridgesCold+time.Millisecond)
	require.Equal(t, 500, st.Docs)
}

func BenchmarkGraphIndexAndQuery(b *testing.B) {
	ctx := context.Background()
	docs := buildSynthetic500Corpus()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		idx, err := Open(b.TempDir(), nil)
		if err != nil {
			b.Fatal(err)
		}
		if err := idx.Sync(ctx, docs); err != nil {
			b.Fatal(err)
		}
		_ = idx.Hubs(10)
		_ = idx.Bridges(10)
		_ = idx.Neighborhood([]string{"file:docs/doc_000.md"}, "bfs", 2, 1000)
		_ = idx.Close()
	}
}
