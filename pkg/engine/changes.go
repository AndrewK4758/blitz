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

package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"

	"github.com/retail-cortex/blitz/pkg/engine/audit"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/retail-cortex/blitz/pkg/secretscan"
)

// Checkpoints of the agent's file changes, and the approvals it was given.

// ListCheckpoints returns the turns that changed files, newest first.
func (w *Workspace) ListCheckpoints() []api.Checkpoint {
	var out []api.Checkpoint
	for _, c := range w.tools.Checkpoints().List() {
		out = append(out, api.Checkpoint{ID: c.ID, Label: c.Label, Time: c.Time, Files: c.Files})
	}
	return out
}

// Undo restores the files session's latest turn with changes modified
// ("": the active session's), counting its sub-agents' and tasks', and
// audits it. Other sessions' turns are left alone, even when the session
// has nothing to undo. A partial restore returns both what was restored
// and why the rest wasn't.
func (w *Workspace) Undo(session string, force bool) (api.UndoResult, error) {
	if session == "" {
		if active := w.storage.Active(); active != nil {
			session = active.ID
		}
	}
	if session == "" {
		return api.UndoResult{}, errNothingToUndoHere
	}
	res, err := w.tools.Checkpoints().Undo(session, force)
	if errors.Is(err, tools.ErrNothingToUndo) {
		return api.UndoResult{}, errNothingToUndoHere // the API's, which the service maps
	}
	out := api.UndoResult{Label: res.Turn.Label, Restored: res.Restored}
	if len(res.Restored) > 0 {
		w.tools.Hooks().Audit().Log(audit.Entry{Kind: audit.KindUndo, Session: res.Turn.Session, Detail: strings.Join(res.Restored, ", ")})
	}
	return out, err
}

// errNothingToUndoHere is /undo's answer when the chat it ran from changed
// nothing it can still restore, whatever other chats changed.
var errNothingToUndoHere = fmt.Errorf("%w in this chat", api.ErrNothingToUndo)

// UndoWorkerRun restores the files worker run runID changed, as they were
// before it (BL-WK-02), with /undo's conflict rules.
func (w *Workspace) UndoWorkerRun(runID string, force bool) (api.UndoResult, error) {
	res, err := w.tools.Checkpoints().UndoRun(runID, force)
	if errors.Is(err, tools.ErrNothingToUndo) {
		return api.UndoResult{}, fmt.Errorf("%w: run %s changed no files that can still be restored", api.ErrNothingToUndo, runID)
	}
	out := api.UndoResult{Label: res.Turn.Label, Restored: res.Restored}
	if len(res.Restored) > 0 {
		w.tools.Hooks().Audit().Log(audit.Entry{Kind: audit.KindUndo, Detail: "worker run " + runID + ": " + strings.Join(res.Restored, ", ")})
	}
	return out, err
}

// SessionDiff is a unified diff of every file the agent changed in the
// active session, against its state before the first change ("" when
// none). Checkpoints persist, so this spans the session's earlier runs.
func (w *Workspace) SessionDiff() string {
	active := w.storage.Active()
	if active == nil {
		return ""
	}
	return w.tools.Checkpoints().SessionDiff(active.ID)
}

// GitDiff is every change in the workspace since the last commit (stat
// and patch): staged and not, and the files git doesn't track yet as new
// files (at most maxUntrackedDiffs of them). Before the first commit, it's
// everything staged and not. color keeps git's terminal colours. On
// failure the output holds git's message.
//
// The agent can write the repository's .git/config, and git diff would run
// commands named there (fsmonitor, external diff, textconv and filter
// drivers) outside the sandbox. They are all switched off.
func (w *Workspace) GitDiff(ctx context.Context, color bool) (string, error) {
	ui := "never"
	if color {
		ui = "always"
	}
	git := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", gitArgs(ctx, w.Dir(), false, append([]string{"-c", "color.ui=" + ui}, args...)...)...)
		cmd.Dir = w.Dir()
		cmd.Env = gitEnv()
		return cmd.CombinedOutput()
	}
	// Against the last commit; before the first, against an empty tree.
	since := "HEAD"
	if _, err := git("rev-parse", "--verify", "--quiet", "HEAD"); err != nil {
		empty, err := git("hash-object", "-t", "tree", os.DevNull)
		if err != nil {
			return string(empty), err
		}
		since = strings.TrimSpace(string(empty))
	}
	out, err := git("diff", "--no-ext-diff", "--no-textconv", "--stat", "--patch", since)
	if err != nil {
		return string(out), err
	}
	untracked, lerr := git("ls-files", "--others", "--exclude-standard", "-z")
	if lerr != nil {
		return string(out), nil
	}
	paths := strings.Split(strings.TrimRight(string(untracked), "\x00"), "\x00")
	for i, p := range paths {
		if p == "" {
			continue
		}
		if i == maxUntrackedDiffs {
			out = append(out, fmt.Sprintf("\n(%d more new files not shown)\n", len(paths)-i)...)
			break
		}
		// --no-index exits 1 when the files differ, as a new file does.
		d, _ := git("diff", "--no-ext-diff", "--no-textconv", "--no-index", "--", os.DevNull, p)
		out = append(out, d...)
	}
	return string(out), nil
}

