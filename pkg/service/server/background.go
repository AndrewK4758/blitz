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
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"

	"connectrpc.com/connect"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Background runs (spec_027_parity PAR-PAR-20): turns the service runs in
// sessions of their own with no client attached (blitz --bg). A run's
// events are kept, so a client can watch it from the start (blitz logs,
// attach); its approval requests and questions go through the broker as a
// turn's do, and wait until a watching client answers.

const (
	// keptRunEvents is how many of a run's latest events are kept.
	keptRunEvents = 5000
	// keptEndedRuns is how many ended runs the list keeps.
	keptEndedRuns = 50
)

// bgRun is one background run.
type bgRun struct {
	id, workspace, prompt string
	started               time.Time
	cancel                context.CancelFunc
	done                  chan struct{} // closed when it has ended
	proc                  *threadProc   // entry in Server.threads (PR-02)

	mu sync.Mutex
	// w is the run's workspace while it runs; an ended run lets it go (it
	// may be closed, and its sessions with it) and keeps its cost.
	w        *workspace
	cost     float64
	session  string
	state    string // running, done, failed or stopped
	ended    time.Time
	errText  string
	events   []*pb.TurnEvent
	dropped  int      // events dropped from the front, to keep keptRunEvents
	requests []string // the requests it made, by ID
	notify   map[chan struct{}]struct{}
	// flowRun is the workflow run it runs, once a step says so.
	flowRun string
}

// runs are the service's background runs.
type runs struct {
	mu   sync.Mutex
	next int
	list []*bgRun // oldest first
	wg   workGroup
}

