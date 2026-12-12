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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genai"
)

// Implements: SRV-08

type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	if b.token != "" {
		clone.Header.Set("Authorization", "Bearer "+b.token)
	}
	return b.base.RoundTrip(clone)
}

func serveMCP(t *testing.T, token string, replies ...*genai.Content) (*httptest.Server, *Server) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MODENV_PREFIX", "")
	t.Chdir(t.TempDir())
	var opts []Option
	if token != "" {
		opts = append(opts, WithMCPToken(token))
	}
	s := New(func(ctx context.Context, dir string) (*engine.Workspace, error) {
		cfg := config.DefaultConfig()
		cfg.Tools.WorkspaceDir = dir
		cfg.Session.StorageDir = t.TempDir()
		return engine.Open(ctx, cfg, engine.Options{
			Model: runtime.NewMockLLM("gemini-3.8-flash", replies...),
		})
	}, opts...)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = s.Close()
	})
	return ts, s
}

func connectMCPClient(t *testing.T, endpoint, token string) *mcp.ClientSession {
	t.Helper()
	hc := &http.Client{Transport: bearerTransport{token: token, base: http.DefaultTransport}}
	t.Cleanup(hc.CloseIdleConnections)
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0"}, nil)
	sess, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   endpoint,
		HTTPClient: hc,
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func decodeToolResult[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	if res.IsError {
		var msg string
		if len(res.Content) > 0 {
			if tc, ok := res.Content[0].(*mcp.TextContent); ok {
				msg = tc.Text
			}
		}
		require.False(t, res.IsError, "unexpected tool error: %s", msg)
	}
	var out T
	if res.StructuredContent != nil {
		raw, err := json.Marshal(res.StructuredContent)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, &out))
		return out
	}
	require.NotEmpty(t, res.Content)
	tc, ok := res.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	require.NoError(t, json.Unmarshal([]byte(tc.Text), &out))
	return out
}

func TestMCPEndpointAuth(t *testing.T) {
	ts, s := serveMCP(t, "secret-mcp-token")
	assert.Equal(t, "secret-mcp-token", s.MCPToken())

	for _, tc := range []struct {
		name   string
		header string
		status int
	}{
		{"missing authorization", "", http.StatusUnauthorized},
		{"wrong scheme", "Basic abc", http.StatusUnauthorized},
		{"wrong token", "Bearer wrong-token", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, ts.URL+"/mcp", nil)
			require.NoError(t, err)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, tc.status, resp.StatusCode)
			assert.Contains(t, resp.Header.Get("WWW-Authenticate"), "Bearer")
		})
	}

	// Default generated token is non-empty and works.
	tsAuto, sAuto := serveMCP(t, "")
	require.NotEmpty(t, sAuto.MCPToken())
	sess := connectMCPClient(t, tsAuto.URL+"/mcp", sAuto.MCPToken())
	listed, err := sess.ListTools(context.Background(), nil)
	require.NoError(t, err)
	assert.Len(t, listed.Tools, 5)

	// Pre-authenticated enterprise caller via WithCaller bypasses local token check.
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	assert.False(t, s.authorizeMCP(req))
	req = req.WithContext(WithCaller(req.Context(), "ent-user-42"))
	assert.True(t, s.authorizeMCP(req))
}

