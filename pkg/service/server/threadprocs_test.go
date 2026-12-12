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
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Implements: PR-02
func TestShortThreadName(t *testing.T) {
	longPrompt := strings.Repeat("abcdefghij", 8) // 80 chars
	cases := []struct {
		name     string
		kind     threadProcKind
		worktree string
		prNumber int
		title    string
		prompt   string
		want     string
	}{
		{
			name:   "foreground from title",
			kind:   threadKindForeground,
			title:  "Fix auth login",
			prompt: "ignored when title present",
			want:   "thread: Fix auth login",
		},
		{
			name:   "live from multiline prompt",
			kind:   threadKindLive,
			prompt: "\n  Fix   auth\tlogin \nsecond line ignored",
			want:   "thread: Fix auth login",
		},
		{
			name:     "worktree thread",
			kind:     threadKindBackground,
			worktree: "auth",
			prompt:   "Fix auth login",
			want:     "thread (wt: auth): Fix auth login",
		},
		{
			name:     "prwatch with pr number and prompt",
			kind:     threadKindPRWatch,
			prNumber: 42,
			prompt:   "Check CI failure",
			want:     "thread (pr #42): Check CI failure",
		},
		{
			name:     "prwatch extracts header title",
			kind:     threadKindPRWatch,
			prNumber: 42,
			prompt:   "PR Watch detected updates on PR #42 (Check CI failure) <https://example.com>.\nDetails",
			want:     "thread (pr #42): Check CI failure",
		},
		{
			name:   "prwatch without number",
			kind:   threadKindPRWatch,
			prompt: "Check CI failure",
			want:   "thread (pr): Check CI failure",
		},
		{
			name:   "background thread",
			kind:   threadKindBackground,
			prompt: "Generate release notes",
			want:   "thread (bg): Generate release notes",
		},
		{
			name:   "rune truncation",
			kind:   threadKindLive,
			prompt: longPrompt,
			want:   "thread: " + longPrompt[:maxThreadNameRunes-1] + "…",
		},
		{
			name: "empty subject",
			kind: threadKindBackground,
			want: "thread (bg)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := shortThreadName(tc.kind, tc.worktree, tc.prNumber, tc.title, tc.prompt)
			assert.Equal(t, tc.want, got)
		})
	}
}

