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

// Implements: DESK-09, SRV-07, SES-64, SES-65, DSK-123

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/retail-cortex/blitz/pkg/engine"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// prWatchInterval is how often the daemon polls watched PRs (SRV-07, DSK-123;
// a variable for tests).
var prWatchInterval = 2 * time.Minute

type prWatchEntry struct {
	workspace string
	sessionID string
	prNumber  int
	cancel    context.CancelFunc

	mu             sync.Mutex
	seenFailures   map[string]string
	seenComments   map[string]struct{}
	wasConflicting bool
}

type prWatcher struct {
	mu      sync.Mutex
	entries map[string]*prWatchEntry // by sessionID
	wg      workGroup
}

func (s *Server) fetchPR(ctx context.Context, w *workspace, prNumber int) (engine.PullRequestStatus, error) {
	if s.prFetch != nil {
		return s.prFetch(ctx, w, prNumber)
	}
	return w.GetPullRequest(ctx, prNumber, "")
}

// setWatchPR enables or disables periodic PR watch polling for sessionID
// (Implements: DESK-09, SRV-07, SES-64, SES-65, DSK-123).
func (s *Server) setWatchPR(w *workspace, sessionID string, prNumber int, watch bool) {
	s.prWatch.mu.Lock()
	if prev, ok := s.prWatch.entries[sessionID]; ok {
		prev.cancel()
		delete(s.prWatch.entries, sessionID)
	}
	if !watch || prNumber <= 0 {
		s.prWatch.mu.Unlock()
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.prWatch.mu.Unlock()
		return
	}
	if s.prWatch.entries == nil {
		s.prWatch.entries = map[string]*prWatchEntry{}
	}
	watchCtx, cancel := context.WithCancel(context.Background())
	entry := &prWatchEntry{
		workspace:    w.Dir(),
		sessionID:    sessionID,
		prNumber:     prNumber,
		cancel:       cancel,
		seenFailures: map[string]string{},
		seenComments: map[string]struct{}{},
	}
	s.prWatch.entries[sessionID] = entry
	s.prWatch.wg.Go("pr-watch:"+sessionID, func() { s.runPRWatchLoop(watchCtx, entry) })
	s.mu.Unlock()
	s.prWatch.mu.Unlock()
}

func (s *Server) stopPRWatch() {
	s.prWatch.mu.Lock()
	for id, entry := range s.prWatch.entries {
		entry.cancel()
		delete(s.prWatch.entries, id)
	}
	s.prWatch.mu.Unlock()
	s.prWatch.wg.Wait()
}

func (s *Server) runPRWatchLoop(ctx context.Context, entry *prWatchEntry) {
	interval := prWatchInterval
	if interval <= 0 {
		interval = 2 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.pollPR(ctx, entry)
		}
	}
}

func (s *Server) pollPR(ctx context.Context, entry *prWatchEntry) {
	if ctx.Err() != nil {
		return
	}
	w, ok := s.lookupOpenWorkspace(entry.workspace)
	if !ok {
		var err error
		w, err = s.workspace(ctx, entry.workspace)
		if err != nil {
			slog.Warn("pr watch: open workspace failed", "workspace", entry.workspace, "session", entry.sessionID, "pr", entry.prNumber, "error", err)
			return
		}
	}
	status, err := s.fetchPR(ctx, w, entry.prNumber)
	if err != nil {
		slog.Warn("pr watch: fetch failed", "workspace", entry.workspace, "session", entry.sessionID, "pr", entry.prNumber, "error", err)
		return
	}
	pr := status.PullRequest
	if pr == nil {
		return
	}
	if strings.EqualFold(pr.State, "MERGED") || strings.EqualFold(pr.State, "CLOSED") {
		_, _, _ = w.SetSessionPullRequest(entry.sessionID, entry.prNumber, false)
		s.stopSinglePRWatch(entry)
		return
	}

	newFailures, newConflict, newComments := entry.diff(pr)
	if len(newFailures) == 0 && !newConflict && len(newComments) == 0 {
		return
	}
	// Do not overlap with an already running turn; retry on the next tick.
	if w.Busy() {
		return
	}

	prompt := formatPRWatchPrompt(pr, newFailures, newConflict, newComments)
	turnID := newPRWatchTurnID()
	// Wake a snoozed session when PR watch detects a new external event (Implements: DESK-10, SES-62).
	w.WakeSnoozedSession(entry.sessionID)
	if _, err := s.liveTurn(ctx, w, &pb.RunTurnRequest{
		Workspace: entry.workspace,
		SessionId: entry.sessionID,
		TurnId:    turnID,
		Turn:      &pb.Turn{Text: prompt},
	}); err != nil {
		slog.Warn("pr watch: start live turn failed", "workspace", entry.workspace, "session", entry.sessionID, "pr", entry.prNumber, "error", err)
		return
	}
	entry.markHandled(pr, newFailures, newConflict, newComments)
}

func (s *Server) stopSinglePRWatch(entry *prWatchEntry) {
	s.prWatch.mu.Lock()
	if cur := s.prWatch.entries[entry.sessionID]; cur == entry {
		delete(s.prWatch.entries, entry.sessionID)
	}
	s.prWatch.mu.Unlock()
	entry.cancel()
}