func TestMCPEndpointThreadAndWorkflowTools(t *testing.T) {
	ts, s := serveMCP(t, "test-token", text("first reply"), text("background reply"), text("workflow step output"))
	sess := connectMCPClient(t, ts.URL+"/mcp", s.MCPToken())
	ctx := context.Background()
	dir := t.TempDir()

	// Verify all five tools are advertised.
	listed, err := sess.ListTools(ctx, nil)
	require.NoError(t, err)
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	assert.ElementsMatch(t, []string{
		"blitz_thread_start",
		"blitz_thread_send",
		"blitz_thread_show",
		"blitz_thread_list",
		"blitz_workflow_run",
	}, names)

	// 1. blitz_thread_start
	startRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "blitz_thread_start",
		Arguments: map[string]any{"workspace": dir, "title": "MCP Thread"},
	})
	require.NoError(t, err)
	started := decodeToolResult[mcpThreadSummary](t, startRes)
	require.NotEmpty(t, started.SessionID)
	assert.Equal(t, "MCP Thread", started.Title)

	// 2. blitz_thread_send (wait: true)
	sendRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "blitz_thread_send",
		Arguments: map[string]any{
			"workspace":  dir,
			"session_id": started.SessionID,
			"prompt":     "hello via mcp",
		},
	})
	require.NoError(t, err)
	sent := decodeToolResult[mcpThreadSendOut](t, sendRes)
	assert.Equal(t, started.SessionID, sent.SessionID)
	assert.Equal(t, "done", sent.Status)
	assert.Equal(t, "first reply", sent.Output)

	// 3. blitz_thread_show
	showRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "blitz_thread_show",
		Arguments: map[string]any{
			"workspace":  dir,
			"session_id": started.SessionID,
		},
	})
	require.NoError(t, err)
	shown := decodeToolResult[mcpThreadShowOut](t, showRes)
	assert.Equal(t, started.SessionID, shown.Thread.SessionID)
	require.Len(t, shown.Messages, 2)
	assert.Equal(t, "hello via mcp", shown.Messages[0].Text)
	assert.Equal(t, "first reply", shown.Messages[1].Text)

	// 4. blitz_thread_list
	listRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "blitz_thread_list",
		Arguments: map[string]any{"workspace": dir},
	})
	require.NoError(t, err)
	threads := decodeToolResult[mcpThreadListOut](t, listRes)
	require.NotEmpty(t, threads.Threads)
	assert.Equal(t, started.SessionID, threads.Threads[0].SessionID)

	// 5. blitz_thread_send (wait: false -> background run)
	bgRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "blitz_thread_send",
		Arguments: map[string]any{
			"workspace":  dir,
			"session_id": started.SessionID,
			"prompt":     "run in bg",
			"wait":       false,
		},
	})
	require.NoError(t, err)
	bg := decodeToolResult[mcpThreadSendOut](t, bgRes)
	assert.Equal(t, started.SessionID, bg.SessionID)
	assert.NotEmpty(t, bg.RunID)
	// Wait for background run to finish before workspace/server teardown.
	run, err := s.run(bg.RunID)
	require.NoError(t, err)
	<-run.done

	// 6. blitz_workflow_run
	wfDir := filepath.Join(dir, ".agents", "workflows")
	require.NoError(t, os.MkdirAll(wfDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wfDir, "hello.flow.yaml"), []byte(`description: Say hello
nodes:
  - {id: greet, type: agent, title: Greet, instructions: Say hello.}
`), 0o644))

	wfRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "blitz_workflow_run",
		Arguments: map[string]any{
			"workspace": dir,
			"workflow":  "hello",
			"input":     "world",
		},
	})
	require.NoError(t, err)
	wfOut := decodeToolResult[mcpWorkflowRunOut](t, wfRes)
	assert.Equal(t, "hello", wfOut.Workflow)
	assert.Equal(t, "done", wfOut.Status)
	assert.Equal(t, "workflow step output", wfOut.Output)
	require.NotEmpty(t, wfOut.Steps)

	// Unknown workflow returns an MCP tool error.
	badWf, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "blitz_workflow_run",
		Arguments: map[string]any{
			"workspace": dir,
			"workflow":  "does-not-exist",
		},
	})
	require.NoError(t, err)
	assert.True(t, badWf.IsError)
}