// add records an event and wakes the watchers.
func (r *bgRun) add(ev *pb.TurnEvent) {
	r.proc.recordEvent(ev)
	r.mu.Lock()
	defer r.mu.Unlock()
	switch k := ev.Kind.(type) {
	case *pb.TurnEvent_ApprovalRequest:
		r.requests = append(r.requests, k.ApprovalRequest.RequestId)
	case *pb.TurnEvent_Question:
		r.requests = append(r.requests, k.Question.RequestId)
	case *pb.TurnEvent_FlowStep:
		if r.flowRun == "" {
			r.flowRun = k.FlowStep.Run
		}
	}
	r.events = append(r.events, ev)
	if over := len(r.events) - keptRunEvents; over > 0 {
		// Resliced, not shifted (as liveRun.add): the dropped are cleared,
		// and append copies the kept when it outgrows the array.
		clear(r.events[:over])
		r.events = r.events[over:]
		r.dropped += over
	}
	for ch := range r.notify {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// info describes the run; b says which of its requests still wait.
func (r *bgRun) info(b *broker) *pb.BackgroundRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := &pb.BackgroundRun{
		Id: r.id, Workspace: r.workspace, SessionId: r.session, Prompt: r.prompt, State: r.state,
		Started: timestamppb.New(r.started), Error: r.errText, WorkflowRun: r.flowRun,
	}
	if !r.ended.IsZero() {
		m.Ended = timestamppb.New(r.ended)
	}
	switch {
	case r.w == nil:
		m.CostUsd = r.cost
	case r.session != "":
		m.CostUsd = r.w.UsageOf(r.session).CostUSD
	}
	for _, id := range r.requests {
		if b.waiting(id) {
			m.Waiting++
		}
	}
	if m.Waiting > 0 && r.state == "running" {
		m.State = "waiting"
	}
	return m
}

type bgStartOpts struct {
	sessionID string
	worktree  string
}

// startRun runs t in a new session of w, in the background.
func (s *Server) startRun(w *workspace, t api.Turn) (*bgRun, error) {
	return s.startExec(w, t.Text, bgStartOpts{}, func(ctx context.Context, started func(string), on func(api.Event)) (api.TurnResult, error) {
		return w.RunDetached(ctx, t, started, on)
	})
}

// startSessionRun runs t in an existing session of w, in the background
// (Implements: SRV-08).
func (s *Server) startSessionRun(w *workspace, sessionID string, t api.Turn) (*bgRun, error) {
	return s.startExec(w, t.Text, bgStartOpts{sessionID: sessionID}, func(ctx context.Context, started func(string), on func(api.Event)) (api.TurnResult, error) {
		started(sessionID)
		return w.Run(ctx, sessionID, t, on)
	})
}

// startWorktreeRun runs t in a new worktree-bound session of w, in the
// background (Implements: DESK-07, SRV-06, SES-60, SES-61).
func (s *Server) startWorktreeRun(w *workspace, t api.Turn, name, path, branch string) (*bgRun, error) {
	return s.startExec(w, t.Text, bgStartOpts{worktree: cmp.Or(name, branch)}, func(ctx context.Context, started func(string), on func(api.Event)) (api.TurnResult, error) {
		return w.RunDetachedWorktree(ctx, t, name, path, branch, started, on)
	})
}

// startExec starts a background run of exec (a turn, or a workflow
// resumed): labelled by its first line, its events kept for watchers.
func (s *Server) startExec(w *workspace, label string, opts bgStartOpts, exec func(ctx context.Context, started func(string), on func(api.Event)) (api.TurnResult, error)) (*bgRun, error) {
	var sid, title, wt string
	var prNum int
	if opts.sessionID != "" {
		sid, title, wt, prNum = sessionMeta(w, opts.sessionID)
	}
	if opts.worktree != "" {
		wt = opts.worktree
	}
	// Checked and added in one step: a run Close's stopRuns misses would
	// never be cancelled.
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, apiError(connect.CodeUnavailable, "SHUTTING_DOWN", errServerClosed)
	}
	ctx, cancel := context.WithCancel(context.Background())
	first, _, _ := strings.Cut(strings.TrimSpace(label), "\n")
	tp := s.threads.start(threadProcSpec{
		workspace: w.Dir(),
		sessionID: sid,
		prompt:    label,
		title:     title,
		worktree:  wt,
		prNumber:  prNum,
		kind:      threadKindBackground,
		cancel:    cancel,
	})
	s.runs.mu.Lock()
	s.runs.next++
	r := &bgRun{
		id: fmt.Sprintf("bg-%d", s.runs.next), workspace: w.Dir(), prompt: first, started: time.Now(),
		cancel: cancel, done: make(chan struct{}), proc: tp, w: w, state: "running", notify: map[chan struct{}]struct{}{},
	}
	s.runs.list = append(s.runs.list, r)
	s.runs.prune()
	s.runs.mu.Unlock()
	s.notifyProcWatchers()

	started := make(chan struct{})
	s.runs.wg.Go("bg-run:"+r.id, func() {
		var res api.TurnResult
		var err error
		completed := false
		var once sync.Once
		defer func() {
			if !completed {
				err = errors.New("background run failed unexpectedly")
			}
			r.mu.Lock()
			switch {
			case ctx.Err() != nil:
				r.state = "stopped"
			case err != nil:
				r.state, r.errText = "failed", err.Error()
			default:
				r.state = "done"
			}
			state := r.state
			r.ended = time.Now()
			if r.session != "" {
				r.cost = w.UsageOf(r.session).CostUSD
			}
			r.w = nil
			r.mu.Unlock()
			cancel() // its context's done with
			once.Do(func() { close(started) })
			r.add(&pb.TurnEvent{Kind: &pb.TurnEvent_Finished{Finished: &pb.TurnFinished{
				Output: res.Output, Before: usageMsg(res.Before), After: usageMsg(res.After), Leftover: res.Leftover, Error: errorInfo(err),
			}}})
			if s.threads.finish(tp, state, err) {
				s.notifyProcWatchers()
			}
			close(r.done)
		}()
		sinkCtx := withSink(ctx, func(ev *pb.TurnEvent) {
			// Auto-wake a snoozed session when a background run raises a pending approval or question (Implements: DESK-10, SES-62).
			if requestID(ev) != "" {
				r.mu.Lock()
				sid := r.session
				r.mu.Unlock()
				if sid != "" {
					w.WakeSnoozedSession(sid)
				}
			}
			r.add(ev)
		})
		res, err = exec(sinkCtx, func(id string) {
			r.mu.Lock()
			r.session = id
			r.mu.Unlock()
			_, t2, wt2, pr2 := sessionMeta(w, id)
			if s.threads.setSession(tp, id, t2, wt2, pr2) {
				s.notifyProcWatchers()
			}
			once.Do(func() { close(started) })
		}, func(e api.Event) { r.add(eventMsg(e)) })
		completed = true
	})
	s.mu.Unlock()
	<-started
	return r, nil
}

// prune forgets the oldest ended runs beyond keptEndedRuns. Call with mu
// held.
func (rs *runs) prune() {
	ended := 0
	for i := len(rs.list) - 1; i >= 0; i-- {
		select {
		case <-rs.list[i].done:
			if ended++; ended > keptEndedRuns {
				rs.list = slices.Delete(rs.list, i, i+1)
			}
		default:
		}
	}
}

// run finds a run by ID.
func (s *Server) run(id string) (*bgRun, error) {
	s.runs.mu.Lock()
	defer s.runs.mu.Unlock()
	for _, r := range s.runs.list {
		if r.id == id {
			return r, nil
		}
	}
	return nil, apiError(connect.CodeNotFound, "UNKNOWN_RUN", fmt.Errorf("%w: %q", api.ErrUnknownRun, id), "id", id)
}

