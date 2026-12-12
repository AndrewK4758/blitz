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

// Package server serves Blitz's API (proto/blitz/v1) over Connect:
// one process holding every workspace a user opens, each an engine.Workspace
// (.agents/specs/005 SRV-01, SRV-02).
// Handlers translate between the protos and the engine; they hold no
// logic of their own.
package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	pings "github.com/retail-cortex/blitz/pkg/activity"
	"github.com/retail-cortex/blitz/pkg/api"

	"connectrpc.com/connect"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine"
	"github.com/retail-cortex/blitz/pkg/engine/workers"
	"github.com/retail-cortex/blitz/pkg/images"
	"github.com/retail-cortex/blitz/pkg/signin"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// Opener opens the workspace in dir, an absolute directory. The server
// calls it once per workspace; each call must build its own configuration,
// since a workspace owns and changes it.
type Opener func(ctx context.Context, dir string) (*engine.Workspace, error)

// Server holds the open workspaces and serves the API.
type Server struct {
	// use counts the front ends' use (WithUse; spec_054_active_installs).
	use        *pings.Recorder
	open       Opener
	version    string      // reported by GetServiceInfo
	configDir  string      // the settings directory (--config; \"\" for ~/.blitz)
	cliAddDirs []string    // launch-time --add-dir overrides (ephemeral read-write)
	started    time.Time   // when New ran
	program    os.FileInfo // the executable as it was then (nil if unknown)
	settings   string      // the global settings as they were then (config.RestartStamp)
	logDir     string      // where the diagnostic log is written ("": off)
	shutdown   func()      // stops the service, for Shutdown (nil: it can't)
	sched      *scheduler  // nil: workers aren't run
	broker     *broker
	runs       runs           // background runs
	turns      liveTurns      // turns with an ID, which outlive their streams
	threads    threadProcs    // active threads exposed in blitzd's process table (PR-02)
	evals      evalRuns       // eval runs going on
	models     modelLists     // providers' models, for ListModels
	act        activity       // requests served, for IdleFor
	signins    signin.Runner  // providers' sign-ins, one per provider at a time
	ent        enterpriseConn // the organization's service (spec_053_enterprise)
	upkeep     upkeep         // health checks and reflections going
	prWatch    prWatcher      // background PR check/review poller (SRV-07, SES-65)
	prFetch    func(ctx context.Context, w *workspace, prNumber int) (engine.PullRequestStatus, error)
	mcpToken   string      // bearer token guarding /mcp (SRV-08)
	mcpSrv     *mcp.Server // shared MCP server instance for /mcp (SRV-08)

	voice        voices // the open voice conversations
	mu           sync.Mutex
	workspaces   map[string]*workspace // by canonical directory
	opening      map[string]*opening   // workspaces being opened, by canonical directory
	opens        workGroup             // openWorkspace calls, which Close waits for
	closed       bool
	procWatchMu  sync.Mutex
	procWatchers map[chan struct{}]struct{}
}

// opening is a workspace being opened; done is closed when w or err is set.
type opening struct {
	done chan struct{}
	w    *workspace
	err  error
}

const (
	// keptImages is how many images a workspace keeps for later turns
	// (each at most images.MaxEncodedBytes); older ones are forgotten.
	keptImages = 16
	// maxRequestBytes bounds a request message: an added image (up to
	// images.DefaultMaxInput) is the largest.
	maxRequestBytes = 32 << 20
)

// workspace is an open workspace and what the server keeps for it.
type workspace struct {
	*engine.Workspace

	mu            sync.Mutex
	images        map[string]*images.Image // for Turn.image_ids, by ID
	order         []string                 // images' IDs, least recently used first
	stopProcWatch func()
}

// Close unsubscribes from workspace process notifications and closes the
// underlying workspace.
func (w *workspace) Close() error {
	if w.stopProcWatch != nil {
		w.stopProcWatch()
	}
	return w.Workspace.Close()
}

// New returns a server that opens workspaces with open.
func New(open Opener, opts ...Option) *Server {
	s := &Server{open: open, version: "dev", started: time.Now(), program: programFile(), broker: newBroker(), workspaces: map[string]*workspace{}, opening: map[string]*opening{}}
	s.act.last = s.started
	s.upkeep.ctx, s.upkeep.cancel = context.WithCancel(context.Background())
	for _, o := range opts {
		o(s)
	}
	if s.mcpToken == "" {
		s.mcpToken = newMCPToken()
	}
	s.settings = config.RestartStamp(s.configDir)
	return s
}