func TestMCPEndpointErrorsAndEdgeCases(t *testing.T) {
	// WithMCPToken with whitespace does not overwrite generated token.
	ts, s := serveMCP(t, "   ", text("auto session reply"), text("bg workflow 1"), text("bg workflow 2"), text("reuse active reply"))
	assert.NotEmpty(t, s.MCPToken())
	sess := connectMCPClient(t, ts.URL+"/mcp", s.MCPToken())
	ctx := context.Background()
	dir := t.TempDir()

	// Table-driven error cases across all tools.
	for _, tc := range []struct {
		name string
		tool string
		args map[string]any
	}{
		{"start missing workspace", "blitz_thread_start", map[string]any{"workspace": " "}},
		{"start invalid workspace", "blitz_thread_start", map[string]any{"workspace": "relative/path"}},
		{"send missing workspace", "blitz_thread_send", map[string]any{"workspace": "", "prompt": "hi"}},
		{"send missing prompt", "blitz_thread_send", map[string]any{"workspace": dir, "prompt": "  "}},
		{"send invalid workspace", "blitz_thread_send", map[string]any{"workspace": "relative/path", "prompt": "hi"}},
		{"show missing workspace", "blitz_thread_show", map[string]any{"workspace": ""}},
		{"show no active session", "blitz_thread_show", map[string]any{"workspace": dir}},
		{"show session not found", "blitz_thread_show", map[string]any{"workspace": dir, "session_id": "nonexistent"}},
		{"list missing workspace", "blitz_thread_list", map[string]any{"workspace": ""}},
		{"workflow missing workspace", "blitz_workflow_run", map[string]any{"workspace": "", "workflow": "hello"}},
		{"workflow missing name", "blitz_workflow_run", map[string]any{"workspace": dir, "workflow": "/"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := sess.CallTool(ctx, &mcp.CallToolParams{
				Name:      tc.tool,
				Arguments: tc.args,
			})
			require.NoError(t, err)
			assert.True(t, res.IsError, "expected tool error for %s", tc.name)
		})
	}

	// Unknown tool returns protocol error.
	_, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "blitz_unknown_tool", Arguments: map[string]any{}})
	assert.Error(t, err)

	// blitz_thread_send without session_id creates a new session and uses it.
	sendRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "blitz_thread_send",
		Arguments: map[string]any{"workspace": dir, "prompt": "hello auto"},
	})
	require.NoError(t, err)
	sent := decodeToolResult[mcpThreadSendOut](t, sendRes)
	require.NotEmpty(t, sent.SessionID)
	assert.Equal(t, "auto session reply", sent.Output)

	// blitz_thread_show without session_id returns active session; include_messages=false omits messages.
	showRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "blitz_thread_show",
		Arguments: map[string]any{
			"workspace":        dir,
			"include_messages": false,
		},
	})
	require.NoError(t, err)
	shown := decodeToolResult[mcpThreadShowOut](t, showRes)
	assert.Equal(t, sent.SessionID, shown.Thread.SessionID)
	assert.Empty(t, shown.Messages)

	// Start a second thread and test blitz_thread_list with limit=1.
	_, err = sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "blitz_thread_start",
		Arguments: map[string]any{"workspace": dir, "title": "Second"},
	})
	require.NoError(t, err)
	listRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "blitz_thread_list",
		Arguments: map[string]any{"workspace": dir, "limit": 1},
	})
	require.NoError(t, err)
	listed := decodeToolResult[mcpThreadListOut](t, listRes)
	assert.Len(t, listed.Threads, 1)

	// blitz_workflow_run with wait=false (both with and without session_id).
	wfDir := filepath.Join(dir, ".agents", "workflows")
	require.NoError(t, os.MkdirAll(wfDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wfDir, "bg.flow.yaml"), []byte(`description: Background
nodes:
  - {id: step1, type: agent, title: Step 1, instructions: Say ok.}
`), 0o644))

	for _, args := range []map[string]any{
		{"workspace": dir, "workflow": "bg", "wait": false},
		{"workspace": dir, "workflow": "bg", "session_id": sent.SessionID, "wait": false},
	} {
		wfRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "blitz_workflow_run",
			Arguments: args,
		})
		require.NoError(t, err)
		wfOut := decodeToolResult[mcpWorkflowRunOut](t, wfRes)
		assert.NotEmpty(t, wfOut.RunID)
		run, err := s.run(wfOut.RunID)
		require.NoError(t, err)
		<-run.done
	}

	// Additional error branches: invalid workspace on show/list/workflow, empty mcpToken, and worktree start.
	for _, tc := range []struct {
		name string
		tool string
		args map[string]any
	}{
		{"show invalid workspace", "blitz_thread_show", map[string]any{"workspace": "rel/path"}},
		{"list invalid workspace", "blitz_thread_list", map[string]any{"workspace": "rel/path"}},
		{"workflow invalid workspace", "blitz_workflow_run", map[string]any{"workspace": "rel/path", "workflow": "bg"}},
		{"start worktree non-repo", "blitz_thread_start", map[string]any{"workspace": dir, "worktree": true, "worktree_name": "wt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
			require.NoError(t, err)
			assert.True(t, res.IsError)
		})
	}

	// blitz_thread_start with worktree=true on a real git repo.
	repoDir := initTestGitRepo(t)
	wtRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "blitz_thread_start",
		Arguments: map[string]any{
			"workspace":     repoDir,
			"worktree":      true,
			"worktree_name": "mcp-wt",
			"title":         "WT Thread",
		},
	})
	require.NoError(t, err)
	wtStarted := decodeToolResult[mcpThreadSummary](t, wtRes)
	assert.Equal(t, "mcp-wt", wtStarted.Worktree)
	assert.Equal(t, "WT Thread", wtStarted.Title)

	// blitz_thread_send reusing active session (no session_id passed).
	sendActiveRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "blitz_thread_send",
		Arguments: map[string]any{"workspace": dir, "prompt": "reuse active"},
	})
	require.NoError(t, err)
	assert.False(t, sendActiveRes.IsError)

	// authorizeMCP returns false when mcpToken is empty.
	sEmpty := &Server{}
	assert.False(t, sEmpty.authorizeMCP(httptest.NewRequest(http.MethodPost, "/mcp", nil)))

	// Closing server while an MCP client session is connected exercises closeMCP loop.
	require.NoError(t, s.Close())
}

