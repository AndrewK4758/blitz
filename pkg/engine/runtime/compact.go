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

package runtime

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/engine/tools"

	"github.com/google/uuid"
	"github.com/retail-cortex/blitz/pkg/observability"
	"go.opentelemetry.io/otel/attribute"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/session/compaction"
	"google.golang.org/genai"
)

// answeredBy passes calls to its model and remembers who answered the
// last one: its origin and the model it reported (a fallback's, when the
// primary failed; .agents/specs/004 ENG-04).
type answeredBy struct {
	inner  model.LLM
	mu     sync.Mutex
	origin Origin
	model  string
}

func (a *answeredBy) Name() string { return a.inner.Name() }

func (a *answeredBy) Capabilities() model.Capabilities { return a.inner.Capabilities() }

func (a *answeredBy) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		for resp, err := range a.inner.GenerateContent(ctx, req, stream) {
			if resp != nil && !resp.Partial {
				o, _ := originOf(resp)
				a.mu.Lock()
				a.origin, a.model = o, cmp.Or(resp.ModelVersion, o.Model)
				a.mu.Unlock()
			}
			if !yield(resp, err) {
				return
			}
		}
	}
}

// served is who answered the last call ("" for the model when unknown).
func (a *answeredBy) served() (Origin, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.origin, a.model
}

// compactTimeout bounds a manual summarization call.
const compactTimeout = 3 * time.Minute

// CompactResult describes a manual compaction.
type CompactResult struct {
	EventsCompacted int
	TurnsKept       int
	SummaryChars    int
}

const compactPromptTemplate = "Summarize the conversation below between a user and an AI agent so the agent " +
	"can continue the work without the original transcript. Keep: the user's goals and constraints, decisions made " +
	"and why, files read or changed (with paths), commands run and their outcomes, errors still unresolved, and the " +
	"agreed next steps. Be specific and concise; omit pleasantries.%s\n\n" + compaction.ConversationHistoryPlaceholder

// Compact summarises a session's history except its last keepTurns user
// turns and records the summary as a compaction event, so later prompts carry
// the summary instead of the covered events. focus, if set, tells the
// summarizer what to emphasise. The cut is always made at the start of a user
// turn so a tool call is never separated from its result.
func (e *Engine) Compact(ctx context.Context, sessionID, focus string, keepTurns int) (CompactResult, error) {
	if keepTurns < 1 {
		keepTurns = 1
	}
	return e.compact(ctx, sessionID, focus, "manual", attribute.Int("keep_turns", keepTurns), func(events []*session.Event) ([]*session.Event, int, error) {
		// Find the start of the keepTurns-th most recent user turn.
		cut, seen := -1, 0
		for i := len(events) - 1; i >= 0; i-- {
			if isUserTurnStart(events[i]) {
				seen++
				if seen == keepTurns {
					cut = i
					break
				}
			}
		}
		if cut <= 0 {
			return nil, 0, fmt.Errorf("%w: need more than %d turn(s) of history", api.ErrNothingToCompact, keepTurns)
		}
		return events[:cut], keepTurns, nil
	})
}

// CompactAt summarises a session's history on one side of the user turn
// that starts at event index at: the turns before it (upTo) or it and every
// turn after (from here). The rest stays as it was.
func (e *Engine) CompactAt(ctx context.Context, sessionID, focus string, at int, upTo bool) (CompactResult, error) {
	return e.compact(ctx, sessionID, focus, "rewind", attribute.Int("at", at), func(events []*session.Event) ([]*session.Event, int, error) {
		if at < 0 || at >= len(events) || !isUserTurnStart(events[at]) {
			return nil, 0, fmt.Errorf("event %d doesn't start a prompt", at)
		}
		kept := 0
		for _, ev := range events[at:] {
			if isUserTurnStart(ev) {
				kept++
			}
		}
		if upTo {
			if at == 0 {
				return nil, 0, fmt.Errorf("%w: nothing before this prompt", api.ErrNothingToCompact)
			}
			return events[:at], kept, nil
		}
		return events[at:], 0, nil
	})
}

