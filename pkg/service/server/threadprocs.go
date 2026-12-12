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
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// Implements: PR-02

const (
	// threadProcIDBase is the base ID for thread processes so allocated IDs
	// (1_000_001+) stay positive and never collide with ProcessManager's
	// sequential shell process IDs (1, 2, ...).
	threadProcIDBase = 1_000_000

	// maxThreadNameRunes bounds the subject portion of shortThreadName.
	maxThreadNameRunes = 52

	// maxWorktreeLabelRunes bounds the worktree tag in shortThreadName.
	maxWorktreeLabelRunes = 24

	// maxFinishedThreadProcs retains recently ended threads for GetProcessOutput
	// and KillProcess calls that race with thread completion.
	maxFinishedThreadProcs = 16

	// threadKillWait bounds how long KillProcess waits for a cancelled thread
	// to exit.
	threadKillWait = 5 * time.Second
)

type threadProcKind int

const (
	threadKindForeground threadProcKind = iota
	threadKindLive
	threadKindBackground
	threadKindPRWatch
)

type threadProcSpec struct {
	workspace string
	sessionID string
	prompt    string
	title     string
	worktree  string
	prNumber  int
	kind      threadProcKind
	cancel    func()
}

type threadProc struct {
	id        int
	workspace string
	prompt    string
	kind      threadProcKind
	started   time.Time
	cancel    func()
	done      chan struct{}

	mu        sync.Mutex
	sessionID string
	title     string
	worktree  string
	prNumber  int
	command   string
	running   bool
	status    string
	exitCode  int
	ended     time.Time
	errText   string
	textBuf   strings.Builder
	recent    []string
}

// threadProcs tracks active (and recently finished) blitzd threads so they
// appear alongside shell background processes in blitzd's process table
// (Implements: PR-02).
type threadProcs struct {
	mu            sync.Mutex
	next          int
	active        map[int]*threadProc
	finished      map[int]*threadProc
	finishedOrder []int
}

func (t *threadProcs) start(spec threadProcSpec) *threadProc {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	t.next++
	id := threadProcIDBase + t.next
	if t.active == nil {
		t.active = map[int]*threadProc{}
	}
	tp := &threadProc{
		id:        id,
		workspace: spec.workspace,
		prompt:    strings.TrimSpace(spec.prompt),
		kind:      spec.kind,
		started:   time.Now(),
		cancel:    spec.cancel,
		done:      make(chan struct{}),
		sessionID: strings.TrimSpace(spec.sessionID),
		title:     strings.TrimSpace(spec.title),
		worktree:  strings.TrimSpace(spec.worktree),
		prNumber:  spec.prNumber,
		command:   shortThreadName(spec.kind, spec.worktree, spec.prNumber, spec.title, spec.prompt),
		running:   true,
		status:    "running",
	}
	t.active[id] = tp
	t.mu.Unlock()
	return tp
}

// setSession updates the session ID (and optional metadata) once a detached
// background thread creates or resolves its session.
func (t *threadProcs) setSession(tp *threadProc, sessionID, title, worktree string, prNumber int) bool {
	if t == nil || tp == nil {
		return false
	}
	tp.mu.Lock()
	defer tp.mu.Unlock()
	changed := false
	if sid := strings.TrimSpace(sessionID); sid != "" && tp.sessionID != sid {
		tp.sessionID = sid
		changed = true
	}
	if title = strings.TrimSpace(title); title != "" && tp.title == "" {
		tp.title = title
		changed = true
	}
	if worktree = strings.TrimSpace(worktree); worktree != "" && tp.worktree == "" {
		tp.worktree = worktree
		changed = true
	}
	if prNumber > 0 && tp.prNumber == 0 {
		tp.prNumber = prNumber
		changed = true
	}
	if changed {
		tp.command = shortThreadName(tp.kind, tp.worktree, tp.prNumber, tp.title, tp.prompt)
	}
	return changed
}

