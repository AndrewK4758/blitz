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

// Implements: DESK-09, SRV-07, SES-64, SES-65, DSK-121, DSK-122, DSK-123

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/engine"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func initTestRepoForPR(t *testing.T, dir string) {
	t.Helper()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, string(out))
	}
	run("init", "-q")
	run("config", "user.email", "t@t")
	run("config", "user.name", "t")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644))
	run("add", "README.md")
	run("commit", "-q", "-m", "initial commit")
	run("branch", "-M", "main")
	run("checkout", "-b", "feat/pr-ui")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\n"), 0o644))
	run("add", "app.go")
	run("commit", "-q", "-m", "feat: add app package")
}

func TestPullRequestRPCs(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	c, _ := serve(t, nil, text("Add app package\n\nAdds the initial app package."))
	ctx := context.Background()

	// Non-repository returns NOT_A_REPOSITORY.
	_, err := c.workspaces.GetPullRequest(ctx, connect.NewRequest(&pb.GetPullRequestRequest{Workspace: t.TempDir()}))
	code, info := errorReason(t, err)
	assert.Equal(t, connect.CodeFailedPrecondition, code)
	assert.Equal(t, "NOT_A_REPOSITORY", info.Reason)

	dir := t.TempDir()
	initTestRepoForPR(t, dir)

	// GetPullRequest reports branch, base, and commits ahead even without a remote.
	got, err := c.workspaces.GetPullRequest(ctx, connect.NewRequest(&pb.GetPullRequestRequest{Workspace: dir}))
	require.NoError(t, err)
	assert.Equal(t, "feat/pr-ui", got.Msg.Branch)
	assert.Equal(t, "main", got.Msg.BaseBranch)
	assert.Equal(t, int32(1), got.Msg.CommitsAhead)
	assert.Nil(t, got.Msg.PullRequest)
	assert.False(t, got.Msg.Available)

	// CreatePullRequest with draft_only=true drafts a title and body without calling GitHub.
	draft, err := c.workspaces.CreatePullRequest(ctx, connect.NewRequest(&pb.CreatePullRequestRequest{
		Workspace: dir,
		DraftOnly: true,
	}))
	require.NoError(t, err)
	assert.Equal(t, "main", draft.Msg.BaseBranch)
	assert.NotEmpty(t, draft.Msg.Title)
	assert.Nil(t, draft.Msg.PullRequest)

	// ListPullRequests without a remote returns NO_REMOTE.
	_, err = c.workspaces.ListPullRequests(ctx, connect.NewRequest(&pb.ListPullRequestsRequest{Workspace: dir, IncludeIssues: true}))
	code, info = errorReason(t, err)
	assert.Equal(t, connect.CodeFailedPrecondition, code)
	assert.Equal(t, "NO_REMOTE", info.Reason)
}