// maxUntrackedDiffs is how many new files GitDiff shows.
var maxUntrackedDiffs = 50

// BranchDiff returns the unified diff (stat and patch) of commits on HEAD
// relative to baseRef (`<base>...HEAD`), along with the resolved base ref
// (Implements: DESK-03, DSK-118). When baseRef is empty, it auto-detects
// origin/HEAD, main, master, origin/main, or origin/master.
func (w *Workspace) BranchDiff(ctx context.Context, baseRef string) (string, string, error) {
	git := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", gitArgs(ctx, w.Dir(), false, append([]string{"-c", "color.ui=never"}, args...)...)...)
		cmd.Dir = w.Dir()
		cmd.Env = gitEnv()
		return cmd.CombinedOutput()
	}
	if out, err := git("rev-parse", "--is-inside-work-tree"); err != nil || strings.TrimSpace(string(out)) != "true" {
		return string(out), "", fmt.Errorf("%w", ErrNotARepository)
	}
	resolved, err := resolveBranchBase(git, baseRef)
	if err != nil {
		return "", "", err
	}
	if _, err := git("rev-parse", "--verify", "--quiet", "HEAD"); err != nil {
		return "", resolved, nil
	}
	out, err := git("diff", "--no-ext-diff", "--no-textconv", "--stat", "--patch", resolved+"...HEAD")
	if err != nil {
		return string(out), resolved, err
	}
	return string(out), resolved, nil
}