func (e *prWatchEntry) diff(pr *engine.PullRequestInfo) (failures []engine.PullRequestCheck, conflict bool, comments []engine.PullRequestComment) {
	e.mu.Lock()
	defer e.mu.Unlock()

	passing := map[string]struct{}{}
	for _, c := range pr.Checks {
		if isFailingCheck(c) {
			sig := checkFailureSig(c)
			if e.seenFailures[c.Name] != sig {
				failures = append(failures, c)
			}
		} else if strings.EqualFold(c.Conclusion, "success") {
			passing[c.Name] = struct{}{}
		}
	}
	// Clear recovered checks so a future regression triggers again.
	for name := range passing {
		delete(e.seenFailures, name)
	}

	if strings.EqualFold(pr.Mergeable, "CONFLICTING") {
		if !e.wasConflicting {
			conflict = true
		}
	} else if strings.EqualFold(pr.Mergeable, "MERGEABLE") {
		e.wasConflicting = false
	}

	for _, c := range pr.Comments {
		if c.Resolved || strings.TrimSpace(c.Body) == "" {
			continue
		}
		key := prCommentKey(c)
		if _, seen := e.seenComments[key]; !seen {
			comments = append(comments, c)
		}
	}
	return failures, conflict, comments
}

func (e *prWatchEntry) markHandled(pr *engine.PullRequestInfo, failures []engine.PullRequestCheck, conflict bool, comments []engine.PullRequestComment) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, c := range failures {
		e.seenFailures[c.Name] = checkFailureSig(c)
	}
	if conflict {
		e.wasConflicting = true
	}
	for _, c := range comments {
		e.seenComments[prCommentKey(c)] = struct{}{}
	}
	_ = pr
}

func isFailingCheck(c engine.PullRequestCheck) bool {
	switch strings.ToLower(strings.TrimSpace(c.Conclusion)) {
	case "failure", "timed_out", "action_required", "startup_failure":
		return true
	}
	return false
}

func checkFailureSig(c engine.PullRequestCheck) string {
	return strings.ToLower(strings.TrimSpace(c.Conclusion)) + "|" + strings.TrimSpace(c.Summary)
}

func prCommentKey(c engine.PullRequestComment) string {
	if c.ID != "" {
		return c.ID
	}
	return fmt.Sprintf("%s|%s:%d|%s", c.Author, c.Path, c.Line, strings.TrimSpace(c.Body))
}

func newPRWatchTurnID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "prwatch-" + hex.EncodeToString(b[:])
}

// formatPRWatchPrompt builds the structured remediation prompt sent to a
// session's liveTurn when PR Watch detects failures, merge conflicts, or new
// review comments (Implements: DESK-09, SRV-07, SES-65, DSK-123).
func formatPRWatchPrompt(pr *engine.PullRequestInfo, failures []engine.PullRequestCheck, conflict bool, comments []engine.PullRequestComment) string {
	var b strings.Builder
	fmt.Fprintf(&b, "PR Watch detected updates on PR #%d (%s)", pr.Number, pr.Title)
	if pr.URL != "" {
		fmt.Fprintf(&b, " <%s>", pr.URL)
	}
	b.WriteString(".\n")
	if pr.HeadBranch != "" && pr.BaseBranch != "" {
		fmt.Fprintf(&b, "Branch: `%s` -> `%s`\n", pr.HeadBranch, pr.BaseBranch)
	}
	if len(failures) > 0 {
		b.WriteString("\n## Failing CI Checks\n")
		for _, c := range failures {
			fmt.Fprintf(&b, "- **%s** (%s)", c.Name, c.Conclusion)
			if c.DetailsURL != "" {
				fmt.Fprintf(&b, " — %s", c.DetailsURL)
			}
			b.WriteString("\n")
			if s := strings.TrimSpace(c.Summary); s != "" {
				fmt.Fprintf(&b, "  ```\n  %s\n  ```\n", s)
			}
		}
	}
	if conflict {
		b.WriteString("\n## Merge Conflicts\n")
		fmt.Fprintf(&b, "- PR #%d currently has merge conflicts against `%s`. Rebase or merge `%s`, resolve conflicts, and verify tests pass.\n", pr.Number, pr.BaseBranch, pr.BaseBranch)
	}
	if len(comments) > 0 {
		b.WriteString("\n## New Review Comments\n")
		for _, c := range comments {
			loc := ""
			if c.Path != "" {
				if c.Line > 0 {
					loc = fmt.Sprintf(" (`%s:%d`)", c.Path, c.Line)
				} else {
					loc = fmt.Sprintf(" (`%s`)", c.Path)
				}
			}
			author := c.Author
			if author == "" {
				author = "reviewer"
			}
			fmt.Fprintf(&b, "- **%s**%s: %s\n", author, loc, strings.TrimSpace(c.Body))
		}
	}
	b.WriteString("\nPlease investigate these items, fix the code and tests as needed, and summarize what you changed.")
	return b.String()
}
