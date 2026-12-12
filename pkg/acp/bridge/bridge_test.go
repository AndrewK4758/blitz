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

package bridge

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/retail-cortex/blitz/pkg/service/servicetest"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// testACPClient implements acp.Client for SDK-to-SDK round-trip tests.
type testACPClient struct {
	mu           sync.Mutex
	updates      []acp.SessionNotification
	permRequests []acp.RequestPermissionRequest
	elicitReqs   []acp.CreateElicitationRequest

	onPerm   func(ctx context.Context, req acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error)
	onElicit func(ctx context.Context, req acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error)
}

var _ acp.Client = (*testACPClient)(nil)

func (c *testACPClient) SessionUpdate(_ context.Context, params acp.SessionNotification) error {
	c.mu.Lock()
	c.updates = append(c.updates, params)
	c.mu.Unlock()
	return nil
}

func (c *testACPClient) RequestPermission(ctx context.Context, params acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	c.mu.Lock()
	c.permRequests = append(c.permRequests, params)
	fn := c.onPerm
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx, params)
	}
	return acp.RequestPermissionResponse{
		Outcome: acp.NewRequestPermissionOutcomeSelected(acp.PermissionOptionId("allow_once")),
	}, nil
}

func (c *testACPClient) CreateElicitation(ctx context.Context, params acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	c.mu.Lock()
	c.elicitReqs = append(c.elicitReqs, params)
	fn := c.onElicit
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx, params)
	}
	return acp.CreateElicitationResponse{
		Accept: &acp.CreateElicitationAccept{
			Action: "accept",
			Content: map[string]acp.ElicitationContentValue{
				"answer": acp.NewElicitationContentValueString("default-answer"),
			},
		},
	}, nil
}

func (c *testACPClient) CompleteElicitation(context.Context, acp.CompleteElicitationNotification) error {
	return nil
}

func (c *testACPClient) ReadTextFile(context.Context, acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, acp.NewMethodNotFound(acp.ClientMethodFsReadTextFile)
}

func (c *testACPClient) WriteTextFile(context.Context, acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, acp.NewMethodNotFound(acp.ClientMethodFsWriteTextFile)
}

func (c *testACPClient) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalCreate)
}

func (c *testACPClient) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalKill)
}

func (c *testACPClient) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalOutput)
}

func (c *testACPClient) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalRelease)
}

func (c *testACPClient) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalWaitForExit)
}

func (c *testACPClient) snapshotUpdates() []acp.SessionNotification {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]acp.SessionNotification(nil), c.updates...)
}

func (c *testACPClient) clearUpdates() {
	c.mu.Lock()
	c.updates = nil
	c.mu.Unlock()
}

func (c *testACPClient) snapshotPermRequests() []acp.RequestPermissionRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]acp.RequestPermissionRequest(nil), c.permRequests...)
}

func (c *testACPClient) snapshotElicitRequests() []acp.CreateElicitationRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]acp.CreateElicitationRequest(nil), c.elicitReqs...)
}

type acpHarness struct {
	workspaceDir string
	client       *testACPClient
	conn         *acp.ClientSideConnection
	disconnect   func()
	serveDone    <-chan error
}

func startACPHarness(t *testing.T, mutate func(*config.Config), replies ...*genai.Content) *acpHarness {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MODENV_PREFIX", "")

	storageDir := t.TempDir()
	imagesDir := t.TempDir()
	workspaceDir := t.TempDir()

	srv := servicetest.New(func(ctx context.Context, dir string) (*engine.Workspace, error) {
		cfg := config.DefaultConfig()
		cfg.Tools.WorkspaceDir = dir
		cfg.Session.StorageDir = storageDir
		cfg.Images.Dir = imagesDir
		if mutate != nil {
			mutate(cfg)
		}
		return engine.Open(ctx, cfg, engine.Options{
			Model: runtime.NewMockLLM("gemini-3.8-flash", replies...),
			NewModel: func(_ context.Context, _ *config.Config, ref string) (model.LLM, error) {
				_, name := runtime.ParseModelRef(ref, "")
				return runtime.NewMockLLM(name), nil
			},
		})
	})
	httpSrv := httptest.NewServer(srv.Handler())

	clients := DaemonClients{
		Sessions:   pb.NewSessionServiceClient(http.DefaultClient, httpSrv.URL),
		Workspaces: pb.NewWorkspaceServiceClient(http.DefaultClient, httpSrv.URL),
		Config:     pb.NewConfigServiceClient(http.DefaultClient, httpSrv.URL),
	}

	c2aReader, c2aWriter := io.Pipe()
	a2cReader, a2cWriter := io.Pipe()

	ctx, cancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- Serve(ctx, c2aReader, a2cWriter, clients, Options{
			DefaultCwd: workspaceDir,
			Version:    "1.5.0-test",
			Logger:     slog.New(slog.DiscardHandler),
		})
	}()

	tc := &testACPClient{}
	clientConn := acp.NewClientSideConnection(tc, c2aWriter, a2cReader)
	clientConn.SetLogger(slog.New(slog.DiscardHandler))

	var closeOnce sync.Once
	disconnect := func() {
		closeOnce.Do(func() {
			_ = c2aWriter.Close()
			_ = a2cWriter.Close()
			_ = c2aReader.Close()
			_ = a2cReader.Close()
			cancel()
			<-serveDone
			<-clientConn.Done()
		})
	}

	t.Cleanup(func() {
		disconnect()
		httpSrv.Close()
		srv.Close()
	})

	return &acpHarness{
		workspaceDir: workspaceDir,
		client:       tc,
		conn:         clientConn,
		disconnect:   disconnect,
		serveDone:    serveDone,
	}
}