// compact summarises the window pick chooses from the session's events.
func (e *Engine) compact(ctx context.Context, sessionID, focus, reason string, attr attribute.KeyValue, pick func([]*session.Event) ([]*session.Event, int, error)) (out CompactResult, err error) {
	ctx = withSettingsLookup(ctx, e.lookupSettings)
	ctx, span := observability.Start(ctx, "compact",
		observability.ConversationID.String(sessionID),
		attr,
		attribute.Bool("focus", focus != ""),
	)
	defer func() {
		span.SetAttributes(attribute.Int("events.compacted", out.EventsCompacted), attribute.Int("summary.chars", out.SummaryChars))
		observability.End(span, err)
	}()
	got, err := e.sessions.Get(ctx, &session.GetRequest{AppName: appName, UserID: "user", SessionID: sessionID})
	if err != nil {
		return CompactResult{}, fmt.Errorf("%w: no conversation in this session", api.ErrNothingToCompact)
	}
	hooks := e.toolReg.ScriptHooks()
	hooks.Async(ctx, "pre_compact", "", tools.HookEvent{SessionID: sessionID, Reason: reason, Prompt: focus})
	defer func() {
		if err == nil {
			hooks.Async(ctx, "post_compact", "", tools.HookEvent{SessionID: sessionID, Reason: reason})
		}
	}()
	sess := got.Session

	events := e.storedEvents(sess)
	window, keptTurns, err := pick(events)
	if err != nil {
		return CompactResult{}, err
	}
	if !hasUncompacted(window) {
		return CompactResult{}, fmt.Errorf("%w: those turns are already compacted", api.ErrNothingToCompact)
	}

	e.mu.RLock()
	llm, gc := e.modelForLocked(e.active), e.generateConfig() // the active agent's model (it may be pinned)
	e.mu.RUnlock()
	focusLine := ""
	if f := strings.TrimSpace(focus); f != "" {
		focusLine = "\n\nPay particular attention to: " + f
	}
	answered := &answeredBy{inner: llm}
	summarizer, err := compaction.NewLLMSummarizer(compaction.LLMSummarizerConfig{
		Model:                 answered,
		PromptTemplate:        fmt.Sprintf(compactPromptTemplate, focusLine),
		Timeout:               compactTimeout,
		GenerateContentConfig: gc,
	})
	if err != nil {
		return CompactResult{}, err
	}
	res, err := summarizer.SummarizeEvents(ctx, transcriptEvents(window))
	if err != nil {
		return CompactResult{}, fmt.Errorf("summarize: %w", err)
	}
	summary := proseOnly(res.Content)
	if summary == nil {
		// Recording an empty summary would delete the covered turns outright.
		return CompactResult{}, errors.New("the summarizer returned no text; history left unchanged")
	}
	// Charged as the model that wrote the summary: a fallback's, when the
	// primary failed (spec_056 CA-92).
	o, served := answered.served()
	e.charge(ctx, Charge{Session: sessionID, Purpose: api.PurposeCompaction, Model: cmp.Or(served, settingsName(llm.Name())), Origin: o, Usage: res.Usage})

	ev, err := compactionEvent(window, events, summary)
	if err != nil {
		return CompactResult{}, err
	}
	if err := e.sessions.AppendEvent(ctx, sess, ev); err != nil {
		return CompactResult{}, fmt.Errorf("record compaction: %w", err)
	}
	chars := 0
	for _, p := range summary.Parts {
		chars += len(p.Text)
	}
	return CompactResult{EventsCompacted: len(window), TurnsKept: keptTurns, SummaryChars: chars}, nil
}

// finalEvents are the session's events, as stored (not partial ones).
func finalEvents(sess session.Session) []*session.Event {
	var events []*session.Event
	for ev := range sess.Events().All() {
		if ev != nil && !ev.Partial {
			events = append(events, ev)
		}
	}
	return events
}

// storedLog is a session service that keeps the events a summary stands
// in for out of memory, in the session's file only
// (session.PersistentService).
type storedLog interface {
	Hidden(id string) int
	Log(id string) ([]*session.Event, error)
}

