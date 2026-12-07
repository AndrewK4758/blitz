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

package search

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSearchExternalRootsEnrichFolderAndOpenPurge(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	now := time.Now()
	extRoot := "/home/u/.hidden-parent/build/ext-ro"

	src := newSource("files")
	src.set("local.go", "package local", now)
	src.items[extRoot+"/docs/notes.md"] = memItem{
		doc:  Doc{Title: "notes.md", Text: "External architecture car guide"},
		mod:  now,
		size: 31,
	}
	src.items[extRoot+"/build/out.go"] = memItem{
		doc:  Doc{Title: "out.go", Text: "generated output file"},
		mod:  now,
		size: 21,
	}

	enr := &fakeEnricher{}
	emb := &fakeEmbedder{model: "fake-v1"}
	idx, err := Open(dir, []Source{src}, nil,
		WithExternalRoots([]string{extRoot}),
		WithEnricher(enr, 10, func() bool { return false }),
		WithEmbedder(emb),
	)
	require.NoError(t, err)
	require.NoError(t, idx.Scan(ctx))

	// Enricher must describe notes.md inside /home/u/.hidden-parent/build/ext-ro,
	// while still skipping root-relative build/out.go.
	assert.Contains(t, enr.described(), "notes.md")
	assert.NotContains(t, enr.described(), "out.go")

	// Folder filtering must preserve POSIX leading "/" (including vector candidates)
	// and Windows drive prefixes.
	hits, err := idx.Search(ctx, Query{Text: "architecture", Folder: extRoot + "/docs/"})
	require.NoError(t, err)
	require.Len(t, hits, 1)
	assert.Equal(t, extRoot+"/docs/notes.md", hits[0].Ref)

	kwHits, err := idx.Search(ctx, Query{Text: "architecture", Mode: ModeKeyword, Folder: extRoot + "/"})
	require.NoError(t, err)
	require.Len(t, kwHits, 1)
	assert.Equal(t, extRoot+"/docs/notes.md", kwHits[0].Ref)

	assert.True(t, inFolder("C:/ext/ro/docs/spec.md", `C:\ext\ro\docs\`))
	assert.False(t, inFolder("C:/ext/ro-other/spec.md", "C:/ext/ro"))
	sqlCond, sqlArgs := folderSQL("/ext/ro/docs/")
	assert.NotEmpty(t, sqlCond)
	assert.Equal(t, []any{"/ext/ro/docs", "/ext/ro/docs/%"}, sqlArgs)

	require.Greater(t, idx.Status().Embedded, 0)
	require.NoError(t, idx.Close())

	// Reopen with embedder DISABLED and no external roots: Open must still purge
	// removed external docs AND prune chromem-go stale chunks deterministically.
	src2 := newSource("files")
	src2.set("local.go", "package local", now)
	idx2, err := Open(dir, []Source{src2}, nil, WithExternalRoots(nil))
	require.NoError(t, err)
	defer idx2.Close()

	st := idx2.Status()
	assert.Equal(t, 1, st.Items["files"], "external root removed from docs at Open")
	var staleCount, vecCount int
	require.NoError(t, idx2.db.QueryRow(`SELECT count(*) FROM stale`).Scan(&staleCount))
	require.NoError(t, idx2.db.QueryRow(`SELECT count(*) FROM vectors`).Scan(&vecCount))
	assert.Zero(t, staleCount, "stale vector chunks pruned even with embedder nil")
	assert.Equal(t, 1, vecCount, "only local.go chunk vector remains in vectors table")

	// Verify chromem-go persistence directory has only local.go's chunk left.
	idx3, err := Open(dir, []Source{src}, nil, WithExternalRoots(nil), WithEmbedder(emb))
	require.NoError(t, err)
	defer idx3.Close()
	col := idx3.vectors.GetCollection("files", nil)
	if col != nil {
		assert.Equal(t, 1, col.Count(), filepath.Join(dir, "vectors"))
	}

	// Edge cases for search root normalization and prefix helpers.
	assert.Equal(t, "", cleanExtRoot(""))
	assert.Equal(t, "", cleanExtRoot("/"))
	assert.Equal(t, "C:/Ext", cleanExtRoot(` C:\Ext\ `))
	assert.True(t, isAbsExtRef(`\\server\share\file.txt`))
	assert.True(t, isAbsExtRef(`C:\ext\file.txt`))
	assert.False(t, isAbsExtRef("rel/file.txt"))
	assert.True(t, matchExtPrefix("c:/ext/docs", "C:/Ext/Docs"))
	assert.False(t, matchExtPrefix("c:/ext/docs-extra", "C:/Ext/Docs"))
	assert.Equal(t, "", idx3.normalizeFolder("/"))

	// Open with active embedder after external roots were removed triggers index.go dropStale on openVectors.
	dirEmb := t.TempDir()
	idxEmb1, err := Open(dirEmb, []Source{src}, nil, WithExternalRoots([]string{extRoot}), WithEmbedder(emb))
	require.NoError(t, err)
	require.NoError(t, idxEmb1.Scan(ctx))
	require.Greater(t, idxEmb1.Status().Embedded, 0)
	require.NoError(t, idxEmb1.Close())

	idxEmb2, err := Open(dirEmb, []Source{src2}, nil, WithExternalRoots(nil), WithEmbedder(emb))
	require.NoError(t, err)
	defer idxEmb2.Close()
	assert.Equal(t, 1, idxEmb2.Status().Items["files"])
	col2 := idxEmb2.vectors.GetCollection("files", nil)
	if col2 != nil {
		assert.Equal(t, 1, col2.Count())
	}
}
