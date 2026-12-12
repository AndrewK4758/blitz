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
	"errors"
	"testing"

	"connectrpc.com/connect"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stubSessions implements pb.SessionServiceClient with configurable behaviors
// for testing Core error paths and edge cases.
type stubSessions struct {
	pb.SessionServiceClient
	newSessionFn      func(context.Context, *connect.Request[pb.NewSessionRequest]) (*connect.Response[pb.NewSessionResponse], error)
	loadSessionFn     func(context.Context, *connect.Request[pb.LoadSessionRequest]) (*connect.Response[pb.LoadSessionResponse], error)
	listSessionsFn    func(context.Context, *connect.Request[pb.ListSessionsRequest]) (*connect.Response[pb.ListSessionsResponse], error)
	getActiveFn       func(context.Context, *connect.Request[pb.GetActiveSessionRequest]) (*connect.Response[pb.GetActiveSessionResponse], error)
	renameSessionFn   func(context.Context, *connect.Request[pb.RenameSessionRequest]) (*connect.Response[pb.RenameSessionResponse], error)
	deleteSessionFn   func(context.Context, *connect.Request[pb.DeleteSessionRequest]) (*connect.Response[pb.DeleteSessionResponse], error)
	setSessionModelFn func(context.Context, *connect.Request[pb.SetSessionModelRequest]) (*connect.Response[pb.SetSessionModelResponse], error)
	runTurnFn         func(context.Context, *connect.Request[pb.RunTurnRequest]) (*connect.ServerStreamForClient[pb.RunTurnResponse], error)
	stopTurnFn        func(context.Context, *connect.Request[pb.StopTurnRequest]) (*connect.Response[pb.StopTurnResponse], error)
	approveFn         func(context.Context, *connect.Request[pb.ApproveRequest]) (*connect.Response[pb.ApproveResponse], error)
	answerFn          func(context.Context, *connect.Request[pb.AnswerRequest]) (*connect.Response[pb.AnswerResponse], error)
}

func (s *stubSessions) NewSession(ctx context.Context, r *connect.Request[pb.NewSessionRequest]) (*connect.Response[pb.NewSessionResponse], error) {
	if s.newSessionFn != nil {
		return s.newSessionFn(ctx, r)
	}
	return nil, errors.New("new session failed")
}

func (s *stubSessions) LoadSession(ctx context.Context, r *connect.Request[pb.LoadSessionRequest]) (*connect.Response[pb.LoadSessionResponse], error) {
	if s.loadSessionFn != nil {
		return s.loadSessionFn(ctx, r)
	}
	return nil, errors.New("load session failed")
}

func (s *stubSessions) ListSessions(ctx context.Context, r *connect.Request[pb.ListSessionsRequest]) (*connect.Response[pb.ListSessionsResponse], error) {
	if s.listSessionsFn != nil {
		return s.listSessionsFn(ctx, r)
	}
	return nil, errors.New("list sessions failed")
}

func (s *stubSessions) GetActiveSession(ctx context.Context, r *connect.Request[pb.GetActiveSessionRequest]) (*connect.Response[pb.GetActiveSessionResponse], error) {
	if s.getActiveFn != nil {
		return s.getActiveFn(ctx, r)
	}
	return connect.NewResponse(&pb.GetActiveSessionResponse{}), nil
}

func (s *stubSessions) RenameSession(ctx context.Context, r *connect.Request[pb.RenameSessionRequest]) (*connect.Response[pb.RenameSessionResponse], error) {
	if s.renameSessionFn != nil {
		return s.renameSessionFn(ctx, r)
	}
	return nil, errors.New("rename failed")
}

func (s *stubSessions) DeleteSession(ctx context.Context, r *connect.Request[pb.DeleteSessionRequest]) (*connect.Response[pb.DeleteSessionResponse], error) {
	if s.deleteSessionFn != nil {
		return s.deleteSessionFn(ctx, r)
	}
	return nil, errors.New("delete failed")
}

func (s *stubSessions) SetSessionModel(ctx context.Context, r *connect.Request[pb.SetSessionModelRequest]) (*connect.Response[pb.SetSessionModelResponse], error) {
	if s.setSessionModelFn != nil {
		return s.setSessionModelFn(ctx, r)
	}
	return nil, errors.New("set model failed")
}

func (s *stubSessions) RunTurn(ctx context.Context, r *connect.Request[pb.RunTurnRequest]) (*connect.ServerStreamForClient[pb.RunTurnResponse], error) {
	if s.runTurnFn != nil {
		return s.runTurnFn(ctx, r)
	}
	return nil, errors.New("run turn failed")
}

