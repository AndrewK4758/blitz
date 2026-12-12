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
	"context"
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"
	acp "github.com/coder/acp-go-sdk"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"
)

type recordingSink struct {
	toolCalls   []ToolCallEvent
	tasks       []TaskItem
	notices     []NoticeEvent
	decision    pb.Decision
	usageErr    error
	questionErr error
}

func (r *recordingSink) OnText(context.Context, string, bool) error { return nil }
func (r *recordingSink) OnToolCall(_ context.Context, ev ToolCallEvent) error {
	r.toolCalls = append(r.toolCalls, ev)
	return nil
}
func (r *recordingSink) OnToolResult(context.Context, ToolResultEvent) error { return nil }
func (r *recordingSink) OnTasks(_ context.Context, tasks []TaskItem) error {
	r.tasks = append(r.tasks, tasks...)
	return nil
}
func (r *recordingSink) OnNotice(_ context.Context, ev NoticeEvent) error {
	r.notices = append(r.notices, ev)
	return nil
}
func (r *recordingSink) OnUsage(context.Context, TurnUsage) error { return r.usageErr }
func (r *recordingSink) RequestApproval(context.Context, ApprovalEvent) (pb.Decision, error) {
	return r.decision, nil
}
func (r *recordingSink) AskQuestion(context.Context, QuestionEvent) (string, error) {
	return "", r.questionErr
}

// TestCoreRunTurnStartAndImageErrors verifies AddImage upload failure and
// RunTurn stream startup errors (including cancellation) (Implements: ACP-04).
func TestCoreRunTurnStartAndImageErrors(t *testing.T) {
	ctx := context.Background()
	core, ss, _, _ := newStubCore(t)

	_, err := core.RunTurn(ctx, "s1", PromptInput{
		Blocks: []PromptBlock{{
			Kind:     BlockImage,
			Name:     "shot.png",
			Data:     base64.StdEncoding.EncodeToString([]byte("png")),
			MIMEType: "image/png",
		}},
	}, &fakeSink{})
	require.Error(t, err)

	_, err = core.RunTurn(ctx, "s1", PromptInput{Blocks: []PromptBlock{{Kind: BlockText, Text: "hi"}}}, &fakeSink{})
	require.Error(t, err)

	ss.runTurnFn = func(context.Context, *connect.Request[pb.RunTurnRequest]) (*connect.ServerStreamForClient[pb.RunTurnResponse], error) {
		return nil, connect.NewError(connect.CodeCanceled, context.Canceled)
	}
	res, err := core.RunTurn(ctx, "s1", PromptInput{Blocks: []PromptBlock{{Kind: BlockText, Text: "hi"}}}, &fakeSink{})
	require.NoError(t, err)
	assert.Equal(t, StopReasonCancelled, res.StopReason)
}

// TestCoreHandleTurnEvents verifies handleTurnEvent dispatching for Text,
// ToolCall, ToolResult, Tasks, Notice, and Finished events
// (Implements: ACP-04, ACP-05).
func TestCoreHandleTurnEvents(t *testing.T) {
	ctx := context.Background()
	core, _, _, dir := newStubCore(t)
	var turnWG sync.WaitGroup
	rec := &recordingSink{usageErr: errors.New("usage fail")}
	require.NoError(t, core.registerTurn("s1", dir, "acp-1", func() {}))

	args, err := structpb.NewStruct(map[string]any{"path": "a.go"})
	require.NoError(t, err)

	events := []*pb.TurnEvent{
		{Kind: &pb.TurnEvent_Text{Text: &pb.Text{Text: "dup", Repeat: true}}},
		{Kind: &pb.TurnEvent_ToolCall{ToolCall: &pb.ToolCall{Name: "read_file", Partial: true}}},
		{Kind: &pb.TurnEvent_ToolCall{ToolCall: &pb.ToolCall{Name: "read_file", Args: args}}},
		{Kind: &pb.TurnEvent_ToolResult{ToolResult: nil}},
		{Kind: &pb.TurnEvent_Tasks{Tasks: nil}},
		{Kind: &pb.TurnEvent_Tasks{Tasks: &pb.Tasks{Items: []*pb.Task{nil, {Content: "step 1", Status: "in_progress"}}}}},
		{Kind: &pb.TurnEvent_Notice{Notice: nil}},
		{Kind: &pb.TurnEvent_Notice{Notice: &pb.Notice{Text: "retrying", Transient: true}}},
	}
	for _, ev := range events {
		_, done, err := core.handleTurnEvent(ctx, dir, "s1", ev, rec, &turnWG)
		require.NoError(t, err)
		assert.False(t, done)
	}
	require.Len(t, rec.toolCalls, 1)
	assert.NotEmpty(t, rec.toolCalls[0].ID)
	assert.Len(t, rec.tasks, 1)
	assert.Len(t, rec.notices, 1)

	finRes, done, err := core.handleTurnEvent(ctx, dir, "s1", &pb.TurnEvent{
		Kind: &pb.TurnEvent_Finished{Finished: &pb.TurnFinished{
			After: &pb.Usage{Input: 10, Output: 5, LastPrompt: 10},
		}},
	}, rec, &turnWG)
	require.NoError(t, err)
	assert.True(t, done)
	assert.Equal(t, StopReasonEndTurn, finRes.StopReason)
}

