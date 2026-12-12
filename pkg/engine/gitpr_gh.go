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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	ghHookMu sync.RWMutex
	// ghRun executes the `gh` CLI in dir; replaced in tests.
	ghRun = defaultGHRun
	// ghLookPath locates `gh` on PATH; replaced in tests.
	ghLookPath = exec.LookPath
)

func defaultGHRun(ctx context.Context, dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir = dir
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		if msg != "" {
			return out.Bytes(), fmt.Errorf("%w: %s", err, msg)
		}
		return out.Bytes(), err
	}
	return out.Bytes(), nil
}

func runGH(ctx context.Context, dir string, args ...string) ([]byte, error) {
	ghHookMu.RLock()
	fn := ghRun
	ghHookMu.RUnlock()
	return fn(ctx, dir, args...)
}

func lookGH() (string, error) {
	ghHookMu.RLock()
	fn := ghLookPath
	ghHookMu.RUnlock()
	return fn("gh")
}

func (w *Workspace) ghAuthenticated(ctx context.Context, host string) bool {
	if _, err := lookGH(); err != nil {
		return false
	}
	args := []string{"auth", "status"}
	if host != "" {
		if strings.HasPrefix(host, "-") {
			return false
		}
		args = append(args, "--hostname="+host)
	}
	_, err := runGH(ctx, w.Dir(), args...)
	return err == nil
}

type ghAuthor struct {
	Login string `json:"login"`
}

type ghStatusCheck struct {
	TypeName    string `json:"__typename"`
	Name        string `json:"name"`
	Context     string `json:"context"`
	Status      string `json:"status"`
	State       string `json:"state"`
	Conclusion  string `json:"conclusion"`
	DetailsURL  string `json:"detailsUrl"`
	TargetURL   string `json:"targetUrl"`
	Description string `json:"description"`
}

type ghComment struct {
	ID        string    `json:"id"`
	Author    ghAuthor  `json:"author"`
	Body      string    `json:"body"`
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"createdAt"`
}

type ghReview struct {
	ID          string    `json:"id"`
	Author      ghAuthor  `json:"author"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	SubmittedAt time.Time `json:"submittedAt"`
}

type ghPRView struct {
	Number            int             `json:"number"`
	Title             string          `json:"title"`
	Body              string          `json:"body"`
	URL               string          `json:"url"`
	State             string          `json:"state"`
	IsDraft           bool            `json:"isDraft"`
	HeadRefName       string          `json:"headRefName"`
	BaseRefName       string          `json:"baseRefName"`
	Author            ghAuthor        `json:"author"`
	ReviewDecision    string          `json:"reviewDecision"`
	Mergeable         string          `json:"mergeable"`
	Additions         int             `json:"additions"`
	Deletions         int             `json:"deletions"`
	ChangedFiles      int             `json:"changedFiles"`
	UpdatedAt         time.Time       `json:"updatedAt"`
	StatusCheckRollup []ghStatusCheck `json:"statusCheckRollup"`
	Comments          []ghComment     `json:"comments"`
	Reviews           []ghReview      `json:"reviews"`
}

type ghIssueView struct {
	Number int      `json:"number"`
	Title  string   `json:"title"`
	Body   string   `json:"body"`
	URL    string   `json:"url"`
	State  string   `json:"state"`
	Author ghAuthor `json:"author"`
}

var prURLNumberRe = regexp.MustCompile(`/pull/(\d+)\b`)

func (w *Workspace) ghGetPullRequest(ctx context.Context, remote githubRemote, number int) (*PullRequestInfo, error) {
	args := []string{"pr", "view"}
	if number > 0 {
		args = append(args, strconv.Itoa(number))
	}
	args = append(args, "--json=number,title,body,url,state,isDraft,headRefName,baseRefName,author,reviewDecision,mergeable,additions,deletions,changedFiles,statusCheckRollup,comments,reviews,updatedAt")
	out, err := runGH(ctx, w.Dir(), args...)
	if err != nil {
		if isGHPRNotFound(err) {
			return nil, ErrPRNotFound
		}
		return nil, err
	}
	var raw ghPRView
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("parse gh pr view: %w", err)
	}
	info := ghPRViewToInfo(raw)
	info.Comments = append(info.Comments, w.ghFetchInlineComments(ctx, remote, raw.Number)...)
	return info, nil
}

