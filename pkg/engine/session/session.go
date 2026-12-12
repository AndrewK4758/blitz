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

// Package session stores conversations: each session's metadata and its
// messages and events on disk, snapshots to branch from, search over a
// session's history, and the store ADK reads the conversation from
// (spec_017_sessions).
package session

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"

	"github.com/retail-cortex/blitz/pkg/engine/jsonl"
	"github.com/retail-cortex/blitz/pkg/engine/optimizer"
	"github.com/retail-cortex/blitz/pkg/engine/tiers"

	"github.com/retail-cortex/blitz/pkg/atomicfile"
)

// Session transcripts can contain secrets pasted by the user or echoed by
// tools, so everything is written owner-only.
const (
	dirPerm  = 0o700
	filePerm = 0o600

	metaSuffix     = ".meta.json"
	messagesSuffix = ".jsonl"
	legacySuffix   = ".json"
)

// sessionSuffixes are every file a session has, metadata first, so a
// session being removed stops being listed even if a later removal fails.
var sessionSuffixes = []string{metaSuffix, messagesSuffix, eventsSuffix, subagentsSuffix, usageSuffix, legacySuffix}

var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ErrInvalidID is returned for session IDs that could escape the storage directory.
var ErrInvalidID = errors.New("invalid session id")

// What started a session (SessionRecord.Origin); a chat has none.
const (
	OriginWorker     = "worker"     // a worker's run, scheduled or not
	OriginBackground = "background" // a detached run (blitz --bg)
	OriginEval       = "eval"       // an eval's case (deleted once it's scored)
)

// Lifecycle states for a session (Implements: DESK-10, SES-62, SES-63).
const (
	LifecycleActive  = ""
	LifecycleSnoozed = "snoozed"
	LifecycleSettled = "settled"
)

// nowFunc returns the current time (overridden in tests).
var nowFunc = time.Now

// ValidateLifecycle reports whether state is a valid session lifecycle value
// ("" active, "snoozed", or "settled"; Implements: DESK-10, SES-62, SES-63).
func ValidateLifecycle(state string) error {
	switch state {
	case LifecycleActive, LifecycleSnoozed, LifecycleSettled:
		return nil
	default:
		return fmt.Errorf("%w: %q", api.ErrInvalidLifecycle, state)
	}
}

// LifecycleUpdate describes partial or full updates to a session's lifecycle
// metadata (Implements: DESK-10, SES-62, SES-63).
type LifecycleUpdate struct {
	Pinned      *bool
	Lifecycle   *string
	SnoozeUntil *time.Time
}

func isSnoozeExpired(rec *SessionRecord, now time.Time) bool {
	return rec != nil && rec.Lifecycle == LifecycleSnoozed && !rec.SnoozeUntil.IsZero() && !rec.SnoozeUntil.After(now)
}