// storedEvents are a session's events as stored: with those a summary
// stands in for, which the session in memory may not hold, so an event's
// index is its place in the log (as /rewind and Truncate count).
func (e *Engine) storedEvents(sess session.Session) []*session.Event {
	if l, ok := e.sessions.(storedLog); ok && l.Hidden(sess.ID()) > 0 {
		if all, err := l.Log(sess.ID()); err == nil {
			return all
		}
	}
	return finalEvents(sess)
}

// EventCount is how many events a session's log holds (0 for a new one).
func (e *Engine) EventCount(ctx context.Context, sessionID string) int {
	got, err := e.sessions.Get(ctx, &session.GetRequest{AppName: appName, UserID: "user", SessionID: sessionID})
	if err != nil {
		return 0
	}
	n := len(finalEvents(got.Session))
	if l, ok := e.sessions.(storedLog); ok {
		n += l.Hidden(sessionID)
	}
	return n
}

// ForgetSession drops a session's event log, in memory and on disk, once
// the session is deleted. A session this process never loaded is fine.
func (e *Engine) ForgetSession(ctx context.Context, sessionID string) {
	if err := e.sessions.Delete(ctx, &session.DeleteRequest{AppName: appName, UserID: "user", SessionID: sessionID}); err != nil {
		slog.WarnContext(ctx, "forgetting a session: its log wasn't deleted", "session", sessionID, "error", err)
	}
	// And what the engine kept about it: its tasks, notes, usage, rules,
	// fallback state.
	e.tasks.mu.Lock()
	tasks := e.tasks.forgetSessionLocked(sessionID)
	e.tasks.mu.Unlock()
	e.usage.Forget(append(tasks, sessionID)...)
	e.scoped.forget(sessionID)
	e.fallbackMu.Lock()
	for key := range e.fallbackBy {
		if s, _, _ := strings.Cut(key, "\x00"); s == sessionID {
			delete(e.fallbackBy, key)
		}
	}
	e.fallbackMu.Unlock()
	e.forgetCacheState(sessionID)
	if e.obs != nil {
		e.obs.Forget(sessionID)
	}
}

// truncater is a session service that can drop the end of a session's log
// in place (session.PersistentService).
type truncater interface {
	Truncate(ctx context.Context, appName, userID, id string, keep int) error
}

// TruncateSession keeps the first keep events of a session's log and drops
// the rest, rewinding the conversation to before them.
func (e *Engine) TruncateSession(ctx context.Context, sessionID string, keep int) (err error) {
	defer func() {
		if err == nil {
			e.forgetCacheState(sessionID)
		}
	}()
	if t, ok := e.sessions.(truncater); ok {
		return t.Truncate(ctx, appName, "user", sessionID, keep)
	}
	got, err := e.sessions.Get(ctx, &session.GetRequest{AppName: appName, UserID: "user", SessionID: sessionID})
	if err != nil {
		return err
	}
	events := finalEvents(got.Session)
	if keep > len(events) {
		return fmt.Errorf("session %s has %d events, fewer than %d", sessionID, len(events), keep)
	}
	if err := e.sessions.Delete(ctx, &session.DeleteRequest{AppName: appName, UserID: "user", SessionID: sessionID}); err != nil {
		return err
	}
	created, err := e.sessions.Create(ctx, &session.CreateRequest{AppName: appName, UserID: "user", SessionID: sessionID})
	if err != nil {
		return err
	}
	for _, ev := range events[:keep] {
		if err := e.sessions.AppendEvent(ctx, created.Session, ev); err != nil {
			return err
		}
	}
	return nil
}

// isUserTurnStart reports whether ev is a prompt typed by the user (as
// opposed to a tool response, which ADK also records with the user role).
func isUserTurnStart(ev *session.Event) bool {
	if ev.Author != "user" || ev.Content == nil || ev.Actions.Compaction != nil {
		return false
	}
	for _, p := range ev.Content.Parts {
		if p != nil && p.FunctionResponse != nil {
			return false
		}
	}
	return true
}