// Handler serves every service.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	limit := connect.WithHandlerOptions(connect.WithReadMaxBytes(maxRequestBytes), connect.WithInterceptors(reasons{}))
	mux.Handle(pb.NewSessionServiceHandler(sessionService{s}, limit))
	mux.Handle(pb.NewWorkspaceServiceHandler(workspaceService{s}, limit))
	mux.Handle(pb.NewWorkerServiceHandler(workerService{s}, limit))
	mux.Handle(pb.NewConfigServiceHandler(configService{s}, limit))
	mux.Handle(pb.NewFileServiceHandler(fileService{s}, limit))
	mux.Handle(pb.NewLanguageServiceHandler(languageService{s}, limit))
	mux.Handle(pb.NewTerminalServiceHandler(terminalService{s}, limit))
	mux.Handle(pb.NewVoiceServiceHandler(voiceService{s}, limit))
	mux.Handle("/mcp", s.mcpHandler())
	return s.act.track(s.countUse(mux))
}

// Close closes every workspace, once those being opened are (they close
// themselves, seeing closed); none opens after it.
func (s *Server) Close() error {
	if s.sched != nil {
		s.sched.stop() // runs use their workspace until they end
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.closeMCP()
	s.opens.Wait()
	s.ent.mu.Lock()
	s.ent.stopCatalog()
	s.ent.mu.Unlock()
	s.stopPRWatch()
	s.stopRuns()
	s.stopTurns()
	s.stopEvals()
	s.stopUpkeep()
	s.mu.Lock()
	open := s.workspaces
	s.workspaces = map[string]*workspace{}
	s.mu.Unlock()
	var errs []error
	for _, w := range open {
		errs = append(errs, w.Close())
	}
	return errors.Join(errs...)
}

var errServerClosed = errors.New("the service is shutting down")

// canonical is the key a workspace is kept under: its absolute directory
// with symlinks resolved, so two spellings share one workspace.
func canonical(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("workspace %q is not an absolute directory", dir)
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(dir))
	if err != nil {
		return "", err
	}
	return real, nil
}

// workspace returns the open workspace for dir, opening it on first use.
func (s *Server) workspace(ctx context.Context, dir string) (*workspace, error) {
	// Ensure ~/.blitz/scratch-workspace exists on demand for project-less
	// Desktop scratch threads (Implements: DESK-10, DSK-124).
	if config.IsScratchWorkspace(s.configDir, dir) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, apiError(connect.CodeFailedPrecondition, "OPEN_FAILED", err, "workspace", dir)
		}
	}
	key, err := canonical(dir)
	if err != nil {
		return nil, apiError(connect.CodeInvalidArgument, "INVALID_WORKSPACE", err, "workspace", dir)
	}
	// Opening can be slow (models, MCP servers): other workspaces don't
	// wait for it, and callers for the same one share it.
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, apiError(connect.CodeUnavailable, "SHUTTING_DOWN", errServerClosed)
	}
	if w, ok := s.workspaces[key]; ok {
		s.mu.Unlock()
		return w, nil
	}
	op, ok := s.opening[key]
	if !ok {
		op = &opening{done: make(chan struct{})}
		s.opening[key] = op
		s.opens.Go("open-workspace:"+key, func() { s.openWorkspace(key, op) })
	}
	s.mu.Unlock()
	select {
	case <-op.done:
		return op.w, op.err
	case <-ctx.Done():
		return nil, connect.NewError(connect.CodeCanceled, ctx.Err())
	}
}