func isGHPRNotFound(err error) bool {
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "no pull requests found") ||
		strings.Contains(low, "could not resolve to a pullrequest") ||
		strings.Contains(low, "not found")
}

func ghPRViewToInfo(raw ghPRView) *PullRequestInfo {
	return &PullRequestInfo{
		Number:         raw.Number,
		Title:          raw.Title,
		Body:           raw.Body,
		URL:            raw.URL,
		State:          strings.ToUpper(raw.State),
		Draft:          raw.IsDraft,
		HeadBranch:     raw.HeadRefName,
		BaseBranch:     raw.BaseRefName,
		Author:         raw.Author.Login,
		ReviewDecision: strings.ToUpper(raw.ReviewDecision),
		Mergeable:      strings.ToUpper(raw.Mergeable),
		DiffSummary:    formatDiffSummary(raw.Additions, raw.Deletions, raw.ChangedFiles),
		Checks:         ghChecksToPR(raw.StatusCheckRollup),
		Comments:       ghCommentsToPR(raw.Comments, raw.Reviews),
		Updated:        raw.UpdatedAt,
	}
}

func ghChecksToPR(raw []ghStatusCheck) []PullRequestCheck {
	if len(raw) == 0 {
		return nil
	}
	checks := make([]PullRequestCheck, 0, len(raw))
	for _, c := range raw {
		name := c.Name
		if name == "" {
			name = c.Context
		}
		status := strings.ToLower(c.Status)
		conclusion := strings.ToLower(c.Conclusion)
		if status == "" && c.State != "" {
			status, conclusion = mapCommitStatusState(c.State)
		}
		details := c.DetailsURL
		if details == "" {
			details = c.TargetURL
		}
		checks = append(checks, PullRequestCheck{
			Name:       name,
			Status:     status,
			Conclusion: conclusion,
			DetailsURL: details,
			Summary:    c.Description,
		})
	}
	return checks
}

func ghCommentsToPR(comments []ghComment, reviews []ghReview) []PullRequestComment {
	var out []PullRequestComment
	for _, c := range comments {
		if strings.TrimSpace(c.Body) == "" {
			continue
		}
		out = append(out, PullRequestComment{
			ID:      c.ID,
			Author:  c.Author.Login,
			Body:    c.Body,
			URL:     c.URL,
			Created: c.CreatedAt,
		})
	}
	for _, r := range reviews {
		if strings.TrimSpace(r.Body) == "" {
			continue
		}
		out = append(out, PullRequestComment{
			ID:      "review-" + r.ID,
			Author:  r.Author.Login,
			Body:    r.Body,
			Created: r.SubmittedAt,
		})
	}
	return out
}

// ghFetchInlineComments performs a best-effort fetch of inline PR review comments via `gh api`.
func (w *Workspace) ghFetchInlineComments(ctx context.Context, remote githubRemote, number int) []PullRequestComment {
	if remote.Owner == "" || remote.Repo == "" || number <= 0 {
		return nil
	}
	endpoint := fmt.Sprintf("repos/%s/%s/pulls/%d/comments", url.PathEscape(remote.Owner), url.PathEscape(remote.Repo), number)
	cOut, err := runGH(ctx, w.Dir(), "api", endpoint)
	if err != nil {
		return nil
	}
	var inline []restReviewComment
	if json.Unmarshal(cOut, &inline) != nil {
		return nil
	}
	out := make([]PullRequestComment, 0, len(inline))
	for _, ic := range inline {
		out = append(out, restReviewCommentToPR(ic))
	}
	return out
}