func TestPRWatchPollerTriggersLiveTurnAndDeduplicates(t *testing.T) {
	prevInterval := prWatchInterval
	prWatchInterval = 25 * time.Millisecond
	t.Cleanup(func() { prWatchInterval = prevInterval })

	c, s := serve(t, nil, text("Investigated CI failure and fixed it."), text("Resolved merge conflict and review comment."))
	ctx := context.Background()
	dir := t.TempDir()

	opened, err := c.sessions.NewSession(ctx, connect.NewRequest(&pb.NewSessionRequest{Workspace: dir}))
	require.NoError(t, err)
	sid := opened.Msg.Session.Id

	var mu sync.Mutex
	curPR := &engine.PullRequestInfo{
		Number:     42,
		Title:      "Fix cart rounding",
		URL:        "https://github.com/acme/shop/pull/42",
		State:      "OPEN",
		HeadBranch: "feat/rounding",
		BaseBranch: "main",
		Mergeable:  "MERGEABLE",
		Checks: []engine.PullRequestCheck{
			{Name: "unit-tests", Status: "completed", Conclusion: "failure", DetailsURL: "https://ci/1", Summary: "TestRounding failed: expected 100 got 99"},
		},
	}
	pollCount := 0
	s.prFetch = func(_ context.Context, _ *workspace, prNumber int) (engine.PullRequestStatus, error) {
		mu.Lock()
		defer mu.Unlock()
		pollCount++
		cp := *curPR
		cp.Checks = append([]engine.PullRequestCheck(nil), curPR.Checks...)
		cp.Comments = append([]engine.PullRequestComment(nil), curPR.Comments...)
		return engine.PullRequestStatus{PullRequest: &cp, Available: true}, nil
	}

	// Enable Watch PR on the session.
	res, err := c.workspaces.SetWatchPullRequest(ctx, connect.NewRequest(&pb.SetWatchPullRequestRequest{
		Workspace: dir,
		SessionId: sid,
		PrNumber:  42,
		Watch:     true,
	}))
	require.NoError(t, err)
	assert.Equal(t, sid, res.Msg.SessionId)
	assert.Equal(t, int32(42), res.Msg.PrNumber)
	assert.True(t, res.Msg.Watch)

	// Session metadata records pr_number and watch_pr (SES-64).
	active, err := c.sessions.GetActiveSession(ctx, connect.NewRequest(&pb.GetActiveSessionRequest{Workspace: dir}))
	require.NoError(t, err)
	assert.Equal(t, int32(42), active.Msg.Session.PrNumber)
	assert.True(t, active.Msg.Session.WatchPr)

	// Wait for the poller to detect the CI failure and run a liveTurn in the session.
	require.Eventually(t, func() bool {
		a, err := c.sessions.GetActiveSession(ctx, connect.NewRequest(&pb.GetActiveSessionRequest{Workspace: dir}))
		return err == nil && len(a.Msg.Session.Messages) >= 2
	}, 5*time.Second, 20*time.Millisecond)

	active, err = c.sessions.GetActiveSession(ctx, connect.NewRequest(&pb.GetActiveSessionRequest{Workspace: dir}))
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(active.Msg.Session.Messages), 2)
	assert.Contains(t, active.Msg.Session.Messages[0].Text, "Failing CI Checks")
	assert.Contains(t, active.Msg.Session.Messages[0].Text, "TestRounding failed")
	assert.Equal(t, "Investigated CI failure and fixed it.", active.Msg.Session.Messages[1].Text)

	// Wait several more poll ticks with unchanged failure — must NOT re-trigger duplicate turns.
	time.Sleep(100 * time.Millisecond)
	active, err = c.sessions.GetActiveSession(ctx, connect.NewRequest(&pb.GetActiveSessionRequest{Workspace: dir}))
	require.NoError(t, err)
	assert.Len(t, active.Msg.Session.Messages, 2, "duplicate CI failure must not trigger another turn")

	// Now introduce a merge conflict and a new review comment -> triggers a second liveTurn.
	mu.Lock()
	curPR.Mergeable = "CONFLICTING"
	curPR.Comments = []engine.PullRequestComment{
		{ID: "rc-1", Author: "reviewer", Path: "discount.go", Line: 42, Body: "Please handle zero quantity."},
	}
	mu.Unlock()

	require.Eventually(t, func() bool {
		a, err := c.sessions.GetActiveSession(ctx, connect.NewRequest(&pb.GetActiveSessionRequest{Workspace: dir}))
		return err == nil && len(a.Msg.Session.Messages) >= 4
	}, 5*time.Second, 20*time.Millisecond)

	active, err = c.sessions.GetActiveSession(ctx, connect.NewRequest(&pb.GetActiveSessionRequest{Workspace: dir}))
	require.NoError(t, err)
	assert.Contains(t, active.Msg.Session.Messages[2].Text, "Merge Conflicts")
	assert.Contains(t, active.Msg.Session.Messages[2].Text, "New Review Comments")
	assert.Contains(t, active.Msg.Session.Messages[2].Text, "discount.go:42")
	assert.Contains(t, active.Msg.Session.Messages[2].Text, "Please handle zero quantity.")

	// Marking the PR MERGED automatically disables watch_pr.
	mu.Lock()
	curPR.State = "MERGED"
	mu.Unlock()
	require.Eventually(t, func() bool {
		a, err := c.sessions.GetActiveSession(ctx, connect.NewRequest(&pb.GetActiveSessionRequest{Workspace: dir}))
		return err == nil && !a.Msg.Session.WatchPr
	}, 5*time.Second, 20*time.Millisecond)
}

