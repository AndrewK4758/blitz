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

// Implements: DESK-09, SRV-07, SES-64, SES-65, DSK-121, DSK-122, DSK-123

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/retail-cortex/blitz/pkg/textutil"
)

var (
	// ErrPRUnavailable reports that neither an authenticated gh CLI nor a
	// GitHub token in Blitz's keychain/secret store is available.
	ErrPRUnavailable = errors.New("GitHub is unavailable: sign in with `gh auth login` or store GITHUB_TOKEN in Blitz Secrets")
	// ErrEmptyPRTitle reports CreatePullRequest without a title.
	ErrEmptyPRTitle = errors.New("a pull request needs a title")
	// ErrPRNotFound reports that no pull request matched the branch or number.
	ErrPRNotFound = errors.New("no pull request found")
)

// PullRequestCheck is a CI check run or commit status on a pull request.
type PullRequestCheck struct {
	Name       string
	Status     string
	Conclusion string
	DetailsURL string
	Summary    string
}

// PullRequestComment is an issue or inline review comment on a pull request.
type PullRequestComment struct {
	ID       string
	Author   string
	Body     string
	Path     string
	Line     int
	URL      string
	Created  time.Time
	Resolved bool
}

// PullRequestInfo describes a GitHub pull request's full state, checks, and comments.
type PullRequestInfo struct {
	Number         int
	Title          string
	Body           string
	URL            string
	State          string
	Draft          bool
	HeadBranch     string
	BaseBranch     string
	Author         string
	ReviewDecision string
	Mergeable      string
	DiffSummary    string
	Checks         []PullRequestCheck
	Comments       []PullRequestComment
	Updated        time.Time
}

// PullRequestStatus combines repository branch state with the active PR if any.
type PullRequestStatus struct {
	PullRequest  *PullRequestInfo
	Branch       string
	BaseBranch   string
	CommitsAhead int
	Available    bool
	Problem      string
}

// PullRequestItem is a compact open PR or issue entry for # composer autocomplete.
type PullRequestItem struct {
	Number      int
	Title       string
	Kind        string // "pull_request" or "issue"
	State       string
	URL         string
	Author      string
	Body        string
	HeadBranch  string
	BaseBranch  string
	DiffSummary string
	Draft       bool
}

// CreatePullRequestOptions configures CreatePullRequest.
type CreatePullRequestOptions struct {
	Title      string
	Body       string
	BaseBranch string
	Draft      bool
	DraftOnly  bool
}

// CreatePullRequestResult is returned by CreatePullRequest.
type CreatePullRequestResult struct {
	PullRequest *PullRequestInfo
	Title       string
	Body        string
	BaseBranch  string
	Problem     string
}

// githubRemote identifies a GitHub repository parsed from a git remote URL.
type githubRemote struct {
	Host    string
	Owner   string
	Repo    string
	APIBase string
}

// maxPRDiffChars caps the branch diff sent to the drafting model.
const maxPRDiffChars = 24_000

const prDraftInstruction = `You write a GitHub pull request title and Markdown description from a branch's commits and diff.
Reply in this exact format (no surrounding Markdown code fences):
First line: a concise PR title (at most 72 characters, imperative mood, no leading # or quotes).
Blank line.
Remaining lines: a clear Markdown summary with a short overview and "- " bullet points of the key changes and testing.
Describe only what the commits and diff show. Never repeat secrets, keys, or credentials.`

// GetPullRequest returns the pull request for number (or the current branch
// when number <= 0), along with commits ahead of baseRef and GitHub availability
// (Implements: DESK-09, SRV-07, DSK-122).
func (w *Workspace) GetPullRequest(ctx context.Context, number int, baseRef string) (PullRequestStatus, error) {
	if !w.inRepository(ctx) {
		return PullRequestStatus{}, ErrNotARepository
	}
	branch, base, ahead := w.branchAheadSummary(ctx, baseRef)
	status := PullRequestStatus{Branch: branch, BaseBranch: base, CommitsAhead: ahead}
	remote, err := w.githubRemote(ctx)
	if err != nil {
		status.Problem = err.Error()
		return status, nil
	}

	var pr *PullRequestInfo
	if w.ghAuthenticated(ctx, remote.Host) {
		status.Available = true
		pr, err = w.ghGetPullRequest(ctx, remote, number)
	} else if token := w.githubToken(); token != "" {
		status.Available = true
		pr, err = w.restGetPullRequest(ctx, remote, token, branch, number)
	} else {
		status.Problem = ErrPRUnavailable.Error()
		return status, nil
	}
	if err != nil {
		if !errors.Is(err, ErrPRNotFound) {
			status.Problem = err.Error()
		}
		return status, nil
	}
	status.PullRequest = pr
	return status, nil
}

