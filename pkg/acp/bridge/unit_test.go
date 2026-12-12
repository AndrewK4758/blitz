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
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"connectrpc.com/connect"
	acp "github.com/coder/acp-go-sdk"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWorkGroupPanicRecovery verifies workGroup recovers panics, logs stack
// traces via slog, and completes Wait cleanly (Implements: ACP-08).
func TestWorkGroupPanicRecovery(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	wg := newWorkGroup(logger)

	wg.Go("nil-fn", nil)
	wg.Go("panicking-worker", func() { panic("boom in worker") })
	ran := false
	wg.Go("healthy-worker", func() { ran = true })
	wg.Wait()

	assert.True(t, ran)
	assert.Contains(t, logBuf.String(), "panicking-worker")
	assert.Contains(t, logBuf.String(), "boom in worker")
	assert.Contains(t, logBuf.String(), "stack=")

	// Zero-value workGroup without logger must also recover without crashing.
	var bare workGroup
	bare.Go("bare-panic", func() { panic("bare") })
	bare.Wait()
}

// TestCoreAndServeNilGuards verifies constructor/Serve nil checks and nil Core
// receiver guards (Implements: ACP-03, ACP-04, ACP-08).
func TestCoreAndServeNilGuards(t *testing.T) {
	ctx := context.Background()
	var nilCore *Core
	nilCore.Close()
	assert.Equal(t, "dev", nilCore.ServiceInfo(ctx).Version)

	cases := []struct {
		name string
		fn   func() error
	}{
		{name: "NewCore empty clients", fn: func() error { _, err := NewCore(DaemonClients{}, Options{}); return err }},
		{name: "NewCore missing workspaces", fn: func() error { _, err := NewCore(DaemonClients{Sessions: &fakeSessionsClient{}}, Options{}); return err }},
		{name: "Serve nil reader", fn: func() error { return Serve(ctx, nil, &bytes.Buffer{}, DaemonClients{}, Options{}) }},
		{name: "Serve nil writer", fn: func() error { return Serve(ctx, strings.NewReader(""), nil, DaemonClients{}, Options{}) }},
		{name: "Serve missing clients", fn: func() error { return Serve(ctx, strings.NewReader(""), &bytes.Buffer{}, DaemonClients{}, Options{}) }},
		{name: "nilCore NewSession", fn: func() error { _, err := nilCore.NewSession(ctx, ""); return err }},
		{name: "nilCore LoadSession", fn: func() error { _, err := nilCore.LoadSession(ctx, "s1", ""); return err }},
		{name: "nilCore ListSessions", fn: func() error { _, err := nilCore.ListSessions(ctx, ""); return err }},
		{name: "nilCore RenameSession", fn: func() error { _, err := nilCore.RenameSession(ctx, "s1", "t"); return err }},
		{name: "nilCore DeleteSession", fn: func() error { return nilCore.DeleteSession(ctx, "s1") }},
		{name: "nilCore CloseSession", fn: func() error { return nilCore.CloseSession(ctx, "s1") }},
		{name: "nilCore AvailableCommands", fn: func() error { _, err := nilCore.AvailableCommands(ctx, ""); return err }},
		{name: "nilCore SessionOptions", fn: func() error { _, err := nilCore.SessionOptions(ctx, "s1", ""); return err }},
		{name: "nilCore SetConfigOption", fn: func() error { _, err := nilCore.SetConfigOption(ctx, "s1", "mode", "plan"); return err }},
		{name: "nilCore RunTurn", fn: func() error { _, err := nilCore.RunTurn(ctx, "s1", PromptInput{}, nil); return err }},
		{name: "nilCore CancelSession", fn: func() error { return nilCore.CancelSession(ctx, "s1") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.ErrorIs(t, tc.fn(), ErrInvalidParams)
		})
	}
}