func TestMCPEndpointExtraBranches(t *testing.T) {
	ts, s := serveMCP(t, "tok", genai.NewContentFromText("ok", genai.RoleModel), genai.NewContentFromText("ok2", genai.RoleModel))
	sess := connectMCPClient(t, ts.URL+"/mcp", "tok")
	ctx := context.Background()

	dir := t.TempDir()
	wfDir := filepath.Join(dir, ".agents", "workflows")
	require.NoError(t, os.MkdirAll(wfDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wfDir, "failflow.flow.yaml"), []byte("description: Fail\nnodes:\n  - {id: step1, type: agent, title: Step1, instructions: Do it.}\n"), 0o644))

	// Create two sessions with messages so both appear in list, then list with limit=1.
	for i := 0; i < 2; i++ {
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "blitz_thread_start",
			Arguments: map[string]any{"workspace": dir},
		})
		require.NoError(t, err)
		started := decodeToolResult[mcpThreadSummary](t, res)
		sendRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "blitz_thread_send",
			Arguments: map[string]any{"workspace": dir, "session_id": started.SessionID, "prompt": "hi"},
		})
		require.NoError(t, err)
		require.False(t, sendRes.IsError)
	}
	listRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "blitz_thread_list",
		Arguments: map[string]any{"workspace": dir, "all": true, "limit": 1},
	})
	require.NoError(t, err)
	listed := decodeToolResult[mcpThreadListOut](t, listRes)
	assert.Len(t, listed.Threads, 1)

	// Calling mcpThreadSend directly with a cancelled context exercises runErr != nil.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	_, sendOut, sendErr := s.mcpThreadSend(cctx, nil, mcpThreadSendIn{Workspace: dir, Prompt: "hi"})
	require.NoError(t, sendErr)
	assert.Equal(t, "failed", sendOut.Status)
	assert.NotEmpty(t, sendOut.Error)

	// Calling mcpWorkflowRun directly with a cancelled context exercises runErr != nil.
	_, wfOut, wfErr := s.mcpWorkflowRun(cctx, nil, mcpWorkflowRunIn{Workspace: dir, Workflow: "failflow"})
	require.NoError(t, wfErr)
	assert.Equal(t, "failed", wfOut.Status)
	assert.NotEmpty(t, wfOut.Error)
}