func (s *stubSessions) StopTurn(ctx context.Context, r *connect.Request[pb.StopTurnRequest]) (*connect.Response[pb.StopTurnResponse], error) {
	if s.stopTurnFn != nil {
		return s.stopTurnFn(ctx, r)
	}
	return nil, errors.New("stop turn failed")
}

func (s *stubSessions) Approve(ctx context.Context, r *connect.Request[pb.ApproveRequest]) (*connect.Response[pb.ApproveResponse], error) {
	if s.approveFn != nil {
		return s.approveFn(ctx, r)
	}
	return nil, errors.New("approve failed")
}

func (s *stubSessions) Answer(ctx context.Context, r *connect.Request[pb.AnswerRequest]) (*connect.Response[pb.AnswerResponse], error) {
	if s.answerFn != nil {
		return s.answerFn(ctx, r)
	}
	return nil, errors.New("answer failed")
}

type stubWorkspaces struct {
	pb.WorkspaceServiceClient
	getSettingsFn       func(context.Context, *connect.Request[pb.GetSettingsRequest]) (*connect.Response[pb.GetSettingsResponse], error)
	listCommandsFn      func(context.Context, *connect.Request[pb.ListCommandsRequest]) (*connect.Response[pb.ListCommandsResponse], error)
	setPermissionModeFn func(context.Context, *connect.Request[pb.SetPermissionModeRequest]) (*connect.Response[pb.SetPermissionModeResponse], error)
	setSettingFn        func(context.Context, *connect.Request[pb.SetSettingRequest]) (*connect.Response[pb.SetSettingResponse], error)
	addImageFn          func(context.Context, *connect.Request[pb.AddImageRequest]) (*connect.Response[pb.AddImageResponse], error)
}

func (w *stubWorkspaces) GetSettings(ctx context.Context, r *connect.Request[pb.GetSettingsRequest]) (*connect.Response[pb.GetSettingsResponse], error) {
	if w.getSettingsFn != nil {
		return w.getSettingsFn(ctx, r)
	}
	return nil, errors.New("get settings failed")
}

func (w *stubWorkspaces) ListCommands(ctx context.Context, r *connect.Request[pb.ListCommandsRequest]) (*connect.Response[pb.ListCommandsResponse], error) {
	if w.listCommandsFn != nil {
		return w.listCommandsFn(ctx, r)
	}
	return nil, errors.New("list commands failed")
}

func (w *stubWorkspaces) SetPermissionMode(ctx context.Context, r *connect.Request[pb.SetPermissionModeRequest]) (*connect.Response[pb.SetPermissionModeResponse], error) {
	if w.setPermissionModeFn != nil {
		return w.setPermissionModeFn(ctx, r)
	}
	return nil, errors.New("set permission mode failed")
}

func (w *stubWorkspaces) SetSetting(ctx context.Context, r *connect.Request[pb.SetSettingRequest]) (*connect.Response[pb.SetSettingResponse], error) {
	if w.setSettingFn != nil {
		return w.setSettingFn(ctx, r)
	}
	return nil, errors.New("set setting failed")
}

func (w *stubWorkspaces) AddImage(ctx context.Context, r *connect.Request[pb.AddImageRequest]) (*connect.Response[pb.AddImageResponse], error) {
	if w.addImageFn != nil {
		return w.addImageFn(ctx, r)
	}
	return nil, errors.New("add image failed")
}

func newStubCore(t *testing.T) (*Core, *stubSessions, *stubWorkspaces, string) {
	t.Helper()
	dir := t.TempDir()
	ss := &stubSessions{}
	ws := &stubWorkspaces{}
	core, err := NewCore(DaemonClients{Sessions: ss, Workspaces: ws}, Options{DefaultCwd: dir})
	require.NoError(t, err)
	t.Cleanup(core.Close)
	return core, ss, ws, dir
}

func newSessionNotFoundError(t *testing.T) *connect.Error {
	t.Helper()
	ce := connect.NewError(connect.CodeFailedPrecondition, errors.New("missing"))
	det, err := connect.NewErrorDetail(&pb.ErrorInfo{Reason: "SESSION_NOT_FOUND"})
	require.NoError(t, err)
	ce.AddDetail(det)
	return ce
}

