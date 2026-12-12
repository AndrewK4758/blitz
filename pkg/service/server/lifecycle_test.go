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
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Implements: DESK-10, SES-62, SES-63, DSK-124
func TestSessionLifecycleRPC(t *testing.T) {
	storageDir := t.TempDir()
	c, _ := serve(t, func(cfg *config.Config) {
		cfg.Session.StorageDir = storageDir
	}, text("hello-1"), text("hello-2"))
	ctx := context.Background()
	dir := t.TempDir()

	// Create two sessions with messages so both are saved and listed.
	s1, err := c.sessions.NewSession(ctx, connect.NewRequest(&pb.NewSessionRequest{Workspace: dir}))
	require.NoError(t, err)
	stream, err := c.sessions.RunTurn(ctx, connect.NewRequest(&pb.RunTurnRequest{
		Workspace: dir,
		SessionId: s1.Msg.Session.Id,
		Turn:      &pb.Turn{Text: "first chat"},
	}))
	require.NoError(t, err)
	for stream.Receive() {
	}
	require.NoError(t, stream.Err())

	s2, err := c.sessions.NewSession(ctx, connect.NewRequest(&pb.NewSessionRequest{Workspace: dir}))
	require.NoError(t, err)
	stream, err = c.sessions.RunTurn(ctx, connect.NewRequest(&pb.RunTurnRequest{
		Workspace: dir,
		SessionId: s2.Msg.Session.Id,
		Turn:      &pb.Turn{Text: "second chat"},
	}))
	require.NoError(t, err)
	for stream.Receive() {
	}
	require.NoError(t, stream.Err())

	boolPtr := func(v bool) *bool { return &v }
	strPtr := func(v string) *string { return &v }

	// Invalid lifecycle value returns INVALID_LIFECYCLE.
	_, err = c.sessions.UpdateSessionLifecycle(ctx, connect.NewRequest(&pb.UpdateSessionLifecycleRequest{
		Workspace: dir,
		SessionId: s1.Msg.Session.Id,
		Lifecycle: strPtr("archived"),
	}))
	code, info := errorReason(t, err)
	assert.Equal(t, connect.CodeInvalidArgument, code)
	assert.Equal(t, "INVALID_LIFECYCLE", info.Reason)

	// Unknown session returns SESSION_NOT_FOUND.
	_, err = c.sessions.UpdateSessionLifecycle(ctx, connect.NewRequest(&pb.UpdateSessionLifecycleRequest{
		Workspace: dir,
		SessionId: "session-does-not-exist",
		Pinned:    boolPtr(true),
	}))
	code, info = errorReason(t, err)
	assert.Equal(t, connect.CodeNotFound, code)
	assert.Equal(t, "SESSION_NOT_FOUND", info.Reason)

	// Pin s1 and snooze it until a future time.
	future := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	upd, err := c.sessions.UpdateSessionLifecycle(ctx, connect.NewRequest(&pb.UpdateSessionLifecycleRequest{
		Workspace:   dir,
		SessionId:   s1.Msg.Session.Id,
		Pinned:      boolPtr(true),
		Lifecycle:   strPtr("snoozed"),
		SnoozeUntil: timestamppb.New(future),
	}))
	require.NoError(t, err)
	assert.True(t, upd.Msg.Session.Pinned)
	assert.Equal(t, "snoozed", upd.Msg.Session.Lifecycle)
	require.NotNil(t, upd.Msg.Session.SnoozeUntil)
	assert.True(t, upd.Msg.Session.SnoozeUntil.AsTime().Equal(future))

	// Settle s2 (the newest session); default continue_latest skips settled sessions and resumes s1 (SES-63).
	upd2, err := c.sessions.UpdateSessionLifecycle(ctx, connect.NewRequest(&pb.UpdateSessionLifecycleRequest{
		Workspace: dir,
		SessionId: s2.Msg.Session.Id,
		Lifecycle: strPtr("settled"),
	}))
	require.NoError(t, err)
	assert.Equal(t, "settled", upd2.Msg.Session.Lifecycle)
	assert.Nil(t, upd2.Msg.Session.SnoozeUntil)

	opened, err := c.sessions.OpenSession(ctx, connect.NewRequest(&pb.OpenSessionRequest{
		Workspace:      dir,
		ContinueLatest: true,
	}))
	require.NoError(t, err)
	assert.True(t, opened.Msg.Resumed)
	assert.Equal(t, s1.Msg.Session.Id, opened.Msg.Session.Id)

	// Explicitly loading the settled session still works and preserves its transcript (SES-63).
	loadedSettled, err := c.sessions.LoadSession(ctx, connect.NewRequest(&pb.LoadSessionRequest{
		Workspace: dir,
		Ref:       s2.Msg.Session.Id,
	}))
	require.NoError(t, err)
	assert.Equal(t, "settled", loadedSettled.Msg.Session.Lifecycle)
	assert.GreaterOrEqual(t, len(loadedSettled.Msg.Session.Messages), 2)

	// Expired snooze_until auto-wakes on ListSessions (SES-62).
	past := time.Now().Add(-time.Minute).UTC()
	_, err = c.sessions.UpdateSessionLifecycle(ctx, connect.NewRequest(&pb.UpdateSessionLifecycleRequest{
		Workspace:   dir,
		SessionId:   s1.Msg.Session.Id,
		Lifecycle:   strPtr("snoozed"),
		SnoozeUntil: timestamppb.New(past),
	}))
	require.NoError(t, err)

	listed, err := c.sessions.ListSessions(ctx, connect.NewRequest(&pb.ListSessionsRequest{Workspace: dir}))
	require.NoError(t, err)
	byID := map[string]*pb.SessionInfo{}
	for _, sess := range listed.Msg.Sessions {
		byID[sess.Id] = sess
	}
	require.Contains(t, byID, s1.Msg.Session.Id)
	assert.True(t, byID[s1.Msg.Session.Id].Pinned)
	assert.Equal(t, "", byID[s1.Msg.Session.Id].Lifecycle)
	assert.Nil(t, byID[s1.Msg.Session.Id].SnoozeUntil)
	assert.Equal(t, "settled", byID[s2.Msg.Session.Id].Lifecycle)
}