// CreatePullRequest drafts (when DraftOnly is true) or creates a GitHub pull
// request from the current branch (Implements: DESK-09, DSK-121).
func (w *Workspace) CreatePullRequest(ctx context.Context, opts CreatePullRequestOptions) (CreatePullRequestResult, error) {
	if !w.inRepository(ctx) {
		return CreatePullRequestResult{}, ErrNotARepository
	}
	branch, base, _ := w.branchAheadSummary(ctx, opts.BaseBranch)
	targetBase := strings.TrimSpace(opts.BaseBranch)
	if targetBase == "" {
		targetBase = stripRemotePrefix(base)
	}
	if targetBase != "" {
		if err := validatePRRef(targetBase); err != nil {
			return CreatePullRequestResult{BaseBranch: targetBase}, err
		}
	}
	if opts.DraftOnly {
		title, body, problem := w.draftPullRequest(ctx, base, branch)
		return CreatePullRequestResult{Title: title, Body: body, BaseBranch: targetBase, Problem: problem}, nil
	}

	title, body, problem, err := w.resolvePRContent(ctx, base, branch, opts)
	if err != nil {
		return CreatePullRequestResult{BaseBranch: targetBase, Problem: problem}, err
	}
	if branch == "" {
		return CreatePullRequestResult{BaseBranch: targetBase}, errors.New("HEAD is detached: switch to a branch first")
	}
	res := CreatePullRequestResult{Title: title, Body: body, BaseBranch: targetBase}
	if err := validatePRRef(branch); err != nil {
		return res, err
	}
	remote, err := w.githubRemote(ctx)
	if err != nil {
		return res, err
	}
	pr, err := w.createPullRequestRemote(ctx, remote, branch, title, body, targetBase, opts.Draft)
	if err != nil {
		return res, err
	}
	return CreatePullRequestResult{PullRequest: pr, Title: pr.Title, Body: pr.Body, BaseBranch: pr.BaseBranch, Problem: problem}, nil
}

func (w *Workspace) resolvePRContent(ctx context.Context, base, branch string, opts CreatePullRequestOptions) (title, body, problem string, err error) {
	title = strings.TrimSpace(opts.Title)
	body = strings.TrimSpace(opts.Body)
	if title == "" {
		draftTitle, draftBody, draftProb := w.draftPullRequest(ctx, base, branch)
		title = strings.TrimSpace(draftTitle)
		if body == "" {
			body = strings.TrimSpace(draftBody)
		}
		problem = draftProb
	}
	if title == "" {
		return "", body, problem, ErrEmptyPRTitle
	}
	return title, body, problem, nil
}

func (w *Workspace) createPullRequestRemote(ctx context.Context, remote githubRemote, branch, title, body, targetBase string, draft bool) (*PullRequestInfo, error) {
	if w.ghAuthenticated(ctx, remote.Host) {
		return w.ghCreatePullRequest(ctx, remote, title, body, targetBase, draft)
	}
	token := w.githubToken()
	if token == "" {
		return nil, ErrPRUnavailable
	}
	return w.restCreatePullRequest(ctx, remote, token, branch, title, body, targetBase, draft)
}

// ListPullRequests lists open GitHub pull requests (and optionally issues) for
// #PR/#issue composer autocomplete (Implements: DESK-09, DSK-122).
func (w *Workspace) ListPullRequests(ctx context.Context, query string, limit int, includeIssues bool) ([]PullRequestItem, error) {
	if !w.inRepository(ctx) {
		return nil, ErrNotARepository
	}
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, 100)
	remote, err := w.githubRemote(ctx)
	if err != nil {
		return nil, err
	}

	var items []PullRequestItem
	if w.ghAuthenticated(ctx, remote.Host) {
		items, err = w.ghListPullRequests(ctx, limit, includeIssues)
	} else if token := w.githubToken(); token != "" {
		items, err = w.restListPullRequests(ctx, remote, token, limit, includeIssues)
	} else {
		return nil, ErrPRUnavailable
	}
	if err != nil {
		return nil, err
	}
	return filterPullRequestItems(items, query, limit), nil
}

func (w *Workspace) branchAheadSummary(ctx context.Context, baseRef string) (branch, resolvedBase string, ahead int) {
	if out, err := w.gitDo(ctx, nil, "symbolic-ref", "--short", "-q", "HEAD"); err == nil {
		branch = strings.TrimSpace(string(out))
	}
	git := func(args ...string) ([]byte, error) {
		return w.gitDo(ctx, nil, args...)
	}
	if base, err := resolveBranchBase(git, baseRef); err == nil {
		resolvedBase = base
		if out, err := w.gitDo(ctx, nil, "rev-list", "--count", base+"..HEAD"); err == nil {
			ahead, _ = strconv.Atoi(strings.TrimSpace(string(out)))
		}
	}
	return branch, resolvedBase, ahead
}

func stripRemotePrefix(ref string) string {
	return strings.TrimPrefix(strings.TrimSpace(ref), "origin/")
}

// validatePRRef rejects branch or ref names that could be parsed as CLI flags
// or contain whitespace / control characters.
func validatePRRef(ref string) error {
	if strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, " \t\r\n\x00") {
		return fmt.Errorf("%w: %q", ErrBadBranchName, ref)
	}
	return nil
}

