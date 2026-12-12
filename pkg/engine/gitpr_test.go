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
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
)

func setupPRBranchRepo(t *testing.T, w *Workspace) {
	t.Helper()
	commitRepo(t, w)
	gitOut(t, w.Dir(), "branch", "-M", "main")
	gitOut(t, w.Dir(), "remote", "add", "origin", "git@github.com:acme/shop.git")
	gitOut(t, w.Dir(), "checkout", "-b", "feat/pr-loop")
	require.NoError(t, os.WriteFile(filepath.Join(w.Dir(), "pr.go"), []byte("package shop\nfunc PR() int { return 42 }\n"), 0o644))
	gitOut(t, w.Dir(), "add", "pr.go")
	gitOut(t, w.Dir(), "commit", "-q", "-m", "feat: add PR helper")
}

func stubGH(t *testing.T, installed bool, fn func(ctx context.Context, dir string, args ...string) ([]byte, error)) {
	t.Helper()
	ghHookMu.Lock()
	prevRun := ghRun
	prevLook := ghLookPath
	if installed {
		ghLookPath = func(string) (string, error) { return "/usr/local/bin/gh", nil }
	} else {
		ghLookPath = func(string) (string, error) { return "", errors.New("not found") }
	}
	if fn != nil {
		ghRun = fn
	}
	ghHookMu.Unlock()
	t.Cleanup(func() {
		ghHookMu.Lock()
		ghRun = prevRun
		ghLookPath = prevLook
		ghHookMu.Unlock()
	})
}

func stubGitHubREST(t *testing.T, baseURL string) {
	t.Helper()
	prHTTPMu.Lock()
	prev := prAPIBaseOverride
	prAPIBaseOverride = baseURL
	prHTTPMu.Unlock()
	t.Cleanup(func() {
		prHTTPMu.Lock()
		prAPIBaseOverride = prev
		prHTTPMu.Unlock()
	})
}

func TestParseGitHubRemote(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		wantHost  string
		wantOwner string
		wantRepo  string
		wantAPI   string
		wantErr   bool
	}{
		{"https", "https://github.com/acme/shop.git", "github.com", "acme", "shop", "https://api.github.com", false},
		{"https no suffix", "https://github.com/acme/shop", "github.com", "acme", "shop", "https://api.github.com", false},
		{"scp ssh", "git@github.com:acme/shop.git", "github.com", "acme", "shop", "https://api.github.com", false},
		{"scp no user", "github.com:acme/shop.git", "github.com", "acme", "shop", "https://api.github.com", false},
		{"ssh url", "ssh://git@github.com/acme/shop.git", "github.com", "acme", "shop", "https://api.github.com", false},
		{"enterprise", "git@git.corp.example:platform/blitz.git", "git.corp.example", "platform", "blitz", "https://git.corp.example/api/v3", false},
		{"empty", "", "", "", "", "", true},
		{"invalid", "not-a-url", "", "", "", "", true},
		{"empty host", "https:///acme/shop", "", "", "", "", true},
		{"missing repo", "https://github.com/acme", "", "", "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseGitHubRemote(tc.raw)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantHost, got.Host)
			assert.Equal(t, tc.wantOwner, got.Owner)
			assert.Equal(t, tc.wantRepo, got.Repo)
			assert.Equal(t, tc.wantAPI, got.APIBase)
		})
	}
}