// Snoozed sessions auto-wake when a turn raises a pending approval or user question
// (Implements: DESK-10, SES-62).
func TestSessionLifecycleSnoozeAutoWakesOnApprovalAndQuestion(t *testing.T) {
	strPtr := func(v string) *string { return &v }
	future := time.Now().Add(4 * time.Hour).UTC()

	cases := []struct {
		name   string
		turnID string
		reply  func() *pb.TurnEvent
		model  func() *config.Config
	}{
		{name: "approval direct stream", turnID: ""},
		{name: "question liveTurn stream", turnID: "live-wake-q"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var toolCall = call("create_file", map[string]any{"path": "wake.txt", "content": "hi\n"})
			if tc.turnID != "" {
				toolCall = call("ask_user_question", map[string]any{"question": "Proceed?", "options": []any{"yes", "no"}})
			}
			storageDir := t.TempDir()
			c, _ := serve(t, func(cfg *config.Config) {
				cfg.Session.StorageDir = storageDir
				cfg.Blitz.AutoApprove = false
				cfg.Blitz.PermissionMode = "default"
			}, text("seed"), toolCall, text("done"))
			ctx := context.Background()
			dir := t.TempDir()

			sess, err := c.sessions.NewSession(ctx, connect.NewRequest(&pb.NewSessionRequest{Workspace: dir}))
			require.NoError(t, err)
			id := sess.Msg.Session.Id

			// Seed the session so it's saved on disk, then snooze it.
			seedStream, err := c.sessions.RunTurn(ctx, connect.NewRequest(&pb.RunTurnRequest{
				Workspace: dir,
				SessionId: id,
				Turn:      &pb.Turn{Text: "seed"},
			}))
			require.NoError(t, err)
			for seedStream.Receive() {
			}
			require.NoError(t, seedStream.Err())

			_, err = c.sessions.UpdateSessionLifecycle(ctx, connect.NewRequest(&pb.UpdateSessionLifecycleRequest{
				Workspace:   dir,
				SessionId:   id,
				Lifecycle:   strPtr("snoozed"),
				SnoozeUntil: timestamppb.New(future),
			}))
			require.NoError(t, err)

			// Trigger the approval/question turn and verify the session wakes while waiting.
			stream, err := c.sessions.RunTurn(ctx, connect.NewRequest(&pb.RunTurnRequest{
				Workspace: dir,
				SessionId: id,
				TurnId:    tc.turnID,
				Turn:      &pb.Turn{Text: "trigger wake"},
			}))
			require.NoError(t, err)
			sawPrompt := false
			for stream.Receive() {
				ev := stream.Msg().Event
				if ar := ev.GetApprovalRequest(); ar != nil {
					sawPrompt = true
					active, gerr := c.sessions.GetActiveSession(ctx, connect.NewRequest(&pb.GetActiveSessionRequest{Workspace: dir}))
					require.NoError(t, gerr)
					assert.Equal(t, "", active.Msg.Session.Lifecycle)
					assert.Nil(t, active.Msg.Session.SnoozeUntil)
					_, aerr := c.sessions.Approve(ctx, connect.NewRequest(&pb.ApproveRequest{
						Workspace: dir,
						RequestId: ar.RequestId,
						Decision:  pb.Decision_DECISION_DENY,
					}))
					require.NoError(t, aerr)
				}
				if q := ev.GetQuestion(); q != nil {
					sawPrompt = true
					active, gerr := c.sessions.GetActiveSession(ctx, connect.NewRequest(&pb.GetActiveSessionRequest{Workspace: dir}))
					require.NoError(t, gerr)
					assert.Equal(t, "", active.Msg.Session.Lifecycle)
					assert.Nil(t, active.Msg.Session.SnoozeUntil)
					_, aerr := c.sessions.Answer(ctx, connect.NewRequest(&pb.AnswerRequest{
						Workspace: dir,
						RequestId: q.RequestId,
						Answer:    "yes",
					}))
					require.NoError(t, aerr)
				}
			}
			require.NoError(t, stream.Err())
			assert.True(t, sawPrompt)
		})
	}
}