// TestCoreValidationAndClosedState verifies parameter validation, ServiceInfo
// version fallback, and closed Core behavior (Implements: ACP-03, ACP-04, ACP-08).
func TestCoreValidationAndClosedState(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	core, err := NewCore(DaemonClients{
		Sessions:   &fakeSessionsClient{},
		Workspaces: &fakeWorkspacesClient{},
		Config:     &fakeConfigClient{},
	}, Options{DefaultCwd: dir, Version: "2.0.0"})
	require.NoError(t, err)

	cases := []struct {
		name string
		fn   func() error
	}{
		{name: "relative cwd", fn: func() error { _, err := core.NewSession(ctx, "relative/path"); return err }},
		{name: "LoadSession empty id", fn: func() error { _, err := core.LoadSession(ctx, "", dir); return err }},
		{name: "RenameSession empty id", fn: func() error { _, err := core.RenameSession(ctx, "", "title"); return err }},
		{name: "RenameSession blank title", fn: func() error { _, err := core.RenameSession(ctx, "s1", "   "); return err }},
		{name: "DeleteSession empty id", fn: func() error { return core.DeleteSession(ctx, "") }},
		{name: "CloseSession empty id", fn: func() error { return core.CloseSession(ctx, "") }},
		{name: "CancelSession empty id", fn: func() error { return core.CancelSession(ctx, "") }},
		{name: "SetConfigOption empty id", fn: func() error { _, err := core.SetConfigOption(ctx, "", "mode", "plan"); return err }},
		{name: "RunTurn empty id", fn: func() error { _, err := core.RunTurn(ctx, "", PromptInput{}, &fakeSink{}); return err }},
		{name: "RunTurn nil sink", fn: func() error { _, err := core.RunTurn(ctx, "s1", PromptInput{}, nil); return err }},
		{name: "RunTurn invalid base64", fn: func() error {
			_, err := core.RunTurn(ctx, "s1", PromptInput{Blocks: []PromptBlock{{Kind: BlockImage, Data: "!!!not-base64!!!"}}}, &fakeSink{})
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.ErrorIs(t, tc.fn(), ErrInvalidParams)
		})
	}

	assert.Equal(t, "2.0.0", core.ServiceInfo(ctx).Version)

	core.Close()
	core.Close()
	_, err = core.RunTurn(ctx, "s1", PromptInput{Blocks: []PromptBlock{{Kind: BlockText, Text: "hi"}}}, &fakeSink{})
	assert.ErrorIs(t, err, ErrClosed)
}

// TestServeContextCancellation verifies Serve exits cleanly when ctx cancels
// (Implements: ACP-08).
func TestServeContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	errCh := make(chan error, 1)
	go func() {
		errCh <- Serve(ctx, inR, outW, DaemonClients{
			Sessions:   &fakeSessionsClient{},
			Workspaces: &fakeWorkspacesClient{},
		}, Options{DefaultCwd: t.TempDir()})
	}()

	cancel()
	assert.ErrorIs(t, <-errCh, context.Canceled)

	_ = inW.Close()
	_ = inR.Close()
	_ = outW.Close()
	_ = outR.Close()
}

