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
	"errors"
	"fmt"
	"strings"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/engine"
	"github.com/retail-cortex/blitz/pkg/secretscan"
	"github.com/retail-cortex/blitz/pkg/worktree"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func (h workspaceService) GetGitStatus(ctx context.Context, r req[pb.GetGitStatusRequest]) (*connect.Response[pb.GetGitStatusResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	st, err := w.GitStatus(ctx)
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(gitStatusMsg(st))
}

func (h workspaceService) InitGitRepo(ctx context.Context, r req[pb.InitGitRepoRequest]) (*connect.Response[pb.InitGitRepoResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	st, err := w.GitInit(ctx)
	switch {
	case errors.Is(err, engine.ErrNoGit):
		return nil, apiError(connect.CodeFailedPrecondition, "NO_GIT", err)
	case err != nil:
		return nil, apiError(connect.CodeFailedPrecondition, "GIT_FAILED", err)
	}
	return ok(&pb.InitGitRepoResponse{Status: gitStatusMsg(st)})
}

func (h workspaceService) InstallSecretHook(ctx context.Context, r req[pb.InstallSecretHookRequest]) (*connect.Response[pb.InstallSecretHookResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	res, err := w.InstallSecretHook(ctx)
	switch {
	case errors.Is(err, secretscan.ErrNotARepository):
		return nil, apiError(connect.CodeFailedPrecondition, "NOT_A_REPOSITORY", err)
	case err != nil:
		return nil, err
	}
	return ok(&pb.InstallSecretHookResponse{Status: res.Status, Path: res.Path, Detail: res.Detail})
}

func (h workspaceService) DraftCommit(ctx context.Context, r req[pb.DraftCommitRequest]) (*connect.Response[pb.DraftCommitResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	d, err := w.DraftCommit(ctx, msg.StageAll)
	if err != nil {
		return nil, commitError(err)
	}
	out := &pb.DraftCommitResponse{Message: d.Message, Problem: d.Problem}
	for _, f := range d.Files {
		out.Files = append(out.Files, &pb.StagedFile{Status: f.Status, Path: f.Path})
	}
	return ok(out)
}

func (h workspaceService) Commit(ctx context.Context, r req[pb.CommitRequest]) (*connect.Response[pb.CommitResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	hash, subject, err := w.Commit(ctx, msg.Message)
	if err != nil {
		return nil, commitError(err)
	}
	return ok(&pb.CommitResponse{Hash: hash, Subject: subject})
}

// commitError gives DraftCommit's and Commit's errors their codes.
func commitError(err error) error {
	switch {
	case errors.Is(err, engine.ErrNotARepository):
		return apiError(connect.CodeFailedPrecondition, "NOT_A_REPOSITORY", err)
	case errors.Is(err, engine.ErrNothingStaged):
		return apiError(connect.CodeFailedPrecondition, "NOTHING_STAGED", err)
	case errors.Is(err, engine.ErrEmptyMessage):
		return apiError(connect.CodeInvalidArgument, "EMPTY_MESSAGE", err)
	default:
		return apiError(connect.CodeFailedPrecondition, "GIT_FAILED", err)
	}
}

func gitStatusMsg(st api.GitStatus) *pb.GetGitStatusResponse {
	out := &pb.GetGitStatusResponse{
		Git: st.Git, Repo: st.Repo, Branch: st.Branch, Changed: int32(st.Changed),
		Remote: st.Remote, Upstream: st.Upstream, Ahead: int32(st.Ahead), Behind: int32(st.Behind),
		Conflicts: st.Conflicts, Merging: st.Merging,
	}
	switch st.Operation {
	case api.GitMerging:
		out.Operation = pb.GitOperation_GIT_OPERATION_MERGE
	case api.GitRebasing:
		out.Operation = pb.GitOperation_GIT_OPERATION_REBASE
	}
	return out
}

func (h workspaceService) FetchRemote(ctx context.Context, r req[pb.FetchRemoteRequest]) (*connect.Response[pb.FetchRemoteResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	st, err := w.Fetch(ctx)
	if err != nil {
		return nil, remoteError(err)
	}
	return ok(&pb.FetchRemoteResponse{Status: gitStatusMsg(st)})
}

// pullOutcomes are the engine's pull outcomes as the API's.
var pullOutcomes = map[engine.PullOutcome]pb.PullOutcome{
	engine.PullUpToDate:    pb.PullOutcome_PULL_OUTCOME_UP_TO_DATE,
	engine.PullFastForward: pb.PullOutcome_PULL_OUTCOME_FAST_FORWARD,
	engine.PullMerged:      pb.PullOutcome_PULL_OUTCOME_MERGED,
	engine.PullRebased:     pb.PullOutcome_PULL_OUTCOME_REBASED,
	engine.PullConflicts:   pb.PullOutcome_PULL_OUTCOME_CONFLICTS,
}

func (h workspaceService) Pull(ctx context.Context, r req[pb.PullRequest]) (*connect.Response[pb.PullResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	res, err := w.Pull(ctx)
	if err != nil {
		return nil, remoteError(err)
	}
	return ok(&pb.PullResponse{Outcome: pullOutcomes[res.Outcome], Commits: int32(res.Commits), Status: gitStatusMsg(res.Status)})
}

func (h workspaceService) Push(ctx context.Context, r req[pb.PushRequest]) (*connect.Response[pb.PushResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	target, st, err := w.Push(ctx)
	if err != nil {
		return nil, remoteError(err)
	}
	return ok(&pb.PushResponse{Target: target, Status: gitStatusMsg(st)})
}

// conflictChoices are the API's conflict choices as the engine's.
var conflictChoices = map[pb.ConflictChoice]engine.ConflictChoice{
	pb.ConflictChoice_CONFLICT_CHOICE_MINE:     engine.KeepMine,
	pb.ConflictChoice_CONFLICT_CHOICE_THEIRS:   engine.TakeTheirs,
	pb.ConflictChoice_CONFLICT_CHOICE_RESOLVED: engine.MarkResolved,
}

func (h workspaceService) ResolveConflict(ctx context.Context, r req[pb.ResolveConflictRequest]) (*connect.Response[pb.ResolveConflictResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	choice, known := conflictChoices[msg.Choice]
	if !known {
		return nil, apiError(connect.CodeInvalidArgument, "INVALID_CHOICE", errors.New("choice is required"))
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	st, err := w.ResolveConflict(ctx, msg.Path, choice)
	if err != nil {
		return nil, remoteError(err)
	}
	return ok(&pb.ResolveConflictResponse{Status: gitStatusMsg(st)})
}

func (h workspaceService) CompleteMerge(ctx context.Context, r req[pb.CompleteMergeRequest]) (*connect.Response[pb.CompleteMergeResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	st, err := w.CompleteMerge(ctx)
	if err != nil {
		return nil, remoteError(err)
	}
	return ok(&pb.CompleteMergeResponse{Status: gitStatusMsg(st)})
}

func (h workspaceService) AbortMerge(ctx context.Context, r req[pb.AbortMergeRequest]) (*connect.Response[pb.AbortMergeResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	st, err := w.AbortMerge(ctx)
	if err != nil {
		return nil, remoteError(err)
	}
	return ok(&pb.AbortMergeResponse{Status: gitStatusMsg(st)})
}

func (h workspaceService) ListBranches(ctx context.Context, r req[pb.ListBranchesRequest]) (*connect.Response[pb.ListBranchesResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	bs, err := w.Branches(ctx)
	if err != nil {
		return nil, remoteError(err)
	}
	out := &pb.ListBranchesResponse{}
	for _, b := range bs {
		bmsg := &pb.Branch{Name: b.Name, Remote: b.Remote, Current: b.Current, Upstream: b.Upstream, Subject: b.Subject}
		if !b.Time.IsZero() {
			bmsg.Time = timestamppb.New(b.Time)
		}
		out.Branches = append(out.Branches, bmsg)
	}
	return ok(out)
}

func (h workspaceService) SwitchBranch(ctx context.Context, r req[pb.SwitchBranchRequest]) (*connect.Response[pb.SwitchBranchResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	st, err := w.SwitchBranch(ctx, msg.Branch)
	if err != nil {
		return nil, remoteError(err)
	}
	return ok(&pb.SwitchBranchResponse{Status: gitStatusMsg(st)})
}

func (h workspaceService) CreateBranch(ctx context.Context, r req[pb.CreateBranchRequest]) (*connect.Response[pb.CreateBranchResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	st, err := w.CreateBranch(ctx, msg.Branch)
	if err != nil {
		return nil, remoteError(err)
	}
	return ok(&pb.CreateBranchResponse{Status: gitStatusMsg(st)})
}

func (h workspaceService) MergeBranch(ctx context.Context, r req[pb.MergeBranchRequest]) (*connect.Response[pb.MergeBranchResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	res, err := w.MergeBranch(ctx, msg.Branch)
	if err != nil {
		return nil, remoteError(err)
	}
	return ok(&pb.MergeBranchResponse{Outcome: pullOutcomes[res.Outcome], Commits: int32(res.Commits), Status: gitStatusMsg(res.Status)})
}

// remoteError gives the remote and branch actions' errors their codes.
func remoteError(err error) error {
	var rc *engine.RepoConfigError
	switch {
	case errors.As(err, &rc):
		return apiError(connect.CodeFailedPrecondition, "REPO_CONFIG_COMMAND", err, "key", rc.Key)
	case errors.Is(err, engine.ErrNotARepository):
		return apiError(connect.CodeFailedPrecondition, "NOT_A_REPOSITORY", err)
	case errors.Is(err, engine.ErrNoRemote):
		return apiError(connect.CodeFailedPrecondition, "NO_REMOTE", err)
	case errors.Is(err, engine.ErrNoUpstream):
		return apiError(connect.CodeFailedPrecondition, "NO_UPSTREAM", err)
	case errors.Is(err, engine.ErrInProgress):
		return apiError(connect.CodeFailedPrecondition, "GIT_BUSY", err)
	case errors.Is(err, engine.ErrPushRejected):
		return apiError(connect.CodeFailedPrecondition, "PUSH_REJECTED", err)
	case errors.Is(err, engine.ErrRemoteAuth):
		return apiError(connect.CodeUnauthenticated, "REMOTE_AUTH", err)
	case errors.Is(err, engine.ErrNoOperation):
		return apiError(connect.CodeFailedPrecondition, "NO_MERGE", err)
	case errors.Is(err, engine.ErrConflictsRemain):
		return apiError(connect.CodeFailedPrecondition, "CONFLICTS_REMAIN", err)
	case errors.Is(err, engine.ErrMarkersRemain):
		return apiError(connect.CodeFailedPrecondition, "MARKERS_REMAIN", err)
	case errors.Is(err, engine.ErrNotConflicted):
		return apiError(connect.CodeFailedPrecondition, "NOT_CONFLICTED", err)
	case errors.Is(err, engine.ErrBadPath):
		return apiError(connect.CodeInvalidArgument, "BAD_PATH", err)
	case errors.Is(err, engine.ErrNoBranch):
		return apiError(connect.CodeNotFound, "NO_BRANCH", err)
	case errors.Is(err, engine.ErrBranchExists):
		return apiError(connect.CodeAlreadyExists, "BRANCH_EXISTS", err)
	case errors.Is(err, engine.ErrBadBranchName):
		return apiError(connect.CodeInvalidArgument, "BAD_BRANCH_NAME", err)
	case errors.Is(err, engine.ErrLocalChanges):
		return apiError(connect.CodeFailedPrecondition, "LOCAL_CHANGES", err)
	case errors.Is(err, engine.ErrMergeSelf):
		return apiError(connect.CodeInvalidArgument, "MERGE_SELF", err)
	default:
		return apiError(connect.CodeFailedPrecondition, "GIT_FAILED", err)
	}
}

// Implements: DESK-07, SRV-06, SES-60, SES-61
func (h workspaceService) ListWorktrees(ctx context.Context, r req[pb.ListWorktreesRequest]) (*connect.Response[pb.ListWorktreesResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	list, err := worktree.List(w.Dir())
	if err != nil {
		return nil, worktreeError(err)
	}
	out := &pb.ListWorktreesResponse{Worktrees: make([]*pb.WorktreeInfo, 0, len(list))}
	for _, wt := range list {
		out.Worktrees = append(out.Worktrees, worktreeMsg(wt))
	}
	return ok(out)
}

// Implements: DESK-07, SRV-06, SES-60, SES-61
func (h workspaceService) CreateWorktree(ctx context.Context, r req[pb.CreateWorktreeRequest]) (*connect.Response[pb.CreateWorktreeResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	wt, _, hookOut, err := h.s.createAndOpenWorktree(ctx, w, msg.Name, msg.Ref)
	if err != nil {
		return nil, err
	}
	return ok(&pb.CreateWorktreeResponse{Worktree: worktreeMsg(wt), HookOutput: hookOut})
}

// Implements: DESK-07, SRV-06, SES-60, SES-61
func (h workspaceService) SettleWorktree(ctx context.Context, r req[pb.SettleWorktreeRequest]) (*connect.Response[pb.SettleWorktreeResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(msg.Name)
	if name == "" {
		return nil, apiError(connect.CodeInvalidArgument, "INVALID_WORKTREE_NAME", errors.New("worktree name is required"))
	}
	list, err := worktree.List(w.Dir())
	if err != nil {
		return nil, worktreeError(err)
	}
	var target *worktree.Worktree
	for i := range list {
		if list[i].Name == name {
			target = &list[i]
			break
		}
	}
	if target == nil {
		return nil, worktreeError(fmt.Errorf("%w %q", worktree.ErrNotFound, name))
	}
	wtW, open := h.s.lookupOpenWorkspace(target.Path)
	if open && wtW.Busy() {
		return nil, apiError(connect.CodeFailedPrecondition, "TURN_RUNNING", errTurnRunning, "workspace", target.Path)
	}
	if open && wtW.Terminals() != nil && wtW.Terminals().Running() > 0 {
		return nil, apiError(connect.CodeFailedPrecondition, "TERMINALS_RUNNING", errTerminalsRunning, "workspace", target.Path)
	}
	if !target.Missing && worktree.Dirty(*target) {
		return nil, worktreeError(fmt.Errorf("worktree %q: %w", target.Name, worktree.ErrDirty))
	}
	var hookOut string
	if !target.Missing {
		settleCmd := strings.TrimSpace(w.Config().Worktree.SettleCommand)
		if open && settleCmd == "" {
			settleCmd = strings.TrimSpace(wtW.Config().Worktree.SettleCommand)
		}
		if settleCmd != "" {
			runner := w
			if open {
				runner = wtW
			}
			hookOut, err = runner.RunSandboxedCommand(ctx, target.Path, settleCmd)
			if err != nil {
				return nil, apiError(connect.CodeFailedPrecondition, "WORKTREE_HOOK_FAILED", fmt.Errorf("worktree settle_command: %w", err))
			}
		}
	}
	if open {
		if err := h.s.closeWorkspace(target.Path); err != nil {
			return nil, err
		}
	}
	if err := worktree.Settle(w.Dir(), target.Name, msg.DeleteBranch); err != nil {
		return nil, worktreeError(err)
	}
	// Mark sessions belonging to the settled worktree as settled (Implements: DESK-10, SES-63).
	if sessions, lerr := w.ListSessions(false); lerr == nil {
		settled := "settled"
		for _, sess := range sessions {
			if sess.Worktree == target.Name || (target.Path != "" && sess.WorktreePath == target.Path) {
				_, _ = w.UpdateSessionLifecycle(sess.ID, nil, &settled, nil)
			}
		}
	}
	return ok(&pb.SettleWorktreeResponse{HookOutput: hookOut})
}

// createAndOpenWorktree creates a git worktree under parent's repository root,
// opens its own isolated *workspace handle in s.workspaces, and runs any
// trusted [worktree] setup_command strictly inside its OS sandbox
// (Implements: DESK-07, SRV-06, SES-60, SES-61).
func (s *Server) createAndOpenWorktree(ctx context.Context, parent *workspace, name, ref string) (worktree.Worktree, *workspace, string, error) {
	wt, err := worktree.Create(parent.Dir(), name, ref)
	if err != nil {
		return worktree.Worktree{}, nil, "", worktreeError(err)
	}
	wtW, err := s.workspace(ctx, wt.Path)
	if err != nil {
		_, _ = worktree.Remove(parent.Dir(), wt.Name, true)
		return worktree.Worktree{}, nil, "", err
	}
	setupCmd := strings.TrimSpace(wtW.Config().Worktree.SetupCommand)
	if setupCmd == "" {
		setupCmd = strings.TrimSpace(parent.Config().Worktree.SetupCommand)
	}
	var hookOut string
	if setupCmd != "" {
		hookOut, err = wtW.RunSandboxedCommand(ctx, wt.Path, setupCmd)
		if err != nil {
			return wt, wtW, hookOut, apiError(connect.CodeFailedPrecondition, "WORKTREE_HOOK_FAILED", fmt.Errorf("worktree setup_command: %w", err))
		}
	}
	return wt, wtW, hookOut, nil
}

func worktreeMsg(wt worktree.Worktree) *pb.WorktreeInfo {
	info := &pb.WorktreeInfo{
		Name:    wt.Name,
		Path:    wt.Path,
		Branch:  wt.Branch,
		Missing: wt.Missing,
	}
	if !wt.Missing {
		info.Dirty = worktree.Dirty(wt)
	}
	return info
}

func worktreeError(err error) error {
	switch {
	case errors.Is(err, worktree.ErrNotRepo):
		return apiError(connect.CodeFailedPrecondition, "NOT_A_REPOSITORY", err)
	case errors.Is(err, worktree.ErrExists):
		return apiError(connect.CodeAlreadyExists, "WORKTREE_EXISTS", err)
	case errors.Is(err, worktree.ErrInvalidName):
		return apiError(connect.CodeInvalidArgument, "INVALID_WORKTREE_NAME", err)
	case errors.Is(err, worktree.ErrNotFound):
		return apiError(connect.CodeNotFound, "WORKTREE_NOT_FOUND", err)
	case errors.Is(err, worktree.ErrDirty):
		return apiError(connect.CodeFailedPrecondition, "WORKTREE_DIRTY", err)
	default:
		return apiError(connect.CodeFailedPrecondition, "GIT_FAILED", err)
	}
}

// Implements: DESK-09, SRV-07, DSK-122
func (h workspaceService) GetPullRequest(ctx context.Context, r req[pb.GetPullRequestRequest]) (*connect.Response[pb.GetPullRequestResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	st, err := w.GetPullRequest(ctx, int(msg.Number), msg.BaseRef)
	if err != nil {
		return nil, prError(err)
	}
	return ok(&pb.GetPullRequestResponse{
		PullRequest:  pullRequestInfoMsg(st.PullRequest),
		Branch:       st.Branch,
		BaseBranch:   st.BaseBranch,
		CommitsAhead: int32(st.CommitsAhead),
		Available:    st.Available,
		Problem:      st.Problem,
	})
}

// Implements: DESK-09, SES-64, DSK-121
func (h workspaceService) CreatePullRequest(ctx context.Context, r req[pb.CreatePullRequestRequest]) (*connect.Response[pb.CreatePullRequestResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	res, err := w.CreatePullRequest(ctx, engine.CreatePullRequestOptions{
		Title:      msg.Title,
		Body:       msg.Body,
		BaseBranch: msg.BaseBranch,
		Draft:      msg.Draft,
		DraftOnly:  msg.DraftOnly,
	})
	if err != nil {
		return nil, prError(err)
	}
	if res.PullRequest != nil && res.PullRequest.Number > 0 {
		// Best-effort associate created PR with the target or active session (SES-64).
		if id, _, watch, err := w.SessionPullRequest(msg.SessionId); err == nil {
			_, _, _ = w.SetSessionPullRequest(id, res.PullRequest.Number, watch)
		}
	}
	return ok(&pb.CreatePullRequestResponse{
		PullRequest: pullRequestInfoMsg(res.PullRequest),
		Title:       res.Title,
		Body:        res.Body,
		BaseBranch:  res.BaseBranch,
		Problem:     res.Problem,
	})
}

// Implements: DESK-09, DSK-122
func (h workspaceService) ListPullRequests(ctx context.Context, r req[pb.ListPullRequestsRequest]) (*connect.Response[pb.ListPullRequestsResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	items, err := w.ListPullRequests(ctx, msg.Query, int(msg.Limit), msg.IncludeIssues)
	if err != nil {
		return nil, prError(err)
	}
	out := &pb.ListPullRequestsResponse{Items: make([]*pb.PullRequestItem, 0, len(items))}
	for _, it := range items {
		out.Items = append(out.Items, &pb.PullRequestItem{
			Number:      int32(it.Number),
			Title:       it.Title,
			Kind:        it.Kind,
			State:       it.State,
			Url:         it.URL,
			Author:      it.Author,
			Body:        it.Body,
			HeadBranch:  it.HeadBranch,
			BaseBranch:  it.BaseBranch,
			DiffSummary: it.DiffSummary,
			Draft:       it.Draft,
		})
	}
	return ok(out)
}

// Implements: DESK-09, SRV-07, SES-64, SES-65, DSK-123
func (h workspaceService) SetWatchPullRequest(ctx context.Context, r req[pb.SetWatchPullRequestRequest]) (*connect.Response[pb.SetWatchPullRequestResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	sessionID, existingNum, _, err := w.SessionPullRequest(msg.SessionId)
	if err != nil {
		return nil, toAPI(err)
	}
	prNum := int(msg.PrNumber)
	if prNum <= 0 {
		prNum = existingNum
	}
	if msg.Watch && prNum <= 0 {
		st, err := h.s.fetchPR(ctx, w, 0)
		if err != nil {
			return nil, prError(err)
		}
		if st.PullRequest == nil || st.PullRequest.Number <= 0 {
			return nil, apiError(connect.CodeFailedPrecondition, "PR_NOT_FOUND", engine.ErrPRNotFound)
		}
		prNum = st.PullRequest.Number
	}
	sessionID, effNum, err := w.SetSessionPullRequest(sessionID, prNum, msg.Watch)
	if err != nil {
		return nil, toAPI(err)
	}
	h.s.setWatchPR(w, sessionID, effNum, msg.Watch)
	return ok(&pb.SetWatchPullRequestResponse{
		SessionId: sessionID,
		PrNumber:  int32(effNum),
		Watch:     msg.Watch,
	})
}

func pullRequestInfoMsg(pr *engine.PullRequestInfo) *pb.PullRequestInfo {
	if pr == nil {
		return nil
	}
	msg := &pb.PullRequestInfo{
		Number:         int32(pr.Number),
		Title:          pr.Title,
		Body:           pr.Body,
		Url:            pr.URL,
		State:          pr.State,
		Draft:          pr.Draft,
		HeadBranch:     pr.HeadBranch,
		BaseBranch:     pr.BaseBranch,
		Author:         pr.Author,
		ReviewDecision: pr.ReviewDecision,
		Mergeable:      pr.Mergeable,
		DiffSummary:    pr.DiffSummary,
		Updated:        timestamp(pr.Updated),
	}
	for _, c := range pr.Checks {
		msg.Checks = append(msg.Checks, &pb.PullRequestCheck{
			Name:       c.Name,
			Status:     c.Status,
			Conclusion: c.Conclusion,
			DetailsUrl: c.DetailsURL,
			Summary:    c.Summary,
		})
	}
	for _, c := range pr.Comments {
		msg.Comments = append(msg.Comments, &pb.PullRequestComment{
			Id:       c.ID,
			Author:   c.Author,
			Body:     c.Body,
			Path:     c.Path,
			Line:     int32(c.Line),
			Url:      c.URL,
			Created:  timestamp(c.Created),
			Resolved: c.Resolved,
		})
	}
	return msg
}

func prError(err error) error {
	switch {
	case errors.Is(err, engine.ErrNotARepository):
		return apiError(connect.CodeFailedPrecondition, "NOT_A_REPOSITORY", err)
	case errors.Is(err, engine.ErrNoRemote):
		return apiError(connect.CodeFailedPrecondition, "NO_REMOTE", err)
	case errors.Is(err, engine.ErrEmptyPRTitle):
		return apiError(connect.CodeInvalidArgument, "EMPTY_PR_TITLE", err)
	case errors.Is(err, engine.ErrBadBranchName):
		return apiError(connect.CodeInvalidArgument, "BAD_BRANCH_NAME", err)
	case errors.Is(err, engine.ErrPRUnavailable):
		return apiError(connect.CodeFailedPrecondition, "PR_UNAVAILABLE", err)
	case errors.Is(err, engine.ErrPRNotFound):
		return apiError(connect.CodeNotFound, "PR_NOT_FOUND", err)
	default:
		return apiError(connect.CodeFailedPrecondition, "GIT_FAILED", err)
	}
}