// openWorkspace opens the workspace for key and settles op. It doesn't use
// the first caller's context: others may be waiting on it.
func (s *Server) openWorkspace(key string, op *opening) {
	defer func() {
		if op.w == nil && op.err == nil {
			s.mu.Lock()
			if s.opening[key] == op {
				delete(s.opening, key)
			}
			s.mu.Unlock()
			op.err = apiError(connect.CodeInternal, "OPEN_FAILED", errors.New("workspace open failed unexpectedly"), "workspace", key)
		}
		close(op.done)
	}()
	aw, err := s.open(context.Background(), key)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.opening, key)
	switch {
	case errors.Is(err, api.ErrWorkspaceBusy):
		op.err = apiError(connect.CodeFailedPrecondition, "WORKSPACE_BUSY", err, "workspace", key)
		return
	case errors.Is(err, api.ErrSandboxUnavailable):
		op.err = apiError(connect.CodeFailedPrecondition, "SANDBOX_UNAVAILABLE", err, "workspace", key)
		return
	case err != nil:
		op.err = apiError(connect.CodeFailedPrecondition, "OPEN_FAILED", err, "workspace", key)
		return
	case s.closed:
		aw.Close()
		op.err = apiError(connect.CodeUnavailable, "SHUTTING_DOWN", errServerClosed)
		return
	}
	// Approvals and questions go to the client running the turn.
	aw.Tools().Hooks().SetApprover(s.broker.approve)
	aw.Tools().Hooks().SetUserPrompter(s.broker.question)
	stopProcWatch := aw.OnProcessChange(s.notifyProcWatchers)
	op.w = &workspace{Workspace: aw, images: map[string]*images.Image{}, stopProcWatch: stopProcWatch}
	s.workspaces[key] = op.w
	s.notifyProcWatchers()
}

// errTurnRunning refuses to close a workspace while a turn runs in it:
// closing would cut the turn off, maybe another client's.
var errTurnRunning = errors.New("a turn is running in this workspace")

// errTerminalsRunning refuses to close a workspace while terminals are
// open in it: closing would end their shells.
var errTerminalsRunning = errors.New("terminals are open in this workspace")

// closeWorkspace closes and forgets the workspace for dir, if open.
func (s *Server) closeWorkspace(dir string) error {
	key, err := canonical(dir)
	if err != nil {
		return apiError(connect.CodeInvalidArgument, "INVALID_WORKSPACE", err, "workspace", dir)
	}
	s.mu.Lock()
	w, ok := s.workspaces[key]
	if ok && w.Busy() {
		s.mu.Unlock()
		return apiError(connect.CodeFailedPrecondition, "TURN_RUNNING", errTurnRunning, "workspace", dir)
	}
	// Closing ends its terminals' shells, a build or an editor in one too
	// (security review terminal#3): a trust decision then applies when
	// the workspace next opens.
	if ok && w.Terminals() != nil && w.Terminals().Running() > 0 {
		s.mu.Unlock()
		return apiError(connect.CodeFailedPrecondition, "TERMINALS_RUNNING", errTerminalsRunning, "workspace", dir)
	}
	delete(s.workspaces, key)
	s.mu.Unlock()
	if !ok {
		return nil
	}
	return w.Close()
}

// openDirs returns the open workspaces' directories, sorted.
func (s *Server) openDirs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for dir := range s.workspaces {
		out = append(out, dir)
	}
	slices.Sort(out)
	return out
}

type callerContextKey struct{}

// WithCaller returns a child context carrying an authenticated caller identity
// for service-level audit logging.
func WithCaller(ctx context.Context, caller string) context.Context {
	return context.WithValue(ctx, callerContextKey{}, strings.TrimSpace(caller))
}

// callerFromContext returns the authenticated caller identity, or "local"
// for direct local socket connections.
func callerFromContext(ctx context.Context) string {
	if ctx != nil {
		if caller, ok := ctx.Value(callerContextKey{}).(string); ok && strings.TrimSpace(caller) != "" {
			return strings.TrimSpace(caller)
		}
	}
	return "local"
}

// WithCLIAddDirs records launch-time --add-dir roots supplied to blitzd so
// WorkspaceService.ListExternalDirs can surface ephemeral CLI roots without
// persisting them into settings files.
func WithCLIAddDirs(dirs []string) Option {
	return func(s *Server) {
		s.cliAddDirs = slices.Clone(dirs)
	}
}