// resolveBranchBase validates an explicit base ref or auto-detects the default
// base branch (origin/HEAD, main, master, origin/main, origin/master).
func resolveBranchBase(git func(args ...string) ([]byte, error), baseRef string) (string, error) {
	validCommit := func(ref string) bool {
		if ref == "" || strings.HasPrefix(ref, "-") {
			return false
		}
		_, err := git("rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
		return err == nil
	}
	baseRef = strings.TrimSpace(baseRef)
	if baseRef != "" {
		if strings.HasPrefix(baseRef, "-") {
			return "", fmt.Errorf("invalid base ref %q", baseRef)
		}
		if !validCommit(baseRef) {
			return "", fmt.Errorf("base ref %q not found", baseRef)
		}
		return baseRef, nil
	}
	if out, err := git("symbolic-ref", "--short", "--quiet", "refs/remotes/origin/HEAD"); err == nil {
		if cand := strings.TrimSpace(string(out)); validCommit(cand) {
			return cand, nil
		}
	}
	for _, cand := range []string{"main", "master", "origin/main", "origin/master"} {
		if validCommit(cand) {
			return cand, nil
		}
	}
	return "", errors.New("could not detect base branch (origin/HEAD, main, or master)")
}

// GitStatus reads the workspace's branch and changed files, its remote
// and upstream with the ahead and behind counts, and a merge or rebase in
// progress with its conflicts.
func (w *Workspace) GitStatus(ctx context.Context) (api.GitStatus, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return api.GitStatus{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	filters := noFilters(ctx, w.Dir()) // once for the status's calls
	git := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", append(append([]string{"-c", "core.fsmonitor=false"}, filters...), args...)...)
		cmd.Dir = w.Dir()
		cmd.Env = gitEnv()
		return cmd.Output()
	}
	st := api.GitStatus{Git: true}
	if out, err := git("rev-parse", "--is-inside-work-tree"); err != nil || strings.TrimSpace(string(out)) != "true" {
		return st, nil // not a repository
	}
	st.Repo = true
	// The branch, also before its first commit; else detached.
	if out, err := git("symbolic-ref", "--short", "-q", "HEAD"); err == nil {
		st.Branch = strings.TrimSpace(string(out))
	} else if sha, err := git("rev-parse", "--short", "HEAD"); err == nil {
		st.Branch = strings.TrimSpace(string(sha))
	}
	status, err := git("status", "--porcelain=v1", "-z", "--untracked-files=normal")
	if err != nil {
		return st, err
	}
	for _, rec := range strings.Split(string(status), "\x00") {
		if len(rec) >= 3 && rec[2] == ' ' {
			st.Changed++
		}
	}
	w.remoteState(git, &st)
	return st, nil
}

// ErrNoGit is GitInit's error without git on PATH.
var ErrNoGit = errors.New("git isn't installed: it isn't on the Blitz service's PATH")

// GitInit makes the workspace a git repository (git init), unless it's in
// one already, and returns its git status.
func (w *Workspace) GitInit(ctx context.Context) (api.GitStatus, error) {
	st, err := w.GitStatus(ctx)
	switch {
	case err != nil:
		return st, err
	case !st.Git:
		return st, ErrNoGit
	case st.Repo:
		return st, nil
	}
	cmd := exec.CommandContext(ctx, "git", "init", "-q")
	cmd.Dir = w.Dir()
	if out, err := cmd.CombinedOutput(); err != nil {
		return st, fmt.Errorf("git init: %w: %s", err, strings.TrimSpace(string(out)))
	}
	// A new repository gets the hook that stops secrets being committed
	// (spec_051_secret_hooks SH-02); it isn't worth failing the init over.
	if r, err := w.InstallSecretHook(ctx); err != nil {
		slog.Warn("adding the secrets hook to a new repository", "workspace", w.Dir(), "error", err)
	} else {
		slog.Info("secrets hook", "workspace", w.Dir(), "status", r.Status, "detail", r.Detail)
	}
	return w.GitStatus(ctx)
}

// InstallSecretHook adds the pre-commit hook that stops commits adding API
// keys and other secrets to the workspace's repository
// (spec_051_secret_hooks): .githooks/pre-commit, versioned, and
// core.hooksPath. A repository with other hooks is left alone.
func (w *Workspace) InstallSecretHook(ctx context.Context) (secretscan.Result, error) {
	return secretscan.Install(ctx, w.Dir())
}

// noFilters returns git options that blank every filter driver configured
// for the repository in dir. Reading config runs nothing.
func noFilters(ctx context.Context, dir string) []string {
	cmd := exec.CommandContext(ctx, "git", "config", "-z", "--name-only", "--get-regexp", `^filter\..*\.(clean|smudge|process|required)$`)
	cmd.Dir = dir
	out, _ := cmd.Output() // none configured: exit status 1
	var args []string
	for _, key := range strings.Split(string(out), "\x00") {
		switch {
		case key == "":
		case strings.HasSuffix(key, ".required"):
			args = append(args, "-c", key+"=false")
		default:
			args = append(args, "-c", key+"=")
		}
	}
	return args
}

func parseApproval(key string) api.Approval {
	a := api.Approval{Key: key}
	kind, rest, ok := strings.Cut(key, ":")
	if !ok {
		return api.Approval{Key: key, Subject: key}
	}
	a.Kind, a.Subject = kind, rest
	switch kind {
	case "cmd":
		if dir, cmd, ok := strings.Cut(rest, "\x00"); ok {
			a.Dir, a.Subject = dir, cmd
		}
	case "uc-run":
		a.Subject = strings.ReplaceAll(rest, "\x00", " ")
	}
	return a
}

// ListApprovals returns this session's approvals, then saved ones.
func (w *Workspace) ListApprovals() []api.Approval {
	hooks := w.tools.Hooks()
	var out []api.Approval
	for _, k := range hooks.SessionRules() {
		out = append(out, parseApproval(k))
	}
	for _, r := range hooks.Store().Rules() {
		a := parseApproval(r.Key)
		a.Always, a.Added = true, r.Added
		out = append(out, a)
	}
	return out
}

// RevokeApprovals removes approvals by key, for this session and from the
// saved ones, and returns how many keys it was given. Saved ones that
// couldn't be removed from the file are an ErrApprovalsStillSaved naming
// them: they're gone for now but come back at the next start.
func (w *Workspace) RevokeApprovals(keys ...string) (int, error) {
	hooks := w.tools.Hooks()
	store := hooks.Store()
	var kept []string
	var cause error
	for _, k := range keys {
		hooks.RevokeSession(k)
		if store != nil {
			if _, err := store.Remove(k); err != nil {
				kept = append(kept, parseApproval(k).Subject)
				cause = err
			}
		}
	}
	if kept != nil {
		return len(keys), fmt.Errorf("%s: %w (%v)", strings.Join(kept, ", "), api.ErrApprovalsStillSaved, cause)
	}
	return len(keys), nil
}

// ClearApprovals revokes every approval and returns how many there were,
// with RevokeApprovals' error.
func (w *Workspace) ClearApprovals() (int, error) {
	var keys []string
	for _, a := range w.ListApprovals() {
		keys = append(keys, a.Key)
	}
	return w.RevokeApprovals(keys...)
}
