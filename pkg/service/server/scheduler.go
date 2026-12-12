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
	"io/fs"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/engine"
	"github.com/retail-cortex/blitz/pkg/engine/workers"
	"github.com/retail-cortex/blitz/pkg/jobspec"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/robfig/cron/v3"
)

// SchedulerConfig configures the service's worker scheduler (.agents/specs/005 SRV-04).
type SchedulerConfig struct {
	// Store says which workers are enabled; the Opener must give each
	// workspace the same one (engine.Options.Workers).
	Store *workers.Store
	// Runs is where workspaces record finished runs (the same directory
	// engine.Workspace uses), for looking runs up by ID.
	Runs *workers.RunLog
	// MaxConcurrent is how many runs may go at once (at least 1).
	MaxConcurrent int
	// Rescan is how often workers are rescanned, to pick up new, edited
	// and removed WORKER.md files (0: a minute).
	Rescan time.Duration
}

// Option configures a Server.
type Option func(*Server)

// WithVersion is the version GetServiceInfo reports ("dev" otherwise).
func WithVersion(v string) Option {
	return func(s *Server) {
		if v != "" {
			s.version = v
		}
	}
}

// WithScheduler makes the server run enabled workers on their schedules
// (StartScheduler) and serve WorkerService.
func WithScheduler(c SchedulerConfig) Option {
	return func(s *Server) {
		if c.MaxConcurrent < 1 {
			c.MaxConcurrent = 1
		}
		if c.Rescan <= 0 {
			c.Rescan = time.Minute
		}
		base, cancel := context.WithCancel(context.Background())
		s.sched = &scheduler{
			s: s, cfg: c, cron: cron.New(), slots: make(chan struct{}, c.MaxConcurrent),
			base: base, cancel: cancel,
			entries: map[string]entry{}, live: map[string]*liveRun{}, waiting: map[string]bool{}, missing: map[string]bool{},
		}
	}
}

// StartScheduler runs workers on their schedules until ctx is done, which
// also stops the runs going then (as Close does). It does nothing without
// WithScheduler.
func (s *Server) StartScheduler(ctx context.Context) {
	sc := s.sched
	if sc == nil {
		return
	}
	context.AfterFunc(ctx, sc.cancel)
	sc.cron.Start()
	sc.goTracked("scheduler-rescan", func() {
		t := time.NewTicker(sc.cfg.Rescan)
		defer t.Stop()
		for {
			sc.rescan(sc.base)
			s.resumeDueTimers(sc.base)
			s.healthDue()
			s.reflectDue()
			select {
			case <-sc.base.Done():
				return
			case <-t.C:
			}
		}
	})
}

// scheduler runs enabled workers on their schedules.
type scheduler struct {
	s     *Server
	cfg   SchedulerConfig
	cron  *cron.Cron
	slots chan struct{} // one per run allowed at once

	// base is cancelled when the scheduler stops, which stops every run;
	// wg counts the goroutines stop waits for.
	base   context.Context
	cancel context.CancelFunc
	wg     workGroup

	mu      sync.Mutex
	entries map[string]entry    // by workspace and worker
	live    map[string]*liveRun // runs going now, by ID
	waiting map[string]bool     // scheduled runs waiting for a slot, by workspace and worker
	missing map[string]bool     // workspaces whose folder is gone, said once
}

var errStopped = errors.New("the worker scheduler has stopped")

// goTracked runs fn in a tracked goroutine unless the scheduler has stopped
// (checked under mu, so stop's Wait never races a Go).
func (sc *scheduler) goTracked(name string, fn func()) bool {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.base.Err() != nil {
		return false
	}
	sc.wg.Go(name, fn)
	return true
}

// stop cancels every run and waits for them, and for cron's jobs, to end.
func (sc *scheduler) stop() {
	sc.mu.Lock()
	sc.cancel()
	sc.mu.Unlock()
	<-sc.cron.Stop().Done()
	sc.wg.Wait()
}

// entry is a worker registered with cron, as registered.
type entry struct {
	id             cron.EntryID
	hash, cron, tz string
}

func key(dir, name string) string { return dir + "\x00" + name }

// cronSchedule adapts a worker's schedule, which has its own time zone.
type cronSchedule struct{ workers.Schedule }

func (c cronSchedule) Next(t time.Time) time.Time { return c.Schedule.Next(t) }