// TestCoreApprovalQuestionAndCleanup verifies fail-closed ApprovalRequest and
// Question dispatch, CancelSession StopTurn propagation, helper edge cases,
// and Close with an active turn (Implements: ACP-06, ACP-08).
func TestCoreApprovalQuestionAndCleanup(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	ss := &stubSessions{}
	core, err := NewCore(DaemonClients{Sessions: ss, Workspaces: &stubWorkspaces{}}, Options{DefaultCwd: dir})
	require.NoError(t, err)

	var turnWG sync.WaitGroup
	rec := &recordingSink{decision: pb.Decision_DECISION_UNSPECIFIED, questionErr: errors.New("question fail")}
	require.NoError(t, core.registerTurn("s1", dir, "acp-1", func() {}))

	var gotDecision pb.Decision
	ss.approveFn = func(_ context.Context, r *connect.Request[pb.ApproveRequest]) (*connect.Response[pb.ApproveResponse], error) {
		gotDecision = r.Msg.GetDecision()
		return nil, errors.New("approve transport error")
	}
	_, _, err = core.handleTurnEvent(ctx, dir, "s1", &pb.TurnEvent{
		Kind: &pb.TurnEvent_ApprovalRequest{ApprovalRequest: &pb.ApprovalRequest{RequestId: "apr-1", Tool: "other_tool"}},
	}, rec, &turnWG)
	require.NoError(t, err)

	var gotAnswer string
	ss.answerFn = func(_ context.Context, r *connect.Request[pb.AnswerRequest]) (*connect.Response[pb.AnswerResponse], error) {
		gotAnswer = r.Msg.GetAnswer()
		return nil, errors.New("answer transport error")
	}
	_, _, err = core.handleTurnEvent(ctx, dir, "s1", &pb.TurnEvent{
		Kind: &pb.TurnEvent_Question{Question: &pb.Question{
			RequestId: "q-1",
			Question:  "Choose",
			Choices:   []*pb.QuestionChoice{nil, {Label: "A", Summary: "opt A"}},
		}},
	}, rec, &turnWG)
	require.NoError(t, err)
	turnWG.Wait()
	assert.Equal(t, pb.Decision_DECISION_DENY, gotDecision)
	assert.Equal(t, "", gotAnswer)

	require.Error(t, core.CancelSession(ctx, "s1"))

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	assert.Equal(t, pb.Decision_DECISION_DENY, core.resolvePermission(canceledCtx, ApprovalEvent{RequestID: "c1"}, rec))
	assert.Equal(t, "", core.resolveAnswer(canceledCtx, QuestionEvent{RequestID: "c2"}, rec))

	assert.Equal(t, "shot.png", imageFilename("shot.png", "image/png", 1))
	assert.Equal(t, []string{"a"}, appendResourceText([]string{"a"}, ""))
	_, err = decodeBase64("   ")
	assert.Error(t, err)
	assert.Equal(t, "", firstNonEmpty("", "   "))
	assert.False(t, isValidDecision(pb.Decision_DECISION_UNSPECIFIED))
	assert.Nil(t, buildTurnUsage(nil, nil))
	assert.Equal(t, StopReasonEndTurn, mapStopReason(&pb.ErrorInfo{Reason: "UNKNOWN", Message: "other"}, nil))
	assert.Equal(t, "fallback", core.pendingToolFor("unknown-session", "read_file", "fallback"))
	core.recordPendingTool("unknown-session", "id", "read_file")
	core.clearPendingTool("unknown-session", "id")
	core.stopTurnBestEffort("", "")

	core.Close()
}