// Implements: PR-02
func TestThreadProcessesInProcessTable(t *testing.T) {
	ctx := context.Background()

	t.Run("liveTurn appears in process table, serves output, and kills cleanly", func(t *testing.T) {
		c, _, dir, sid := askFirst(t)
		_, err := c.sessions.RenameSession(ctx, connect.NewRequest(&pb.RenameSessionRequest{Workspace: dir, Title: "Fix auth login"}))
		require.NoError(t, err)

		stream, err := c.sessions.RunTurn(ctx, connect.NewRequest(&pb.RunTurnRequest{
			Workspace: dir,
			SessionId: sid,
			TurnId:    "live-proc-1",
			Turn:      &pb.Turn{Text: "make a file"},
		}))
		require.NoError(t, err)
		untilApproval(t, stream)

		all, err := c.workspaces.ListRunningProcesses(ctx, connect.NewRequest(&pb.ListRunningProcessesRequest{}))
		require.NoError(t, err)
		require.Len(t, all.Msg.Processes, 1)
		tp := all.Msg.Processes[0].Process
		assert.Greater(t, tp.Id, int32(threadProcIDBase))
		assert.True(t, tp.Running)
		assert.Equal(t, sid, tp.SessionId)
		assert.Equal(t, "thread: Fix auth login", tp.Command)

		listed, err := c.workspaces.ListProcesses(ctx, connect.NewRequest(&pb.ListProcessesRequest{Workspace: dir, SessionIds: []string{sid}}))
		require.NoError(t, err)
		require.Len(t, listed.Msg.Processes, 1)
		assert.Equal(t, tp.Id, listed.Msg.Processes[0].Id)

		otherListed, err := c.workspaces.ListProcesses(ctx, connect.NewRequest(&pb.ListProcessesRequest{Workspace: dir, SessionIds: []string{"other-session"}}))
		require.NoError(t, err)
		assert.Empty(t, otherListed.Msg.Processes)

		out, err := c.workspaces.GetProcessOutput(ctx, connect.NewRequest(&pb.GetProcessOutputRequest{Workspace: dir, Id: tp.Id, SessionIds: []string{sid}}))
		require.NoError(t, err)
		assert.Contains(t, out.Msg.Output, "Status: running")
		assert.Contains(t, out.Msg.Output, "Session: "+sid)
		assert.Contains(t, out.Msg.Output, "Prompt: make a file")
		assert.Contains(t, out.Msg.Output, "[approval]")

		assert.Equal(t, "UNKNOWN_PROCESS", reason(t, unary(c.workspaces.GetProcessOutput, &pb.GetProcessOutputRequest{
			Workspace: dir, Id: tp.Id, SessionIds: []string{"other-session"},
		})))
		anyOut, err := c.workspaces.GetProcessOutput(ctx, connect.NewRequest(&pb.GetProcessOutputRequest{
			Workspace: dir, Id: tp.Id, AnySession: true,
		}))
		require.NoError(t, err)
		assert.Contains(t, anyOut.Msg.Output, "Prompt: make a file")

		killed, err := c.workspaces.KillProcess(ctx, connect.NewRequest(&pb.KillProcessRequest{Workspace: dir, Id: tp.Id, AnySession: true}))
		require.NoError(t, err)
		assert.Equal(t, tp.Id, killed.Msg.Process.Id)
		assert.False(t, killed.Msg.Process.Running)

		for stream.Receive() {
		}
		require.NoError(t, stream.Err())

		after, err := c.workspaces.ListRunningProcesses(ctx, connect.NewRequest(&pb.ListRunningProcessesRequest{}))
		require.NoError(t, err)
		assert.Empty(t, after.Msg.Processes)
	})

	t.Run("prwatch liveTurn uses PR prefix", func(t *testing.T) {
		c, _, dir, sid := askFirst(t)
		stream, err := c.sessions.RunTurn(ctx, connect.NewRequest(&pb.RunTurnRequest{
			Workspace: dir,
			SessionId: sid,
			TurnId:    "prwatch-abc123",
			Turn:      &pb.Turn{Text: "PR Watch detected updates on PR #42 (Check CI failure).\nDetails"},
		}))
		require.NoError(t, err)
		untilApproval(t, stream)

		all, err := c.workspaces.ListRunningProcesses(ctx, connect.NewRequest(&pb.ListRunningProcessesRequest{}))
		require.NoError(t, err)
		require.Len(t, all.Msg.Processes, 1)
		tp := all.Msg.Processes[0].Process
		assert.Equal(t, "thread (pr #42): Check CI failure", tp.Command)

		killed, err := c.workspaces.KillProcess(ctx, connect.NewRequest(&pb.KillProcessRequest{Workspace: dir, Id: tp.Id, AnySession: true}))
		require.NoError(t, err)
		assert.False(t, killed.Msg.Process.Running)
		for stream.Receive() {
		}
	})

	t.Run("foreground RunTurn appears in process table and kills cleanly", func(t *testing.T) {
		c, _, dir, sid := askFirst(t)
		stream, err := c.sessions.RunTurn(ctx, connect.NewRequest(&pb.RunTurnRequest{
			Workspace: dir,
			SessionId: sid,
			Turn:      &pb.Turn{Text: "Foreground refactor"},
		}))
		require.NoError(t, err)
		for stream.Receive() {
			if stream.Msg().Event.GetApprovalRequest() != nil {
				break
			}
		}

		all, err := c.workspaces.ListRunningProcesses(ctx, connect.NewRequest(&pb.ListRunningProcessesRequest{}))
		require.NoError(t, err)
		require.Len(t, all.Msg.Processes, 1)
		tp := all.Msg.Processes[0].Process
		assert.Greater(t, tp.Id, int32(threadProcIDBase))
		assert.Equal(t, "thread: Foreground refactor", tp.Command)
		assert.Equal(t, sid, tp.SessionId)

		killed, err := c.workspaces.KillProcess(ctx, connect.NewRequest(&pb.KillProcessRequest{Workspace: dir, Id: tp.Id, SessionIds: []string{sid}}))
		require.NoError(t, err)
		assert.False(t, killed.Msg.Process.Running)
		for stream.Receive() {
		}

		after, err := c.workspaces.ListRunningProcesses(ctx, connect.NewRequest(&pb.ListRunningProcessesRequest{}))
		require.NoError(t, err)
		assert.Empty(t, after.Msg.Processes)
	})

	t.Run("background bgRun registers once without duplicates and kills cleanly", func(t *testing.T) {
		create := call("create_file", map[string]any{"path": "bg.txt", "content": "hi\n"})
		c, _ := serve(t, func(cfg *config.Config) { cfg.Blitz.AutoApprove, cfg.Blitz.PermissionMode = false, "default" }, create, text("done"))
		dir := t.TempDir()
		sess, err := c.sessions.NewSession(ctx, connect.NewRequest(&pb.NewSessionRequest{Workspace: dir}))
		require.NoError(t, err)
		sid := sess.Msg.Session.Id

		started, err := c.sessions.StartBackground(ctx, connect.NewRequest(&pb.StartBackgroundRequest{
			Workspace: dir,
			SessionId: sid,
			Turn:      &pb.Turn{Text: "Generate release notes"},
		}))
		require.NoError(t, err)
		require.Equal(t, sid, started.Msg.Run.SessionId)

		var tp *pb.Process
		require.Eventually(t, func() bool {
			all, err := c.workspaces.ListRunningProcesses(ctx, connect.NewRequest(&pb.ListRunningProcessesRequest{}))
			if err != nil || len(all.Msg.Processes) != 1 {
				return false
			}
			tp = all.Msg.Processes[0].Process
			return tp.Id > int32(threadProcIDBase)
		}, 5*time.Second, 10*time.Millisecond)

		assert.Equal(t, "thread (bg): Generate release notes", tp.Command)
		assert.Equal(t, sid, tp.SessionId)

		// Verify no duplicate entry when bgRun calls w.Run on an existing session.
		listed, err := c.workspaces.ListProcesses(ctx, connect.NewRequest(&pb.ListProcessesRequest{Workspace: dir, SessionIds: []string{sid}}))
		require.NoError(t, err)
		require.Len(t, listed.Msg.Processes, 1)

		out, err := c.workspaces.GetProcessOutput(ctx, connect.NewRequest(&pb.GetProcessOutputRequest{Workspace: dir, Id: tp.Id, AnySession: true}))
		require.NoError(t, err)
		assert.Contains(t, out.Msg.Output, "Status: running")
		assert.Contains(t, out.Msg.Output, "Prompt: Generate release notes")

		killed, err := c.workspaces.KillProcess(ctx, connect.NewRequest(&pb.KillProcessRequest{Workspace: dir, Id: tp.Id, AnySession: true}))
		require.NoError(t, err)
		assert.False(t, killed.Msg.Process.Running)

		after, err := c.workspaces.ListRunningProcesses(ctx, connect.NewRequest(&pb.ListRunningProcessesRequest{}))
		require.NoError(t, err)
		assert.Empty(t, after.Msg.Processes)
	})
}