func TestPullRequestGHCLI(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	w := openTest(t)
	setupPRBranchRepo(t, w)

	var seenArgs [][]string
	stubGH(t, true, func(_ context.Context, _ string, args ...string) ([]byte, error) {
		seenArgs = append(seenArgs, append([]string(nil), args...))
		joined := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(joined, "auth status"):
			return []byte("Logged in"), nil
		case strings.HasPrefix(joined, "pr view"):
			return json.Marshal(map[string]any{
				"number":         42,
				"title":          "Add PR helper",
				"body":           "Adds PR helper function.",
				"url":            "https://github.com/acme/shop/pull/42",
				"state":          "OPEN",
				"isDraft":        false,
				"headRefName":    "feat/pr-loop",
				"baseRefName":    "main",
				"author":         map[string]string{"login": "ada"},
				"reviewDecision": "CHANGES_REQUESTED",
				"mergeable":      "MERGEABLE",
				"additions":      12,
				"deletions":      3,
				"changedFiles":   2,
				"statusCheckRollup": []map[string]any{
					{"name": "ci/test", "status": "COMPLETED", "conclusion": "FAILURE", "detailsUrl": "https://ci/1", "description": "TestFoo failed"},
					{"context": "lint", "state": "SUCCESS", "targetUrl": "https://ci/2"},
				},
				"comments": []map[string]any{
					{"id": "c1", "author": map[string]string{"login": "sam"}, "body": "Please add a test.", "url": "https://github.com/acme/shop/pull/42#issuecomment-1"},
				},
			})
		case strings.HasPrefix(joined, "api repos/acme/shop/pulls/42/comments"):
			return json.Marshal([]map[string]any{
				{"id": 99, "user": map[string]string{"login": "reviewer"}, "body": "Handle nil input", "path": "pr.go", "line": 2, "html_url": "https://github.com/acme/shop/pull/42#discussion_r99"},
			})
		case strings.HasPrefix(joined, "pr create"):
			return []byte("https://github.com/acme/shop/pull/42\n"), nil
		case strings.HasPrefix(joined, "pr list"):
			return json.Marshal([]map[string]any{
				{"number": 42, "title": "Add PR helper", "url": "https://github.com/acme/shop/pull/42", "state": "OPEN", "headRefName": "feat/pr-loop", "baseRefName": "main", "author": map[string]string{"login": "ada"}, "additions": 12, "deletions": 3, "changedFiles": 2},
			})
		case strings.HasPrefix(joined, "issue list"):
			return json.Marshal([]map[string]any{
				{"number": 17, "title": "Fix cart rounding", "url": "https://github.com/acme/shop/issues/17", "state": "OPEN", "author": map[string]string{"login": "sam"}, "body": "Rounding off by 1 cent"},
			})
		default:
			return nil, errors.New("unexpected gh args: " + joined)
		}
	})

	// GetPullRequest via gh CLI.
	st, err := w.GetPullRequest(ctx, 0, "")
	require.NoError(t, err)
	assert.True(t, st.Available)
	assert.Equal(t, "feat/pr-loop", st.Branch)
	assert.Equal(t, "main", st.BaseBranch)
	assert.Equal(t, 1, st.CommitsAhead)
	require.NotNil(t, st.PullRequest)
	assert.Equal(t, 42, st.PullRequest.Number)
	assert.Equal(t, "CHANGES_REQUESTED", st.PullRequest.ReviewDecision)
	assert.Equal(t, "MERGEABLE", st.PullRequest.Mergeable)
	assert.Equal(t, "+12 -3 across 2 files", st.PullRequest.DiffSummary)
	require.Len(t, st.PullRequest.Checks, 2)
	assert.Equal(t, "failure", st.PullRequest.Checks[0].Conclusion)
	assert.Equal(t, "success", st.PullRequest.Checks[1].Conclusion)
	require.Len(t, st.PullRequest.Comments, 2)
	assert.Equal(t, "pr.go", st.PullRequest.Comments[1].Path)
	assert.Equal(t, 2, st.PullRequest.Comments[1].Line)

	// ListPullRequests returns both PRs and issues, filtered by query.
	items, err := w.ListPullRequests(ctx, "", 20, true)
	require.NoError(t, err)
	require.Len(t, items, 2)
	assert.Equal(t, "pull_request", items[0].Kind)
	assert.Equal(t, 42, items[0].Number)
	assert.Equal(t, "issue", items[1].Kind)
	assert.Equal(t, 17, items[1].Number)

	filtered, err := w.ListPullRequests(ctx, "#17", 20, true)
	require.NoError(t, err)
	require.Len(t, filtered, 1)
	assert.Equal(t, 17, filtered[0].Number)

	// CreatePullRequest via gh CLI with draft flag.
	created, err := w.CreatePullRequest(ctx, CreatePullRequestOptions{
		Title:      "Add PR helper",
		Body:       "Summary",
		BaseBranch: "main",
		Draft:      true,
	})
	require.NoError(t, err)
	require.NotNil(t, created.PullRequest)
	assert.Equal(t, 42, created.PullRequest.Number)
}