func TestPRWatchDisableAndErrors(t *testing.T) {
	c, s := serve(t, nil)
	ctx := context.Background()
	dir := t.TempDir()

	// Without an active session, SetWatchPullRequest returns NO_ACTIVE_SESSION.
	_, err := c.workspaces.SetWatchPullRequest(ctx, connect.NewRequest(&pb.SetWatchPullRequestRequest{
		Workspace: dir,
		PrNumber:  10,
		Watch:     true,
	}))
	code, info := errorReason(t, err)
	assert.Equal(t, connect.CodeFailedPrecondition, code)
	assert.Equal(t, "NO_ACTIVE_SESSION", info.Reason)

	// With an active session and no PR found, returns PR_NOT_FOUND.
	opened, err := c.sessions.NewSession(ctx, connect.NewRequest(&pb.NewSessionRequest{Workspace: dir}))
	require.NoError(t, err)
	s.prFetch = func(_ context.Context, _ *workspace, _ int) (engine.PullRequestStatus, error) {
		return engine.PullRequestStatus{Available: true}, nil
	}
	_, err = c.workspaces.SetWatchPullRequest(ctx, connect.NewRequest(&pb.SetWatchPullRequestRequest{
		Workspace: dir,
		SessionId: opened.Msg.Session.Id,
		Watch:     true,
	}))
	code, info = errorReason(t, err)
	assert.Equal(t, connect.CodeFailedPrecondition, code)
	assert.Equal(t, "PR_NOT_FOUND", info.Reason)

	// Enabling and then explicitly disabling clears the watch entry cleanly.
	_, err = c.workspaces.SetWatchPullRequest(ctx, connect.NewRequest(&pb.SetWatchPullRequestRequest{
		Workspace: dir,
		SessionId: opened.Msg.Session.Id,
		PrNumber:  55,
		Watch:     true,
	}))
	require.NoError(t, err)
	off, err := c.workspaces.SetWatchPullRequest(ctx, connect.NewRequest(&pb.SetWatchPullRequestRequest{
		Workspace: dir,
		SessionId: opened.Msg.Session.Id,
		Watch:     false,
	}))
	require.NoError(t, err)
	assert.Equal(t, int32(55), off.Msg.PrNumber)
	assert.False(t, off.Msg.Watch)
}

func TestPRWatchDiffAndFormatEdgeCases(t *testing.T) {
	entry := &prWatchEntry{
		workspace:    "/tmp/ws",
		sessionID:    "s1",
		prNumber:     7,
		seenFailures: map[string]string{},
		seenComments: map[string]struct{}{},
	}

	// Table-driven check conclusions and comment edge cases.
	for _, tc := range []struct {
		name         string
		conclusion   string
		wantFailing  bool
		wantContains string
	}{
		{"timed_out", "timed_out", true, "timed_out"},
		{"action_required", "action_required", true, "action_required"},
		{"startup_failure", "startup_failure", true, "startup_failure"},
		{"success", "success", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := &engine.PullRequestInfo{
				Number:     7,
				Title:      "Test PR",
				HeadBranch: "feat/x",
				BaseBranch: "main",
				Mergeable:  "CONFLICTING",
				Checks: []engine.PullRequestCheck{
					{Name: "chk-" + tc.name, Conclusion: tc.conclusion, Summary: "detail"},
				},
			}
			failures, conflict, _ := entry.diff(pr)
			if tc.wantFailing {
				require.Len(t, failures, 1)
				assert.True(t, conflict)
				prompt := formatPRWatchPrompt(pr, failures, conflict, nil)
				assert.Contains(t, prompt, tc.wantContains)
			} else {
				assert.Empty(t, failures)
			}
		})
	}

	// Passing check clears previous failure; MERGEABLE clears wasConflicting.
	entry.seenFailures["build"] = "failure|err"
	entry.wasConflicting = true
	pr := &engine.PullRequestInfo{
		Number:    7,
		Title:     "Test PR",
		Mergeable: "MERGEABLE",
		Checks:    []engine.PullRequestCheck{{Name: "build", Conclusion: "success"}},
		Comments: []engine.PullRequestComment{
			{ID: "c-resolved", Resolved: true, Body: "old"},
			{ID: "c-empty", Body: "   "},
			{Path: "main.go", Body: "needs nil check"}, // empty ID, empty Author, Line == 0
		},
	}
	failures, conflict, comments := entry.diff(pr)
	assert.Empty(t, failures)
	assert.False(t, conflict)
	assert.Empty(t, entry.seenFailures["build"])
	assert.False(t, entry.wasConflicting)
	require.Len(t, comments, 1)

	prompt := formatPRWatchPrompt(pr, nil, false, comments)
	assert.Contains(t, prompt, "**reviewer** (`main.go`): needs nil check")

	entry.markHandled(pr, nil, false, comments)
	_, _, comments2 := entry.diff(pr)
	assert.Empty(t, comments2, "comment without ID should be deduplicated by fallback key")
}

