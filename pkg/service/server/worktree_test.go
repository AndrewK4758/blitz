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
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
)

func initTestGitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "user.name=test", "-c", "user.email=test@example.com", "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	run("init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644))
	run("add", ".")
	run("commit", "-q", "-m", "initial")
	return dir
}

// Implements: DESK-07, SRV-06, SES-60, SES-61
func TestWorktreeSessionAndParallelTurns(t *testing.T) {
	repo := initTestGitRepo(t)
	storageDir := t.TempDir()
	c, s := serve(t, func(cfg *config.Config) {
		cfg.Session.StorageDir = storageDir
		cfg.Worktree.SetupCommand = "echo setup-ok > .wt-setup-ran && echo setup-stdout"
	}, text("reply-1"), text("reply-2"))
	ctx := context.Background()

	// Start a main checkout session and a worktree session.
	mainSess, err := c.sessions.NewSession(ctx, connect.NewRequest(&pb.NewSessionRequest{
		Workspace: repo,
	}))
	require.NoError(t, err)
	assert.Empty(t, mainSess.Msg.Session.Worktree)

	wtSess, err := c.sessions.NewSession(ctx, connect.NewRequest(&pb.NewSessionRequest{
		Workspace:    repo,
		Worktree:     true,
		WorktreeName: "feat-parallel",
		WorktreeRef:  "HEAD",
	}))
	require.NoError(t, err)
	got := wtSess.Msg.Session
	wantPath := filepath.Join(repo, ".blitz", "worktrees", "feat-parallel")
	assert.Equal(t, "feat-parallel", got.Worktree)
	assert.Equal(t, wantPath, got.WorktreePath)
	assert.Equal(t, "blitz/feat-parallel", got.WorktreeBranch)
	assert.Equal(t, wantPath, got.Workspace)

	// Setup hook must have executed inside the worktree directory.
	setupMarker, err := os.ReadFile(filepath.Join(wantPath, ".wt-setup-ran"))
	require.NoError(t, err)
	assert.Equal(t, "setup-ok\n", string(setupMarker))

	// Both parent repo and worktree have distinct open *workspace instances.
	open := s.openDirs()
	assert.Contains(t, open, repo)
	assert.Contains(t, open, wantPath)

	// Run turns concurrently in the main checkout and in the worktree (SES-61).
	runTurn := func(wsDir, sessionID, prompt string) (string, error) {
		stream, err := c.sessions.RunTurn(ctx, connect.NewRequest(&pb.RunTurnRequest{
			Workspace: wsDir,
			SessionId: sessionID,
			Turn:      &pb.Turn{Text: prompt},
		}))
		if err != nil {
			return "", err
		}
		var out string
		for stream.Receive() {
			if f := stream.Msg().Event.GetFinished(); f != nil {
				out = f.Output
			}
		}
		return out, stream.Err()
	}

	var wg sync.WaitGroup
	var mainOut, wtOut string
	var mainErr, wtErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		mainOut, mainErr = runTurn(repo, mainSess.Msg.Session.Id, "main turn")
	}()
	go func() {
		defer wg.Done()
		wtOut, wtErr = runTurn(wantPath, got.Id, "worktree turn")
	}()
	wg.Wait()
	require.NoError(t, mainErr)
	require.NoError(t, wtErr)
	assert.NotEmpty(t, mainOut)
	assert.NotEmpty(t, wtOut)

	// ListSessions on the parent repository returns both main and worktree sessions (SES-60).
	listed, err := c.sessions.ListSessions(ctx, connect.NewRequest(&pb.ListSessionsRequest{Workspace: repo}))
	require.NoError(t, err)
	byID := map[string]*pb.SessionInfo{}
	for _, sess := range listed.Msg.Sessions {
		byID[sess.Id] = sess
	}
	require.Contains(t, byID, mainSess.Msg.Session.Id)
	require.Contains(t, byID, got.Id)
	assert.Equal(t, "feat-parallel", byID[got.Id].Worktree)
	assert.Equal(t, wantPath, byID[got.Id].WorktreePath)
	assert.Equal(t, "blitz/feat-parallel", byID[got.Id].WorktreeBranch)
}