// rescan brings cron in line with the enabled workers of every workspace
// that has any.
func (sc *scheduler) rescan(ctx context.Context) {
	seen := map[string]bool{}
	for _, dir := range sc.cfg.Store.Workspaces() {
		// A folder that's gone (moved, deleted, an unplugged drive) is said
		// once, not every rescan; its workers run again if it comes back,
		// and Settings › Jobs can forget them (WK-62).
		if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
			sc.mu.Lock()
			said := sc.missing[dir]
			sc.missing[dir] = true
			sc.mu.Unlock()
			if !said {
				slog.Warn("workers: the workspace's folder is gone; its workers don't run until it's back", "workspace", dir)
			}
			continue
		}
		sc.mu.Lock()
		delete(sc.missing, dir)
		sc.mu.Unlock()
		// A workspace that can't be read now keeps its jobs scheduled as
		// they were, until it can.
		keep := func() {
			sc.mu.Lock()
			for k := range sc.entries {
				if strings.HasPrefix(k, dir+"\x00") {
					seen[k] = true
				}
			}
			sc.mu.Unlock()
		}
		w, err := sc.s.workspace(ctx, dir)
		if err != nil {
			slog.Warn("workers: can't open workspace", "workspace", dir, "error", err)
			keep()
			continue
		}
		list, err := w.ListWorkers()
		if err != nil {
			slog.Warn("workers: can't list the workspace's jobs", "workspace", dir, "error", err)
			keep()
			continue
		}
		for _, info := range list {
			// The organization's service runs its own (EN-40).
			if info.State != api.StateEnabled || info.RunsOn == jobspec.Service {
				continue
			}
			k := key(dir, info.Name)
			seen[k] = true
			sc.register(dir, info)
		}
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	for k, e := range sc.entries {
		if !seen[k] {
			sc.cron.Remove(e.id)
			delete(sc.entries, k)
		}
	}
}

// register adds or updates a worker's cron entry, and catches up on a
// missed run when the worker asks for it.
func (sc *scheduler) register(dir string, info api.WorkerInfo) {
	k := key(dir, info.Name)
	sc.mu.Lock()
	old, had := sc.entries[k]
	if had && old.hash == info.Hash && old.cron == info.Cron && old.tz == info.Timezone {
		sc.mu.Unlock()
		return
	}
	if had {
		sc.cron.Remove(old.id)
	}
	sched, err := workers.ParseSchedule(info.Cron, info.Timezone)
	if err != nil {
		// Kept unscheduled, so the same bad schedule is said once.
		sc.entries[k] = entry{hash: info.Hash, cron: info.Cron, tz: info.Timezone}
		sc.mu.Unlock()
		slog.Warn("workers: bad schedule", "workspace", dir, "worker", info.Name, "error", err)
		return
	}
	name := info.Name
	id := sc.cron.Schedule(cronSchedule{sched}, cron.FuncJob(func() {
		if _, err := sc.start(sc.base, dir, name, false); err != nil && !errors.Is(err, api.ErrRunInProgress) && !errors.Is(err, errStopped) {
			slog.Warn("workers: run failed to start", "workspace", dir, "worker", name, "error", err)
		}
	}))
	sc.entries[k] = entry{id: id, hash: info.Hash, cron: info.Cron, tz: info.Timezone}
	sc.mu.Unlock()
	slog.Info("workers: scheduled", "workspace", dir, "worker", name, "cron", info.Cron, "next", sched.Next(time.Now()))

	if !had && info.CatchUp == "once" {
		if last := sc.cfg.Runs.Last(dir, name); !last.IsZero() && sched.Next(last).Before(time.Now()) {
			sc.goTracked("scheduler-catchup:"+name, func() {
				sc.start(sc.base, dir, name, false)
			})
		}
	}
}

// liveRun is a run going now: its record and its latest events (at most
// keptRunEvents, as a background run's), for watchers.
type liveRun struct {
	mu      sync.Mutex
	run     api.Run
	events  []*pb.TurnEvent
	dropped int // events dropped from the front, to keep keptRunEvents
	keep    int // how many to keep instead, when set (tests)
	done    bool
	changed chan struct{} // closed and replaced when events arrive or the run ends
	// stop cancels the run's context with api.ErrRunStopped: the run ends,
	// recorded as stopped.
	stop context.CancelCauseFunc
}

func (lr *liveRun) add(ev *pb.TurnEvent, done bool) {
	lr.mu.Lock()
	defer lr.mu.Unlock()
	if ev != nil {
		lr.events = append(lr.events, ev)
		if over := len(lr.events) - cmp.Or(lr.keep, keptRunEvents); over > 0 {
			// Resliced, not shifted: moving every kept event down on each
			// one added made a long run's events quadratic. The array is
			// copied when append outgrows it; until then the dropped are
			// cleared so they can go.
			clear(lr.events[:over])
			lr.events = lr.events[over:]
			lr.dropped += over
		}
	}
	lr.done = lr.done || done
	close(lr.changed)
	lr.changed = make(chan struct{})
}