func TestPRWatchPollErrorsClosedAndConcurrentCleanup(t *testing.T) {
	prevInterval := prWatchInterval
	prWatchInterval = 20 * time.Millisecond
	t.Cleanup(func() { prWatchInterval = prevInterval })

	c, s := serve(t, nil)
	ctx := context.Background()
	dir1 := t.TempDir()
	dir2 := t.TempDir()

	opened1, err := c.sessions.NewSession(ctx, connect.NewRequest(&pb.NewSessionRequest{Workspace: dir1}))
	require.NoError(t, err)
	opened2, err := c.sessions.NewSession(ctx, connect.NewRequest(&pb.NewSessionRequest{Workspace: dir2}))
	require.NoError(t, err)

	// 1. pollPR with cancelled context returns immediately.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	s.pollPR(cctx, &prWatchEntry{workspace: dir1, sessionID: opened1.Msg.Session.Id, prNumber: 1, cancel: func() {}})

	// 2. pollPR with unopened/invalid workspace logs warning and returns.
	s.pollPR(ctx, &prWatchEntry{workspace: "relative/invalid", sessionID: "s1", prNumber: 1, cancel: func() {}})

	// 3. pollPR when fetchPR returns error logs warning and returns.
	s.prFetch = func(_ context.Context, _ *workspace, _ int) (engine.PullRequestStatus, error) {
		return engine.PullRequestStatus{}, errors.New("gh unavailable")
	}
	w1, ok := s.lookupOpenWorkspace(dir1)
	require.True(t, ok)
	entry1 := &prWatchEntry{
		workspace:    dir1,
		sessionID:    opened1.Msg.Session.Id,
		prNumber:     11,
		cancel:       func() {},
		seenFailures: map[string]string{},
		seenComments: map[string]struct{}{},
	}
	s.pollPR(ctx, entry1)

	// 4. pollPR when PullRequest is nil returns cleanly.
	s.prFetch = func(_ context.Context, _ *workspace, _ int) (engine.PullRequestStatus, error) {
		return engine.PullRequestStatus{Available: true}, nil
	}
	s.pollPR(ctx, entry1)

	// 5. pollPR when PR is CLOSED auto-stops watch.
	_, _, err = w1.SetSessionPullRequest(opened1.Msg.Session.Id, 11, true)
	require.NoError(t, err)
	s.prFetch = func(_ context.Context, _ *workspace, _ int) (engine.PullRequestStatus, error) {
		return engine.PullRequestStatus{
			Available:   true,
			PullRequest: &engine.PullRequestInfo{Number: 11, State: "CLOSED"},
		}, nil
	}
	s.pollPR(ctx, entry1)
	active, err := c.sessions.GetActiveSession(ctx, connect.NewRequest(&pb.GetActiveSessionRequest{Workspace: dir1}))
	require.NoError(t, err)
	assert.False(t, active.Msg.Session.WatchPr)

	// 6. Multiple concurrent watchers are cleaned up by stopPRWatch.
	w2, ok := s.lookupOpenWorkspace(dir2)
	require.True(t, ok)
	s.setWatchPR(w1, opened1.Msg.Session.Id, 12, true)
	s.setWatchPR(w2, opened2.Msg.Session.Id, 13, true)
	s.stopPRWatch()
	s.prWatch.mu.Lock()
	assert.Empty(t, s.prWatch.entries)
	s.prWatch.mu.Unlock()

	// 7. setWatchPR after server Close is a no-op.
	require.NoError(t, s.Close())
	s.setWatchPR(w1, opened1.Msg.Session.Id, 14, true)
	s.prWatch.mu.Lock()
	assert.Empty(t, s.prWatch.entries)
	s.prWatch.mu.Unlock()
}