func TestPullRequestRESTFallback(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	mem := &secrets.Memory{}
	prevStore := secrets.Default(t.TempDir())
	secrets.SetDefault(mem)
	t.Cleanup(func() { secrets.SetDefault(prevStore) })

	w := openTest(t)
	setupPRBranchRepo(t, w)
	stubGH(t, false, nil)

	// Without a token in the keychain, GetPullRequest reports Available=false and List returns ErrPRUnavailable.
	st, err := w.GetPullRequest(ctx, 0, "")
	require.NoError(t, err)
	assert.False(t, st.Available)
	assert.Equal(t, 1, st.CommitsAhead)
	_, err = w.ListPullRequests(ctx, "", 10, true)
	assert.ErrorIs(t, err, ErrPRUnavailable)

	// Store GITHUB_TOKEN in the secret store (keychain/memory), never plaintext config.
	require.NoError(t, config.Vault(w.cfg.Dir).Set(config.SecretScope(w.cfg.Dir, w.Dir()), "GITHUB_TOKEN", "ghp_test_secret_token"))

	var authHeaders []string
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		rw.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/pulls" && r.URL.Query().Get("head") != "":
			_ = json.NewEncoder(rw).Encode([]map[string]any{{"number": 7, "title": "REST PR"}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/pulls":
			_ = json.NewEncoder(rw).Encode([]map[string]any{
				{"number": 7, "title": "REST PR", "html_url": "https://github.com/acme/shop/pull/7", "state": "open", "head": map[string]string{"ref": "feat/pr-loop"}, "base": map[string]string{"ref": "main"}, "user": map[string]string{"login": "ada"}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/shop/pulls":
			rw.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(rw).Encode(map[string]any{"number": 7, "title": "Created via REST", "html_url": "https://github.com/acme/shop/pull/7", "state": "open"})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/pulls/7":
			mergeable := false
			_ = json.NewEncoder(rw).Encode(map[string]any{
				"number":          7,
				"title":           "REST PR",
				"body":            "Body from REST",
				"html_url":        "https://github.com/acme/shop/pull/7",
				"state":           "open",
				"head":            map[string]string{"ref": "feat/pr-loop", "sha": "abc123"},
				"base":            map[string]string{"ref": "main"},
				"user":            map[string]string{"login": "ada"},
				"mergeable":       mergeable,
				"mergeable_state": "dirty",
				"additions":       5,
				"deletions":       1,
				"changed_files":   1,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/commits/abc123/check-runs":
			_ = json.NewEncoder(rw).Encode(map[string]any{
				"check_runs": []map[string]any{
					{"name": "unit-tests", "status": "completed", "conclusion": "failure", "html_url": "https://ci/run/1", "output": map[string]string{"title": "Unit tests failed", "summary": "FAIL TestCart"}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/commits/abc123/status":
			_ = json.NewEncoder(rw).Encode(map[string]any{"statuses": []any{}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/pulls/7/reviews":
			_ = json.NewEncoder(rw).Encode([]map[string]any{
				{"id": 1, "user": map[string]string{"login": "bob"}, "state": "APPROVED", "body": ""},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/pulls/7/comments":
			_ = json.NewEncoder(rw).Encode([]map[string]any{
				{"id": 10, "user": map[string]string{"login": "bob"}, "body": "Nit: rename var", "path": "pr.go", "line": 2, "html_url": "https://github.com/acme/shop/pull/7#r10"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/issues/7/comments":
			_ = json.NewEncoder(rw).Encode([]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/issues":
			_ = json.NewEncoder(rw).Encode([]map[string]any{
				{"number": 7, "title": "REST PR", "pull_request": map[string]any{}},
				{"number": 3, "title": "Issue via REST", "html_url": "https://github.com/acme/shop/issues/3", "state": "open", "user": map[string]string{"login": "sam"}},
			})
		default:
			http.NotFound(rw, r)
		}
	}))
	defer srv.Close()
	stubGitHubREST(t, srv.URL)

	// GetPullRequest via REST fallback.
	st, err = w.GetPullRequest(ctx, 0, "")
	require.NoError(t, err)
	assert.True(t, st.Available)
	require.NotNil(t, st.PullRequest)
	assert.Equal(t, 7, st.PullRequest.Number)
	assert.Equal(t, "CONFLICTING", st.PullRequest.Mergeable)
	assert.Equal(t, "APPROVED", st.PullRequest.ReviewDecision)
	require.Len(t, st.PullRequest.Checks, 1)
	assert.Equal(t, "FAIL TestCart", st.PullRequest.Checks[0].Summary)
	require.Len(t, st.PullRequest.Comments, 1)
	assert.Equal(t, "Nit: rename var", st.PullRequest.Comments[0].Body)
	require.NotEmpty(t, authHeaders)
	assert.Equal(t, "Bearer ghp_test_secret_token", authHeaders[0])

	// ListPullRequests via REST fallback deduplicates PRs from /issues.
	items, err := w.ListPullRequests(ctx, "", 20, true)
	require.NoError(t, err)
	require.Len(t, items, 2)
	assert.Equal(t, "pull_request", items[0].Kind)
	assert.Equal(t, "issue", items[1].Kind)
	assert.Equal(t, 3, items[1].Number)

	// CreatePullRequest via REST fallback.
	res, err := w.CreatePullRequest(ctx, CreatePullRequestOptions{Title: "Created via REST", Body: "Details", BaseBranch: "main"})
	require.NoError(t, err)
	require.NotNil(t, res.PullRequest)
	assert.Equal(t, 7, res.PullRequest.Number)
}

func TestCreatePullRequestDraftOnly(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	const secret = "sk-secret-value-0123456789"
	w, _ := openTestWith(t, func(c *config.Config) { c.LLM.Gemini.APIKey = secret })
	setupPRBranchRepo(t, w)
	require.NoError(t, os.WriteFile(filepath.Join(w.Dir(), "pr.go"), []byte("package shop // "+secret+"\nfunc PR() int { return 43 }\n"), 0o644))
	gitOut(t, w.Dir(), "add", "pr.go")
	gitOut(t, w.Dir(), "commit", "-q", "-m", "chore: bump return")

	llm := &promptLLM{reply: "# Add PR helper\n\nImplements PR support.\n\n- Added PR() helper\n- Verified tests"}
	w.newModel = func(context.Context, *config.Config, string) (model.LLM, error) { return llm, nil }

	res, err := w.CreatePullRequest(ctx, CreatePullRequestOptions{DraftOnly: true})
	require.NoError(t, err)
	assert.Nil(t, res.PullRequest)
	assert.Equal(t, "Add PR helper", res.Title)
	assert.Contains(t, res.Body, "Implements PR support.")
	assert.Equal(t, "main", res.BaseBranch)
	assert.Empty(t, res.Problem)
	require.Len(t, llm.prompts, 1)
	assert.NotContains(t, llm.prompts[0], secret, "secrets must be redacted from PR draft prompts")

	// Model failure gracefully falls back to commit title and reports Problem.
	w.newModel = func(context.Context, *config.Config, string) (model.LLM, error) {
		return &promptLLM{err: errors.New("quota exceeded")}, nil
	}
	res, err = w.CreatePullRequest(ctx, CreatePullRequestOptions{DraftOnly: true})
	require.NoError(t, err)
	assert.Equal(t, "chore: bump return", res.Title)
	assert.Contains(t, res.Problem, "quota exceeded")
}

func TestSessionPullRequestMetadata(t *testing.T) {
	w := openTest(t)
	s, err := w.NewSession()
	require.NoError(t, err)

	id, num, err := w.SetSessionPullRequest("", 42, true)
	require.NoError(t, err)
	assert.Equal(t, s.ID, id)
	assert.Equal(t, 42, num)

	gotID, gotNum, watch, err := w.SessionPullRequest(s.ID)
	require.NoError(t, err)
	assert.Equal(t, s.ID, gotID)
	assert.Equal(t, 42, gotNum)
	assert.True(t, watch)

	active, ok := w.ActiveSession()
	require.True(t, ok)
	assert.Equal(t, 42, active.PRNumber)
	assert.True(t, active.WatchPR)

	// Disabling watch keeps PRNumber recorded.
	_, num, err = w.SetSessionPullRequest(s.ID, 0, false)
	require.NoError(t, err)
	assert.Equal(t, 42, num)
	_, _, watch, err = w.SessionPullRequest(s.ID)
	require.NoError(t, err)
	assert.False(t, watch)
}

func TestPullRequestErrorsAndFallbacks(t *testing.T) {
	needGit(t)
	ctx := context.Background()

	// Non-repository workspace returns ErrNotARepository.
	nonRepo := openTest(t)
	_, err := nonRepo.GetPullRequest(ctx, 0, "")
	assert.ErrorIs(t, err, ErrNotARepository)
	_, err = nonRepo.CreatePullRequest(ctx, CreatePullRequestOptions{Title: "t"})
	assert.ErrorIs(t, err, ErrNotARepository)
	_, err = nonRepo.ListPullRequests(ctx, "", 0, false)
	assert.ErrorIs(t, err, ErrNotARepository)

	// Repository with no remote.
	w := openTest(t)
	commitRepo(t, w)
	gitOut(t, w.Dir(), "branch", "-M", "main")
	st, err := w.GetPullRequest(ctx, 0, "")
	require.NoError(t, err)
	assert.NotEmpty(t, st.Problem)
	_, err = w.CreatePullRequest(ctx, CreatePullRequestOptions{Title: "t"})
	assert.ErrorIs(t, err, ErrNoRemote)
	_, err = w.ListPullRequests(ctx, "", 0, false)
	assert.ErrorIs(t, err, ErrNoRemote)

	// Non-origin remote fallback (upstream).
	gitOut(t, w.Dir(), "remote", "add", "upstream", "https://github.com/acme/shop.git")
	stubGH(t, false, nil)
	st, err = w.GetPullRequest(ctx, 0, "")
	require.NoError(t, err)
	assert.Contains(t, st.Problem, ErrPRUnavailable.Error())

	// CreatePullRequest without token when gh is unavailable.
	_, err = w.CreatePullRequest(ctx, CreatePullRequestOptions{Title: "t"})
	assert.ErrorIs(t, err, ErrPRUnavailable)

	// CreatePullRequest on detached HEAD.
	gitOut(t, w.Dir(), "checkout", "--detach", "HEAD")
	_, err = w.CreatePullRequest(ctx, CreatePullRequestOptions{Title: "t"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "detached")

	// stripRemotePrefix and formatDiffSummary helpers.
	assert.Equal(t, "main", stripRemotePrefix("origin/main"))
	assert.Equal(t, "+10 -2", formatDiffSummary(10, 2, 0))
	assert.Equal(t, "", formatDiffSummary(0, 0, 0))
}

func TestPullRequestGHCLIEdgeCases(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	w := openTest(t)
	setupPRBranchRepo(t, w)

	t.Run("not found and error paths", func(t *testing.T) {
		stubGH(t, true, func(_ context.Context, _ string, args ...string) ([]byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case strings.HasPrefix(joined, "auth status"):
				return []byte("ok"), nil
			case strings.HasPrefix(joined, "pr view"):
				return nil, errors.New("no pull requests found for branch")
			case strings.HasPrefix(joined, "pr create"):
				return nil, errors.New("gh create failed")
			case strings.HasPrefix(joined, "pr list"):
				return nil, errors.New("gh list failed")
			default:
				return nil, errors.New("unexpected")
			}
		})

		st, err := w.GetPullRequest(ctx, 99, "")
		require.NoError(t, err)
		assert.True(t, st.Available)
		assert.Nil(t, st.PullRequest)
		assert.Empty(t, st.Problem)

		_, err = w.CreatePullRequest(ctx, CreatePullRequestOptions{Title: "t"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "gh create failed")

		_, err = w.ListPullRequests(ctx, "", 200, false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "gh list failed")
	})

	t.Run("pr view error, invalid json, and create fallback", func(t *testing.T) {
		stubGH(t, true, func(_ context.Context, _ string, args ...string) ([]byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case strings.HasPrefix(joined, "auth status"):
				return []byte("ok"), nil
			case strings.HasPrefix(joined, "pr view"):
				return nil, errors.New("rate limit exceeded")
			case strings.HasPrefix(joined, "pr create"):
				return []byte("https://github.com/acme/shop/pull/55\n"), nil
			case strings.HasPrefix(joined, "pr list"):
				return []byte("{bad-json"), nil
			default:
				return nil, errors.New("unexpected")
			}
		})

		st, err := w.GetPullRequest(ctx, 0, "")
		require.NoError(t, err)
		assert.Contains(t, st.Problem, "rate limit exceeded")

		created, err := w.CreatePullRequest(ctx, CreatePullRequestOptions{Title: "Fallback PR", Body: "Body", BaseBranch: "main"})
		require.NoError(t, err)
		require.NotNil(t, created.PullRequest)
		assert.Equal(t, 55, created.PullRequest.Number)
		assert.Equal(t, "Fallback PR", created.PullRequest.Title)

		_, err = w.ListPullRequests(ctx, "", 0, false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "parse gh pr list")
	})

	t.Run("reviews, empty comments, check states, and filter limit", func(t *testing.T) {
		stubGH(t, true, func(_ context.Context, _ string, args ...string) ([]byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case strings.HasPrefix(joined, "auth status"):
				return []byte("ok"), nil
			case strings.HasPrefix(joined, "pr view"):
				return json.Marshal(map[string]any{
					"number": 88,
					"title":  "Checks & Reviews",
					"state":  "OPEN",
					"statusCheckRollup": []map[string]any{
						{"context": "c-err", "state": "ERROR"},
						{"context": "c-pend", "state": "PENDING"},
						{"context": "c-unk", "state": "NEUTRAL"},
					},
					"comments": []map[string]any{
						{"id": "c-empty", "author": map[string]string{"login": "a"}, "body": "   "},
					},
					"reviews": []map[string]any{
						{"id": "r-empty", "author": map[string]string{"login": "b"}, "body": ""},
						{"id": "r-1", "author": map[string]string{"login": "b"}, "body": "LGTM!"},
					},
				})
			case strings.HasPrefix(joined, "api "):
				return []byte("[]"), nil
			default:
				return nil, errors.New("unexpected")
			}
		})

		st, err := w.GetPullRequest(ctx, 88, "")
		require.NoError(t, err)
		require.NotNil(t, st.PullRequest)
		require.Len(t, st.PullRequest.Checks, 3)
		assert.Equal(t, "failure", st.PullRequest.Checks[0].Conclusion)
		assert.Equal(t, "in_progress", st.PullRequest.Checks[1].Status)
		assert.Equal(t, "neutral", st.PullRequest.Checks[2].Status)
		require.Len(t, st.PullRequest.Comments, 1)
		assert.Equal(t, "review-r-1", st.PullRequest.Comments[0].ID)

		filtered := filterPullRequestItems([]PullRequestItem{
			{Number: 10, Kind: "issue", Title: "Issue 10"},
			{Number: 10, Kind: "pull_request", Title: "PR 10"},
			{Number: 20, Kind: "pull_request", Title: "PR 20"},
		}, "", 2)
		require.Len(t, filtered, 2)
		assert.Equal(t, 20, filtered[0].Number)
		assert.Equal(t, "pull_request", filtered[1].Kind)
	})
}

func TestPullRequestRESTEdgeCases(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	mem := &secrets.Memory{}
	prevStore := secrets.Default(t.TempDir())
	secrets.SetDefault(mem)
	t.Cleanup(func() { secrets.SetDefault(prevStore) })

	w := openTest(t)
	setupPRBranchRepo(t, w)
	stubGH(t, false, nil)
	require.NoError(t, config.Vault(w.cfg.Dir).Set(config.SecretScope(w.cfg.Dir, w.Dir()), "GITHUB_TOKEN", "tok"))

	// apiBaseFor without override returns remote.APIBase.
	assert.Equal(t, "https://api.github.com", w.apiBaseFor(githubRemote{APIBase: "https://api.github.com/"}))

	t.Run("404 and 500 responses", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/repos/acme/shop/pulls/404":
				rw.WriteHeader(http.StatusNotFound)
				_, _ = rw.Write([]byte(`{"message":"Not Found"}`))
			case r.URL.Path == "/repos/acme/shop/pulls/500":
				rw.WriteHeader(http.StatusInternalServerError)
				_, _ = rw.Write([]byte("internal error"))
			case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/pulls":
				rw.WriteHeader(http.StatusBadGateway)
				_, _ = rw.Write([]byte(`{"message":"bad gateway"}`))
			case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/shop/pulls":
				rw.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = rw.Write([]byte(`{"message":"Validation Failed"}`))
			default:
				http.NotFound(rw, r)
			}
		}))
		defer srv.Close()
		stubGitHubREST(t, srv.URL)

		st, err := w.GetPullRequest(ctx, 404, "")
		require.NoError(t, err)
		assert.Nil(t, st.PullRequest)
		assert.Empty(t, st.Problem)

		st, err = w.GetPullRequest(ctx, 500, "")
		require.NoError(t, err)
		assert.Contains(t, st.Problem, "GitHub API 500")

		_, err = w.ListPullRequests(ctx, "", 10, false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "bad gateway")

		_, err = w.CreatePullRequest(ctx, CreatePullRequestOptions{Title: "Fail"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "Validation Failed")
	})

	t.Run("merged PR, commit status, reviews, inline & issue comments, create fallback", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			rw.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/pulls" && r.URL.Query().Get("head") != "":
				_ = json.NewEncoder(rw).Encode([]map[string]any{{"number": 9, "title": "Merged PR", "state": "closed", "merged": true}})
			case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/pulls/9":
				if r.URL.Query().Get("fail") == "1" {
					rw.WriteHeader(http.StatusNotFound)
					return
				}
				m := true
				_ = json.NewEncoder(rw).Encode(map[string]any{
					"number":    9,
					"title":     "Merged PR",
					"state":     "closed",
					"merged":    true,
					"mergeable": m,
					"head":      map[string]string{"ref": "feat/pr-loop", "sha": "deadbeef"},
					"base":      map[string]string{"ref": "main"},
					"user":      map[string]string{"login": "ada"},
				})
			case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/commits/deadbeef/check-runs":
				_ = json.NewEncoder(rw).Encode(map[string]any{
					"check_runs": []map[string]any{
						{"name": "build", "status": "completed", "conclusion": "success", "output": map[string]string{"title": "Build OK"}},
					},
				})
			case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/commits/deadbeef/status":
				_ = json.NewEncoder(rw).Encode(map[string]any{
					"statuses": []map[string]any{
						{"context": "deploy/preview", "state": "success", "description": "Ready", "target_url": "https://preview"},
					},
				})
			case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/pulls/9/reviews":
				_ = json.NewEncoder(rw).Encode([]map[string]any{
					{"id": 1, "user": map[string]string{"login": "rev1"}, "state": "CHANGES_REQUESTED", "body": "Fix this"},
				})
			case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/pulls/9/comments":
				_ = json.NewEncoder(rw).Encode([]map[string]any{
					{"id": 2, "user": map[string]string{"login": "rev1"}, "body": "Old line", "path": "pr.go", "line": 0, "original_line": 15},
				})
			case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/issues/9/comments":
				_ = json.NewEncoder(rw).Encode([]map[string]any{
					{"id": 3, "user": map[string]string{"login": "bot"}, "body": "  "},
					{"id": 4, "user": map[string]string{"login": "sam"}, "body": "Looks good overall"},
				})
			case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/shop/pulls":
				rw.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(rw).Encode(map[string]any{"number": 999, "title": "Created", "state": "open"})
			default:
				http.NotFound(rw, r)
			}
		}))
		defer srv.Close()
		stubGitHubREST(t, srv.URL)

		st, err := w.GetPullRequest(ctx, 0, "")
		require.NoError(t, err)
		require.NotNil(t, st.PullRequest)
		assert.Equal(t, "MERGED", st.PullRequest.State)
		assert.Equal(t, "MERGEABLE", st.PullRequest.Mergeable)
		assert.Equal(t, "CHANGES_REQUESTED", st.PullRequest.ReviewDecision)
		require.Len(t, st.PullRequest.Checks, 2)
		assert.Equal(t, "Build OK", st.PullRequest.Checks[0].Summary)
		assert.Equal(t, "deploy/preview", st.PullRequest.Checks[1].Name)
		require.Len(t, st.PullRequest.Comments, 3)
		assert.Equal(t, 15, st.PullRequest.Comments[1].Line)
		assert.Equal(t, "ic-4", st.PullRequest.Comments[2].ID)

		// restCreatePullRequest falls back to POST payload when GET /pulls/999 returns 404.
		res, err := w.CreatePullRequest(ctx, CreatePullRequestOptions{Title: "Created", BaseBranch: "main"})
		require.NoError(t, err)
		require.NotNil(t, res.PullRequest)
		assert.Equal(t, 999, res.PullRequest.Number)

		// restGetPullRequest with empty branch returns ErrPRNotFound.
		_, err = w.restGetPullRequest(ctx, githubRemote{Owner: "acme", Repo: "shop"}, "tok", "", 0)
		assert.ErrorIs(t, err, ErrPRNotFound)
	})
}

func TestDraftPullRequestFallbacks(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	w := openTest(t)
	commitRepo(t, w)
	gitOut(t, w.Dir(), "branch", "-M", "main")

	// Empty diff/commits on main -> returns fallback title with empty body and no problem.
	title, body, problem := w.draftPullRequest(ctx, "main", "main")
	assert.NotEmpty(t, title)
	assert.Empty(t, body)
	assert.Empty(t, problem)

	// fallbackPRTitle with empty baseRef uses HEAD commit subject.
	assert.NotEmpty(t, w.fallbackPRTitle(ctx, "", "main"))

	// parseDraftedPR with leading blank lines and empty input.
	assert.Equal(t, "", func() string { t, _ := parseDraftedPR("   \n\n  "); return t }())
	pt, pb := parseDraftedPR("\n\n# My Title\n\nBody text")
	assert.Equal(t, "My Title", pt)
	assert.Equal(t, "Body text", pb)
}

func TestDefaultGHRun(t *testing.T) {
	binDir := t.TempDir()
	ghPath := filepath.Join(binDir, "gh")
	script := `#!/bin/sh
case "$1" in
  ok)
    echo "hello stdout"
    exit 0
    ;;
  stderr)
    echo "boom stderr" >&2
    exit 1
    ;;
  stdout)
    echo "boom stdout"
    exit 1
    ;;
  *)
    exit 1
    ;;
esac
`
	require.NoError(t, os.WriteFile(ghPath, []byte(script), 0o755))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx := context.Background()
	dir := t.TempDir()

	out, err := defaultGHRun(ctx, dir, "ok")
	require.NoError(t, err)
	assert.Equal(t, "hello stdout\n", string(out))

	_, err = defaultGHRun(ctx, dir, "stderr")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "boom stderr")

	_, err = defaultGHRun(ctx, dir, "stdout")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "boom stdout")

	_, err = defaultGHRun(ctx, dir, "silent")
	require.Error(t, err)
}

func TestPullRequestGHCLIFlagSafety(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	w := openTest(t)
	setupPRBranchRepo(t, w)

	t.Run("leading dash title and body use equals-joined flags", func(t *testing.T) {
		var createArgs []string
		stubGH(t, true, func(_ context.Context, _ string, args ...string) ([]byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case strings.HasPrefix(joined, "auth status"):
				return []byte("Logged in"), nil
			case strings.HasPrefix(joined, "pr create"):
				createArgs = append([]string(nil), args...)
				return []byte("https://github.com/acme/shop/pull/88\n"), nil
			case strings.HasPrefix(joined, "pr view"):
				return nil, errors.New("skip view")
			default:
				return nil, errors.New("unexpected gh args: " + joined)
			}
		})

		res, err := w.CreatePullRequest(ctx, CreatePullRequestOptions{
			Title:      "--draft -fix leading dash title",
			Body:       "- bullet one\n- bullet two",
			BaseBranch: "main",
		})
		require.NoError(t, err)
		require.NotNil(t, res.PullRequest)
		assert.Equal(t, 88, res.PullRequest.Number)
		assert.Contains(t, createArgs, "--title=--draft -fix leading dash title")
		assert.Contains(t, createArgs, "--body=- bullet one\n- bullet two")
		assert.Contains(t, createArgs, "--base=main")
		for _, arg := range createArgs {
			assert.NotEqual(t, "--title", arg, "flags must use --flag=value form")
			assert.NotEqual(t, "--body", arg, "flags must use --flag=value form")
			assert.NotEqual(t, "--base", arg, "flags must use --flag=value form")
		}
	})

	t.Run("rejects unsafe baseRef and host starting with dash", func(t *testing.T) {
		ghCalled := false
		stubGH(t, true, func(_ context.Context, _ string, _ ...string) ([]byte, error) {
			ghCalled = true
			return nil, errors.New("must not invoke gh")
		})

		for _, badRef := range []string{"--base-evil", "-x", "main evil", "main\n--evil", "main\x00x"} {
			t.Run("base_"+badRef, func(t *testing.T) {
				_, err := w.CreatePullRequest(ctx, CreatePullRequestOptions{
					Title:      "Safe title",
					BaseBranch: badRef,
				})
				require.ErrorIs(t, err, ErrBadBranchName)
				assert.False(t, ghCalled)

				_, err = w.ghCreatePullRequest(ctx, githubRemote{Owner: "acme", Repo: "shop"}, "Safe title", "", badRef, false)
				require.ErrorIs(t, err, ErrBadBranchName)
				assert.False(t, ghCalled)
			})
		}

		assert.False(t, w.ghAuthenticated(ctx, "--evil-host"))
		assert.False(t, ghCalled)
	})
}