// TestToolKindTitleAndLocationsMapping covers tool kind inference, action-kind
// mapping, title formatting, and location extraction (Implements: ACP-05).
func TestToolKindTitleAndLocationsMapping(t *testing.T) {
	kindCases := []struct {
		tool string
		want acp.ToolKind
	}{
		{"read_file", acp.ToolKindRead},
		{"create_file", acp.ToolKindEdit},
		{"replace_in_file", acp.ToolKindEdit},
		{"delete_file", acp.ToolKindDelete},
		{"grep", acp.ToolKindSearch},
		{"run_shell_command", acp.ToolKindExecute},
		{"web_fetch", acp.ToolKindFetch},
		{"todo_write", acp.ToolKindThink},
		{"custom_mcp_tool", acp.ToolKindOther},
	}
	for _, tc := range kindCases {
		t.Run("infer/"+tc.tool, func(t *testing.T) {
			assert.Equal(t, tc.want, inferToolKind(tc.tool))
		})
	}

	actionCases := []struct {
		tool string
		kind pb.ActionKind
		want acp.ToolKind
	}{
		{"x", pb.ActionKind_ACTION_KIND_COMMAND, acp.ToolKindExecute},
		{"x", pb.ActionKind_ACTION_KIND_WRITE, acp.ToolKindEdit},
		{"x", pb.ActionKind_ACTION_KIND_DELETE, acp.ToolKindDelete},
		{"x", pb.ActionKind_ACTION_KIND_NETWORK, acp.ToolKindFetch},
		{"read_file", pb.ActionKind_ACTION_KIND_UNSPECIFIED, acp.ToolKindRead},
	}
	for _, tc := range actionCases {
		assert.Equal(t, tc.want, actionKindToToolKind(tc.tool, tc.kind))
	}

	assert.Equal(t, "read_file: main.go", formatToolTitle("read_file", map[string]any{"path": "main.go"}))
	assert.True(t, strings.HasSuffix(formatToolTitle("run_shell_command", map[string]any{"command": strings.Repeat("a", 100)}), "..."))
	assert.Equal(t, "noop", formatToolTitle("noop", nil))

	locs := extractToolLocations("/repo", map[string]any{"path": "sub/a.go", "start_line": float64(42)})
	require.Len(t, locs, 1)
	assert.Equal(t, "/repo/sub/a.go", locs[0].Path)
	require.NotNil(t, locs[0].Line)
	assert.Equal(t, int64(42), *locs[0].Line)

	locsDir := extractToolLocations("/repo", map[string]any{"directory": "/abs/dir", "line": int64(7)})
	require.Len(t, locsDir, 1)
	assert.Equal(t, "/abs/dir", locsDir[0].Path)
	assert.Equal(t, int64(7), *locsDir[0].Line)
}

// TestToolResultContentMapping verifies tool error detection and diff/text
// content extraction (Implements: ACP-05).
func TestToolResultContentMapping(t *testing.T) {
	assert.True(t, isToolError(map[string]any{"error": "boom"}))
	assert.True(t, isToolError(map[string]any{"success": false}))
	assert.False(t, isToolError(map[string]any{"success": true, "error": ""}))

	cases := []struct {
		name   string
		result map[string]any
		check  func(*testing.T, []acp.ToolCallContent)
	}{
		{
			name:   "old_text and new_text diff",
			result: map[string]any{"path": "a.go", "old_text": "old", "new_text": "new"},
			check: func(t *testing.T, got []acp.ToolCallContent) {
				require.Len(t, got, 1)
				require.NotNil(t, got[0].Diff)
				assert.Equal(t, "/repo/a.go", got[0].Diff.Path)
				assert.Equal(t, "new", got[0].Diff.NewText)
			},
		},
		{
			name:   "unified diff with path",
			result: map[string]any{"path": "b.go", "diff": "+added"},
			check: func(t *testing.T, got []acp.ToolCallContent) {
				require.Len(t, got, 1)
				assert.NotNil(t, got[0].Diff)
			},
		},
		{
			name:   "raw diff without path",
			result: map[string]any{"diff": "+raw"},
			check: func(t *testing.T, got []acp.ToolCallContent) {
				require.Len(t, got, 1)
				assert.NotNil(t, got[0].Content)
			},
		},
		{
			name:   "plain text output",
			result: map[string]any{"output": "ok"},
			check: func(t *testing.T, got []acp.ToolCallContent) {
				require.Len(t, got, 1)
				assert.NotNil(t, got[0].Content)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.check(t, extractToolResultContent("/repo", tc.result))
		})
	}
}