func TestWorkGroupPanicRecovery(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	var wg workGroup
	var ran atomic.Bool
	wg.Go("panicking-worker", func() {
		panic("boom from background goroutine")
	})
	wg.Go("healthy-worker", func() {
		ran.Store(true)
	})

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("workGroup.Wait deadlocked after goroutine panic")
	}

	assert.True(t, ran.Load())
	logged := buf.String()
	assert.Contains(t, logged, "background goroutine panicked")
	assert.Contains(t, logged, "panicking-worker")
	assert.Contains(t, logged, "boom from background goroutine")
	assert.Contains(t, logged, "stack=")
}

// Implements: PR-02
func TestThreadProcsLifecycleAndOutput(t *testing.T) {
	var procs threadProcs

	// setSession updates session/title/worktree/prNumber and refreshes command.
	assert.False(t, procs.setSession(nil, "s1", "", "", 0))
	assert.False(t, procs.finish(nil, "done", nil))

	tp := procs.start(threadProcSpec{
		workspace: "/ws/b",
		prompt:    "initial prompt",
		kind:      threadKindBackground,
		cancel:    func() {},
	})
	assert.True(t, procs.setSession(tp, "sess-1", "My Title", "feat-x", 7))
	assert.False(t, procs.setSession(tp, "sess-1", "Ignored", "ignored", 9))
	assert.Equal(t, "thread (wt: feat-x): My Title", tp.info().Command)

	// Record every TurnEvent variant plus line ring cap and pending partial text.
	tp.recordEvent(nil)
	tp.recordEvent(&pb.TurnEvent{Kind: &pb.TurnEvent_Text{Text: &pb.Text{Text: "hidden", Thought: true}}})
	tp.recordEvent(&pb.TurnEvent{Kind: &pb.TurnEvent_Text{Text: &pb.Text{Text: "part1 ", Partial: true}}})
	tp.recordEvent(&pb.TurnEvent{Kind: &pb.TurnEvent_Text{Text: &pb.Text{Text: "part2\n", Partial: true}}})
	tp.recordEvent(&pb.TurnEvent{Kind: &pb.TurnEvent_Text{Text: &pb.Text{Text: "full line\n\n"}}})
	tp.recordEvent(&pb.TurnEvent{Kind: &pb.TurnEvent_ToolCall{ToolCall: &pb.ToolCall{Name: "ignored", Partial: true}}})
	tp.recordEvent(&pb.TurnEvent{Kind: &pb.TurnEvent_ToolCall{ToolCall: &pb.ToolCall{Name: "read_file"}}})
	tp.recordEvent(&pb.TurnEvent{Kind: &pb.TurnEvent_Question{Question: &pb.Question{Question: "Continue?"}}})
	tp.recordEvent(&pb.TurnEvent{Kind: &pb.TurnEvent_Notice{Notice: &pb.Notice{Text: "heads up"}}})
	tp.recordEvent(&pb.TurnEvent{Kind: &pb.TurnEvent_FlowStep{FlowStep: &pb.FlowStep{Title: "Deploy", Status: "running"}}})
	tp.recordEvent(&pb.TurnEvent{Kind: &pb.TurnEvent_Text{Text: &pb.Text{Text: "streaming...", Partial: true}}})

	outText, info, err := procs.output("/ws/b", tp.id, []string{"sess-1"}, false)
	require.NoError(t, err)
	assert.True(t, info.Running)
	assert.Contains(t, outText, "part1 part2")
	assert.Contains(t, outText, "full line")
	assert.Contains(t, outText, "[tool] read_file")
	assert.Contains(t, outText, "[question] Continue?")
	assert.Contains(t, outText, "[notice] heads up")
	assert.Contains(t, outText, "[step] Deploy: running")
	assert.Contains(t, outText, "streaming...")

	// Exceed maxThreadOutputLines to exercise ring trimming.
	for i := range maxThreadOutputLines + 5 {
		tp.recordEvent(&pb.TurnEvent{Kind: &pb.TurnEvent_Notice{Notice: &pb.Notice{Text: fmt.Sprintf("line-%d", i)}}})
	}
	tp.recordEvent(&pb.TurnEvent{Kind: &pb.TurnEvent_Finished{Finished: &pb.TurnFinished{Error: &pb.ErrorInfo{Message: "boom"}}}})

	// Sorting across workspaces and IDs.
	tpA := procs.start(threadProcSpec{workspace: "/ws/a", sessionID: "sa", prompt: "alpha", kind: threadKindLive})
	tpA.recordEvent(&pb.TurnEvent{Kind: &pb.TurnEvent_Finished{Finished: &pb.TurnFinished{Output: "final answer"}}})
	tpB2 := procs.start(threadProcSpec{workspace: "/ws/b", sessionID: "sess-2", prompt: "beta", kind: threadKindForeground})

	runningAll := procs.running("")
	require.Len(t, runningAll, 3)
	assert.Equal(t, "/ws/a", runningAll[0].Workspace)
	assert.Equal(t, tp.id, int(runningAll[1].Process.Id))
	assert.Equal(t, tpB2.id, int(runningAll[2].Process.Id))

	// Error paths for output and kill.
	_, _, err = procs.output("/ws/wrong", tp.id, nil, true)
	assert.Error(t, err)
	_, err = procs.kill(context.Background(), "/ws/b", 9999999, nil, true)
	assert.Error(t, err)
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = procs.kill(cctx, "/ws/b", tpB2.id, nil, true)
	assert.ErrorIs(t, err, context.Canceled)

	// Finish with empty status (inferred from err vs nil) and idempotent second call.
	assert.True(t, procs.finish(tp, "", errors.New("failed run")))
	assert.False(t, procs.finish(tp, "done", nil))
	outAfter, infoAfter, err := procs.output("/ws/b", tp.id, nil, true)
	require.NoError(t, err)
	assert.False(t, infoAfter.Running)
	assert.Equal(t, 1, infoAfter.ExitCode)
	assert.Contains(t, outAfter, "Error: failed run")

	assert.True(t, procs.finish(tpA, "", nil))
	assert.Equal(t, 0, tpA.info().ExitCode)
	assert.True(t, procs.finish(tpB2, "stopped", nil))
	assert.Equal(t, -1, tpB2.info().ExitCode)

	// Prune finished beyond maxFinishedThreadProcs.
	var firstID int
	for i := range maxFinishedThreadProcs + 3 {
		x := procs.start(threadProcSpec{workspace: "/ws/prune", sessionID: "sp", prompt: fmt.Sprintf("p-%d", i)})
		if i == 0 {
			firstID = x.id
		}
		assert.True(t, procs.finish(x, "done", nil))
	}
	_, _, err = procs.output("/ws/prune", firstID, nil, true)
	assert.Error(t, err)

	// Helper edge cases.
	assert.Equal(t, 0, parsePRNumber("no pr number here"))
	assert.Equal(t, "", truncateRunes("abc", 0))
	assert.Equal(t, "…", truncateRunes("abc", 1))

	// Non-active session metadata lookup via ListSessions (sessions are persisted
	// once they have at least one message).
	c, s := serve(t, nil, text("ok"))
	dir := t.TempDir()
	s1, err := c.sessions.NewSession(context.Background(), connect.NewRequest(&pb.NewSessionRequest{Workspace: dir}))
	require.NoError(t, err)
	require.NoError(t, streamErr(c.sessions.RunTurn(context.Background(), connect.NewRequest(&pb.RunTurnRequest{
		Workspace: dir, SessionId: s1.Msg.Session.Id, Turn: &pb.Turn{Text: "hello"},
	}))))
	_, err = c.sessions.RenameSession(context.Background(), connect.NewRequest(&pb.RenameSessionRequest{Workspace: dir, Title: "First Session"}))
	require.NoError(t, err)
	_, err = c.sessions.NewSession(context.Background(), connect.NewRequest(&pb.NewSessionRequest{Workspace: dir}))
	require.NoError(t, err)
	w, err := s.workspace(context.Background(), dir)
	require.NoError(t, err)
	rid, title, _, _ := sessionMeta(w, s1.Msg.Session.Id)
	assert.Equal(t, s1.Msg.Session.Id, rid)
	assert.Equal(t, "First Session", title)
	rid2, _, _, _ := sessionMeta(w, "unknown-session-id")
	assert.Equal(t, "unknown-session-id", rid2)
}