// transcriptEvents prepares a window for the summarizer the way the prompt
// builder would see it: an earlier summary becomes an event carrying its text,
// and the events it already covers are left out. Without this a second
// compaction would summarize the raw events it can see and silently lose
// everything the first summary stood in for.
func transcriptEvents(window []*session.Event) []*session.Event {
	var ranges []*session.EventCompaction
	for _, ev := range window {
		if c := ev.Actions.Compaction; c != nil && c.CompactedContent != nil {
			ranges = append(ranges, c)
		}
	}
	covered := func(ev *session.Event) bool {
		for _, r := range ranges {
			if ev.Timestamp.Before(r.StartTimestamp) || ev.Timestamp.After(r.EndTimestamp) {
				continue
			}
			excluded := false
			for _, x := range r.ExcludedEvents {
				if x.InvocationID == ev.InvocationID && x.Timestamp.Equal(ev.Timestamp) {
					excluded = true
				}
			}
			if !excluded {
				return true
			}
		}
		return false
	}
	out := make([]*session.Event, 0, len(window))
	for _, ev := range window {
		if c := ev.Actions.Compaction; c != nil {
			if c.CompactedContent == nil {
				continue
			}
			summary := &session.Event{ID: ev.ID, InvocationID: ev.InvocationID, Timestamp: ev.Timestamp, Author: "model"}
			summary.LLMResponse.Content = &genai.Content{Role: genai.RoleModel, Parts: append([]*genai.Part{{Text: "[Summary of earlier conversation]\n"}}, c.CompactedContent.Parts...)}
			out = append(out, summary)
			continue
		}
		if !covered(ev) {
			out = append(out, ev)
		}
	}
	return out
}

func hasUncompacted(events []*session.Event) bool {
	for _, ev := range events {
		if ev.Actions.Compaction == nil {
			return true
		}
	}
	return false
}

func proseOnly(c *genai.Content) *genai.Content {
	if c == nil {
		return nil
	}
	out := &genai.Content{Role: genai.RoleModel}
	for _, p := range c.Parts {
		if p != nil && p.Text != "" && !p.Thought && p.FunctionCall == nil && p.FunctionResponse == nil {
			out.Parts = append(out.Parts, &genai.Part{Text: p.Text})
		}
	}
	if len(out.Parts) == 0 {
		return nil
	}
	return out
}

// compactionEvent mirrors ADK's own summary events: the range is the true
// timestamp span of the window, and any event inside that span that is not in
// the window (and not already covered by an earlier summary in the window) is
// listed as excluded so it is never dropped unsummarized.
func compactionEvent(window, all []*session.Event, summary *genai.Content) (*session.Event, error) {
	start, end := window[0].Timestamp, window[0].Timestamp
	in := make(map[*session.Event]bool, len(window))
	var rolled []*session.EventCompaction
	for _, ev := range window {
		in[ev] = true
		if ev.Timestamp.Before(start) {
			start = ev.Timestamp
		}
		if ev.Timestamp.After(end) {
			end = ev.Timestamp
		}
		if ev.Actions.Compaction != nil {
			rolled = append(rolled, ev.Actions.Compaction)
		}
	}
	var excluded []session.EventRef
	for _, ev := range all {
		if in[ev] || ev.Actions.Compaction != nil || ev.Timestamp.Before(start) || ev.Timestamp.After(end) {
			continue
		}
		covered := false
		for _, r := range rolled {
			if !ev.Timestamp.Before(r.StartTimestamp) && !ev.Timestamp.After(r.EndTimestamp) {
				covered = true
			}
		}
		if !covered {
			excluded = append(excluded, session.EventRef{InvocationID: ev.InvocationID, Timestamp: ev.Timestamp})
		}
	}
	now := time.Now()
	if !now.After(end) {
		return nil, errors.New("clock is behind the conversation; refusing to record a compaction")
	}
	return &session.Event{
		ID:           uuid.NewString(),
		InvocationID: "e-" + uuid.NewString(),
		Timestamp:    now,
		Author:       "user",
		Branch:       window[0].Branch,
		Actions: session.EventActions{Compaction: &session.EventCompaction{
			StartTimestamp:   start,
			EndTimestamp:     end,
			CompactedContent: summary,
			ExcludedEvents:   excluded,
		}},
	}, nil
}