// Settling a worktree automatically transitions its sessions to settled (Implements: DESK-10, SES-63).
func TestSessionLifecycleWorktreeSettleMarksSettled(t *testing.T) {
	repo := initTestGitRepo(t)
	storageDir := t.TempDir()
	c, _ := serve(t, func(cfg *config.Config) {
		cfg.Session.StorageDir = storageDir
	}, text("wt-reply"))
	ctx := context.Background()

	wtSess, err := c.sessions.NewSession(ctx, connect.NewRequest(&pb.NewSessionRequest{
		Workspace:    repo,
		Worktree:     true,
		WorktreeName: "wt-settle-life",
	}))
	require.NoError(t, err)
	stream, err := c.sessions.RunTurn(ctx, connect.NewRequest(&pb.RunTurnRequest{
		Workspace: wtSess.Msg.Session.WorktreePath,
		SessionId: wtSess.Msg.Session.Id,
		Turn:      &pb.Turn{Text: "work in worktree"},
	}))
	require.NoError(t, err)
	for stream.Receive() {
	}
	require.NoError(t, stream.Err())

	_, err = c.workspaces.SettleWorktree(ctx, connect.NewRequest(&pb.SettleWorktreeRequest{
		Workspace:    repo,
		Name:         "wt-settle-life",
		DeleteBranch: true,
	}))
	require.NoError(t, err)

	listed, err := c.sessions.ListSessions(ctx, connect.NewRequest(&pb.ListSessionsRequest{Workspace: repo}))
	require.NoError(t, err)
	require.Len(t, listed.Msg.Sessions, 1)
	assert.Equal(t, wtSess.Msg.Session.Id, listed.Msg.Sessions[0].Id)
	assert.Equal(t, "settled", listed.Msg.Sessions[0].Lifecycle)
}

// Scratch workspace is reported by GetServiceInfo, auto-created on first open,
// and scratch threads promote cleanly into a project workspace via MoveSession
// (Implements: DESK-10, DSK-124).
func TestScratchWorkspaceLifecycleAndPromote(t *testing.T) {
	cfgDir := t.TempDir()
	storageDir := t.TempDir()
	projectDir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	s := New(func(ctx context.Context, dir string) (*engine.Workspace, error) {
		cfg := config.DefaultConfig()
		cfg.Tools.WorkspaceDir = dir
		cfg.Session.StorageDir = storageDir
		return engine.Open(ctx, cfg, engine.Options{
			Model: runtime.NewMockLLM("gemini-3.8-flash", text("scratch reply")),
		})
	}, WithConfigDir(cfgDir))
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(func() { srv.Close(); s.Close() })

	wsClient := pb.NewWorkspaceServiceClient(http.DefaultClient, srv.URL)
	sessClient := pb.NewSessionServiceClient(http.DefaultClient, srv.URL)
	ctx := context.Background()

	info, err := wsClient.GetServiceInfo(ctx, connect.NewRequest(&pb.GetServiceInfoRequest{}))
	require.NoError(t, err)
	scratchDir := info.Msg.ScratchWorkspace
	assert.Equal(t, filepath.Join(cfgDir, "scratch-workspace"), scratchDir)

	// Scratch directory does not exist yet; opening a session in it creates it on demand.
	_, statErr := os.Stat(scratchDir)
	assert.True(t, os.IsNotExist(statErr))

	scratchSess, err := sessClient.NewSession(ctx, connect.NewRequest(&pb.NewSessionRequest{Workspace: scratchDir}))
	require.NoError(t, err)
	st, err := sessClient.RunTurn(ctx, connect.NewRequest(&pb.RunTurnRequest{
		Workspace: scratchDir,
		SessionId: scratchSess.Msg.Session.Id,
		Turn:      &pb.Turn{Text: "quick scratch thought"},
	}))
	require.NoError(t, err)
	for st.Receive() {
	}
	require.NoError(t, st.Err())

	// Promote the scratch thread into projectDir via MoveSession.
	moved, err := sessClient.MoveSession(ctx, connect.NewRequest(&pb.MoveSessionRequest{
		Workspace: projectDir,
		SessionId: scratchSess.Msg.Session.Id,
	}))
	require.NoError(t, err)
	assert.Equal(t, projectDir, moved.Msg.Session.Workspace)
	assert.NotEmpty(t, moved.Msg.Session.MovedFrom)
	assert.Equal(t, scratchSess.Msg.Session.Id, moved.Msg.Session.Id)
}