// start runs a worker in the background once a slot is free, and returns
// its record as it starts. A manual run fails at once when every slot is
// busy; a scheduled one waits, unless the same worker is already waiting
// (a worker that falls behind runs once, not once per missed tick).
func (sc *scheduler) start(ctx context.Context, dir, name string, manual bool) (api.Run, error) {
	w, err := sc.s.workspace(ctx, dir)
	if err != nil {
		return api.Run{}, err
	}
	if err := sc.acquire(dir, name, manual); err != nil {
		return api.Run{}, err
	}
	started := make(chan api.Run, 1)
	failed := make(chan error, 1)
	// Each run can be stopped on its own (StopWorkerRun); stopping the
	// scheduler stops them all.
	runCtx, cancel := context.WithCancelCause(sc.base)
	if !sc.goTracked("worker-run:"+name, func() {
		defer func() { <-sc.slots }()
		defer cancel(nil)
		var lr *liveRun
		sentResult := false
		defer func() {
			if lr == nil && !sentResult {
				failed <- fmt.Errorf("worker %q failed unexpectedly", name)
			}
		}()
		run, err := w.RunWorker(runCtx, name, engine.RunOptions{
			Manual: manual,
			OnStart: func(r api.Run) {
				lr = &liveRun{run: r, changed: make(chan struct{}), stop: cancel}
				sc.mu.Lock()
				sc.live[r.ID] = lr
				sc.mu.Unlock()
				started <- r
			},
			OnEvent: func(e api.Event) { lr.add(eventMsg(e), false) },
		})
		if lr == nil { // never started
			if err == nil {
				err = fmt.Errorf("worker %q did not start", name)
			}
			sentResult = true
			failed <- err
			return
		}
		finished := &pb.TurnFinished{}
		if run.Status != api.RunSucceeded {
			finished.Error = &pb.ErrorInfo{Reason: "RUN_" + strings.ToUpper(string(run.Status)), Message: run.Error}
		}
		lr.mu.Lock()
		lr.run = run
		lr.mu.Unlock()
		lr.add(&pb.TurnEvent{Kind: &pb.TurnEvent_Finished{Finished: finished}}, true)
		slog.Info("workers: run finished", "workspace", dir, "worker", name, "status", run.Status, "cost_usd", run.CostUSD, "refusals", len(run.Refusals))
		sc.mu.Lock()
		delete(sc.live, run.ID)
		sc.mu.Unlock()
	}) {
		cancel(nil)
		<-sc.slots
		return api.Run{}, errStopped
	}
	select {
	case r := <-started:
		return r, nil
	case err := <-failed:
		return api.Run{}, err
	}
}

// acquire takes a run slot. See start.
func (sc *scheduler) acquire(dir, name string, manual bool) error {
	if manual {
		select {
		case sc.slots <- struct{}{}:
			return nil
		default:
			return apiError(connect.CodeResourceExhausted, "TOO_MANY_RUNS", fmt.Errorf(
				"%d job runs are already going, as many as workers.policy.max_concurrent allows (a change to it applies once the Blitz service restarts)", cap(sc.slots)),
				"max_concurrent", strconv.Itoa(cap(sc.slots)))
		}
	}
	k := key(dir, name)
	sc.mu.Lock()
	if sc.waiting[k] {
		sc.mu.Unlock()
		return api.ErrRunInProgress
	}
	sc.waiting[k] = true
	sc.mu.Unlock()
	defer func() {
		sc.mu.Lock()
		delete(sc.waiting, k)
		sc.mu.Unlock()
	}()
	select {
	case sc.slots <- struct{}{}:
		return nil
	case <-sc.base.Done():
		return errStopped
	}
}

// liveRuns returns the runs going now, for a workspace and worker ("" for
// any).
func (sc *scheduler) liveRuns(dir, name string) []api.Run {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	var out []api.Run
	for _, lr := range sc.live {
		lr.mu.Lock()
		r := lr.run
		lr.mu.Unlock()
		// A run that has ended stays in live a moment while its watchers
		// hear so; its record is already in the run log.
		if r.Status != api.RunRunning {
			continue
		}
		if (dir == "" || r.Workspace == dir) && (name == "" || r.Worker == name) {
			out = append(out, r)
		}
	}
	return out
}

// stopRun stops the run going now with id, and returns its record as it
// was; false when no such run is going.
func (sc *scheduler) stopRun(id string) (api.Run, bool) {
	lr := sc.liveRun(id)
	if lr == nil {
		return api.Run{}, false
	}
	lr.mu.Lock()
	r := lr.run
	lr.mu.Unlock()
	lr.stop(api.ErrRunStopped)
	return r, true
}

func (sc *scheduler) liveRun(id string) *liveRun {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.live[id]
}