// lookupOpenWorkspace returns the already-open workspace matching dir without
// opening a closed workspace.
func (s *Server) lookupOpenWorkspace(dir string) (*workspace, bool) {
	key, err := canonical(dir)
	if err != nil {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.workspaces[key]
	return w, ok
}

// openWorkspacesForScope returns open workspaces affected by a config write in
// scope dir (all open workspaces when dir == "", else only the matching root).
func (s *Server) openWorkspacesForScope(dir string) []*workspace {
	key := ""
	if dir != "" {
		c, err := canonical(dir)
		if err != nil {
			key = filepath.Clean(dir)
		} else {
			key = c
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*workspace
	for d, w := range s.workspaces {
		if dir == "" || d == key {
			out = append(out, w)
		}
	}
	return out
}

// keepImage remembers an image for later turns and returns its message.
func (w *workspace) keepImage(img *images.Image) *pb.Image {
	w.mu.Lock()
	w.images[img.SHA256] = img
	w.touchImage(img.SHA256)
	for len(w.order) > keptImages {
		delete(w.images, w.order[0])
		w.order = w.order[1:]
	}
	w.mu.Unlock()
	return imageMsg(img)
}

// image returns a kept image by ID.
func (w *workspace) image(id string) (*images.Image, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	img, ok := w.images[id]
	if !ok {
		return nil, apiError(connect.CodeNotFound, "UNKNOWN_IMAGE", fmt.Errorf("no image %q: load or add it first", id), "id", id)
	}
	w.touchImage(id)
	return img, nil
}

// touchImage makes id the most recently used image. w.mu is held.
func (w *workspace) touchImage(id string) {
	w.order = slices.DeleteFunc(w.order, func(o string) bool { return o == id })
	w.order = append(w.order, id)
}

// apiError is a Connect error with an ErrorInfo detail. kv are metadata
// key-value pairs.
func apiError(code connect.Code, reason string, err error, kv ...string) *connect.Error {
	info := &pb.ErrorInfo{Reason: reason, Message: err.Error()}
	if len(kv) > 0 {
		info.Metadata = map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			info.Metadata[kv[i]] = kv[i+1]
		}
	}
	ce := connect.NewError(code, err)
	if d, derr := connect.NewErrorDetail(info); derr == nil {
		ce.AddDetail(d)
	}
	return ce
}

// toAPI maps internal/app's typed errors to Connect codes and reasons.
func toAPI(err error) error {
	if err == nil {
		return nil
	}
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce
	}
	var (
		unknownAgent   *api.UnknownAgentError
		resume         *api.ResumeError
		invalidSetting *api.InvalidSettingError
		unknownSetting *api.UnknownSettingError
		blocked        *api.BlockedError
		invalidWorker  *workers.InvalidError
	)
	switch {
	case errors.As(err, &unknownAgent):
		return apiError(connect.CodeNotFound, "UNKNOWN_AGENT", err, "name", unknownAgent.Name)
	case errors.As(err, &resume):
		return apiError(connect.CodeNotFound, "RESUME_FAILED", err)
	case errors.As(err, &invalidSetting):
		return apiError(connect.CodeInvalidArgument, "INVALID_SETTING", err)
	case errors.As(err, &unknownSetting):
		return apiError(connect.CodeInvalidArgument, "UNKNOWN_SETTING", err, "key", unknownSetting.Key)
	case errors.As(err, &blocked):
		return apiError(connect.CodePermissionDenied, "PROMPT_BLOCKED", err, "reason", blocked.Reason)
	case errors.As(err, &invalidWorker):
		return apiError(connect.CodeFailedPrecondition, "WORKER_INVALID", err)
	}
	for _, m := range []struct {
		target error
		code   connect.Code
		reason string
	}{
		{api.ErrNoActiveSession, connect.CodeFailedPrecondition, "NO_ACTIVE_SESSION"},
		{api.ErrMaxTurns, connect.CodeResourceExhausted, "MAX_TURNS"},
		{api.ErrUnknownMode, connect.CodeInvalidArgument, "UNKNOWN_MODE"},
		{api.ErrBadRule, connect.CodeInvalidArgument, "BAD_RULE"},
		{api.ErrUnknownCommand, connect.CodeNotFound, "UNKNOWN_COMMAND"},
		{api.ErrBypassNeedsSandbox, connect.CodeFailedPrecondition, "BYPASS_NEEDS_SANDBOX"},
		{api.ErrUnsafeNotHere, connect.CodeFailedPrecondition, "UNSAFE_NOT_HERE"},
		{api.ErrCostLimit, connect.CodeResourceExhausted, "COST_LIMIT"},
		{api.ErrTimeLimit, connect.CodeDeadlineExceeded, "TIME_LIMIT"},
		{api.ErrSnapshotNameTaken, connect.CodeAlreadyExists, "SNAPSHOT_NAME_TAKEN"},
		{api.ErrNoNote, connect.CodeNotFound, "NO_NOTE"},
		{api.ErrNoGoal, connect.CodeNotFound, "NO_GOAL"},
		{api.ErrBadModelRef, connect.CodeInvalidArgument, "BAD_MODEL_REF"},
		{api.ErrInvalidAgency, connect.CodeInvalidArgument, "INVALID_AGENCY"},
		{api.ErrUndoConflict, connect.CodeFailedPrecondition, "UNDO_CONFLICT"},
		{api.ErrNothingToUndo, connect.CodeFailedPrecondition, "NOTHING_TO_UNDO"},
		{api.ErrApprovalsStillSaved, connect.CodeFailedPrecondition, "APPROVALS_STILL_SAVED"},
		{api.ErrSearchDisabled, connect.CodeFailedPrecondition, "SEARCH_DISABLED"},
		{api.ErrGraphDisabled, connect.CodeFailedPrecondition, "GRAPH_DISABLED"},
		{api.ErrUnknownSearchSource, connect.CodeInvalidArgument, "UNKNOWN_SEARCH_SOURCE"},
		{api.ErrEmptySearch, connect.CodeInvalidArgument, "EMPTY_SEARCH"},
		{api.ErrNoEmbeddings, connect.CodeFailedPrecondition, "NO_EMBEDDINGS"},
		{api.ErrUnknownSearchMode, connect.CodeInvalidArgument, "UNKNOWN_SEARCH_MODE"},
		{api.ErrSteerTooLate, connect.CodeFailedPrecondition, "STEER_TOO_LATE"},
		{api.ErrSessionBusy, connect.CodeFailedPrecondition, "SESSION_BUSY"},
		{api.ErrSessionOpen, connect.CodeFailedPrecondition, "SESSION_OPEN"},
		{api.ErrSessionNotFound, connect.CodeNotFound, "SESSION_NOT_FOUND"},
		{api.ErrInvalidLifecycle, connect.CodeInvalidArgument, "INVALID_LIFECYCLE"},
		{api.ErrNotRewindPoint, connect.CodeInvalidArgument, "NOT_REWIND_POINT"},
		{api.ErrCantRewindConversation, connect.CodeFailedPrecondition, "CANT_REWIND_CONVERSATION"},
		{api.ErrUnknownRewindMode, connect.CodeInvalidArgument, "UNKNOWN_REWIND_MODE"},
		{api.ErrScriptsDisabled, connect.CodeFailedPrecondition, "SCRIPTS_DISABLED"},
		{api.ErrUnknownLocale, connect.CodeInvalidArgument, "UNKNOWN_LOCALE"},
		{api.ErrImagesDisabled, connect.CodeFailedPrecondition, "IMAGES_DISABLED"},
		{api.ErrUnsupportedMedia, connect.CodeFailedPrecondition, "UNSUPPORTED_MEDIA"},
		{api.ErrNoFetch, connect.CodeFailedPrecondition, "NO_FETCH"},
		{api.ErrNoSearch, connect.CodeFailedPrecondition, "NO_SEARCH"},
		{api.ErrNothingToCompact, connect.CodeFailedPrecondition, "NOTHING_TO_COMPACT"},
		{api.ErrOutputLimit, connect.CodeResourceExhausted, "OUTPUT_LIMIT"},
		{api.ErrRefused, connect.CodeFailedPrecondition, "MODEL_REFUSED"},
		{api.ErrBlocked, connect.CodeFailedPrecondition, "BLOCKED"},
		{api.ErrRecitation, connect.CodeFailedPrecondition, "RECITATION"},
		{api.ErrMalformedToolCall, connect.CodeFailedPrecondition, "MALFORMED_TOOL_CALL"},
		{api.ErrContextLength, connect.CodeResourceExhausted, "CONTEXT_LENGTH"},
		{api.ErrUnknownWorker, connect.CodeNotFound, "UNKNOWN_WORKER"},
		{api.ErrWorkerNotEnabled, connect.CodeFailedPrecondition, "WORKER_DISABLED"},
		{api.ErrRunInProgress, connect.CodeFailedPrecondition, "RUN_IN_PROGRESS"},
		{api.ErrWorkersDisabled, connect.CodeFailedPrecondition, "WORKERS_DISABLED"},
		{api.ErrHashMismatch, connect.CodeFailedPrecondition, "HASH_MISMATCH"},
		{api.ErrWorkerExists, connect.CodeAlreadyExists, "WORKER_EXISTS"},
		{api.ErrUnknownProcess, connect.CodeNotFound, "UNKNOWN_PROCESS"},
		{api.ErrProjectChanged, connect.CodeFailedPrecondition, "PROJECT_CHANGED"},
		{api.ErrUnknownTask, connect.CodeNotFound, "UNKNOWN_TASK"},
		{api.ErrUnknownRequest, connect.CodeNotFound, "UNKNOWN_REQUEST"},
		// Plugins (Implements: SRV-09, PLG-50, PLG-52, PLG-53, PLG-54, PLG-55).
		{api.ErrPluginNotFound, connect.CodeNotFound, "PLUGIN_NOT_FOUND"},
		{api.ErrPluginNotTrusted, connect.CodeFailedPrecondition, "PLUGIN_NOT_TRUSTED"},
		{api.ErrPluginHashMismatch, connect.CodeFailedPrecondition, "PLUGIN_HASH_MISMATCH"},
		{api.ErrPluginNoCLI, connect.CodeFailedPrecondition, "PLUGIN_NO_CLI"},
		{api.ErrPluginCommandNotFound, connect.CodeNotFound, "PLUGIN_COMMAND_NOT_FOUND"},
		{api.ErrPluginOrgDisabled, connect.CodePermissionDenied, "PLUGIN_ORG_DISABLED"},
		{api.ErrPluginSandboxUnavailable, connect.CodeFailedPrecondition, "PLUGIN_SANDBOX_UNAVAILABLE"},
		{api.ErrPluginGoUnavailable, connect.CodeFailedPrecondition, "PLUGIN_GO_UNAVAILABLE"},
		{api.ErrPluginApplyExpired, connect.CodeNotFound, "PLUGIN_APPLY_EXPIRED"},
	} {
		if errors.Is(err, m.target) {
			return apiError(m.code, m.reason, err)
		}
	}
	if errors.Is(err, context.Canceled) {
		return connect.NewError(connect.CodeCanceled, err)
	}
	return apiError(connect.CodeInternal, "INTERNAL", err)
}

// reasons gives every error a handler returns its ErrorInfo (SVC-30): an
// error that isn't a Connect error goes through toAPI, and a Connect error
// with no ErrorInfo gets one, its reason its code's name (INVALID_ARGUMENT,
// INTERNAL, ...). A call cancelled or out of time is left as it is, so a
// client reads it as its context's own error.
type reasons struct{}

func (reasons) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, r connect.AnyRequest) (connect.AnyResponse, error) {
		res, err := next(ctx, r)
		return res, withReason(err)
	}
}