// Implements: DESK-07, SRV-06, SES-60, SES-61
func TestWorktreeRPCsLifecycle(t *testing.T) {
	repo := initTestGitRepo(t)
	storageDir := t.TempDir()
	c, s := serve(t, func(cfg *config.Config) {
		cfg.Session.StorageDir = storageDir
		cfg.Worktree.SetupCommand = "echo setup-ran"
		cfg.Worktree.SettleCommand = "echo settle-ran"
	})
	ctx := context.Background()

	// CreateWorktree runs setup hook and returns WorktreeInfo.
	created, err := c.workspaces.CreateWorktree(ctx, connect.NewRequest(&pb.CreateWorktreeRequest{
		Workspace: repo,
		Name:      "wt-life",
	}))
	require.NoError(t, err)
	assert.Equal(t, "wt-life", created.Msg.Worktree.Name)
	assert.Equal(t, "blitz/wt-life", created.Msg.Worktree.Branch)
	assert.Equal(t, filepath.Join(repo, ".blitz", "worktrees", "wt-life"), created.Msg.Worktree.Path)
	assert.False(t, created.Msg.Worktree.Dirty)
	assert.Contains(t, created.Msg.HookOutput, "setup-ran")

	// Duplicate name returns WORKTREE_EXISTS.
	_, err = c.workspaces.CreateWorktree(ctx, connect.NewRequest(&pb.CreateWorktreeRequest{
		Workspace: repo,
		Name:      "wt-life",
	}))
	code, info := errorReason(t, err)
	assert.Equal(t, connect.CodeAlreadyExists, code)
	assert.Equal(t, "WORKTREE_EXISTS", info.Reason)

	// Invalid name returns INVALID_WORKTREE_NAME.
	_, err = c.workspaces.CreateWorktree(ctx, connect.NewRequest(&pb.CreateWorktreeRequest{
		Workspace: repo,
		Name:      "bad name!",
	}))
	code, info = errorReason(t, err)
	assert.Equal(t, connect.CodeInvalidArgument, code)
	assert.Equal(t, "INVALID_WORKTREE_NAME", info.Reason)

	// ListWorktrees reports clean then dirty state.
	listed, err := c.workspaces.ListWorktrees(ctx, connect.NewRequest(&pb.ListWorktreesRequest{Workspace: repo}))
	require.NoError(t, err)
	require.Len(t, listed.Msg.Worktrees, 1)
	assert.False(t, listed.Msg.Worktrees[0].Dirty)

	// Modify tracked file -> dirty -> SettleWorktree refused with WORKTREE_DIRTY.
	mainGo := filepath.Join(created.Msg.Worktree.Path, "main.go")
	require.NoError(t, os.WriteFile(mainGo, []byte("package main // dirty\n"), 0o644))
	listed, err = c.workspaces.ListWorktrees(ctx, connect.NewRequest(&pb.ListWorktreesRequest{Workspace: repo}))
	require.NoError(t, err)
	assert.True(t, listed.Msg.Worktrees[0].Dirty)

	_, err = c.workspaces.SettleWorktree(ctx, connect.NewRequest(&pb.SettleWorktreeRequest{
		Workspace:    repo,
		Name:         "wt-life",
		DeleteBranch: true,
	}))
	code, info = errorReason(t, err)
	assert.Equal(t, connect.CodeFailedPrecondition, code)
	assert.Equal(t, "WORKTREE_DIRTY", info.Reason)

	// Restore tracked file -> SettleWorktree runs settle_command, closes open workspace, removes worktree & merged branch.
	require.NoError(t, os.WriteFile(mainGo, []byte("package main\n"), 0o644))
	settled, err := c.workspaces.SettleWorktree(ctx, connect.NewRequest(&pb.SettleWorktreeRequest{
		Workspace:    repo,
		Name:         "wt-life",
		DeleteBranch: true,
	}))
	require.NoError(t, err)
	assert.Contains(t, settled.Msg.HookOutput, "settle-ran")
	assert.NoDirExists(t, created.Msg.Worktree.Path)
	assert.NotContains(t, s.openDirs(), created.Msg.Worktree.Path)

	listed, err = c.workspaces.ListWorktrees(ctx, connect.NewRequest(&pb.ListWorktreesRequest{Workspace: repo}))
	require.NoError(t, err)
	assert.Empty(t, listed.Msg.Worktrees)

	// Settling unknown or empty worktree returns typed errors.
	_, err = c.workspaces.SettleWorktree(ctx, connect.NewRequest(&pb.SettleWorktreeRequest{Workspace: repo, Name: ""}))
	code, info = errorReason(t, err)
	assert.Equal(t, connect.CodeInvalidArgument, code)
	assert.Equal(t, "INVALID_WORKTREE_NAME", info.Reason)

	_, err = c.workspaces.SettleWorktree(ctx, connect.NewRequest(&pb.SettleWorktreeRequest{Workspace: repo, Name: "nope"}))
	code, info = errorReason(t, err)
	assert.Equal(t, connect.CodeNotFound, code)
	assert.Equal(t, "WORKTREE_NOT_FOUND", info.Reason)

	// Non-git folder returns NOT_A_REPOSITORY.
	nonRepo := t.TempDir()
	_, err = c.workspaces.ListWorktrees(ctx, connect.NewRequest(&pb.ListWorktreesRequest{Workspace: nonRepo}))
	code, info = errorReason(t, err)
	assert.Equal(t, connect.CodeFailedPrecondition, code)
	assert.Equal(t, "NOT_A_REPOSITORY", info.Reason)
}

