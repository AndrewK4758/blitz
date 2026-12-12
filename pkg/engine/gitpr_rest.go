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

// Implements: DESK-09, SRV-07, DSK-121, DSK-122, DSK-123

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/secrets"
)

var (
	prHTTPMu          sync.RWMutex
	prHTTPClient      = &http.Client{Timeout: 30 * time.Second}
	prAPIBaseOverride string
)

// githubTokenKeys are the keychain/secret store keys checked for GitHub API
// authentication when `gh` CLI is unavailable. Plaintext config is never read.
var githubTokenKeys = []string{"GITHUB_TOKEN", "GH_TOKEN", "github_token", "gh_token"}

// githubToken resolves a GitHub token strictly from Blitz's keychain/secret
// store (workspace scope first, then global scope), never plaintext config.
func (w *Workspace) githubToken() string {
	vault := config.Vault(w.cfg.Dir)
	wsScope := config.SecretScope(w.cfg.Dir, w.Dir())
	for _, sc := range []string{wsScope, secrets.GlobalScope} {
		for _, key := range githubTokenKeys {
			if val, ok := vault.Lookup(sc, key); ok && strings.TrimSpace(val) != "" {
				return strings.TrimSpace(val)
			}
		}
	}
	return ""
}

func (w *Workspace) apiBaseFor(remote githubRemote) string {
	prHTTPMu.RLock()
	override := prAPIBaseOverride
	prHTTPMu.RUnlock()
	if override != "" {
		return strings.TrimRight(override, "/")
	}
	return strings.TrimRight(remote.APIBase, "/")
}

func githubHTTPClient() *http.Client {
	prHTTPMu.RLock()
	c := prHTTPClient
	prHTTPMu.RUnlock()
	return c
}

func (w *Workspace) githubDoJSON(ctx context.Context, method, fullURL, token string, reqBody any, out any) (int, error) {
	var bodyReader io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return 0, err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "blitz")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := githubHTTPClient().Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var apiErr struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &apiErr)
		if apiErr.Message != "" {
			return resp.StatusCode, fmt.Errorf("GitHub API %d: %s", resp.StatusCode, apiErr.Message)
		}
		return resp.StatusCode, fmt.Errorf("GitHub API %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, fmt.Errorf("decode GitHub response: %w", err)
		}
	}
	return resp.StatusCode, nil
}

type restUser struct {
	Login string `json:"login"`
}

type restBranchRef struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
}

type restPull struct {
	Number         int           `json:"number"`
	Title          string        `json:"title"`
	Body           string        `json:"body"`
	HTMLURL        string        `json:"html_url"`
	State          string        `json:"state"`
	Merged         bool          `json:"merged"`
	Draft          bool          `json:"draft"`
	Head           restBranchRef `json:"head"`
	Base           restBranchRef `json:"base"`
	User           restUser      `json:"user"`
	Mergeable      *bool         `json:"mergeable"`
	MergeableState string        `json:"mergeable_state"`
	Additions      int           `json:"additions"`
	Deletions      int           `json:"deletions"`
	ChangedFiles   int           `json:"changed_files"`
	UpdatedAt      time.Time     `json:"updated_at"`
}