func (w *Workspace) githubRemote(ctx context.Context) (githubRemote, error) {
	out, err := w.gitDo(ctx, nil, "remote", "get-url", "origin")
	if err != nil {
		remotes, rerr := w.gitDo(ctx, nil, "remote")
		first := strings.Fields(string(remotes))
		if rerr != nil || len(first) == 0 {
			return githubRemote{}, ErrNoRemote
		}
		if out, err = w.gitDo(ctx, nil, "remote", "get-url", first[0]); err != nil {
			return githubRemote{}, ErrNoRemote
		}
	}
	return parseGitHubRemote(strings.TrimSpace(string(out)))
}

// parseGitHubRemote extracts host, owner, repo, and API base URL from HTTPS or SSH remote URLs.
func parseGitHubRemote(raw string) (githubRemote, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return githubRemote{}, ErrNoRemote
	}
	var host, pathPart string
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return githubRemote{}, fmt.Errorf("unsupported git remote URL %q", raw)
		}
		host = u.Hostname()
		pathPart = strings.TrimPrefix(u.Path, "/")
	} else if idx := strings.IndexByte(raw, ':'); idx > 0 {
		left := raw[:idx]
		if at := strings.LastIndexByte(left, '@'); at >= 0 {
			host = left[at+1:]
		} else {
			host = left
		}
		pathPart = strings.TrimPrefix(raw[idx+1:], "/")
	} else {
		return githubRemote{}, fmt.Errorf("unsupported git remote URL %q", raw)
	}
	pathPart = strings.TrimSuffix(strings.TrimSuffix(pathPart, "/"), ".git")
	parts := strings.Split(pathPart, "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return githubRemote{}, fmt.Errorf("could not parse owner/repo from remote %q", raw)
	}
	owner, repo := parts[0], parts[1]
	apiBase := "https://api.github.com"
	if !strings.EqualFold(host, "github.com") {
		apiBase = "https://" + host + "/api/v3"
	}
	return githubRemote{Host: host, Owner: owner, Repo: repo, APIBase: apiBase}, nil
}

// draftPullRequest asks the suggestions model to draft a PR title and Markdown body
// from the branch's commit subjects and diff (secrets redacted), falling back to
// commit/branch heuristics if the model fails (Implements: DESK-09, DSK-121).
func (w *Workspace) draftPullRequest(ctx context.Context, baseRef, branch string) (title, body, problem string) {
	fallbackTitle := w.fallbackPRTitle(ctx, baseRef, branch)
	var input strings.Builder
	if baseRef != "" {
		if commits, err := w.gitDo(ctx, nil, "log", "--format=- %s", baseRef+"..HEAD"); err == nil && len(commits) > 0 {
			input.WriteString("Branch commits:\n")
			input.Write(commits)
			input.WriteString("\n")
		}
		if diff, err := w.gitDo(ctx, nil, "diff", "--no-color", "--no-ext-diff", "--no-textconv", "--stat", "--patch", baseRef+"...HEAD"); err == nil && len(diff) > 0 {
			text := string(diff)
			if len(text) > maxPRDiffChars {
				text = text[:maxPRDiffChars] + "\n[… the rest of the diff is cut]"
			}
			input.WriteString("Branch diff:\n")
			input.WriteString(w.secretRedactor().String(text))
		}
	}
	if input.Len() == 0 {
		return fallbackTitle, "", ""
	}
	llm, err := w.suggestionsModel(ctx)
	if err != nil {
		return fallbackTitle, "", ModelErrorSummary(err, w.settings())
	}
	reply, served, usage, err := runtime.Ask(ctx, llm, prDraftInstruction, input.String())
	if err != nil {
		return fallbackTitle, "", ModelErrorSummary(err, w.settings())
	}
	if usage != nil {
		slog.Info("pull request drafted", "model", served, "input_tokens", usage.PromptTokenCount, "output_tokens", usage.CandidatesTokenCount)
	}
	t, b := parseDraftedPR(reply)
	if t == "" {
		t = fallbackTitle
	}
	return t, b, ""
}

func (w *Workspace) fallbackPRTitle(ctx context.Context, baseRef, branch string) string {
	if baseRef != "" {
		if out, err := w.gitDo(ctx, nil, "log", "-1", "--format=%s", baseRef+"..HEAD"); err == nil {
			if s := strings.TrimSpace(string(out)); s != "" {
				return s
			}
		}
	}
	if out, err := w.gitDo(ctx, nil, "log", "-1", "--format=%s"); err == nil {
		if s := strings.TrimSpace(string(out)); s != "" {
			return s
		}
	}
	return strings.TrimSpace(branch)
}

func parseDraftedPR(reply string) (title, body string) {
	s := cleanCommitMessage(reply)
	if s == "" {
		return "", ""
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		trimmed = strings.TrimLeft(trimmed, "# ")
		trimmed = strings.TrimPrefix(trimmed, "Title:")
		trimmed = strings.TrimSpace(trimmed)
		rest := strings.TrimSpace(strings.Join(lines[i+1:], "\n"))
		return textutil.Ellipsize(trimmed, 120), rest
	}
	return "", ""
}