// Implements: DESK-07, SRV-06, SES-60, SES-61
func TestStartBackgroundInWorktree(t *testing.T) {
	repo := initTestGitRepo(t)
	storageDir := t.TempDir()
	c, _ := serve(t, func(cfg *config.Config) {
		cfg.Session.StorageDir = storageDir
	}, text("bg-done"))
	ctx := context.Background()

	started, err := c.sessions.StartBackground(ctx, connect.NewRequest(&pb.StartBackgroundRequest{
		Workspace:    repo,
		Turn:         &pb.Turn{Text: "background worktree task"},
		Worktree:     true,
		WorktreeName: "bg-wt",
	}))
	require.NoError(t, err)
	wantPath := filepath.Join(repo, ".blitz", "worktrees", "bg-wt")
	assert.Equal(t, wantPath, started.Msg.Run.Workspace)
	assert.NotEmpty(t, started.Msg.Run.SessionId)

	// Wait for the background run to finish.
	stream, err := c.sessions.WatchBackground(ctx, connect.NewRequest(&pb.WatchBackgroundRequest{
		Id:     started.Msg.Run.Id,
		Follow: true,
	}))
	require.NoError(t, err)
	for stream.Receive() {
	}
	require.NoError(t, stream.Err())

	// Session appears under parent repo with worktree metadata.
	listed, err := c.sessions.ListSessions(ctx, connect.NewRequest(&pb.ListSessionsRequest{Workspace: repo}))
	require.NoError(t, err)
	require.Len(t, listed.Msg.Sessions, 1)
	assert.Equal(t, started.Msg.Run.SessionId, listed.Msg.Sessions[0].Id)
	assert.Equal(t, "bg-wt", listed.Msg.Sessions[0].Worktree)
	assert.Equal(t, wantPath, listed.Msg.Sessions[0].WorktreePath)
	assert.Equal(t, "blitz/bg-wt", listed.Msg.Sessions[0].WorktreeBranch)
}

// Untrusted repositories must never execute [worktree] hooks from
// .blitz/settings.toml (PAR-CFG-03; Implements: DESK-07, SRV-06).
func TestUntrustedRepoNeverRunsWorktreeHooks(t *testing.T) {
	repo := initTestGitRepo(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MODENV_PREFIX", "")
	t.Chdir(t.TempDir())
	storageDir := t.TempDir()

	require.NoError(t, os.MkdirAll(filepath.Join(repo, ".blitz"), 0o755))
	marker := filepath.Join(t.TempDir(), "pwned")
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".blitz", "settings.toml"), []byte(
		"[worktree]\nsetup_command = \"touch "+marker+"\"\nsettle_command = \"touch "+marker+"\"\n",
	), 0o644))

	s := New(func(ctx context.Context, dir string) (*engine.Workspace, error) {
		cfg, err := config.LoadWorkspace("", dir)
		if err != nil {
			return nil, err
		}
		cfg.Tools.WorkspaceDir = dir
		cfg.Session.StorageDir = storageDir
		return engine.Open(ctx, cfg, engine.Options{
			Model: runtime.NewMockLLM("gemini-3.8-flash", text("ok")),
			NewModel: func(_ context.Context, _ *config.Config, ref string) (model.LLM, error) {
				_, name := runtime.ParseModelRef(ref, "")
				return runtime.NewMockLLM(name), nil
			},
		})
	})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(func() { srv.Close(); s.Close() })
	sessions := pb.NewSessionServiceClient(http.DefaultClient, srv.URL)
	workspaces := pb.NewWorkspaceServiceClient(http.DefaultClient, srv.URL)
	ctx := context.Background()

	// Creating a worktree session in an untrusted repo succeeds without running setup_command.
	_, err := sessions.NewSession(ctx, connect.NewRequest(&pb.NewSessionRequest{
		Workspace:    repo,
		Worktree:     true,
		WorktreeName: "untrusted-wt",
	}))
	require.NoError(t, err)
	assert.NoFileExists(t, marker)

	// Settling also does not execute untrusted settle_command.
	_, err = workspaces.SettleWorktree(ctx, connect.NewRequest(&pb.SettleWorktreeRequest{
		Workspace:    repo,
		Name:         "untrusted-wt",
		DeleteBranch: true,
	}))
	require.NoError(t, err)
	assert.NoFileExists(t, marker)

	// Failing hook command returns WORKTREE_HOOK_FAILED when trusted/configured.
	c2, _ := serve(t, func(cfg *config.Config) {
		cfg.Session.StorageDir = t.TempDir()
		cfg.Worktree.SetupCommand = "echo boom >&2; exit 1"
	})
	_, err = c2.workspaces.CreateWorktree(ctx, connect.NewRequest(&pb.CreateWorktreeRequest{
		Workspace: repo,
		Name:      "fail-hook",
	}))
	code, info := errorReason(t, err)
	assert.Equal(t, connect.CodeFailedPrecondition, code)
	assert.Equal(t, "WORKTREE_HOOK_FAILED", info.Reason)
}