// TestStopReasonPlanAndUsageMapping covers stop reason mapping, plan status
// conversion, and usage delta/ACP conversion (Implements: ACP-04, ACP-05).
func TestStopReasonPlanAndUsageMapping(t *testing.T) {
	stopCases := []struct {
		name   string
		info   *pb.ErrorInfo
		ctxErr error
		want   StopReason
		wantV1 acp.StopReason
	}{
		{"cancelled ctx", nil, context.Canceled, StopReasonCancelled, acp.StopReasonCancelled},
		{"normal end", nil, nil, StopReasonEndTurn, acp.StopReasonEndTurn},
		{"output limit", &pb.ErrorInfo{Reason: "OUTPUT_LIMIT"}, nil, StopReasonMaxTokens, acp.StopReasonMaxTokens},
		{"max turns", &pb.ErrorInfo{Reason: "MAX_TURNS"}, nil, StopReasonMaxTurnRequests, acp.StopReasonMaxTurnRequests},
		{"prompt blocked", &pb.ErrorInfo{Reason: "PROMPT_BLOCKED"}, nil, StopReasonRefusal, acp.StopReasonRefusal},
		{"stopped msg", &pb.ErrorInfo{Reason: "OTHER", Message: "turn stopped"}, nil, StopReasonCancelled, acp.StopReasonCancelled},
	}
	for _, tc := range stopCases {
		t.Run(tc.name, func(t *testing.T) {
			got := mapStopReason(tc.info, tc.ctxErr)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.wantV1, toACPStopReason(got))
		})
	}

	assert.Equal(t, acp.PlanEntryStatusCompleted, toACPPlanStatus("done"))
	assert.Equal(t, acp.PlanEntryStatusInProgress, toACPPlanStatus("in_progress"))
	assert.Equal(t, acp.PlanEntryStatusPending, toACPPlanStatus("pending"))

	u := buildTurnUsage(
		&pb.Usage{Input: 100, Output: 20, Cached: 10, CacheWrite: 5, Reasoning: 2},
		&pb.Usage{Input: 250, Output: 80, Cached: 40, CacheWrite: 15, Reasoning: 12, LastPrompt: 250, CostUsd: 0.04, Priced: true},
	)
	require.NotNil(t, u)
	assert.Equal(t, int64(150), u.InputTokens)
	assert.Equal(t, int64(60), u.OutputTokens)
	assert.Equal(t, int64(30), u.CachedReadTokens)
	assert.Equal(t, int64(10), u.CachedWriteTokens)
	assert.Equal(t, int64(10), u.ThoughtTokens)
	assert.Equal(t, int64(210), u.TotalTokens)

	acpU := toACPUsage(*u)
	assert.Equal(t, int64(210), acpU.TotalTokens)
	assert.Equal(t, int64(30), *acpU.CachedReadTokens)
	assert.Equal(t, int64(10), *acpU.CachedWriteTokens)
	assert.Equal(t, int64(10), *acpU.ThoughtTokens)
}