func (w *Workspace) ghCreatePullRequest(ctx context.Context, remote githubRemote, title, body, base string, draft bool) (*PullRequestInfo, error) {
	if base != "" {
		if err := validatePRRef(base); err != nil {
			return nil, err
		}
	}
	args := []string{"pr", "create", "--title=" + title, "--body=" + body}
	if base != "" {
		args = append(args, "--base="+base)
	}
	if draft {
		args = append(args, "--draft")
	}
	out, err := runGH(ctx, w.Dir(), args...)
	if err != nil {
		return nil, err
	}
	text := strings.TrimSpace(string(out))
	num := 0
	if m := prURLNumberRe.FindStringSubmatch(text); len(m) == 2 {
		num, _ = strconv.Atoi(m[1])
	}
	if pr, err := w.ghGetPullRequest(ctx, remote, num); err == nil {
		return pr, nil
	}
	return &PullRequestInfo{
		Number:     num,
		Title:      title,
		Body:       body,
		URL:        text,
		State:      "OPEN",
		Draft:      draft,
		BaseBranch: base,
	}, nil
}

func (w *Workspace) ghListPullRequests(ctx context.Context, limit int, includeIssues bool) ([]PullRequestItem, error) {
	prOut, err := runGH(ctx, w.Dir(), "pr", "list", "--state=open", "--limit="+strconv.Itoa(limit),
		"--json=number,title,url,state,isDraft,author,body,headRefName,baseRefName,additions,deletions,changedFiles")
	if err != nil {
		return nil, err
	}
	var prs []ghPRView
	if err := json.Unmarshal(prOut, &prs); err != nil {
		return nil, fmt.Errorf("parse gh pr list: %w", err)
	}
	items := make([]PullRequestItem, 0, len(prs))
	for _, p := range prs {
		items = append(items, PullRequestItem{
			Number:      p.Number,
			Title:       p.Title,
			Kind:        "pull_request",
			State:       strings.ToUpper(p.State),
			URL:         p.URL,
			Author:      p.Author.Login,
			Body:        p.Body,
			HeadBranch:  p.HeadRefName,
			BaseBranch:  p.BaseRefName,
			DiffSummary: formatDiffSummary(p.Additions, p.Deletions, p.ChangedFiles),
			Draft:       p.IsDraft,
		})
	}
	if includeIssues {
		items = append(items, w.ghListIssues(ctx, limit)...)
	}
	return items, nil
}

func (w *Workspace) ghListIssues(ctx context.Context, limit int) []PullRequestItem {
	issOut, err := runGH(ctx, w.Dir(), "issue", "list", "--state=open", "--limit="+strconv.Itoa(limit),
		"--json=number,title,url,state,author,body")
	if err != nil {
		return nil
	}
	var issues []ghIssueView
	if json.Unmarshal(issOut, &issues) != nil {
		return nil
	}
	items := make([]PullRequestItem, 0, len(issues))
	for _, iss := range issues {
		items = append(items, PullRequestItem{
			Number: iss.Number,
			Title:  iss.Title,
			Kind:   "issue",
			State:  strings.ToUpper(iss.State),
			URL:    iss.URL,
			Author: iss.Author.Login,
			Body:   iss.Body,
		})
	}
	return items
}

func formatDiffSummary(additions, deletions, changedFiles int) string {
	if additions == 0 && deletions == 0 && changedFiles == 0 {
		return ""
	}
	if changedFiles > 0 {
		unit := "files"
		if changedFiles == 1 {
			unit = "file"
		}
		return fmt.Sprintf("+%d -%d across %d %s", additions, deletions, changedFiles, unit)
	}
	return fmt.Sprintf("+%d -%d", additions, deletions)
}

func mapCommitStatusState(state string) (status, conclusion string) {
	switch strings.ToUpper(state) {
	case "SUCCESS":
		return "completed", "success"
	case "FAILURE", "ERROR":
		return "completed", "failure"
	case "PENDING", "EXPECTED":
		return "in_progress", ""
	default:
		return strings.ToLower(state), ""
	}
}

func filterPullRequestItems(items []PullRequestItem, query string, limit int) []PullRequestItem {
	q := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(query), "#"))
	out := make([]PullRequestItem, 0, len(items))
	for _, it := range items {
		if q != "" {
			num := strconv.Itoa(it.Number)
			if !strings.HasPrefix(num, q) &&
				!strings.Contains(strings.ToLower(it.Title), q) &&
				!strings.Contains(strings.ToLower(it.HeadBranch), q) {
				continue
			}
		}
		out = append(out, it)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Number != out[j].Number {
			return out[i].Number > out[j].Number
		}
		return out[i].Kind == "pull_request" && out[j].Kind != "pull_request"
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}