// stopRuns stops every run and waits for them to end (the service is
// closing).
func (s *Server) stopRuns() {
	s.runs.mu.Lock()
	list := slices.Clone(s.runs.list)
	s.runs.mu.Unlock()
	for _, r := range list {
		r.cancel()
	}
	s.runs.wg.Wait()
}

// watch sends the run's events from the first kept one: requests that no
// longer wait are left out. With follow it goes on until the run ends.
func (r *bgRun) watch(ctx context.Context, b *broker, follow bool, send func(*pb.TurnEvent) error) error {
	ch := make(chan struct{}, 1)
	r.mu.Lock()
	r.notify[ch] = struct{}{}
	next := r.dropped
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.notify, ch)
		r.mu.Unlock()
	}()
	for {
		r.mu.Lock()
		next = max(next, r.dropped)
		batch := slices.Clone(r.events[next-r.dropped:])
		next += len(batch)
		r.mu.Unlock()
		for _, ev := range batch {
			if id := requestID(ev); id != "" && !b.waiting(id) {
				continue
			}
			if err := send(ev); err != nil {
				return err
			}
			if _, ok := ev.Kind.(*pb.TurnEvent_Finished); ok {
				return nil
			}
		}
		if !follow {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// requestID is the ID of the request an event asks, or "".
func requestID(ev *pb.TurnEvent) string {
	switch k := ev.Kind.(type) {
	case *pb.TurnEvent_ApprovalRequest:
		return k.ApprovalRequest.RequestId
	case *pb.TurnEvent_Question:
		return k.Question.RequestId
	}
	return ""
}

// Implements: DESK-07, SRV-06, SES-60, SES-61
func (h sessionService) StartBackground(ctx context.Context, r req[pb.StartBackgroundRequest]) (*connect.Response[pb.StartBackgroundResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	t := r.Msg.Turn
	if t == nil || strings.TrimSpace(t.Text) == "" {
		return nil, apiError(connect.CodeInvalidArgument, "INVALID_TURN", errors.New("a background run needs a prompt"))
	}
	if r.Msg.Worktree {
		wt, wtW, _, err := h.s.createAndOpenWorktree(ctx, w, r.Msg.WorktreeName, r.Msg.WorktreeRef)
		if err != nil {
			return nil, err
		}
		turn, err := h.s.turn(wtW, wt.Path, t)
		if err != nil {
			return nil, err
		}
		run, err := h.s.startWorktreeRun(wtW, turn, wt.Name, wt.Path, wt.Branch)
		if err != nil {
			return nil, err
		}
		return ok(&pb.StartBackgroundResponse{Run: run.info(h.s.broker)})
	}
	// Every field a turn takes, as RunTurn's (spec_027 PAR-PAR-20).
	turn, err := h.s.turn(w, r.Msg.Workspace, t)
	if err != nil {
		return nil, err
	}
	var run *bgRun
	if sid := strings.TrimSpace(r.Msg.SessionId); sid != "" {
		run, err = h.s.startSessionRun(w, sid, turn)
	} else {
		run, err = h.s.startRun(w, turn)
	}
	if err != nil {
		return nil, err
	}
	return ok(&pb.StartBackgroundResponse{Run: run.info(h.s.broker)})
}

func (h sessionService) ListBackground(ctx context.Context, r req[pb.ListBackgroundRequest]) (*connect.Response[pb.ListBackgroundResponse], error) {
	h.s.runs.mu.Lock()
	list := slices.Clone(h.s.runs.list)
	h.s.runs.mu.Unlock()
	res := &pb.ListBackgroundResponse{}
	for _, run := range slices.Backward(list) {
		res.Runs = append(res.Runs, run.info(h.s.broker))
	}
	return ok(res)
}

func (h sessionService) WatchBackground(ctx context.Context, r req[pb.WatchBackgroundRequest], stream *connect.ServerStream[pb.WatchBackgroundResponse]) error {
	run, err := h.s.run(r.Msg.Id)
	if err != nil {
		return err
	}
	return run.watch(ctx, h.s.broker, r.Msg.Follow, func(ev *pb.TurnEvent) error {
		return stream.Send(&pb.WatchBackgroundResponse{Event: ev})
	})
}

func (h sessionService) StopBackground(ctx context.Context, r req[pb.StopBackgroundRequest]) (*connect.Response[pb.StopBackgroundResponse], error) {
	run, err := h.s.run(r.Msg.Id)
	if err != nil {
		return nil, err
	}
	run.cancel()
	select {
	case <-run.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return ok(&pb.StopBackgroundResponse{Run: run.info(h.s.broker)})
}