// Implements: PR-02
func TestThreadProcsNilInputsAndGuards(t *testing.T) {
	ctx := context.Background()

	t.Run("nil threadProcs receiver", func(t *testing.T) {
		var nilProcs *threadProcs
		assert.Nil(t, nilProcs.start(threadProcSpec{workspace: "/ws"}))
		assert.False(t, nilProcs.setSession(&threadProc{}, "s1", "title", "wt", 1))
		assert.False(t, nilProcs.finish(&threadProc{}, "done", nil))
		assert.Nil(t, nilProcs.running(""))
		assert.Nil(t, nilProcs.listIn("/ws", []string{"s1"}))

		_, err := nilProcs.lookup("/ws", 1, nil, true)
		assert.ErrorIs(t, err, api.ErrUnknownProcess)
		_, _, err = nilProcs.output("/ws", 1, nil, true)
		assert.ErrorIs(t, err, api.ErrUnknownProcess)
		_, err = nilProcs.kill(ctx, "/ws", 1, nil, true)
		assert.ErrorIs(t, err, api.ErrUnknownProcess)
	})

	t.Run("nil threadProc receiver", func(t *testing.T) {
		var nilTP *threadProc
		assert.Equal(t, api.ProcessInfo{}, nilTP.info())
		nilTP.recordEvent(&pb.TurnEvent{Kind: &pb.TurnEvent_Notice{Notice: &pb.Notice{Text: "hi"}}})
		text, info := nilTP.formatOutput()
		assert.Empty(t, text)
		assert.Equal(t, api.ProcessInfo{}, info)
	})

	t.Run("nil Server process methods", func(t *testing.T) {
		var nilSrv *Server
		assert.Nil(t, nilSrv.runningProcesses(""))
		nilSrv.notifyProcWatchers()
		ch, unsub := nilSrv.subscribeProcWatchers()
		assert.NotNil(t, ch)
		unsub()
	})

	t.Run("empty prompt and title shortThreadName", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			kind threadProcKind
			want string
		}{
			{"foreground", threadKindForeground, "thread"},
			{"live", threadKindLive, "thread"},
			{"background", threadKindBackground, "thread (bg)"},
			{"prwatch", threadKindPRWatch, "thread (pr)"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				assert.Equal(t, tc.want, shortThreadName(tc.kind, "", 0, "", ""))
			})
		}
	})

	t.Run("nil workspace in sessionMeta", func(t *testing.T) {
		rid, title, wt, prNum := sessionMeta(nil, " sess-1 ")
		assert.Equal(t, "sess-1", rid)
		assert.Empty(t, title)
		assert.Empty(t, wt)
		assert.Zero(t, prNum)

		rid, title, wt, prNum = sessionMeta(&workspace{}, "sess-2")
		assert.Equal(t, "sess-2", rid)
		assert.Empty(t, title)
		assert.Empty(t, wt)
		assert.Zero(t, prNum)
	})
}