// SessionRecord holds persistent metadata and chat history for a session.
type SessionRecord struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Agent        string    `json:"agent"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	MessageCount int       `json:"message_count"`
	// Workspace is the canonical workspace directory the session belongs to;
	// empty for sessions created before sessions were workspace-scoped.
	Workspace string `json:"workspace,omitempty"`
	// LastTurn identifies the trace of the most recent turn so the next one,
	// even in a later process, can link to it. Empty with telemetry off.
	LastTurn *TurnRef `json:"last_turn,omitempty"`
	// Usage is the session's usage so far (calls, tokens, cost, the last
	// prompt's size), kept after each model call so it survives a restart.
	Usage *api.Usage `json:"usage,omitempty"`
	// Model is the conversation's own model (a model reference, such as
	// anthropic/claude-opus-5-5), set by /model; "" runs it on the
	// workspace's (spec_056_conversation_adapters CA-100).
	Model string `json:"model,omitempty"`
	// Optimizer is the conversation's prompt and context optimizer
	// settings, set by /optimize; nil leaves it off (.agents/specs/008
	// OPT-01).
	Optimizer *optimizer.Settings `json:"optimizer,omitempty"`
	// Tiers is the conversation's model tiering overrides, set by /tiers;
	// nil defers to global [tiers] settings (.agents/specs/009 TIER-01).
	Tiers *tiers.Settings `json:"tiers,omitempty"`
	// Name labels a snapshot saved with /session save; "" otherwise.
	Name string `json:"name,omitempty"`
	// From is the session this one was copied from: the saved session for
	// a snapshot, the snapshot for a session started from one.
	From string `json:"from,omitempty"`
	// MovedFrom is the workspace the session was in before /cd moved it
	// here, and MovedAt how many messages it had then: prompts before
	// that were in the other workspace.
	MovedFrom string `json:"moved_from,omitempty"`
	MovedAt   int    `json:"moved_at,omitempty"`
	// Origin is what started the session: OriginWorker, OriginBackground,
	// or "" for a chat.
	Origin string `json:"origin,omitempty"`
	// Worktree, WorktreePath, and WorktreeBranch bind a session to an
	// isolated git worktree (<repo>/.blitz/worktrees/<name> on blitz/<name>;
	// Implements: DESK-07, SRV-06, SES-60).
	Worktree       string `json:"worktree,omitempty"`
	WorktreePath   string `json:"worktree_path,omitempty"`
	WorktreeBranch string `json:"worktree_branch,omitempty"`
	// PRNumber and WatchPR associate a session with a GitHub pull request and
	// enable daemon PR watch polling (Implements: DESK-09, SRV-07, SES-64, SES-65).
	PRNumber int  `json:"pr_number,omitempty"`
	WatchPR  bool `json:"watch_pr,omitempty"`
	// Pinned, Lifecycle, and SnoozeUntil track sidebar thread lifecycle state
	// ("" active, "snoozed", "settled"; Implements: DESK-10, SES-62, SES-63).
	Pinned      bool      `json:"pinned,omitempty"`
	Lifecycle   string    `json:"lifecycle,omitempty"`
	SnoozeUntil time.Time `json:"snooze_until,omitzero"`
	// Messages is populated by Load and for the active session; List leaves it
	// empty and reports MessageCount instead.
	Messages []Message `json:"messages,omitempty"`
}

// Message represents a single chat turn.
type Message struct {
	Role      string    `json:"role"` // "user", "model", "tool"
	Content   string    `json:"content"`
	Timestamp time.Time `json:"timestamp"`
	// Kind tells user messages apart: "" for a prompt, KindSteer for a
	// message sent while a turn ran, KindHook for a stop hook's request.
	// Only prompts are rewind points.
	Kind string `json:"kind,omitempty"`
	// Events is how many events the session's event log held before this
	// prompt, so rewinding the conversation can cut the log there. Unset for
	// other messages and for prompts recorded by older versions.
	Events *int `json:"events,omitempty"`
}

// Kinds of user message other than prompts.
const (
	KindSteer = "steer"
	KindHook  = "hook"
	KindRule  = "rule" // after-agent rules asking for a revision (spec_041_gates)
	KindPlan  = "plan" // the approved plan's go-ahead
	KindTask  = "task" // a background task that ended (the model's side)
	// KindSpoken is a voice conversation's line, the person's or the
	// voice's (spec_063_voice VOX-16).
	KindSpoken = "spoken"
)

// IsPrompt reports whether m is a prompt the user sent (a rewind point).
func (m Message) IsPrompt() bool { return m.Role == "user" && m.Kind == "" }

// Storage manages persistent sessions on disk. Metadata lives in
// <id>.meta.json (small, rewritten atomically) and messages are appended to
// <id>.jsonl, so adding a message costs O(message) rather than O(session).
type Storage struct {
	mu        sync.RWMutex
	dir       string
	active    *SessionRecord
	workspace string
	// unsaved means the active session hasn't been written yet. A new session
	// is saved with its first message (or a rename), so chats never used leave
	// nothing behind.
	unsaved bool
}

// SetWorkspace records the workspace new sessions belong to.
func (s *Storage) SetWorkspace(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.workspace = dir
}

// Workspace returns the workspace new sessions belong to.
func (s *Storage) Workspace() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.workspace
}

// worktreesDir is the relative directory under a repository root that holds
// Blitz git worktrees (matches pkg/worktree.Dir).
const worktreesDir = ".blitz/worktrees"

// ListWorkspace returns sessions belonging to workspace, newest first.
// Querying a repository root aggregates both main-checkout sessions and
// child worktree sessions under <workspace>/.blitz/worktrees/*
// (Implements: DESK-07, SRV-06, SES-60).
func (s *Storage) ListWorkspace(workspace string) ([]*SessionRecord, error) {
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	var out []*SessionRecord
	for _, r := range all {
		if belongsToWorkspace(r, workspace) {
			out = append(out, r)
		}
	}
	return out, nil
}

// belongsToWorkspace reports whether r belongs directly to workspace or to a
// child Blitz worktree under <workspace>/.blitz/worktrees/* (SES-60).
func belongsToWorkspace(r *SessionRecord, workspace string) bool {
	if r.Workspace == workspace {
		return true
	}
	if workspace == "" {
		return false
	}
	prefix := filepath.Join(filepath.Clean(workspace), filepath.FromSlash(worktreesDir)) + string(filepath.Separator)
	return isChildWorktree(r.Workspace, prefix) || isChildWorktree(r.WorktreePath, prefix)
}

func isChildWorktree(dir, prefix string) bool {
	if dir == "" {
		return false
	}
	clean := filepath.Clean(dir)
	return strings.HasPrefix(clean, prefix) && len(clean) > len(prefix)
}

// NewStorage creates session storage in the specified directory.
func NewStorage(dir string) (*Storage, error) {
	if dir == "" || dir == "~" || strings.HasPrefix(dir, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("resolve home directory: %w", err)
		}
		if dir == "" {
			dir = filepath.Join(home, ".blitz", "sessions")
		} else {
			dir = filepath.Join(home, dir[1:])
		}
	}

	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return nil, fmt.Errorf("failed to create session dir: %w", err)
	}
	// Tighten permissions on directories created by older versions.
	if err := os.Chmod(dir, dirPerm); err != nil {
		return nil, fmt.Errorf("failed to secure session dir: %w", err)
	}
	return &Storage{dir: dir}, nil
}

// NewSessionID returns a collision-resistant session identifier.
func NewSessionID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("session-%s-%s", time.Now().UTC().Format("20060102-150405"), hex.EncodeToString(b[:]))
}

// ValidateID reports whether id is safe to use as a file name component.
func ValidateID(id string) error {
	if !validID.MatchString(id) {
		return fmt.Errorf("%w: %q", ErrInvalidID, id)
	}
	return nil
}

// CreateSession starts a new session and makes it active. With title ""
// the session is named after its first prompt (see AddMessage). It is
// saved with its first message: until then it isn't listed or loadable.
func (s *Storage) CreateSession(id, title, agent string) (*SessionRecord, error) {
	if id == "" {
		id = NewSessionID()
	}
	if err := ValidateID(id); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	rec := &SessionRecord{
		ID:        id,
		Title:     title,
		Agent:     agent,
		CreatedAt: now,
		UpdatedAt: now,
		Workspace: s.workspace,
		Messages:  []Message{},
	}
	s.setActiveLocked(rec)
	s.unsaved = true
	return rec, nil
}

// AddMessage appends a message to the active session.
func (s *Storage) AddMessage(role, content string) error {
	return s.Append(Message{Role: role, Content: content})
}

// Append adds msg (stamped now) to the active session.
func (s *Storage) Append(msg Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil {
		return errors.New("no active session")
	}
	return s.appendLocked(s.active, msg)
}

// AppendTo adds msg (stamped now) to session id, active or not: a turn's
// messages go to the session it runs in, whatever another client (or a
// service that restarted since the session was opened) made active. A
// session with no metadata yet is created under id. A session another
// storage of this process has active is that storage's to write (SES-49a).
func (s *Storage) AppendTo(id string, msg Message) error {
	if err := ValidateID(id); err != nil {
		return err
	}
	if o := s.ownerOf(id); o != nil {
		return o.AppendTo(id, msg)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil && s.active.ID == id {
		return s.appendLocked(s.active, msg)
	}
	rec, err := s.readMeta(id)
	if errors.Is(err, os.ErrNotExist) {
		// Opened but never saved, by a process since restarted: the
		// client still holds the ID, and its conversation starts here.
		now := time.Now()
		rec, err = &SessionRecord{ID: id, CreatedAt: now, UpdatedAt: now, Workspace: s.workspace}, nil
	}
	if err != nil {
		return err
	}
	return s.appendLocked(rec, msg)
}

// appendLocked writes msg to rec's transcript and its metadata. rec is the
// active session (its messages kept in memory) or one read from disk
// (MessageCount only).
func (s *Storage) appendLocked(rec *SessionRecord, msg Message) error {
	msg.Timestamp = time.Now()
	line, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if err := jsonl.Append(s.path(rec.ID, messagesSuffix), filePerm, line); err != nil {
		return err
	}
	if rec == s.active {
		rec.Messages = append(rec.Messages, msg)
		rec.MessageCount = len(rec.Messages)
	} else {
		rec.MessageCount++
	}
	if rec.Title == "" && msg.Role == "user" {
		rec.Title = TitleFrom(msg.Content)
	}
	rec.UpdatedAt = msg.Timestamp
	return s.writeMeta(rec)
}

// Truncate keeps the active session's first n messages and drops the
// rest (rewinding the conversation). The file is replaced atomically.
func (s *Storage) Truncate(n int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil {
		return errors.New("no active session")
	}
	if n < 0 || n > len(s.active.Messages) {
		return fmt.Errorf("truncate to %d of %d messages", n, len(s.active.Messages))
	}
	var buf bytes.Buffer
	for _, m := range s.active.Messages[:n] {
		line, err := json.Marshal(m)
		if err != nil {
			return err
		}
		buf.Write(append(line, '\n'))
	}
	if err := replaceFile(s.path(s.active.ID, messagesSuffix), buf.Bytes()); err != nil {
		return err
	}
	s.active.Messages = slices.Clone(s.active.Messages[:n])
	s.active.MessageCount = n
	s.active.UpdatedAt = time.Now()
	return s.writeMeta(s.active)
}

// replaceFile writes data to path atomically, owner-only.
func replaceFile(path string, data []byte) error { return atomicfile.Write(path, data, filePerm) }

// maxTitle is the longest session title kept, in runes.
const maxTitle = 60

// TitleFrom makes a session title from a prompt: its first non-empty line,
// with whitespace collapsed and long text cut short.
func TitleFrom(prompt string) string {
	for line := range strings.Lines(prompt) {
		if t := strings.Join(strings.Fields(line), " "); t != "" {
			if r := []rune(t); len(r) > maxTitle {
				t = strings.TrimSpace(string(r[:maxTitle-1])) + "…"
			}
			return t
		}
	}
	return ""
}

// Rename sets the active session's title (shown in /session list and the
// terminal title). An empty title is refused.
func (s *Storage) Rename(title string) error {
	title = TitleFrom(title)
	if title == "" {
		return errors.New("empty session name")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil {
		return errors.New("no active session")
	}
	prev := s.active.Title
	s.active.Title = title
	if err := s.writeMeta(s.active); err != nil {
		s.active.Title = prev
		return err
	}
	return nil
}

// Active returns a snapshot of the currently active session, or nil.
// If the active session's snooze timer has expired, it auto-wakes to active
// (Implements: DESK-10, SES-62).
func (s *Storage) Active() *SessionRecord {
	now := nowFunc()
	s.mu.RLock()
	if s.active == nil {
		s.mu.RUnlock()
		return nil
	}
	expired := isSnoozeExpired(s.active, now)
	if !expired {
		cp := *s.active
		cp.Messages = append([]Message(nil), s.active.Messages...)
		s.mu.RUnlock()
		return &cp
	}
	s.mu.RUnlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil {
		return nil
	}
	if isSnoozeExpired(s.active, nowFunc()) {
		s.active.Lifecycle = LifecycleActive
		s.active.SnoozeUntil = time.Time{}
		if !s.unsaved {
			_ = s.writeMeta(s.active)
		}
	}
	cp := *s.active
	cp.Messages = append([]Message(nil), s.active.Messages...)
	return &cp
}

// Load loads a session by ID and makes it active.
func (s *Storage) Load(id string) (*SessionRecord, error) {
	if err := ValidateID(id); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.readMeta(id)
	if errors.Is(err, os.ErrNotExist) {
		rec, err = s.readLegacy(id)
	} else if err == nil {
		rec.Messages, err = s.readMessages(id)
		rec.MessageCount = len(rec.Messages)
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("session '%s' not found", id)
		}
		return nil, err
	}

	dirty := false
	// Sessions saved before sessions were workspace-scoped are adopted by
	// the workspace that resumes them, so --continue finds them afterwards.
	if rec.Workspace == "" && s.workspace != "" {
		rec.Workspace = s.workspace
		dirty = true
	}
	// Auto-wake a snoozed session once its snooze_until timer has passed
	// (Implements: DESK-10, SES-62).
	if isSnoozeExpired(rec, nowFunc()) {
		rec.Lifecycle = LifecycleActive
		rec.SnoozeUntil = time.Time{}
		dirty = true
	}
	if dirty {
		if err := s.writeMeta(rec); err != nil {
			return nil, err
		}
	}
	s.setActiveLocked(rec)
	return rec, nil
}

// Move makes session id this storage's workspace's and active: /cd
// carried it here from the workspace it was in, which it remembers with
// the number of messages it had then (PAR-SES-40). It becomes active only
// once the move is saved.
func (s *Storage) Move(id string) (*SessionRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.readSourceLocked(id)
	if err != nil {
		return nil, err
	}
	rec.MessageCount = len(rec.Messages)
	if rec.Workspace != s.workspace {
		if rec.Workspace != "" { // else adopted, as Load does
			rec.MovedFrom, rec.MovedAt = rec.Workspace, len(rec.Messages)
		}
		rec.Workspace = s.workspace
		if err := s.writeMeta(rec); err != nil {
			return nil, err
		}
	}
	s.setActiveLocked(rec)
	return rec, nil
}

// TurnRef is the W3C traceparent of a turn's span and the turn's number
// within the session (1-based).
type TurnRef struct {
	Traceparent string `json:"traceparent"`
	Index       int    `json:"index"`
}

// owners maps a session ID to the storage that has it active in this
// process. Only that storage writes the session's metadata: another asked
// to (the workspace's, for a worker run's session) hands it over, so their
// read-modify-writes of the file can't lose each other's (BL-WK-20).
var owners sync.Map

// setActiveLocked makes rec the active session, owned by s.
func (s *Storage) setActiveLocked(rec *SessionRecord) {
	if s.active != nil {
		owners.CompareAndDelete(s.active.ID, s)
	}
	s.active = rec
	if rec != nil {
		owners.Store(rec.ID, s)
	}
}

// Release lets go of the active session, so other storages of this
// process write it, and delete it, themselves again: for a storage made
// for one run, when the run ends.
func (s *Storage) Release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setActiveLocked(nil)
}

// ownerOf is the other storage that has session id active, or nil.
func (s *Storage) ownerOf(id string) *Storage {
	if o, ok := owners.Load(id); ok && o.(*Storage) != s {
		return o.(*Storage)
	}
	return nil
}

// LastTurn returns the latest turn recorded for session id: from memory
// for the active session, otherwise from its metadata file. It returns
// ("", 0) when there is none.
func (s *Storage) LastTurn(id string) (traceparent string, index int) {
	if o := s.ownerOf(id); o != nil {
		return o.LastTurn(id)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec := s.active
	if rec == nil || rec.ID != id {
		if ValidateID(id) != nil {
			return "", 0
		}
		var err error
		if rec, err = s.readMeta(id); err != nil {
			return "", 0
		}
	}
	if rec.LastTurn == nil {
		return "", 0
	}
	return rec.LastTurn.Traceparent, rec.LastTurn.Index
}

// SetLastTurn records the latest turn of session id in its metadata.
func (s *Storage) SetLastTurn(id, traceparent string, index int) error {
	if err := ValidateID(id); err != nil {
		return err
	}
	if o := s.ownerOf(id); o != nil {
		return o.SetLastTurn(id, traceparent, index)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ref := &TurnRef{Traceparent: traceparent, Index: index}
	if s.active != nil && s.active.ID == id {
		s.active.LastTurn = ref
		return s.writeMeta(s.active)
	}
	rec, err := s.readMeta(id)
	if err != nil {
		return err
	}
	rec.LastTurn = ref
	return s.writeMeta(rec)
}

// Usage returns the usage saved for session id, and whether there is any.
func (s *Storage) Usage(id string) (api.Usage, bool) {
	if o := s.ownerOf(id); o != nil {
		return o.Usage(id)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec := s.active
	if rec == nil || rec.ID != id {
		if ValidateID(id) != nil {
			return api.Usage{}, false
		}
		var err error
		if rec, err = s.readMeta(id); err != nil {
			return api.Usage{}, false
		}
	}
	if rec.Usage == nil {
		return api.Usage{}, false
	}
	return *rec.Usage, true
}

// SetUsage saves session id's usage so far in its metadata. A session
// this store doesn't have (a worker run's, kept elsewhere) is left alone.
func (s *Storage) SetUsage(id string, u api.Usage) error {
	if err := ValidateID(id); err != nil {
		return err
	}
	if o := s.ownerOf(id); o != nil {
		return o.SetUsage(id, u)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil && s.active.ID == id {
		s.active.Usage = &u
		return s.writeMeta(s.active)
	}
	rec, err := s.readMeta(id)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	rec.Usage = &u
	return s.writeMeta(rec)
}

// Model returns session id's own model ("" when it has none).
func (s *Storage) Model(id string) string {
	if o := s.ownerOf(id); o != nil {
		return o.Model(id)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.active != nil && s.active.ID == id {
		return s.active.Model
	}
	if ValidateID(id) != nil {
		return ""
	}
	rec, err := s.readMeta(id)
	if err != nil {
		return ""
	}
	return rec.Model
}

// SetModel saves session id's own model in its metadata ("" for the
// workspace's).
func (s *Storage) SetModel(id, ref string) error {
	if err := ValidateID(id); err != nil {
		return err
	}
	if o := s.ownerOf(id); o != nil {
		return o.SetModel(id, ref)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil && s.active.ID == id {
		s.active.Model = ref
		return s.writeMeta(s.active)
	}
	rec, err := s.readMeta(id)
	if err != nil {
		return err
	}
	rec.Model = ref
	return s.writeMeta(rec)
}

// SetWorktree records git worktree metadata on session id
// (Implements: DESK-07, SRV-06, SES-60).
func (s *Storage) SetWorktree(id, name, path, branch string) error {
	if err := ValidateID(id); err != nil {
		return err
	}
	if o := s.ownerOf(id); o != nil {
		return o.SetWorktree(id, name, path, branch)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil && s.active.ID == id {
		s.active.Worktree = name
		s.active.WorktreePath = path
		s.active.WorktreeBranch = branch
		if s.unsaved {
			return nil
		}
		return s.writeMeta(s.active)
	}
	rec, err := s.readMeta(id)
	if err != nil {
		return err
	}
	rec.Worktree = name
	rec.WorktreePath = path
	rec.WorktreeBranch = branch
	return s.writeMeta(rec)
}

// PullRequest returns the associated PR number and watch flag for session id
// (Implements: DESK-09, SRV-07, SES-64, SES-65).
func (s *Storage) PullRequest(id string) (int, bool, error) {
	if err := ValidateID(id); err != nil {
		return 0, false, err
	}
	if o := s.ownerOf(id); o != nil {
		return o.PullRequest(id)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.active != nil && s.active.ID == id {
		return s.active.PRNumber, s.active.WatchPR, nil
	}
	rec, err := s.readMeta(id)
	if err != nil {
		return 0, false, err
	}
	return rec.PRNumber, rec.WatchPR, nil
}

// SetPullRequest records the associated GitHub PR number and watch flag on
// session id (Implements: DESK-09, SRV-07, SES-64, SES-65).
func (s *Storage) SetPullRequest(id string, prNumber int, watch bool) error {
	if err := ValidateID(id); err != nil {
		return err
	}
	if o := s.ownerOf(id); o != nil {
		return o.SetPullRequest(id, prNumber, watch)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil && s.active.ID == id {
		if prNumber > 0 {
			s.active.PRNumber = prNumber
		}
		s.active.WatchPR = watch
		return s.writeMeta(s.active)
	}
	rec, err := s.readMeta(id)
	if err != nil {
		return err
	}
	if prNumber > 0 {
		rec.PRNumber = prNumber
	}
	rec.WatchPR = watch
	return s.writeMeta(rec)
}

// SetLifecycle updates a session's pinned state, lifecycle ("", "snoozed",
// "settled"), and optional snooze_until timestamp
// (Implements: DESK-10, SES-62, SES-63).
func (s *Storage) SetLifecycle(id string, upd LifecycleUpdate) (*SessionRecord, error) {
	if err := ValidateID(id); err != nil {
		return nil, err
	}
	if upd.Lifecycle != nil {
		if err := ValidateLifecycle(*upd.Lifecycle); err != nil {
			return nil, err
		}
	}
	if o := s.ownerOf(id); o != nil {
		return o.SetLifecycle(id, upd)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var rec *SessionRecord
	isActive := s.active != nil && s.active.ID == id
	if isActive {
		rec = s.active
	} else {
		var err error
		rec, err = s.readMeta(id)
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", api.ErrSessionNotFound, id)
		}
		if err != nil {
			return nil, err
		}
	}

	if upd.Pinned != nil {
		rec.Pinned = *upd.Pinned
	}
	if upd.Lifecycle != nil {
		rec.Lifecycle = *upd.Lifecycle
		if rec.Lifecycle == LifecycleSnoozed {
			if upd.SnoozeUntil != nil {
				rec.SnoozeUntil = *upd.SnoozeUntil
			} else {
				rec.SnoozeUntil = time.Time{}
			}
		} else {
			rec.SnoozeUntil = time.Time{}
		}
	} else if upd.SnoozeUntil != nil && rec.Lifecycle == LifecycleSnoozed {
		rec.SnoozeUntil = *upd.SnoozeUntil
	}

	if !isActive || !s.unsaved {
		if err := s.writeMeta(rec); err != nil {
			return nil, err
		}
	}
	cp := *rec
	cp.Messages = append([]Message(nil), rec.Messages...)
	return &cp, nil
}

// Wake clears a snoozed session back to active (e.g., when snooze_until passes
// or a turn raises a pending approval or question; Implements: DESK-10, SES-62).
// Returns true if the session transitioned from snoozed to active.
func (s *Storage) Wake(id string) (bool, error) {
	if err := ValidateID(id); err != nil {
		return false, err
	}
	if o := s.ownerOf(id); o != nil {
		return o.Wake(id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var rec *SessionRecord
	isActive := s.active != nil && s.active.ID == id
	if isActive {
		rec = s.active
	} else {
		var err error
		rec, err = s.readMeta(id)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	if rec.Lifecycle != LifecycleSnoozed {
		return false, nil
	}
	rec.Lifecycle = LifecycleActive
	rec.SnoozeUntil = time.Time{}
	if !isActive || !s.unsaved {
		if err := s.writeMeta(rec); err != nil {
			return false, err
		}
	}
	return true, nil
}

// Optimizer returns session id's optimizer settings (the zero value, off,
// when none are set); fs.ErrNotExist when there is no such session.
func (s *Storage) Optimizer(id string) (optimizer.Settings, error) {
	if err := ValidateID(id); err != nil {
		return optimizer.Settings{}, err
	}
	if o := s.ownerOf(id); o != nil {
		return o.Optimizer(id)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec := s.active
	if rec == nil || rec.ID != id {
		var err error
		if rec, err = s.readMeta(id); err != nil {
			return optimizer.Settings{}, err
		}
	}
	if rec.Optimizer == nil {
		return optimizer.Settings{}, nil
	}
	return *rec.Optimizer, nil
}

// SetOptimizer saves session id's optimizer settings in its metadata.
func (s *Storage) SetOptimizer(id string, o optimizer.Settings) error {
	if err := ValidateID(id); err != nil {
		return err
	}
	if other := s.ownerOf(id); other != nil {
		return other.SetOptimizer(id, o)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.active
	if rec == nil || rec.ID != id {
		var err error
		if rec, err = s.readMeta(id); err != nil {
			return err
		}
	}
	rec.Optimizer = &o
	return s.writeMeta(rec)
}

// Tiers returns session id's model tiering overrides (the zero value when
// none are set); fs.ErrNotExist when there is no such session
// (Implements: TIER-01).
func (s *Storage) Tiers(id string) (tiers.Settings, error) {
	if err := ValidateID(id); err != nil {
		return tiers.Settings{}, err
	}
	if o := s.ownerOf(id); o != nil {
		return o.Tiers(id)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec := s.active
	if rec == nil || rec.ID != id {
		var err error
		if rec, err = s.readMeta(id); err != nil {
			return tiers.Settings{}, err
		}
	}
	if rec.Tiers == nil {
		return tiers.Settings{}, nil
	}
	return rec.Tiers.Clone(), nil
}

// SetTiers saves session id's model tiering overrides in its metadata
// (Implements: TIER-01).
func (s *Storage) SetTiers(id string, t tiers.Settings) error {
	if err := ValidateID(id); err != nil {
		return err
	}
	if other := s.ownerOf(id); other != nil {
		return other.SetTiers(id, t)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.active
	if rec == nil || rec.ID != id {
		var err error
		if rec, err = s.readMeta(id); err != nil {
			return err
		}
	}
	cp := t.Clone()
	rec.Tiers = &cp
	return s.writeMeta(rec)
}

// List returns saved session metadata sorted by update time descending.
// Message bodies are not read. Snoozed sessions whose snooze_until has passed
// auto-wake back to active (Implements: DESK-10, SES-62).
func (s *Storage) List() ([]*SessionRecord, error) {
	now := nowFunc()
	s.mu.RLock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		s.mu.RUnlock()
		return nil, err
	}

	seen := make(map[string]bool)
	var sessions []*SessionRecord
	var expired []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, metaSuffix) {
			continue
		}
		if rec, err := s.readMeta(strings.TrimSuffix(name, metaSuffix)); err == nil {
			seen[rec.ID] = true
			if rec.MessageCount == 0 && !s.hasEvents(rec.ID) {
				continue // an empty chat, saved before chats were saved lazily
			}
			if isSnoozeExpired(rec, now) {
				rec.Lifecycle = LifecycleActive
				rec.SnoozeUntil = time.Time{}
				expired = append(expired, rec.ID)
			}
			sessions = append(sessions, rec)
		}
	}
	// Legacy single-file sessions from earlier versions.
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, legacySuffix) || strings.HasSuffix(name, metaSuffix) {
			continue
		}
		id := strings.TrimSuffix(name, legacySuffix)
		if seen[id] || ValidateID(id) != nil {
			continue
		}
		if rec, err := s.readLegacy(id); err == nil {
			rec.Messages = nil
			sessions = append(sessions, rec)
		}
	}
	s.mu.RUnlock()

	for _, id := range expired {
		_, _ = s.Wake(id)
	}

	sort.Slice(sessions, func(i, j int) bool {
		return sessions[i].UpdatedAt.After(sessions[j].UpdatedAt)
	})
	return sessions, nil
}

// RemoveEmpty deletes the empty chats earlier versions saved when a chat
// was opened rather than with its first message: metadata with no title,
// no messages, no transcript and no history. The active session and
// named chats are kept. It returns how many it removed.
func (s *Storage) RemoveEmpty() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, metaSuffix) {
			continue
		}
		rec, err := s.readMeta(strings.TrimSuffix(name, metaSuffix))
		if err != nil || rec.MessageCount != 0 || rec.Title != "" || s.hasEvents(rec.ID) || s.hasMessages(rec.ID) {
			continue
		}
		if s.active != nil && s.active.ID == rec.ID {
			continue
		}
		if err := os.Remove(s.path(rec.ID, metaSuffix)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return n, err
		}
		for _, suffix := range []string{messagesSuffix, eventsSuffix, subagentsSuffix} { // empty, if there
			_ = os.Remove(s.path(rec.ID, suffix))
		}
		n++
	}
	return n, nil
}

// Delete removes saved session id (a snapshot too): its metadata,
// transcript, event log and sub-agent log. The session open here, or in another storage
// of this process (a workspace's, a background run's), is refused with
// api.ErrSessionOpen; an unknown one is api.ErrSessionNotFound. Sessions
// copied from it keep their own files.
func (s *Storage) Delete(id string) error {
	if err := ValidateID(id); err != nil {
		return fmt.Errorf("%w: %w", api.ErrSessionNotFound, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if (s.active != nil && s.active.ID == id) || s.ownerOf(id) != nil {
		return api.ErrSessionOpen
	}
	_, metaErr := os.Stat(s.path(id, metaSuffix))
	_, legacyErr := os.Stat(s.path(id, legacySuffix))
	if errors.Is(metaErr, os.ErrNotExist) && errors.Is(legacyErr, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", api.ErrSessionNotFound, id)
	}
	// Metadata first, so it stops being listed even if a later removal fails.
	for _, suffix := range sessionSuffixes {
		if err := os.Remove(s.path(id, suffix)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// hasMessages reports whether session id has a transcript with anything
// in it.
func (s *Storage) hasMessages(id string) bool {
	info, err := os.Stat(s.path(id, messagesSuffix))
	return err == nil && info.Size() > 0
}

// hasEvents reports whether session id has a conversation history file.
func (s *Storage) hasEvents(id string) bool {
	info, err := os.Stat(s.path(id, eventsSuffix))
	return err == nil && info.Size() > 0
}

// TranscriptPath is where session id's messages are kept (JSON lines),
// for hooks; "" for an invalid ID.
func (s *Storage) TranscriptPath(id string) string {
	if ValidateID(id) != nil {
		return ""
	}
	return s.path(id, messagesSuffix)
}

func (s *Storage) path(id, suffix string) string {
	return filepath.Join(s.dir, id+suffix)
}

func (s *Storage) readMeta(id string) (*SessionRecord, error) {
	data, err := os.ReadFile(s.path(id, metaSuffix))
	if err != nil {
		return nil, err
	}
	var rec SessionRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		// Its transcript is intact: the conversation stays in the history
		// and can be continued, its metadata rebuilt from it (SES-13a).
		if r := s.metaFromTranscript(id); r != nil {
			slog.Warn("session metadata unreadable: rebuilt from its transcript", "session", id, "error", err)
			return r, nil
		}
		return nil, fmt.Errorf("corrupt session metadata %s: %w", id, err)
	}
	rec.Messages = nil
	return &rec, nil
}

// metaFromTranscript is session id's metadata as its transcript gives it
// (times, count, title), or nil when it has no messages.
func (s *Storage) metaFromTranscript(id string) *SessionRecord {
	msgs, err := s.readMessages(id)
	if err != nil || len(msgs) == 0 {
		return nil
	}
	rec := &SessionRecord{ID: id, Workspace: s.workspace, CreatedAt: msgs[0].Timestamp, UpdatedAt: msgs[len(msgs)-1].Timestamp, MessageCount: len(msgs)}
	for _, m := range msgs {
		if m.Role == "user" {
			rec.Title = TitleFrom(m.Content)
			break
		}
	}
	return rec
}

func (s *Storage) readMessages(id string) ([]Message, error) {
	f, err := os.Open(s.path(id, messagesSuffix))
	if errors.Is(err, os.ErrNotExist) {
		return []Message{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	msgs := []Message{}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			var m Message
			// Skip a torn final line left by a crash mid-append.
			if json.Unmarshal(trimmed, &m) == nil {
				msgs = append(msgs, m)
			}
		}
		if err != nil {
			break
		}
	}
	return msgs, nil
}

func (s *Storage) readLegacy(id string) (*SessionRecord, error) {
	data, err := os.ReadFile(s.path(id, legacySuffix))
	if err != nil {
		return nil, err
	}
	var rec SessionRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("corrupt session file: %w", err)
	}
	rec.MessageCount = len(rec.Messages)
	return &rec, nil
}

// writeMeta atomically replaces the metadata file (temp file + rename).
func (s *Storage) writeMeta(rec *SessionRecord) error {
	meta := *rec
	meta.Messages = nil
	data, err := json.MarshalIndent(&meta, "", "  ")
	if err != nil {
		return err
	}
	if err := replaceFile(s.path(rec.ID, metaSuffix), data); err != nil {
		return err
	}
	if rec == s.active {
		s.unsaved = false
	}
	return nil
}