// finish marks tp as ended, removes it from the active set, retains a bounded
// finished snapshot for trailing output lookups, and closes tp.done.
// It returns true on the first call that transitions tp out of running.
func (t *threadProcs) finish(tp *threadProc, status string, err error) bool {
	if t == nil || tp == nil {
		return false
	}
	tp.mu.Lock()
	if !tp.running {
		tp.mu.Unlock()
		return false
	}
	tp.flushTextLocked()
	tp.running = false
	tp.ended = time.Now()
	if status == "" {
		if err != nil {
			status = "failed"
		} else {
			status = "done"
		}
	}
	tp.status = status
	switch status {
	case "done":
		tp.exitCode = 0
	case "stopped":
		tp.exitCode = -1
	default:
		tp.exitCode = 1
	}
	if err != nil {
		tp.errText = err.Error()
	}
	tp.mu.Unlock()

	t.mu.Lock()
	delete(t.active, tp.id)
	if t.finished == nil {
		t.finished = map[int]*threadProc{}
	}
	t.finished[tp.id] = tp
	t.finishedOrder = append(t.finishedOrder, tp.id)
	for len(t.finishedOrder) > maxFinishedThreadProcs {
		oldest := t.finishedOrder[0]
		t.finishedOrder = t.finishedOrder[1:]
		delete(t.finished, oldest)
	}
	t.mu.Unlock()

	close(tp.done)
	return true
}

func (tp *threadProc) info() api.ProcessInfo {
	if tp == nil {
		return api.ProcessInfo{}
	}
	tp.mu.Lock()
	defer tp.mu.Unlock()
	end := time.Now()
	if !tp.running && !tp.ended.IsZero() {
		end = tp.ended
	}
	return api.ProcessInfo{
		ID:        tp.id,
		Command:   tp.command,
		Running:   tp.running,
		ExitCode:  tp.exitCode,
		RuntimeMs: max(0, end.Sub(tp.started).Milliseconds()),
		Session:   tp.sessionID,
	}
}

func (t *threadProcs) running(dir string) []*pb.WorkspaceProcess {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	list := make([]*threadProc, 0, len(t.active))
	for _, tp := range t.active {
		if dir == "" || tp.workspace == dir {
			list = append(list, tp)
		}
	}
	t.mu.Unlock()

	slices.SortFunc(list, func(a, b *threadProc) int {
		if c := strings.Compare(a.workspace, b.workspace); c != 0 {
			return c
		}
		return cmp.Compare(a.id, b.id)
	})
	out := make([]*pb.WorkspaceProcess, 0, len(list))
	for _, tp := range list {
		info := tp.info()
		if !info.Running {
			continue
		}
		out = append(out, &pb.WorkspaceProcess{Workspace: tp.workspace, Process: processMsg(info)})
	}
	return out
}

func (t *threadProcs) listIn(dir string, sessions []string) []api.ProcessInfo {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	list := make([]*threadProc, 0, len(t.active))
	for _, tp := range t.active {
		if tp.workspace == dir {
			list = append(list, tp)
		}
	}
	t.mu.Unlock()

	slices.SortFunc(list, func(a, b *threadProc) int { return cmp.Compare(a.id, b.id) })
	out := make([]api.ProcessInfo, 0, len(list))
	for _, tp := range list {
		info := tp.info()
		if info.Running && slices.Contains(sessions, info.Session) {
			out = append(out, info)
		}
	}
	return out
}

func (t *threadProcs) lookup(dir string, id int, sessions []string, anySession bool) (*threadProc, error) {
	if t == nil {
		return nil, fmt.Errorf("%w: %d", api.ErrUnknownProcess, id)
	}
	t.mu.Lock()
	tp := t.active[id]
	if tp == nil {
		tp = t.finished[id]
	}
	t.mu.Unlock()
	if tp == nil || tp.workspace != dir {
		return nil, fmt.Errorf("%w: %d", api.ErrUnknownProcess, id)
	}
	if !anySession {
		tp.mu.Lock()
		sid := tp.sessionID
		tp.mu.Unlock()
		if !slices.Contains(sessions, sid) {
			return nil, fmt.Errorf("%w: %d", api.ErrUnknownProcess, id)
		}
	}
	return tp, nil
}

