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
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSearchExternalRootsEnrichFolderAndOpenPurge(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	now := time.Now()
	extRoot := filepath.ToSlash(filepath.Join(t.TempDir(), ".hidden-parent", "build", "ext-ro"))
	notesRef := path.Join(extRoot, "docs", "notes.md")
	outRef := path.Join(extRoot, "build", "out.go")
	extFolder := strings.Join([]string{extRoot, ""}, "/")
	docsFolder := strings.Join([]string{extRoot, "docs", ""}, "/")

	src := newSource("files")
	src.set("local.go", "package local", now)
	src.items[notesRef] = memItem{
		doc:  Doc{Title: "notes.md", Text: "External architecture car guide"},
		mod:  now,
		size: 31,
	}
	src.items[outRef] = memItem{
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

	// Enricher must describe notes.md inside the hidden/build ancestor extRoot,
	// while still skipping root-relative build/out.go.
	assert.Contains(t, enr.described(), "notes.md")
	assert.NotContains(t, enr.described(), "out.go")

	// Folder filtering preserves external root prefixes across semantic and keyword modes.
	hits, err := idx.Search(ctx, Query{Text: "architecture", Folder: docsFolder})
	require.NoError(t, err)
	require.Len(t, hits, 1)
	assert.Equal(t, notesRef, hits[0].Ref)

	kwHits, err := idx.Search(ctx, Query{Text: "architecture", Mode: ModeKeyword, Folder: extFolder})
	require.NoError(t, err)
	require.Len(t, kwHits, 1)
	assert.Equal(t, notesRef, kwHits[0].Ref)

	// Root "/" folder filter matches all indexed documents without error.
	allHits, err := idx.Search(ctx, Query{Text: "architecture", Mode: ModeKeyword, Folder: "/"})
	require.NoError(t, err)
	require.Len(t, allHits, 1)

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

	// Cross-OS external root normalization & folder filtering via public Open/Scan/Search.
	winSrc := newSource("files")
	winSrc.set("rel/file.txt", "windows guide local token", now)
	winSrc.items["C:/Ext/Docs/spec.md"] = memItem{doc: Doc{Title: "spec.md", Text: "windows guide spec token"}, mod: now, size: 24}
	winSrc.items["C:/Ext/Docs-extra/other.md"] = memItem{doc: Doc{Title: "other.md", Text: "windows guide extra token"}, mod: now, size: 25}
	winSrc.items[`\\server\share\file.txt`] = memItem{doc: Doc{Title: "unc.txt", Text: "unconfigured unc token"}, mod: now, size: 22}

	idxWin, err := Open(t.TempDir(), []Source{winSrc}, nil,
		WithExternalRoots([]string{`  C:\Ext\Docs\  `, "/", ""}),
		WithEmbedder(emb),
	)
	require.NoError(t, err)
	defer idxWin.Close()
	require.NoError(t, idxWin.Scan(ctx))

	for _, tc := range []struct {
		name   string
		mode   string
		folder string
		want   []string
	}{
		{name: "backslash_windows_folder_hybrid", folder: `C:\Ext\Docs\`, want: []string{"C:/Ext/Docs/spec.md"}},
		{name: "lowercase_windows_folder_keyword", mode: ModeKeyword, folder: "c:/ext/docs", want: []string{"C:/Ext/Docs/spec.md"}},
		{name: "relative_folder_keyword", mode: ModeKeyword, folder: "/rel/", want: []string{"rel/file.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := idxWin.Search(ctx, Query{Text: "token", Mode: tc.mode, Folder: tc.folder})
			require.NoError(t, err)
			var refs []string
			for _, h := range got {
				refs = append(refs, h.Ref)
			}
			assert.Equal(t, tc.want, refs)
		})
	}

	// Open with active embedder after external roots were removed triggers dropStale on openVectors.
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
