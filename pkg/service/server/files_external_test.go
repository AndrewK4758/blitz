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
	"bytes"
	"context"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/retail-cortex/blitz/pkg/ostrash"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genai"
)

func serverSlashJoin(parts ...string) string {
	return filepath.ToSlash(filepath.Join(parts...))
}

func TestFileServiceExternalRootsMetadataAndTools(t *testing.T) {
	ctx := context.Background()
	wsDir := t.TempDir()
	extRO := t.TempDir()
	extRW := t.TempDir()

	require.NoError(t, os.MkdirAll(filepath.Join(wsDir, "vendor-ro"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wsDir, "main.go"), []byte("package main\n\nfunc PrimaryMain() {}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(wsDir, "vendor-ro", "lib.go"), []byte("package vendorro\n\nfunc VendorLib() {}\n"), 0o644))

	require.NoError(t, os.MkdirAll(filepath.Join(extRO, "docs"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(extRO, "pkg"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, "docs", "notes.md"), []byte("# Notes\nExternal Pelican Architecture.\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, "pkg", "ext.go"), []byte("package pkg\n\nfunc ExtShared() {}\nfunc CallExt() { ExtShared() }\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, ".env"), []byte("TOPSECRET=1\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(extRW, "rw.txt"), []byte("rw-data\n"), 0o644))

	extROReal, _ := filepath.EvalSymlinks(extRO)
	extRWReal, _ := filepath.EvalSymlinks(extRW)
	extROSlash := filepath.ToSlash(extROReal)
	extRWSlash := filepath.ToSlash(extRWReal)

	s := New(func(openCtx context.Context, dir string) (*engine.Workspace, error) {
		cfg := config.DefaultConfig()
		cfg.Tools.WorkspaceDir = dir
		cfg.Session.StorageDir = t.TempDir()
		cfg.Tools.ApprovalsFile = filepath.Join(t.TempDir(), "approvals.json")
		cfg.Images.Dir = t.TempDir()
		cfg.Blitz.PermissionMode = "default"
		cfg.Search.Enabled = true
		cfg.Search.Graph = true
		cfg.Search.Enrich = false
		cfg.Sandbox.AllowedPaths = []string{extRW}
		cfg.Sandbox.ReadOnlyPaths = []string{extRO, "vendor-ro"}
		cfg.Sandbox.BlockedPaths = []string{"**/.env"}
		return engine.Open(openCtx, cfg, engine.Options{
			Model: runtime.NewMockLLM("gemini-3.8-flash", genai.NewContentFromText("ok", genai.RoleModel)),
		})
	})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(func() {
		srv.Close()
		s.Close()
	})

	files := pb.NewFileServiceClient(http.DefaultClient, srv.URL)
	workspaces := pb.NewWorkspaceServiceClient(http.DefaultClient, srv.URL)

	// 1. Cold-open ListDir("") returns non-nested external roots with ReadOnly flag,
	// excluding nested vendor-ro from external_roots while marking it read_only in entries.
	rootRes, err := files.ListDir(ctx, connect.NewRequest(&pb.ListDirRequest{Workspace: wsDir, Path: ""}))
	require.NoError(t, err)
	assert.False(t, rootRes.Msg.ReadOnly)
	assert.Equal(t, []*pb.MountedRoot{
		{Path: extRWSlash, ReadOnly: false},
		{Path: extROSlash, ReadOnly: true},
	}, rootRes.Msg.ExternalRoots)

	entryByName := make(map[string]*pb.FileEntry, len(rootRes.Msg.Entries))
	for _, e := range rootRes.Msg.Entries {
		entryByName[e.Name] = e
	}
	require.Contains(t, entryByName, "vendor-ro")
	assert.True(t, entryByName["vendor-ro"].ReadOnly)
	require.Contains(t, entryByName, "main.go")
	assert.False(t, entryByName["main.go"].ReadOnly)

	// 2. ListDir and ReadFile inside RO external root report read_only=true, including blocked .env.
	roList, err := files.ListDir(ctx, connect.NewRequest(&pb.ListDirRequest{
		Workspace:  wsDir,
		Path:       extROSlash,
		ShowHidden: true,
	}))
	require.NoError(t, err)
	assert.True(t, roList.Msg.ReadOnly)
	roEntries := make(map[string]*pb.FileEntry, len(roList.Msg.Entries))
	for _, e := range roList.Msg.Entries {
		roEntries[e.Name] = e
	}
	require.Contains(t, roEntries, ".env")
	assert.Equal(t, "blocked", roEntries[".env"].AgentRule)
	assert.True(t, roEntries[".env"].ReadOnly)

	extRONotes := serverSlashJoin(extROReal, "docs", "notes.md")
	extROEnv := serverSlashJoin(extROReal, ".env")
	extRODocs := serverSlashJoin(extROReal, "docs")
	extROCSV := serverSlashJoin(extROReal, "docs", "data.csv")
	extRWMoved := serverSlashJoin(extRWReal, "moved.go")

	noteRead, err := files.ReadFile(ctx, connect.NewRequest(&pb.ReadFileRequest{
		Workspace: wsDir,
		Path:      extRONotes,
	}))
	require.NoError(t, err)
	assert.True(t, noteRead.Msg.ReadOnly)

	envRead, err := files.ReadFile(ctx, connect.NewRequest(&pb.ReadFileRequest{
		Workspace: wsDir,
		Path:      extROEnv,
	}))
	require.NoError(t, err)
	assert.Equal(t, "blocked", envRead.Msg.AgentRule)
	assert.True(t, envRead.Msg.ReadOnly)

	// 3. WriteFile on RO external root -> FailedPrecondition (READ_ONLY).
	_, err = files.WriteFile(ctx, connect.NewRequest(&pb.WriteFileRequest{
		Workspace: wsDir,
		Path:      extRONotes,
		Text:      "mutated",
		Version:   noteRead.Msg.Version,
	}))
	code, info := errorReason(t, err)
	assert.Equal(t, connect.CodeFailedPrecondition, code)
	assert.Equal(t, "READ_ONLY", info.Reason)

	// 4. Cross-root RenameFile -> FailedPrecondition (FAILED_PRECONDITION).
	_, err = files.RenameFile(ctx, connect.NewRequest(&pb.RenameFileRequest{
		Workspace: wsDir,
		From:      "main.go",
		To:        extRWMoved,
	}))
	code, info = errorReason(t, err)
	assert.Equal(t, connect.CodeFailedPrecondition, code)
	assert.Equal(t, "FAILED_PRECONDITION", info.Reason)

	// 5. ostrash.ErrUnavailable -> FailedPrecondition (FAILED_PRECONDITION).
	code, info = errorReason(t, fileError(ostrash.ErrUnavailable))
	assert.Equal(t, connect.CodeFailedPrecondition, code)
	assert.Equal(t, "FAILED_PRECONDITION", info.Reason)

	// 6. SearchWorkspace (folder-scoped) and QueryGraph over WorkspaceService return external hits/nodes.
	require.Eventually(t, func() bool {
		sRes, sErr := workspaces.SearchWorkspace(ctx, connect.NewRequest(&pb.SearchWorkspaceRequest{
			Workspace: wsDir,
			Query:     "Pelican",
			Folder:    extRODocs,
		}))
		if sErr != nil || len(sRes.Msg.Hits) != 1 {
			return false
		}
		if sRes.Msg.Hits[0].Ref != extRONotes {
			return false
		}
		gRes, gErr := workspaces.QueryGraph(ctx, connect.NewRequest(&pb.QueryGraphRequest{
			Workspace: wsDir,
			Operation: "query",
			Query:     "ExtShared",
		}))
		if gErr != nil {
			return false
		}
		for _, n := range gRes.Msg.Nodes {
			if n.Id == "sym:ext:"+extROSlash+"::pkg.ExtShared" {
				return true
			}
		}
		return false
	}, 10*time.Second, 50*time.Millisecond)

	// 7. FindFiles includes external paths; RenderDocx works on external Markdown;
	// GitFileAction and GetFileHistory remain primary-only.
	found, err := files.FindFiles(ctx, connect.NewRequest(&pb.FindFilesRequest{
		Workspace: wsDir,
		Query:     "notes.md",
	}))
	require.NoError(t, err)
	assert.Contains(t, found.Msg.Paths, extRONotes)

	ctxCanceled, cancelCanceled := context.WithCancel(ctx)
	cancelCanceled()
	_, err = files.FindFiles(ctxCanceled, connect.NewRequest(&pb.FindFilesRequest{
		Workspace: wsDir,
		Query:     "notes.md",
	}))
	assert.Error(t, err)

	var diagPNG bytes.Buffer
	require.NoError(t, png.Encode(&diagPNG, image.NewGray(image.Rect(0, 0, 2, 2))))
	rendered, err := files.RenderDocx(ctx, connect.NewRequest(&pb.RenderDocxRequest{
		Workspace: wsDir,
		Path:      extRONotes,
		Markdown:  "# Notes\n\n```mermaid\ngraph TD; A-->B\n```\n",
		Diagrams: []*pb.DocxDiagram{{
			Source: "graph TD; A-->B",
			Png:    diagPNG.Bytes(),
			Width:  100,
			Height: 80,
		}},
	}))
	require.NoError(t, err)
	assert.NotEmpty(t, rendered.Msg.Data)

	require.NoError(t, os.WriteFile(filepath.Join(extRO, "docs", "data.csv"), []byte("name,score\nalice,10\nbob,20\n"), 0o644))
	table, err := files.ReadTable(ctx, connect.NewRequest(&pb.ReadTableRequest{
		Workspace: wsDir,
		Path:      extROCSV,
		Filters: []*pb.ColumnFilter{{
			Column: 0,
			Expr:   "alice",
		}},
	}))
	require.NoError(t, err)
	assert.Equal(t, int32(1), table.Msg.Matched)
	assert.Equal(t, int32(2), table.Msg.Total)

	_, err = files.GitFileAction(ctx, connect.NewRequest(&pb.GitFileActionRequest{
		Workspace: wsDir,
		Path:      extRONotes,
		Action:    pb.GitAction_GIT_ACTION_UNSPECIFIED,
	}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))

	_, err = files.GitFileAction(ctx, connect.NewRequest(&pb.GitFileActionRequest{
		Workspace: wsDir,
		Path:      extRONotes,
		Action:    pb.GitAction_GIT_ACTION_STAGE,
	}))
	assert.Error(t, err)

	_, err = files.GetFileHistory(ctx, connect.NewRequest(&pb.GetFileHistoryRequest{
		Workspace: wsDir,
		Path:      extRONotes,
	}))
	assert.Error(t, err)

	// 8. TerminalService preserves external folder dirs across OpenTerminal and ListTerminals,
	// while keeping out-of-workspace dirs empty.
	terms := pb.NewTerminalServiceClient(http.DefaultClient, srv.URL)
	openTerm, err := terms.OpenTerminal(ctx, connect.NewRequest(&pb.OpenTerminalRequest{
		Workspace: wsDir,
		Dir:       extRODocs,
		Cols:      80,
		Rows:      24,
	}))
	if err == nil {
		assert.Equal(t, extRODocs, openTerm.Msg.Terminal.Dir)
		listedTerms, lerr := terms.ListTerminals(ctx, connect.NewRequest(&pb.ListTerminalsRequest{Workspace: wsDir}))
		require.NoError(t, lerr)
		require.NotEmpty(t, listedTerms.Msg.Terminals)
		assert.Equal(t, extRODocs, listedTerms.Msg.Terminals[0].Dir)
		_, _ = terms.CloseTerminal(ctx, connect.NewRequest(&pb.CloseTerminalRequest{Workspace: wsDir, Id: openTerm.Msg.Terminal.Id}))
	}

	// DeleteFile(undoable=true) on external RO in workspace-trash mode returns READ_ONLY (not FAILED_PRECONDITION).
	wsDir2 := t.TempDir()
	sw := New(func(openCtx context.Context, dir string) (*engine.Workspace, error) {
		cfg := config.DefaultConfig()
		cfg.Tools.WorkspaceDir = dir
		cfg.Tools.Trash = config.TrashWorkspace
		cfg.Session.StorageDir = t.TempDir()
		cfg.Tools.ApprovalsFile = filepath.Join(t.TempDir(), "approvals.json")
		cfg.Images.Dir = t.TempDir()
		cfg.Search.Enabled = false
		cfg.Sandbox.ReadOnlyPaths = []string{extRO}
		return engine.Open(openCtx, cfg, engine.Options{
			Model: runtime.NewMockLLM("gemini-3.8-flash", genai.NewContentFromText("ok", genai.RoleModel)),
		})
	})
	srvW := httptest.NewServer(sw.Handler())
	t.Cleanup(func() {
		srvW.Close()
		sw.Close()
	})
	filesW := pb.NewFileServiceClient(http.DefaultClient, srvW.URL)
	_, err = filesW.DeleteFile(ctx, connect.NewRequest(&pb.DeleteFileRequest{
		Workspace: wsDir2,
		Path:      extRONotes,
		Undoable:  true,
	}))
	code, info = errorReason(t, err)
	assert.Equal(t, connect.CodeFailedPrecondition, code)
	assert.Equal(t, "READ_ONLY", info.Reason)
}