type restCheckRuns struct {
	CheckRuns []struct {
		Name       string `json:"name"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		HTMLURL    string `json:"html_url"`
		DetailsURL string `json:"details_url"`
		Output     struct {
			Title   string `json:"title"`
			Summary string `json:"summary"`
		} `json:"output"`
	} `json:"check_runs"`
}

type restCommitStatus struct {
	Statuses []struct {
		Context     string `json:"context"`
		State       string `json:"state"`
		Description string `json:"description"`
		TargetURL   string `json:"target_url"`
	} `json:"statuses"`
}

type restReview struct {
	ID          int64     `json:"id"`
	User        restUser  `json:"user"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	SubmittedAt time.Time `json:"submitted_at"`
}

type restReviewComment struct {
	ID           int64     `json:"id"`
	User         restUser  `json:"user"`
	Body         string    `json:"body"`
	Path         string    `json:"path"`
	Line         int       `json:"line"`
	OriginalLine int       `json:"original_line"`
	HTMLURL      string    `json:"html_url"`
	CreatedAt    time.Time `json:"created_at"`
}

type restIssueComment struct {
	ID        int64     `json:"id"`
	User      restUser  `json:"user"`
	Body      string    `json:"body"`
	HTMLURL   string    `json:"html_url"`
	CreatedAt time.Time `json:"created_at"`
}

type restIssueItem struct {
	Number      int       `json:"number"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	HTMLURL     string    `json:"html_url"`
	State       string    `json:"state"`
	Draft       bool      `json:"draft"`
	User        restUser  `json:"user"`
	PullRequest *struct{} `json:"pull_request"`
}

func restReviewCommentToPR(c restReviewComment) PullRequestComment {
	line := c.Line
	if line == 0 {
		line = c.OriginalLine
	}
	return PullRequestComment{
		ID:      "rc-" + strconv.FormatInt(c.ID, 10),
		Author:  c.User.Login,
		Body:    c.Body,
		Path:    c.Path,
		Line:    line,
		URL:     c.HTMLURL,
		Created: c.CreatedAt,
	}
}

func (w *Workspace) restGetPullRequest(ctx context.Context, remote githubRemote, token, branch string, number int) (*PullRequestInfo, error) {
	base := w.apiBaseFor(remote)
	var pr restPull
	if number > 0 {
		u := fmt.Sprintf("%s/repos/%s/%s/pulls/%d", base, remote.Owner, remote.Repo, number)
		status, err := w.githubDoJSON(ctx, http.MethodGet, u, token, nil, &pr)
		if err != nil {
			if status == http.StatusNotFound {
				return nil, ErrPRNotFound
			}
			return nil, err
		}
	} else {
		if branch == "" {
			return nil, ErrPRNotFound
		}
		u := fmt.Sprintf("%s/repos/%s/%s/pulls?head=%s&state=open", base, remote.Owner, remote.Repo, url.QueryEscape(remote.Owner+":"+branch))
		var list []restPull
		if _, err := w.githubDoJSON(ctx, http.MethodGet, u, token, nil, &list); err != nil {
			return nil, err
		}
		if len(list) == 0 {
			return nil, ErrPRNotFound
		}
		// Fetch full PR payload for mergeable & additions/deletions fields.
		detailURL := fmt.Sprintf("%s/repos/%s/%s/pulls/%d", base, remote.Owner, remote.Repo, list[0].Number)
		if _, err := w.githubDoJSON(ctx, http.MethodGet, detailURL, token, nil, &pr); err != nil {
			pr = list[0]
		}
	}

	state := strings.ToUpper(pr.State)
	if pr.Merged {
		state = "MERGED"
	}
	mergeable := "UNKNOWN"
	switch {
	case strings.EqualFold(pr.MergeableState, "dirty"):
		mergeable = "CONFLICTING"
	case pr.Mergeable != nil && *pr.Mergeable:
		mergeable = "MERGEABLE"
	case pr.Mergeable != nil && !*pr.Mergeable:
		mergeable = "CONFLICTING"
	}

	info := &PullRequestInfo{
		Number:      pr.Number,
		Title:       pr.Title,
		Body:        pr.Body,
		URL:         pr.HTMLURL,
		State:       state,
		Draft:       pr.Draft,
		HeadBranch:  pr.Head.Ref,
		BaseBranch:  pr.Base.Ref,
		Author:      pr.User.Login,
		Mergeable:   mergeable,
		DiffSummary: formatDiffSummary(pr.Additions, pr.Deletions, pr.ChangedFiles),
		Updated:     pr.UpdatedAt,
	}

	// Fetch CI check runs & commit statuses for HEAD SHA.
	if pr.Head.SHA != "" {
		var runs restCheckRuns
		runsURL := fmt.Sprintf("%s/repos/%s/%s/commits/%s/check-runs", base, remote.Owner, remote.Repo, pr.Head.SHA)
		if _, err := w.githubDoJSON(ctx, http.MethodGet, runsURL, token, nil, &runs); err == nil {
			for _, cr := range runs.CheckRuns {
				details := cr.DetailsURL
				if details == "" {
					details = cr.HTMLURL
				}
				summary := strings.TrimSpace(cr.Output.Summary)
				if summary == "" {
					summary = strings.TrimSpace(cr.Output.Title)
				}
				info.Checks = append(info.Checks, PullRequestCheck{
					Name:       cr.Name,
					Status:     strings.ToLower(cr.Status),
					Conclusion: strings.ToLower(cr.Conclusion),
					DetailsURL: details,
					Summary:    summary,
				})
			}
		}
		var cs restCommitStatus
		csURL := fmt.Sprintf("%s/repos/%s/%s/commits/%s/status", base, remote.Owner, remote.Repo, pr.Head.SHA)
		if _, err := w.githubDoJSON(ctx, http.MethodGet, csURL, token, nil, &cs); err == nil {
			for _, st := range cs.Statuses {
				status, conc := mapCommitStatusState(st.State)
				info.Checks = append(info.Checks, PullRequestCheck{
					Name:       st.Context,
					Status:     status,
					Conclusion: conc,
					DetailsURL: st.TargetURL,
					Summary:    st.Description,
				})
			}
		}
	}

	// Fetch reviews (for review decision + review bodies).
	var reviews []restReview
	reviewsURL := fmt.Sprintf("%s/repos/%s/%s/pulls/%d/reviews", base, remote.Owner, remote.Repo, pr.Number)
	if _, err := w.githubDoJSON(ctx, http.MethodGet, reviewsURL, token, nil, &reviews); err == nil {
		info.ReviewDecision = deriveReviewDecision(reviews)
		for _, r := range reviews {
			if strings.TrimSpace(r.Body) == "" {
				continue
			}
			info.Comments = append(info.Comments, PullRequestComment{
				ID:      "review-" + strconv.FormatInt(r.ID, 10),
				Author:  r.User.Login,
				Body:    r.Body,
				Created: r.SubmittedAt,
			})
		}
	}

	// Fetch inline review comments.
	var rComments []restReviewComment
	rcURL := fmt.Sprintf("%s/repos/%s/%s/pulls/%d/comments", base, remote.Owner, remote.Repo, pr.Number)
	if _, err := w.githubDoJSON(ctx, http.MethodGet, rcURL, token, nil, &rComments); err == nil {
		for _, rc := range rComments {
			info.Comments = append(info.Comments, restReviewCommentToPR(rc))
		}
	}

	// Fetch general issue comments on the PR.
	var iComments []restIssueComment
	icURL := fmt.Sprintf("%s/repos/%s/%s/issues/%d/comments", base, remote.Owner, remote.Repo, pr.Number)
	if _, err := w.githubDoJSON(ctx, http.MethodGet, icURL, token, nil, &iComments); err == nil {
		for _, ic := range iComments {
			if strings.TrimSpace(ic.Body) == "" {
				continue
			}
			info.Comments = append(info.Comments, PullRequestComment{
				ID:      "ic-" + strconv.FormatInt(ic.ID, 10),
				Author:  ic.User.Login,
				Body:    ic.Body,
				URL:     ic.HTMLURL,
				Created: ic.CreatedAt,
			})
		}
	}

	return info, nil
}

func deriveReviewDecision(reviews []restReview) string {
	latestByAuthor := map[string]string{}
	for _, r := range reviews {
		st := strings.ToUpper(r.State)
		if st == "APPROVED" || st == "CHANGES_REQUESTED" || st == "DISMISSED" {
			latestByAuthor[r.User.Login] = st
		}
	}
	approved := false
	for _, st := range latestByAuthor {
		if st == "CHANGES_REQUESTED" {
			return "CHANGES_REQUESTED"
		}
		if st == "APPROVED" {
			approved = true
		}
	}
	if approved {
		return "APPROVED"
	}
	return ""
}

func (w *Workspace) restCreatePullRequest(ctx context.Context, remote githubRemote, token, branch, title, body, baseBranch string, draft bool) (*PullRequestInfo, error) {
	base := w.apiBaseFor(remote)
	u := fmt.Sprintf("%s/repos/%s/%s/pulls", base, remote.Owner, remote.Repo)
	payload := map[string]any{
		"title": title,
		"body":  body,
		"head":  branch,
		"base":  baseBranch,
		"draft": draft,
	}
	var created restPull
	if _, err := w.githubDoJSON(ctx, http.MethodPost, u, token, payload, &created); err != nil {
		return nil, err
	}
	if pr, err := w.restGetPullRequest(ctx, remote, token, branch, created.Number); err == nil {
		return pr, nil
	}
	return &PullRequestInfo{
		Number:     created.Number,
		Title:      created.Title,
		Body:       created.Body,
		URL:        created.HTMLURL,
		State:      strings.ToUpper(created.State),
		Draft:      created.Draft,
		HeadBranch: created.Head.Ref,
		BaseBranch: created.Base.Ref,
		Author:     created.User.Login,
	}, nil
}

func (w *Workspace) restListPullRequests(ctx context.Context, remote githubRemote, token string, limit int, includeIssues bool) ([]PullRequestItem, error) {
	base := w.apiBaseFor(remote)
	prURL := fmt.Sprintf("%s/repos/%s/%s/pulls?state=open&per_page=%d", base, remote.Owner, remote.Repo, limit)
	var prs []restPull
	if _, err := w.githubDoJSON(ctx, http.MethodGet, prURL, token, nil, &prs); err != nil {
		return nil, err
	}
	items := make([]PullRequestItem, 0, len(prs))
	seenPR := make(map[int]struct{}, len(prs))
	for _, p := range prs {
		seenPR[p.Number] = struct{}{}
		items = append(items, PullRequestItem{
			Number:      p.Number,
			Title:       p.Title,
			Kind:        "pull_request",
			State:       strings.ToUpper(p.State),
			URL:         p.HTMLURL,
			Author:      p.User.Login,
			Body:        p.Body,
			HeadBranch:  p.Head.Ref,
			BaseBranch:  p.Base.Ref,
			DiffSummary: formatDiffSummary(p.Additions, p.Deletions, p.ChangedFiles),
			Draft:       p.Draft,
		})
	}
	if includeIssues {
		issURL := fmt.Sprintf("%s/repos/%s/%s/issues?state=open&per_page=%d", base, remote.Owner, remote.Repo, limit)
		var issues []restIssueItem
		if _, err := w.githubDoJSON(ctx, http.MethodGet, issURL, token, nil, &issues); err == nil {
			for _, iss := range issues {
				if iss.PullRequest != nil {
					continue
				}
				if _, exists := seenPR[iss.Number]; exists {
					continue
				}
				items = append(items, PullRequestItem{
					Number: iss.Number,
					Title:  iss.Title,
					Kind:   "issue",
					State:  strings.ToUpper(iss.State),
					URL:    iss.HTMLURL,
					Author: iss.User.Login,
					Body:   iss.Body,
				})
			}
		}
	}
	return items, nil
}