func (reasons) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (reasons) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		return withReason(next(ctx, conn))
	}
}

// withReason is err with its ErrorInfo, as reasons gives it.
func withReason(err error) error {
	if err == nil {
		return nil
	}
	var ce *connect.Error
	if !errors.As(err, &ce) {
		err = toAPI(err)
		if !errors.As(err, &ce) {
			return err
		}
	}
	if ce.Code() == connect.CodeCanceled || ce.Code() == connect.CodeDeadlineExceeded {
		return ce
	}
	for _, d := range ce.Details() {
		if v, derr := d.Value(); derr == nil {
			if _, ok := v.(*pb.ErrorInfo); ok {
				return ce
			}
		}
	}
	return apiError(ce.Code(), strings.ToUpper(ce.Code().String()), errors.New(ce.Message()))
}

// errorInfo is err as an ErrorInfo message, for errors reported inside a
// response rather than as the call's error.
func errorInfo(err error) *pb.ErrorInfo {
	if err == nil {
		return nil
	}
	var ce *connect.Error
	if errors.As(toAPI(err), &ce) {
		for _, d := range ce.Details() {
			if v, derr := d.Value(); derr == nil {
				if info, ok := v.(*pb.ErrorInfo); ok {
					return info
				}
			}
		}
	}
	return &pb.ErrorInfo{Reason: "INTERNAL", Message: err.Error()}
}