// TestCoreNewAndLoadSessionErrorPaths verifies default cwd fallback,
// SESSION_NOT_FOUND detection, and NewSession/LoadSession error handling
// (Implements: ACP-03).
func TestCoreNewAndLoadSessionErrorPaths(t *testing.T) {
	ctx := context.Background()

	wdCore, err := NewCore(DaemonClients{Sessions: &stubSessions{}, Workspaces: &stubWorkspaces{}}, Options{})
	require.NoError(t, err)
	assert.NotEmpty(t, wdCore.defaultCwd)
	wdCore.Close()

	notFoundErr := newSessionNotFoundError(t)
	assert.True(t, isSessionNotFound(notFoundErr))
	assert.False(t, isSessionNotFound(nil))
	assert.False(t, isSessionNotFound(errors.New("plain")))

	core, ss, _, dir := newStubCore(t)

	_, err = core.NewSession(ctx, dir)
	require.Error(t, err)
	ss.newSessionFn = func(context.Context, *connect.Request[pb.NewSessionRequest]) (*connect.Response[pb.NewSessionResponse], error) {
		return connect.NewResponse(&pb.NewSessionResponse{}), nil
	}
	_, err = core.NewSession(ctx, dir)
	require.Error(t, err)
	ss.newSessionFn = func(context.Context, *connect.Request[pb.NewSessionRequest]) (*connect.Response[pb.NewSessionResponse], error) {
		return connect.NewResponse(&pb.NewSessionResponse{Session: &pb.SessionInfo{Id: "s1"}}), nil
	}
	res, err := core.NewSession(ctx, dir)
	require.NoError(t, err)
	assert.Equal(t, "s1", res.ID)

	_, err = core.LoadSession(ctx, "s1", "rel")
	require.ErrorIs(t, err, ErrInvalidParams)

	loadErrCases := []struct {
		name    string
		resp    *pb.LoadSessionResponse
		rpcErr  error
		wantErr error
	}{
		{name: "not found detail", rpcErr: notFoundErr, wantErr: ErrSessionNotFound},
		{name: "generic rpc error", rpcErr: errors.New("boom")},
		{name: "empty session response", resp: &pb.LoadSessionResponse{}, wantErr: ErrSessionNotFound},
	}
	for _, tc := range loadErrCases {
		t.Run(tc.name, func(t *testing.T) {
			ss.loadSessionFn = func(context.Context, *connect.Request[pb.LoadSessionRequest]) (*connect.Response[pb.LoadSessionResponse], error) {
				if tc.rpcErr != nil {
					return nil, tc.rpcErr
				}
				return connect.NewResponse(tc.resp), nil
			}
			_, err := core.LoadSession(ctx, "s1", dir)
			require.Error(t, err)
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr)
			}
		})
	}

	ss.loadSessionFn = func(context.Context, *connect.Request[pb.LoadSessionRequest]) (*connect.Response[pb.LoadSessionResponse], error) {
		return connect.NewResponse(&pb.LoadSessionResponse{
			Session: &pb.SessionInfo{
				Id:       "s1",
				Messages: []*pb.Message{nil, {Role: "user", Text: ""}, {Role: "user", Text: "hello"}},
			},
		}), nil
	}
	loaded, err := core.LoadSession(ctx, "s1", dir)
	require.NoError(t, err)
	assert.Len(t, loaded.History, 1)
}