func (h *acpHarness) initAndNewSession(t *testing.T, caps acp.ClientCapabilities) acp.NewSessionResponse {
	t.Helper()
	ctx := context.Background()
	_, err := h.conn.Initialize(ctx, acp.InitializeRequest{
		ProtocolVersion:    acp.ProtocolVersionNumber,
		ClientCapabilities: caps,
	})
	require.NoError(t, err)
	sess, err := h.conn.NewSession(ctx, acp.NewSessionRequest{
		Cwd:        h.workspaceDir,
		McpServers: []acp.McpServer{},
	})
	require.NoError(t, err)
	return sess
}

func modelText(s string) *genai.Content {
	return genai.NewContentFromText(s, genai.RoleModel)
}

func modelThoughtAndText(thought, answer string) *genai.Content {
	return &genai.Content{
		Role: genai.RoleModel,
		Parts: []*genai.Part{
			{Text: thought, Thought: true},
			{Text: answer},
		},
	}
}

func modelToolCall(name string, args map[string]any) *genai.Content {
	return &genai.Content{
		Role: genai.RoleModel,
		Parts: []*genai.Part{{
			FunctionCall: &genai.FunctionCall{Name: name, Args: args},
		}},
	}
}

func testPNGDataBase64(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 8, 8))))
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func findConfigOptionValue(opts []acp.SessionConfigOption, id string) string {
	for _, opt := range opts {
		if opt.Select != nil && string(opt.Select.Id) == id {
			return string(opt.Select.CurrentValue)
		}
	}
	return ""
}

// TestACPInitializeNegotiationAndCapabilities verifies ACP v1 initialization,
// forward-compatible v2 -> v1 protocol negotiation, capabilities, authenticate,
// and logout (Implements: ACP-01, ACP-02).
func TestACPInitializeNegotiationAndCapabilities(t *testing.T) {
	h := startACPHarness(t, nil)
	ctx := context.Background()

	// Send ProtocolVersion: 2 to verify clean fallback to ProtocolVersionNumber (1).
	initResp, err := h.conn.Initialize(ctx, acp.InitializeRequest{
		ProtocolVersion: 2,
		ClientInfo:      &acp.Implementation{Name: "test-ide", Version: "0.1.0"},
	})
	require.NoError(t, err)
	assert.Equal(t, acp.ProtocolVersion(acp.ProtocolVersionNumber), initResp.ProtocolVersion)
	require.NotNil(t, initResp.AgentInfo)
	assert.Equal(t, "blitz", initResp.AgentInfo.Name)
	assert.NotEmpty(t, initResp.AgentInfo.Version)
	assert.True(t, initResp.AgentCapabilities.LoadSession)
	assert.True(t, initResp.AgentCapabilities.PromptCapabilities.Image)
	assert.True(t, initResp.AgentCapabilities.PromptCapabilities.EmbeddedContext)
	assert.NotNil(t, initResp.AgentCapabilities.SessionCapabilities.List)
	assert.NotNil(t, initResp.AgentCapabilities.SessionCapabilities.Delete)
	assert.NotNil(t, initResp.AgentCapabilities.SessionCapabilities.Close)
	assert.NotNil(t, initResp.AgentCapabilities.SessionCapabilities.Resume)
	assert.NotNil(t, initResp.AgentCapabilities.SessionCapabilities.Title)

	_, err = h.conn.Authenticate(ctx, acp.AuthenticateRequest{MethodId: "local"})
	require.NoError(t, err)
	_, err = h.conn.Logout(ctx, acp.LogoutRequest{})
	require.NoError(t, err)
}