// TestElicitationPermissionAndErrorMapping covers elicitation schemas/answers,
// permission request building, error code mapping, and blob image prompt input
// (Implements: ACP-04, ACP-06, ACP-07).
func TestElicitationPermissionAndErrorMapping(t *testing.T) {
	req1 := buildElicitationRequest("s1", QuestionEvent{
		Question: "Pick stack",
		Choices:  []QuestionChoice{{Label: "Go", Summary: "Fast compiled"}},
	})
	require.NotNil(t, req1.Form)
	assert.Len(t, req1.Form.RequestedSchema.Properties["answer"].String.OneOf, 1)

	req2 := buildElicitationRequest("s1", QuestionEvent{
		Question:    "Pick tags",
		MultiSelect: true,
		Choices:     []QuestionChoice{{Label: "a", Summary: "first"}},
	})
	assert.NotNil(t, req2.Form.RequestedSchema.Properties["answer"].Array.Items.Titled)

	req3 := buildElicitationRequest("s1", QuestionEvent{
		Question:    "Pick plain",
		MultiSelect: true,
		Options:     []string{"x", "y"},
	})
	assert.NotNil(t, req3.Form.RequestedSchema.Properties["answer"].Array.Items.String)

	answerCases := []struct {
		name string
		resp acp.CreateElicitationResponse
		want string
	}{
		{"string", acp.CreateElicitationResponse{Accept: &acp.CreateElicitationAccept{Content: map[string]acp.ElicitationContentValue{"answer": acp.NewElicitationContentValueString("hello")}}}, "hello"},
		{"string array", acp.CreateElicitationResponse{Accept: &acp.CreateElicitationAccept{Content: map[string]acp.ElicitationContentValue{"answer": acp.NewElicitationContentValueStringArray("a", "b")}}}, "a\nb"},
		{"boolean fallback key", acp.CreateElicitationResponse{Accept: &acp.CreateElicitationAccept{Content: map[string]acp.ElicitationContentValue{"other": acp.NewElicitationContentValueBoolean(true)}}}, "true"},
		{"integer", acp.CreateElicitationResponse{Accept: &acp.CreateElicitationAccept{Content: map[string]acp.ElicitationContentValue{"answer": acp.NewElicitationContentValueInteger(42)}}}, "42"},
		{"number", acp.CreateElicitationResponse{Accept: &acp.CreateElicitationAccept{Content: map[string]acp.ElicitationContentValue{"answer": acp.NewElicitationContentValueNumber(3.5)}}}, "3.5"},
		{"decline", acp.CreateElicitationResponse{Decline: &acp.CreateElicitationDecline{Action: "decline"}}, ""},
	}
	for _, tc := range answerCases {
		t.Run("answer/"+tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, extractElicitationAnswer(tc.resp))
		})
	}

	permReq := buildPermissionRequest("s1", "/repo", ApprovalEvent{
		RequestID: "req-1", Tool: "replace_in_file", ToolCallID: "tc-1",
		Kind: pb.ActionKind_ACTION_KIND_WRITE, Detail: "edit a.go", Diff: "-old\n+new",
		Key: "write:/repo", ScopeLabel: "edits in workspace", Targets: []string{"/repo/a.go"},
	})
	assert.Equal(t, acp.ToolCallId("tc-1"), permReq.ToolCall.ToolCallId)
	assert.Len(t, permReq.Options, 4)
	_, hasContent := permReq.ToolCall.Content.Value()
	_, hasLocations := permReq.ToolCall.Locations.Value()
	assert.True(t, hasContent)
	assert.True(t, hasLocations)

	assert.Nil(t, mapBridgeErr(nil))
	errCases := []struct {
		err  error
		code int
	}{
		{ErrInvalidParams, -32602},
		{ErrSessionNotFound, -32002},
		{context.Canceled, -32800},
		{errors.New("boom"), -32603},
	}
	for _, tc := range errCases {
		var re *acp.RequestError
		require.ErrorAs(t, mapBridgeErr(tc.err), &re)
		assert.Equal(t, tc.code, re.Code)
	}

	in := toPromptInput([]acp.ContentBlock{
		acp.ResourceBlock(acp.EmbeddedResourceResource{
			BlobResourceContents: &acp.BlobResourceContents{Uri: "file:///pic.png", MimeType: acp.Ptr("image/png"), Blob: "AAAA"},
		}),
		acp.ResourceBlock(acp.EmbeddedResourceResource{
			BlobResourceContents: &acp.BlobResourceContents{Uri: "file:///bin.dat", MimeType: acp.Ptr("application/octet-stream"), Blob: "AAAA"},
		}),
	})
	require.Len(t, in.Blocks, 1)
	assert.Equal(t, BlockImage, in.Blocks[0].Kind)
	assert.Equal(t, "image/png", in.Blocks[0].MIMEType)
}