// TestCoreListRenameDeleteSessionErrorPaths verifies ListSessions,
// RenameSession (including inactive session activation), and DeleteSession
// error paths (Implements: ACP-03).
func TestCoreListRenameDeleteSessionErrorPaths(t *testing.T) {
	ctx := context.Background()
	core, ss, _, dir := newStubCore(t)
	notFoundErr := newSessionNotFoundError(t)

	_, err := core.ListSessions(ctx, "rel")
	require.ErrorIs(t, err, ErrInvalidParams)
	_, err = core.ListSessions(ctx, dir)
	require.Error(t, err)

	ss.listSessionsFn = func(context.Context, *connect.Request[pb.ListSessionsRequest]) (*connect.Response[pb.ListSessionsResponse], error) {
		return connect.NewResponse(&pb.ListSessionsResponse{
			Sessions: []*pb.SessionInfo{nil, {Id: "untracked", Workspace: dir}, {Id: "no-ws"}},
		}), nil
	}
	listed, err := core.ListSessions(ctx, "")
	require.NoError(t, err)
	assert.Len(t, listed, 2)
	assert.Equal(t, dir, listed[1].Cwd)

	ss.loadSessionFn = func(context.Context, *connect.Request[pb.LoadSessionRequest]) (*connect.Response[pb.LoadSessionResponse], error) {
		return nil, notFoundErr
	}
	_, err = core.RenameSession(ctx, "untracked", "New Title")
	require.ErrorIs(t, err, ErrSessionNotFound)

	ss.loadSessionFn = func(context.Context, *connect.Request[pb.LoadSessionRequest]) (*connect.Response[pb.LoadSessionResponse], error) {
		return nil, errors.New("load fail")
	}
	_, err = core.RenameSession(ctx, "untracked", "New Title")
	require.Error(t, err)

	ss.loadSessionFn = func(context.Context, *connect.Request[pb.LoadSessionRequest]) (*connect.Response[pb.LoadSessionResponse], error) {
		return connect.NewResponse(&pb.LoadSessionResponse{Session: &pb.SessionInfo{Id: "untracked"}}), nil
	}
	_, err = core.RenameSession(ctx, "untracked", "New Title")
	require.Error(t, err)

	ss.renameSessionFn = func(context.Context, *connect.Request[pb.RenameSessionRequest]) (*connect.Response[pb.RenameSessionResponse], error) {
		return connect.NewResponse(&pb.RenameSessionResponse{Session: &pb.SessionInfo{Id: "untracked", Title: ""}}), nil
	}
	stored, err := core.RenameSession(ctx, "untracked", "Fallback Title")
	require.NoError(t, err)
	assert.Equal(t, "Fallback Title", stored)

	require.Error(t, core.DeleteSession(ctx, "s1"))
}

// TestCoreConfigAndCwdErrorPaths verifies AvailableCommands, SessionOptions,
// SetConfigOption errors, formatModelRef, and empty defaultCwd rejection
// (Implements: ACP-03, ACP-07).
func TestCoreConfigAndCwdErrorPaths(t *testing.T) {
	ctx := context.Background()
	core, ss, ws, dir := newStubCore(t)
	notFoundErr := newSessionNotFoundError(t)

	_, err := core.AvailableCommands(ctx, "rel")
	require.ErrorIs(t, err, ErrInvalidParams)
	ws.listCommandsFn = func(context.Context, *connect.Request[pb.ListCommandsRequest]) (*connect.Response[pb.ListCommandsResponse], error) {
		return connect.NewResponse(&pb.ListCommandsResponse{Commands: []*pb.Command{nil, {Name: ""}}}), nil
	}
	cmds, err := core.AvailableCommands(ctx, dir)
	require.NoError(t, err)
	assert.Empty(t, cmds)

	_, err = core.SessionOptions(ctx, "s1", "rel")
	require.ErrorIs(t, err, ErrInvalidParams)

	_, err = core.SetConfigOption(ctx, "s1", "mode", "plan")
	require.Error(t, err)
	_, err = core.SetConfigOption(ctx, "s1", "model", "gemini/x")
	require.Error(t, err)
	ss.setSessionModelFn = func(context.Context, *connect.Request[pb.SetSessionModelRequest]) (*connect.Response[pb.SetSessionModelResponse], error) {
		return nil, notFoundErr
	}
	_, err = core.SetConfigOption(ctx, "s1", "model", "gemini/x")
	require.ErrorIs(t, err, ErrSessionNotFound)
	_, err = core.SetConfigOption(ctx, "s1", "thought_level", "high")
	require.Error(t, err)

	assert.Equal(t, "", formatModelRef("p", ""))
	assert.Equal(t, "solo", formatModelRef("", "solo"))
	assert.Equal(t, "a/b", formatModelRef("p", "a/b"))

	core.defaultCwd = ""
	emptyCwdCalls := []struct {
		name string
		fn   func() error
	}{
		{name: "resolveCwd", fn: func() error { _, err := core.resolveCwd(""); return err }},
		{name: "ListSessions", fn: func() error { _, err := core.ListSessions(ctx, ""); return err }},
		{name: "RenameSession", fn: func() error { _, err := core.RenameSession(ctx, "missing-cwd", "x"); return err }},
		{name: "DeleteSession", fn: func() error { return core.DeleteSession(ctx, "missing-cwd") }},
		{name: "SetConfigOption", fn: func() error { _, err := core.SetConfigOption(ctx, "missing-cwd", "mode", "plan"); return err }},
		{name: "RunTurn", fn: func() error { _, err := core.RunTurn(ctx, "missing-cwd", PromptInput{}, &fakeSink{}); return err }},
	}
	for _, tc := range emptyCwdCalls {
		t.Run("empty_cwd/"+tc.name, func(t *testing.T) {
			require.ErrorIs(t, tc.fn(), ErrInvalidParams)
		})
	}
}