func (t *threadProcs) output(dir string, id int, sessions []string, anySession bool) (string, api.ProcessInfo, error) {
	tp, err := t.lookup(dir, id, sessions, anySession)
	if err != nil {
		return "", api.ProcessInfo{}, err
	}
	text, info := tp.formatOutput()
	return text, info, nil
}

func (t *threadProcs) kill(ctx context.Context, dir string, id int, sessions []string, anySession bool) (api.ProcessInfo, error) {
	tp, err := t.lookup(dir, id, sessions, anySession)
	if err != nil {
		return api.ProcessInfo{}, err
	}
	if tp.cancel != nil {
		tp.cancel()
	}
	timer := time.NewTimer(threadKillWait)
	defer timer.Stop()
	select {
	case <-tp.done:
	case <-ctx.Done():
		return tp.info(), ctx.Err()
	case <-timer.C:
		return tp.info(), fmt.Errorf("thread process %d did not exit after kill", id)
	}
	return tp.info(), nil
}

// shortThreadName formats a concise, single-line human-readable label for a
// thread process in blitzd's process table (Implements: PR-02).
func shortThreadName(kind threadProcKind, worktree string, prNumber int, title, prompt string) string {
	var prefix string
	switch {
	case kind == threadKindPRWatch:
		if prNumber > 0 {
			prefix = fmt.Sprintf("thread (pr #%d)", prNumber)
		} else {
			prefix = "thread (pr)"
		}
	case normalizeInline(worktree) != "":
		wt := truncateRunes(normalizeInline(worktree), maxWorktreeLabelRunes)
		prefix = fmt.Sprintf("thread (wt: %s)", wt)
	case kind == threadKindBackground:
		prefix = "thread (bg)"
	default:
		prefix = "thread"
	}

	subject := firstLineInline(title)
	if subject == "" {
		if kind == threadKindPRWatch {
			subject = extractPRWatchSubject(prompt)
		}
		if subject == "" {
			subject = firstLineInline(prompt)
		}
	}
	if subject == "" {
		return prefix
	}
	return prefix + ": " + truncateRunes(subject, maxThreadNameRunes)
}

var prNumberRe = regexp.MustCompile(`\bPR #(\d+)\b`)
var prWatchHeaderRe = regexp.MustCompile(`^PR Watch detected updates on PR #\d+\s*\(([^)]+)\)`)

func parsePRNumber(prompt string) int {
	m := prNumberRe.FindStringSubmatch(prompt)
	if len(m) < 2 {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

func extractPRWatchSubject(prompt string) string {
	line := firstLineInline(prompt)
	if m := prWatchHeaderRe.FindStringSubmatch(line); len(m) >= 2 {
		return normalizeInline(m[1])
	}
	return line
}

func firstLineInline(s string) string {
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if trimmed := normalizeInline(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func normalizeInline(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	return strings.TrimRight(string(runes[:maxRunes-1]), " ") + "…"
}

// sessionMeta resolves the session ID, title, worktree label, and PR number
// for sessionID in w (falling back to the active session when sessionID == "").
func sessionMeta(w *workspace, sessionID string) (resolvedID, title, worktree string, prNumber int) {
	sid := strings.TrimSpace(sessionID)
	if w == nil || w.Workspace == nil {
		return sid, "", "", 0
	}
	if active, ok := w.ActiveSession(); ok && (sid == "" || active.ID == sid) {
		return active.ID, active.Title, cmp.Or(active.Worktree, active.WorktreeBranch), active.PRNumber
	}
	if sid == "" {
		return "", "", "", 0
	}
	if list, err := w.ListSessions(false); err == nil {
		for _, s := range list {
			if s.ID == sid {
				return s.ID, s.Title, cmp.Or(s.Worktree, s.WorktreeBranch), s.PRNumber
			}
		}
	}
	return sid, "", "", 0
}