// TestV1AgentErrorPathsAndServeEOF verifies v1Agent error propagation and
// Serve clean EOF return (Implements: ACP-02, ACP-07, ACP-08).
func TestV1AgentErrorPathsAndServeEOF(t *testing.T) {
	ctx := context.Background()
	core, _, _, dir := newStubCore(t)

	require.NoError(t, Serve(ctx, strings.NewReader(""), io.Discard, DaemonClients{
		Sessions:   &stubSessions{},
		Workspaces: &stubWorkspaces{},
	}, Options{DefaultCwd: dir}))

	agent := newV1Agent(core, nil)
	calls := []struct {
		name string
		fn   func() error
	}{
		{name: "NewSession", fn: func() error { _, err := agent.NewSession(ctx, acp.NewSessionRequest{Cwd: dir}); return err }},
		{name: "LoadSession", fn: func() error {
			_, err := agent.LoadSession(ctx, acp.LoadSessionRequest{SessionId: "s1", Cwd: dir})
			return err
		}},
		{name: "ResumeSession", fn: func() error {
			_, err := agent.ResumeSession(ctx, acp.ResumeSessionRequest{SessionId: "s1", Cwd: dir})
			return err
		}},
		{name: "ListSessions", fn: func() error {
			_, err := agent.ListSessions(ctx, acp.ListSessionsRequest{Cwd: acp.Ptr(dir)})
			return err
		}},
		{name: "CloseSession", fn: func() error { _, err := agent.CloseSession(ctx, acp.CloseSessionRequest{SessionId: ""}); return err }},
		{name: "SetSessionMode", fn: func() error {
			_, err := agent.SetSessionMode(ctx, acp.SetSessionModeRequest{SessionId: "s1", ModeId: "plan"})
			return err
		}},
		{name: "Prompt", fn: func() error { _, err := agent.Prompt(ctx, acp.PromptRequest{SessionId: "s1"}); return err }},
	}
	for _, tc := range calls {
		t.Run(tc.name, func(t *testing.T) {
			require.Error(t, tc.fn())
		})
	}

	agent.replayTranscript(ctx, "s1", []TranscriptMessage{{Role: "user", Text: ""}})

	agent.clientCaps.Elicitation = &acp.ElicitationCapabilities{Form: &acp.ElicitationFormCapabilities{}}
	sink := &v1Sink{agent: agent, sessionID: "s1", cwd: dir}
	_, err := sink.AskQuestion(ctx, QuestionEvent{Question: "hi"})
	require.Error(t, err)
}

// TestV1MapEdgeCasesAndModels verifies v1_map/v1_tools edge cases and
// provider model deduplication (Implements: ACP-05, ACP-07).
func TestV1MapEdgeCasesAndModels(t *testing.T) {
	assert.Nil(t, toACPModes(SessionOptions{}))
	modeState := toACPModes(SessionOptions{Modes: []ModeOption{{ID: "default", Name: "Default"}}})
	require.NotNil(t, modeState)
	assert.Equal(t, acp.SessionModeId("default"), modeState.CurrentModeId)

	cfgOpts := toACPConfigOptions(SessionOptions{
		Modes:   []ModeOption{{ID: "default", Name: "Default"}},
		Models:  []ModelOption{{ID: "m1", Name: "M1"}},
		Efforts: []EffortOption{{ID: "auto", Name: "Auto"}},
	})
	assert.Len(t, cfgOpts, 3)

	assert.False(t, isToolError(nil))
	newOnlyDiff := extractToolResultContent("/repo", map[string]any{"path": "new.go", "new_text": "hello"})
	require.Len(t, newOnlyDiff, 1)
	require.NotNil(t, newOnlyDiff[0].Diff)
	assert.Nil(t, newOnlyDiff[0].Diff.OldText)

	detailPerm := buildPermissionRequest("s1", "/repo", ApprovalEvent{Tool: "run_shell_command", Detail: "echo hi"})
	_, hasContent := detailPerm.ToolCall.Content.Value()
	assert.True(t, hasContent)

	assert.Equal(t, "false", extractElicitationAnswer(acp.CreateElicitationResponse{
		Accept: &acp.CreateElicitationAccept{Content: map[string]acp.ElicitationContentValue{
			"answer": acp.NewElicitationContentValueBoolean(false),
		}},
	}))
	assert.Equal(t, "", extractElicitationAnswer(acp.CreateElicitationResponse{
		Accept: &acp.CreateElicitationAccept{Content: map[string]acp.ElicitationContentValue{"answer": {}}},
	}))
	assert.Equal(t, int64(9), int64FromAny(int(9)))
	assert.Equal(t, int64(0), int64FromAny("not-a-number"))

	seen := map[string]bool{}
	models, cw := appendProviderModels(nil, "", seen, nil, 0)
	assert.Empty(t, models)
	assert.Equal(t, int64(0), cw)
	models, _ = appendProviderModels(&pb.ProviderModels{
		Provider: "p",
		Models:   []*pb.ListedModel{nil, {Id: ""}, {Id: "a"}, {Id: "a"}},
	}, "", seen, nil, 0)
	assert.Len(t, models, 1)
	models, _ = appendProviderModels(&pb.ProviderModels{
		Provider: "p",
		Ids:      []string{"", "a", "b", "b"},
	}, "", seen, models, 0)
	assert.Len(t, models, 2)
}