// TestACPPromptStreamingBlocksAndUsage verifies text, thought, tool call/result
// streaming, inline image upload (AddImage), embedded resources, and resource
// links (Implements: ACP-04, ACP-05).
func TestACPPromptStreamingBlocksAndUsage(t *testing.T) {
	h := startACPHarness(t,
		func(c *config.Config) {
			c.Blitz.AutoApprove = true
			c.Blitz.PermissionMode = "accept-edits"
		},
		modelToolCall("create_file", map[string]any{"path": "hello.txt", "content": "world\n"}),
		modelThoughtAndText("Let me verify the file.", "Created hello.txt successfully."),
	)
	sess := h.initAndNewSession(t, acp.ClientCapabilities{})
	h.client.clearUpdates()

	promptResp, err := h.conn.Prompt(context.Background(), acp.PromptRequest{
		SessionId: sess.SessionId,
		Prompt: []acp.ContentBlock{
			acp.TextBlock("Create hello.txt based on this image and context"),
			acp.ImageBlock(testPNGDataBase64(t), "image/png"),
			acp.ResourceBlock(acp.EmbeddedResourceResource{
				TextResourceContents: &acp.TextResourceContents{
					Uri:  "file:///notes.md",
					Text: "Remember to say world",
				},
			}),
			acp.ResourceLinkBlock("spec", "https://example.com/spec"),
		},
	})
	require.NoError(t, err)
	assert.Equal(t, acp.StopReasonEndTurn, promptResp.StopReason)

	assertPromptStreamUpdates(t, h.client.snapshotUpdates(), "Let me verify the file.", "Created hello.txt successfully.")

	data, err := os.ReadFile(filepath.Join(h.workspaceDir, "hello.txt"))
	require.NoError(t, err)
	assert.Equal(t, "world\n", string(data))
}

func assertPromptStreamUpdates(t *testing.T, updates []acp.SessionNotification, wantThought, wantAnswer string) {
	t.Helper()
	var sawToolStart, sawToolDone, sawThought, sawAnswer bool
	for _, u := range updates {
		switch {
		case u.Update.ToolCall != nil:
			sawToolStart = true
			assert.Equal(t, acp.ToolKindEdit, u.Update.ToolCall.Kind)
			assert.NotEmpty(t, u.Update.ToolCall.Locations)
		case u.Update.ToolCallUpdate != nil:
			if st, ok := u.Update.ToolCallUpdate.Status.Value(); ok && st == acp.ToolCallStatusCompleted {
				sawToolDone = true
			}
		case u.Update.AgentThoughtChunk != nil:
			if u.Update.AgentThoughtChunk.Content.Text != nil && u.Update.AgentThoughtChunk.Content.Text.Text == wantThought {
				sawThought = true
			}
		case u.Update.AgentMessageChunk != nil:
			if u.Update.AgentMessageChunk.Content.Text != nil && u.Update.AgentMessageChunk.Content.Text.Text == wantAnswer {
				sawAnswer = true
			}
		}
	}
	assert.True(t, sawToolStart, "expected tool_call start update")
	assert.True(t, sawToolDone, "expected tool_call_update completed")
	assert.True(t, sawThought, "expected agent_thought_chunk")
	assert.True(t, sawAnswer, "expected agent_message_chunk")
}

// TestACPCancelInFlightTurn verifies session/cancel stops an in-flight turn
// via StopTurn and returns StopReasonCancelled (Implements: ACP-04, ACP-08).
func TestACPCancelInFlightTurn(t *testing.T) {
	h := startACPHarness(t,
		func(c *config.Config) {
			c.Blitz.AutoApprove = false
			c.Blitz.PermissionMode = "default"
		},
		modelToolCall("create_file", map[string]any{"path": "cancelled.txt", "content": "x\n"}),
		modelText("unreachable"),
	)
	permArrived := make(chan struct{})
	h.client.onPerm = func(ctx context.Context, _ acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
		close(permArrived)
		<-ctx.Done()
		return acp.RequestPermissionResponse{}, ctx.Err()
	}

	ctx := context.Background()
	sess := h.initAndNewSession(t, acp.ClientCapabilities{})

	type promptOutcome struct {
		resp acp.PromptResponse
		err  error
	}
	resCh := make(chan promptOutcome, 1)
	go func() {
		r, e := h.conn.Prompt(ctx, acp.PromptRequest{
			SessionId: sess.SessionId,
			Prompt:    []acp.ContentBlock{acp.TextBlock("create cancelled.txt")},
		})
		resCh <- promptOutcome{resp: r, err: e}
	}()

	select {
	case <-permArrived:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for permission request")
	}

	require.NoError(t, h.conn.Cancel(ctx, acp.CancelNotification{SessionId: sess.SessionId}))

	select {
	case out := <-resCh:
		require.NoError(t, out.err)
		assert.Equal(t, acp.StopReasonCancelled, out.resp.StopReason)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for cancelled prompt to return")
	}

	_, statErr := os.Stat(filepath.Join(h.workspaceDir, "cancelled.txt"))
	assert.ErrorIs(t, statErr, os.ErrNotExist)
}