// TestListModelOptionsAndEventSink exercises listModelOptions (both Models and
// Ids paths) and v1Sink direct methods (OnTasks, OnNotice, OnUsage)
// (Implements: ACP-05, ACP-07).
func TestListModelOptionsAndEventSink(t *testing.T) {
	dir := t.TempDir()
	core, err := NewCore(DaemonClients{
		Sessions:   &fakeSessionsClient{},
		Workspaces: &fakeWorkspacesClient{},
		Config: &fakeConfigClient{
			resp: &pb.ListModelsResponse{
				Providers: []*pb.ProviderModels{
					{
						Provider: "gemini",
						Models: []*pb.ListedModel{
							{Id: "gemini-3.8-flash", DisplayName: "Gemini 3.8 Flash", Capabilities: &pb.ModelCapabilities{Context: 1000000}},
						},
					},
					{Provider: "openai", Ids: []string{"gpt-5.4"}},
				},
			},
		},
	}, Options{DefaultCwd: dir})
	require.NoError(t, err)
	defer core.Close()

	models, cw := core.listModelOptions(context.Background(), dir, "gemini/gemini-3.8-flash")
	assert.Len(t, models, 2)
	assert.Equal(t, int64(1000000), cw)

	agent := newV1Agent(core, nil)
	sink := &v1Sink{agent: agent, sessionID: "s1", cwd: dir}
	require.NoError(t, sink.OnTasks(context.Background(), []TaskItem{{Content: "step 1", Status: "done"}}))
	require.NoError(t, sink.OnNotice(context.Background(), NoticeEvent{Text: "info"}))
	require.NoError(t, sink.OnUsage(context.Background(), TurnUsage{ContextUsed: 500, ContextSize: 100000, CostUSD: 0.01, Priced: true}))

	dec, err := sink.RequestApproval(context.Background(), ApprovalEvent{RequestID: "r1"})
	assert.Error(t, err)
	assert.Equal(t, pb.Decision_DECISION_DENY, dec)

	_, err = agent.SetSessionConfigOption(context.Background(), acp.SetSessionConfigOptionRequest{
		Boolean: &acp.SetSessionConfigOptionBoolean{SessionId: "s1", ConfigId: "x", Value: true},
	})
	var re *acp.RequestError
	require.ErrorAs(t, err, &re)
	assert.Equal(t, -32602, re.Code)
}

type fakeSessionsClient struct{ pb.SessionServiceClient }

type fakeWorkspacesClient struct{ pb.WorkspaceServiceClient }

func (f *fakeWorkspacesClient) GetServiceInfo(context.Context, *connect.Request[pb.GetServiceInfoRequest]) (*connect.Response[pb.GetServiceInfoResponse], error) {
	return nil, connect.NewError(connect.CodeUnavailable, errors.New("offline"))
}

type fakeConfigClient struct {
	pb.ConfigServiceClient
	resp *pb.ListModelsResponse
}

func (f *fakeConfigClient) ListModels(context.Context, *connect.Request[pb.ListModelsRequest]) (*connect.Response[pb.ListModelsResponse], error) {
	if f.resp == nil {
		return connect.NewResponse(&pb.ListModelsResponse{}), nil
	}
	return connect.NewResponse(f.resp), nil
}

type fakeSink struct{}

func (f *fakeSink) OnText(context.Context, string, bool) error          { return nil }
func (f *fakeSink) OnToolCall(context.Context, ToolCallEvent) error     { return nil }
func (f *fakeSink) OnToolResult(context.Context, ToolResultEvent) error { return nil }
func (f *fakeSink) OnTasks(context.Context, []TaskItem) error           { return nil }
func (f *fakeSink) OnNotice(context.Context, NoticeEvent) error         { return nil }
func (f *fakeSink) OnUsage(context.Context, TurnUsage) error            { return nil }
func (f *fakeSink) RequestApproval(context.Context, ApprovalEvent) (pb.Decision, error) {
	return pb.Decision_DECISION_DENY, nil
}
func (f *fakeSink) AskQuestion(context.Context, QuestionEvent) (string, error) { return "", nil }
