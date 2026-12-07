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

// Package client is a workspace held by the Blitz service, reached
// over its socket: an api.Backend, so front ends drive it exactly as they
// drive a local *engine.Workspace.
package client

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/socket"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/i18n"
	"github.com/retail-cortex/blitz/pkg/images"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"google.golang.org/protobuf/types/known/durationpb"
)

// Remote is one workspace in the service.
type Remote struct {
	dir        string
	sessions   pb.SessionServiceClient
	workspaces pb.WorkspaceServiceClient
	config     pb.ConfigServiceClient
	languages  pb.LanguageServiceClient
	// warn reports calls that failed where Backend has no error to return
	// (a listing comes back empty instead).
	warn     func(string)
	modelErr error

	mu      sync.Mutex
	approve api.Approver
	ask     api.UserPromptFunc
	// ran are the sessions this client ran turns in: their background
	// processes are the ones it accounts for when it exits.
	ran []string
}

var _ api.Backend = (*Remote)(nil)

// Attach opens dir (made absolute) in the service listening on sock.
func Attach(ctx context.Context, sock, dir string, warn func(string)) (*Remote, error) {
	return AttachHTTP(ctx, socket.Client(sock), socket.BaseURL, dir, warn)
}

// AttachHTTP is Attach over any HTTP client, e.g. in tests.
func AttachHTTP(ctx context.Context, hc connect.HTTPClient, baseURL, dir string, warn func(string)) (*Remote, error) {
	abs, err := filepath.Abs(config.ExpandHome(dir))
	if err != nil {
		return nil, err
	}
	if warn == nil {
		warn = func(string) {}
	}
	r := &Remote{
		dir:        abs,
		sessions:   pb.NewSessionServiceClient(hc, baseURL),
		workspaces: pb.NewWorkspaceServiceClient(hc, baseURL),
		config:     pb.NewConfigServiceClient(hc, baseURL),
		languages:  pb.NewLanguageServiceClient(hc, baseURL),
		warn:       warn,
	}
	// Opens the workspace in the service, and says whether its model works.
	m, err := r.workspaces.GetModel(ctx, connect.NewRequest(&pb.GetModelRequest{Workspace: abs}))
	if err != nil {
		return nil, fromAPI(err)
	}
	if m.Msg.Unavailable != "" {
		r.modelErr = errors.New(m.Msg.Unavailable)
	}
	return r, nil
}

// Release asks the service on sock to close dir's workspace, so another
// process can open it: refused (an error) while a turn runs there; nothing
// to do when it isn't open (WorkspaceService.CloseWorkspace).
func Release(ctx context.Context, sock, dir string) error {
	abs, err := filepath.Abs(config.ExpandHome(dir))
	if err != nil {
		return err
	}
	c := pb.NewWorkspaceServiceClient(socket.Client(sock), socket.BaseURL)
	_, err = c.CloseWorkspace(ctx, connect.NewRequest(&pb.CloseWorkspaceRequest{Workspace: abs}))
	return fromAPI(err)
}

// failed reports a call Backend can't return an error from.
func (r *Remote) failed(what string, err error) {
	r.warn(fmt.Sprintf("%s: %v", what, fromAPI(err)))
}

// Dir is the workspace's directory.
func (r *Remote) Dir() string { return r.dir }

// ModelErr is why the workspace's model was unavailable when attaching
// (nil if it worked).
func (r *Remote) ModelErr() error { return r.modelErr }

// Close leaves the workspace open in the service, for other clients.
func (r *Remote) Close() error { return nil }

// SetUI sets how Run asks the user: approve for approval requests, ask for
// the agent's questions.
func (r *Remote) SetUI(approve api.Approver, ask api.UserPromptFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.approve, r.ask = approve, ask
}

// ImagesEnabled reports whether the workspace accepts images (its
// [images] settings, from GetSettings).
func (r *Remote) ImagesEnabled() bool { return r.getSettings().ImagesEnabled }

// How a turn's stream is taken up again when it drops (spec_021_service
// SVC-20a): less long than the minute the service keeps a turn nobody
// watches.
var (
	turnGiveUp   = 45 * time.Second
	turnRetries  = []time.Duration{100 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond, time.Second}
	turnRetryMax = 2 * time.Second
	turnStopWait = 10 * time.Second
)

// newTurnID names a turn for the service: 128 random bits, in hex (a
// variable so that tests know the name).
var newTurnID = func() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// streamDropped reports whether a turn's stream failed as a connection
// does (the network changed, the socket closed), rather than with the
// service's own answer: every error the service sends has a reason
// (SVC-30a), and one made here has none.
func streamDropped(err error) bool {
	var ce *connect.Error
	if !errors.As(err, &ce) {
		return err != nil
	}
	for _, d := range ce.Details() {
		if v, derr := d.Value(); derr == nil {
			if _, ok := v.(*pb.ErrorInfo); ok {
				return false
			}
		}
	}
	// Whatever its code: a stream cut mid-message is "incomplete
	// envelope", an invalid argument by its code.
	return true
}

// Run runs a turn in the service, answering its approval requests and
// questions through the UI set with SetUI. OnFinished runs when the turn's
// last event arrives, after the service has collected unread steer
// messages; a message sent later waits for the agent's next turn.
//
// The turn has a name, so it outlives its stream (SVC-20a): when the
// stream drops, Run asks for the turn again from the last event it
// received, for up to turnGiveUp, and the turn carries on as if nothing
// happened. Stopping is said, not left to the stream's end: when ctx
// ends (Ctrl-C), the service is told to stop the turn.
func (r *Remote) Run(ctx context.Context, sessionID string, t api.Turn, on func(api.Event)) (api.TurnResult, error) {
	turn := &pb.Turn{
		Text: t.Text, Prompt: t.Prompt, Plan: t.Plan, ReadOnly: t.ReadOnly, Aside: t.Aside, Accepted: t.Accepted,
		MaxTurns: int32(t.MaxTurns), FetchGrants: t.FetchGrants, MaxCostUsd: t.MaxCostUSD, Command: t.Command,
	}
	if t.Timeout > 0 {
		turn.Timeout = durationpb.New(t.Timeout)
	}
	for _, img := range t.Images {
		turn.ImageIds = append(turn.ImageIds, img.SHA256)
	}
	turn.Context = contextMsgs(t.Context)
	r.ranIn(sessionID)
	r.mu.Lock()
	approve, ask := r.approve, r.ask
	r.mu.Unlock()

	id := newTurnID()
	// stop tells the service to stop the turn, which the stream's end no
	// longer does; ctx has ended, so it's asked on a context of its own.
	stop := func() {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), turnStopWait)
		defer cancel()
		_, _ = r.sessions.StopTurn(sctx, connect.NewRequest(&pb.StopTurnRequest{Workspace: r.dir, TurnId: id}))
	}
	var last uint64 // the last event received, by its seq
	var lost time.Time
	tries := 0
	for {
		res, done, err := r.follow(ctx, sessionID, turn, id, &last, t, approve, ask, on, func() { lost, tries = time.Time{}, 0 })
		if done {
			return res, err
		}
		switch {
		case ctx.Err() != nil:
			stop()
			return api.TurnResult{}, cmp.Or(fromAPI(err), ctx.Err())
		case last == 0 || !streamDropped(err):
			// The service's own answer; or a service that doesn't number
			// its events (an older one, whose turn ended with the stream):
			// asking again would run the prompt twice.
			if err == nil {
				err = errors.New(i18n.T("attached.turn_unfinished"))
			}
			return api.TurnResult{}, fromAPI(err)
		}
		if lost.IsZero() {
			lost = time.Now()
		}
		if time.Since(lost) >= turnGiveUp {
			stop() // no longer followed: so it doesn't run on unseen
			return api.TurnResult{}, fromAPI(err)
		}
		wait := turnRetryMax
		if tries < len(turnRetries) {
			wait = turnRetries[tries]
		}
		tries++
		select {
		case <-ctx.Done():
			stop()
			return api.TurnResult{}, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// follow reads the turn's stream once, from the event after *last: done
// with the turn's result when its last event came; else why the stream
// ended (nil when it ended without one), to be asked for again or not.
// alive is called for each message, which shows the service is there.
func (r *Remote) follow(ctx context.Context, sessionID string, turn *pb.Turn, id string, last *uint64, t api.Turn, approve api.Approver, ask api.UserPromptFunc, on func(api.Event), alive func()) (api.TurnResult, bool, error) {
	stream, err := r.sessions.RunTurn(ctx, connect.NewRequest(&pb.RunTurnRequest{Workspace: r.dir, SessionId: sessionID, Turn: turn, TurnId: id, AfterSeq: *last}))
	if err != nil {
		return api.TurnResult{}, false, err
	}
	defer stream.Close()
	for stream.Receive() {
		alive()
		m := stream.Msg()
		if m.Seq > 0 {
			if m.Seq <= *last {
				continue // sent again: already acted on
			}
			*last = m.Seq
		}
		ev := m.Event
		if ev == nil {
			continue
		}
		switch k := ev.Kind.(type) {
		case *pb.TurnEvent_Accepted:
			if t.OnAccepted != nil {
				t.OnAccepted()
			}
		case *pb.TurnEvent_ApprovalRequest:
			r.answerApproval(ctx, approve, k.ApprovalRequest)
		case *pb.TurnEvent_Question:
			r.answerQuestion(ctx, ask, k.Question)
		case *pb.TurnEvent_Finished:
			if t.OnFinished != nil {
				t.OnFinished()
			}
			f := k.Finished
			res := api.TurnResult{Output: f.Output, Before: usage(f.Before), After: usage(f.After), Leftover: f.Leftover}
			return res, true, errorFromInfo(f.Error)
		default:
			if e, ok := event(ev); ok {
				on(e)
			}
		}
	}
	return api.TurnResult{}, false, stream.Err()
}

func (r *Remote) answerApproval(ctx context.Context, approve api.Approver, req *pb.ApprovalRequest) {
	d := api.DecisionDeny
	if approve != nil {
		var err error
		if d, err = approve(ctx, api.ApprovalRequest{
			Tool: req.Tool, Kind: actionKind(req.Kind), Detail: req.Detail, Diff: req.Diff, KeyLabel: req.ScopeLabel,
			Key: req.Key, Targets: req.Targets, MustAsk: req.MustAsk, ReviewerDenied: req.ReviewerDenied,
		}); err != nil {
			d = api.DecisionDeny
		}
	}
	if ctx.Err() != nil {
		return // the turn is being stopped: there's nothing left to answer
	}
	if _, err := r.sessions.Approve(ctx, connect.NewRequest(&pb.ApproveRequest{Workspace: r.dir, RequestId: req.RequestId, Decision: decisionMsg(d)})); err != nil {
		r.failed("answering an approval", err)
	}
}

func (r *Remote) answerQuestion(ctx context.Context, ask api.UserPromptFunc, q *pb.Question) {
	answer := ""
	if ask != nil {
		if q.MultiSelect {
			ctx = api.WithMultiSelect(ctx)
		}
		ctx = api.WithChoices(ctx, choicesOf(q.Choices), q.Order)
		if q.Secret {
			ctx = api.WithSecretAnswer(ctx)
		}
		answer, _ = ask(ctx, q.Question, q.Options)
	}
	if _, err := r.sessions.Answer(ctx, connect.NewRequest(&pb.AnswerRequest{Workspace: r.dir, RequestId: q.RequestId, Answer: answer})); err != nil {
		r.failed("answering a question", err)
	}
}

// Steer adds text to the turn running in sessionID, which the agent reads
// before its next step (SessionService.Steer).
func (r *Remote) Steer(ctx context.Context, sessionID, text string) error {
	_, err := r.sessions.Steer(ctx, connect.NewRequest(&pb.SteerRequest{Workspace: r.dir, SessionId: sessionID, Text: text}))
	return fromAPI(err)
}

// OpenSession picks the session to use, as the CLI does at start: the one
// resume names (an ID, or a snapshot to start from), the latest when cont
// is set, else a new one. It reports whether a session was resumed
// (SessionService.OpenSession).
func (r *Remote) OpenSession(resume string, cont bool) (api.SessionInfo, bool, error) {
	res, err := r.sessions.OpenSession(context.Background(), connect.NewRequest(&pb.OpenSessionRequest{Workspace: r.dir, Resume: resume, ContinueLatest: cont}))
	if err != nil {
		return api.SessionInfo{}, false, fromAPI(err)
	}
	return session(res.Msg.Session), res.Msg.Resumed, nil
}

// ActiveSession returns the session in use and whether there is one
// (SessionService.GetActiveSession) (on failure, warn is told and it returns nothing).
func (r *Remote) ActiveSession() (api.SessionInfo, bool) {
	res, err := r.sessions.GetActiveSession(context.Background(), connect.NewRequest(&pb.GetActiveSessionRequest{Workspace: r.dir}))
	if err != nil {
		r.failed("reading the active session", err)
		return api.SessionInfo{}, false
	}
	if res.Msg.Session == nil {
		return api.SessionInfo{}, false
	}
	return session(res.Msg.Session), true
}

// ListSessions lists the workspace's sessions, or every workspace's with
// all (SessionService.ListSessions).
func (r *Remote) ListSessions(all bool) ([]api.SessionInfo, error) {
	res, err := r.sessions.ListSessions(context.Background(), connect.NewRequest(&pb.ListSessionsRequest{Workspace: r.dir, All: all}))
	if err != nil {
		return nil, fromAPI(err)
	}
	return sessions(res.Msg.Sessions), nil
}

// NewSession starts a new session and makes it active (SessionService.NewSession).
func (r *Remote) NewSession() (api.SessionInfo, error) {
	res, err := r.sessions.NewSession(context.Background(), connect.NewRequest(&pb.NewSessionRequest{Workspace: r.dir}))
	if err != nil {
		return api.SessionInfo{}, fromAPI(err)
	}
	return session(res.Msg.Session), nil
}

// LoadSession makes the session ref names active: an ID, or a snapshot's
// name, which starts a new session copied from it (reported as branched)
// (SessionService.LoadSession).
func (r *Remote) LoadSession(ref string) (api.SessionInfo, bool, error) {
	res, err := r.sessions.LoadSession(context.Background(), connect.NewRequest(&pb.LoadSessionRequest{Workspace: r.dir, Ref: ref}))
	if err != nil {
		return api.SessionInfo{}, false, fromAPI(err)
	}
	return session(res.Msg.Session), res.Msg.Branched, nil
}

// SaveSnapshot saves the active session as the named snapshot; force
// replaces one of that name (SessionService.SaveSnapshot).
func (r *Remote) SaveSnapshot(name string, force bool) (api.SessionInfo, error) {
	res, err := r.sessions.SaveSnapshot(context.Background(), connect.NewRequest(&pb.SaveSnapshotRequest{Workspace: r.dir, Name: name, Force: force}))
	if err != nil {
		return api.SessionInfo{}, fromAPI(err)
	}
	return session(res.Msg.Snapshot), nil
}

// RenameSession gives the active session a title (SessionService.RenameSession).
func (r *Remote) RenameSession(title string) (api.SessionInfo, error) {
	res, err := r.sessions.RenameSession(context.Background(), connect.NewRequest(&pb.RenameSessionRequest{Workspace: r.dir, Title: title}))
	if err != nil {
		return api.SessionInfo{}, fromAPI(err)
	}
	return session(res.Msg.Session), nil
}

// ForkSession starts a copy of the active session (SessionService.ForkSession).
func (r *Remote) ForkSession(ctx context.Context, turn int) (api.SessionInfo, error) {
	res, err := r.sessions.ForkSession(ctx, connect.NewRequest(&pb.ForkSessionRequest{Workspace: r.dir, Turn: int32(turn)}))
	if err != nil {
		return api.SessionInfo{}, fromAPI(err)
	}
	return session(res.Msg.Session), nil
}

// ExportSession is a session as Markdown (SessionService.ExportSession).
func (r *Remote) ExportSession(id string) (string, error) {
	res, err := r.sessions.ExportSession(context.Background(), connect.NewRequest(&pb.ExportSessionRequest{Workspace: r.dir, SessionId: id}))
	if err != nil {
		return "", fromAPI(err)
	}
	return res.Msg.Markdown, nil
}

// Reasoning is session id's turns and one turn's reasoning graph
// (SessionService.GetReasoning).
func (r *Remote) Reasoning(id string, turn int) (api.Reasoning, error) {
	req := &pb.GetReasoningRequest{Workspace: r.dir, SessionId: id}
	if turn >= 0 {
		t := int32(turn)
		req.Turn = &t
	}
	res, err := r.sessions.GetReasoning(context.Background(), connect.NewRequest(req))
	if err != nil {
		return api.Reasoning{}, fromAPI(err)
	}
	return reasoningOf(res.Msg), nil
}

// MoveSession carries session id into this client's workspace in the
// service and makes it active there (SessionService.MoveSession, /cd).
func (r *Remote) MoveSession(id string) (api.SessionInfo, error) {
	res, err := r.sessions.MoveSession(context.Background(), connect.NewRequest(&pb.MoveSessionRequest{Workspace: r.dir, SessionId: id}))
	if err != nil {
		return api.SessionInfo{}, fromAPI(err)
	}
	r.ranIn(id)
	return session(res.Msg.Session), nil
}

// ListAgents lists the agents the workspace offers, marking the active one
// (WorkspaceService.ListAgents) (on failure, warn is told and it returns nothing).
func (r *Remote) ListAgents() []api.AgentInfo {
	res, err := r.workspaces.ListAgents(context.Background(), connect.NewRequest(&pb.ListAgentsRequest{Workspace: r.dir}))
	if err != nil {
		r.failed("listing agents", err)
		return nil
	}
	out := make([]api.AgentInfo, len(res.Msg.Agents))
	for i, a := range res.Msg.Agents {
		out[i] = agent(a)
	}
	return out
}

// ActiveAgent is the agent in use (from ListAgents).
func (r *Remote) ActiveAgent() api.AgentInfo {
	for _, a := range r.ListAgents() {
		if a.Active {
			return a
		}
	}
	return api.AgentInfo{}
}

// SetAgent switches the workspace to the named agent (WorkspaceService.SetAgent).
func (r *Remote) SetAgent(ctx context.Context, name string) (api.AgentInfo, error) {
	res, err := r.workspaces.SetAgent(ctx, connect.NewRequest(&pb.SetAgentRequest{Workspace: r.dir, Name: name}))
	if err != nil {
		return api.AgentInfo{}, fromAPI(err)
	}
	return agent(res.Msg.Agent), nil
}

// Model describes the model in use, and why it's unavailable if it is
// (WorkspaceService.GetModel) (on failure, warn is told and it returns nothing).
func (r *Remote) Model() api.ModelInfo {
	res, err := r.workspaces.GetModel(context.Background(), connect.NewRequest(&pb.GetModelRequest{Workspace: r.dir}))
	if err != nil {
		r.failed("reading the model", err)
		return api.ModelInfo{}
	}
	return api.ModelInfo{Name: res.Msg.Name, Provider: res.Msg.Provider}
}

// SetModel switches the workspace's model to ref ("provider/model" or a
// model); it returns the agent's pin that now overrides it, if any
// (WorkspaceService.SetModel).
func (r *Remote) SetModel(ctx context.Context, ref string) (string, error) {
	res, err := r.workspaces.SetModel(ctx, connect.NewRequest(&pb.SetModelRequest{Workspace: r.dir, Ref: ref}))
	if err != nil {
		return "", fromAPI(err)
	}
	return res.Msg.ActivePin, nil
}

// SetSessionModel moves conversation id to ref from its next turn
// (SessionService.SetSessionModel).
func (r *Remote) SetSessionModel(ctx context.Context, id, ref string) (api.ModelPreview, error) {
	res, err := r.sessions.SetSessionModel(ctx, connect.NewRequest(&pb.SetSessionModelRequest{Workspace: r.dir, SessionId: id, Model: ref}))
	if err != nil {
		return api.ModelPreview{}, fromAPI(err)
	}
	return modelPreview(res.Msg.Preview), nil
}

// SessionOptimizer is conversation id's optimizer settings
// (SessionService.GetSessionOptimizer).
func (r *Remote) SessionOptimizer(ctx context.Context, id string) (api.OptimizerSettings, error) {
	res, err := r.sessions.GetSessionOptimizer(ctx, connect.NewRequest(&pb.GetSessionOptimizerRequest{Workspace: r.dir, SessionId: id}))
	if err != nil {
		return api.OptimizerSettings{}, fromAPI(err)
	}
	return optimizerSettings(res.Msg.Settings), nil
}

// SetSessionOptimizer replaces conversation id's optimizer settings
// (SessionService.SetSessionOptimizer).
func (r *Remote) SetSessionOptimizer(ctx context.Context, id string, o api.OptimizerSettings) (api.OptimizerSettings, error) {
	msg := &pb.OptimizerSettings{Enabled: o.Enabled, Mode: o.Mode, MaxToolTokens: int32(o.MaxToolTokens), StripFiller: o.StripFiller}
	res, err := r.sessions.SetSessionOptimizer(ctx, connect.NewRequest(&pb.SetSessionOptimizerRequest{Workspace: r.dir, SessionId: id, Settings: msg}))
	if err != nil {
		return api.OptimizerSettings{}, fromAPI(err)
	}
	return optimizerSettings(res.Msg.Settings), nil
}

func optimizerSettings(m *pb.OptimizerSettings) api.OptimizerSettings {
	return api.OptimizerSettings{Enabled: m.GetEnabled(), Mode: m.GetMode(), MaxToolTokens: int(m.GetMaxToolTokens()), StripFiller: m.GetStripFiller()}
}

// SessionTiers is conversation id's resolved model tiering settings
// (SessionService.GetSessionTiers; Implements: TIER-10).
func (r *Remote) SessionTiers(ctx context.Context, id string) (api.TierSettings, error) {
	res, err := r.sessions.GetSessionTiers(ctx, connect.NewRequest(&pb.GetSessionTiersRequest{Workspace: r.dir, SessionId: id}))
	if err != nil {
		return api.TierSettings{}, fromAPI(err)
	}
	return tierSettings(res.Msg.Settings), nil
}

// SetSessionTiers replaces conversation id's model tiering settings
// (SessionService.SetSessionTiers; Implements: TIER-10).
func (r *Remote) SetSessionTiers(ctx context.Context, id string, t api.TierSettings) (api.TierSettings, error) {
	msg := &pb.TierSettings{
		Enabled:               t.Enabled,
		Lightweight:           t.Lightweight,
		Mid:                   t.Mid,
		Frontier:              t.Frontier,
		Escalate:              t.Escalate,
		EscalateAfterFailures: int32(t.EscalateAfterFailures),
		EscalateBudgetPct:     int32(t.EscalateBudgetPct),
		EdgeCompress:          t.EdgeCompress,
		EdgeCompressBytes:     int32(t.EdgeCompressBytes),
		VerifyDiff:            t.VerifyDiff,
		DynamicEffort:         t.DynamicEffort,
	}
	res, err := r.sessions.SetSessionTiers(ctx, connect.NewRequest(&pb.SetSessionTiersRequest{Workspace: r.dir, SessionId: id, Settings: msg}))
	if err != nil {
		return api.TierSettings{}, fromAPI(err)
	}
	return tierSettings(res.Msg.Settings), nil
}

func tierSettings(m *pb.TierSettings) api.TierSettings {
	return api.TierSettings{
		Enabled:               m.GetEnabled(),
		Lightweight:           m.GetLightweight(),
		Mid:                   m.GetMid(),
		Frontier:              m.GetFrontier(),
		Escalate:              m.GetEscalate(),
		EscalateAfterFailures: int(m.GetEscalateAfterFailures()),
		EscalateBudgetPct:     int(m.GetEscalateBudgetPct()),
		EdgeCompress:          m.GetEdgeCompress(),
		EdgeCompressBytes:     int(m.GetEdgeCompressBytes()),
		VerifyDiff:            m.GetVerifyDiff(),
		DynamicEffort:         m.GetDynamicEffort(),
	}
}

// PreviewSessionModel says what moving conversation id to ref would mean
// (SessionService.PreviewSessionModel).
func (r *Remote) PreviewSessionModel(ctx context.Context, id, ref string) (api.ModelPreview, error) {
	res, err := r.sessions.PreviewSessionModel(ctx, connect.NewRequest(&pb.PreviewSessionModelRequest{Workspace: r.dir, SessionId: id, Model: ref}))
	if err != nil {
		return api.ModelPreview{}, fromAPI(err)
	}
	return modelPreview(res.Msg.Preview), nil
}

// PinModel runs agent on the model ref from now on, and saves the pin in
// the configuration (WorkspaceService.PinModel).
func (r *Remote) PinModel(ctx context.Context, agent, ref string) (api.PinResult, error) {
	res, err := r.workspaces.PinModel(ctx, connect.NewRequest(&pb.PinModelRequest{Workspace: r.dir, Agent: agent, Ref: ref}))
	if err != nil {
		return api.PinResult{}, fromAPI(err)
	}
	return api.PinResult{Agent: res.Msg.Agent, Model: res.Msg.Model, Saved: saved(res.Msg.Saved)}, nil
}

// Unpin returns agent to the workspace's model (WorkspaceService.UnpinModel).
func (r *Remote) Unpin(ctx context.Context, agent string) (api.PinResult, error) {
	res, err := r.workspaces.UnpinModel(ctx, connect.NewRequest(&pb.UnpinModelRequest{Workspace: r.dir, Agent: agent}))
	if err != nil {
		return api.PinResult{}, fromAPI(err)
	}
	return api.PinResult{Agent: res.Msg.Agent, Model: res.Msg.Model, Saved: saved(res.Msg.Saved)}, nil
}

// AllModelSettings returns every model's generation settings from the
// configuration (WorkspaceService.GetModelSettings) (on failure, warn is told and it returns nothing).
func (r *Remote) AllModelSettings() map[string]config.ModelSettings {
	res, err := r.workspaces.GetModelSettings(context.Background(), connect.NewRequest(&pb.GetModelSettingsRequest{Workspace: r.dir}))
	if err != nil {
		r.failed("reading model settings", err)
		return nil
	}
	out := map[string]config.ModelSettings{}
	for name, s := range res.Msg.All {
		out[name] = modelSettings(s)
	}
	return out
}

// ModelSettings returns one model's generation settings, with the global
// ones they fall back to (WorkspaceService.GetModelSettings).
func (r *Remote) ModelSettings(ref string) (api.ModelSettingsInfo, error) {
	res, err := r.workspaces.GetModelSettings(context.Background(), connect.NewRequest(&pb.GetModelSettingsRequest{Workspace: r.dir, Ref: ref}))
	if err != nil {
		return api.ModelSettingsInfo{}, fromAPI(err)
	}
	return modelSettingsInfo(res.Msg.Model), nil
}

// UpdateModelSettings changes a model's generation settings, or with reset
// clears them, and saves them (WorkspaceService.UpdateModelSettings).
func (r *Remote) UpdateModelSettings(ref string, reset bool, changes []api.Setting) (api.ModelSettingsChange, error) {
	req := &pb.UpdateModelSettingsRequest{Workspace: r.dir, Ref: ref, Reset_: reset}
	for _, c := range changes {
		req.Changes = append(req.Changes, &pb.Setting{Key: c.Key, Value: c.Value})
	}
	res, err := r.workspaces.UpdateModelSettings(context.Background(), connect.NewRequest(req))
	if err != nil {
		return api.ModelSettingsChange{}, fromAPI(err)
	}
	return api.ModelSettingsChange{ModelSettingsInfo: modelSettingsInfo(res.Msg.Model), Unsupported: res.Msg.Unsupported, Saved: saved(res.Msg.Saved)}, nil
}

// settings is the service's settings plus whether images are enabled.
type settings struct {
	api.Settings
	ImagesEnabled bool
}

func (r *Remote) getSettings() settings {
	res, err := r.workspaces.GetSettings(context.Background(), connect.NewRequest(&pb.GetSettingsRequest{Workspace: r.dir}))
	if err != nil {
		r.failed("reading settings", err)
		return settings{}
	}
	m := res.Msg
	return settings{Settings: api.Settings{
		Agency: m.Agency,
		Model:  api.ModelInfo{Name: m.Model, Provider: m.Provider}, Agent: m.Agent, Locale: m.Locale,
		PermissionMode: m.PermissionMode, ModeNote: m.ModeNote, Effort: m.Effort, Style: m.Style,
		SpeechModel: m.SpeechModel, SpeechError: m.SpeechError,
		ImageModel: m.ImageModel, ImageError: m.ImageError,
	}, ImagesEnabled: m.ImagesEnabled}
}

// Settings returns the workspace's run settings: agent, model, mode,
// effort, agency, language (WorkspaceService.GetSettings).
func (r *Remote) Settings() api.Settings { return r.getSettings().Settings }

// Set changes one run setting (such as effort or agency) and returns its
// key as applied (WorkspaceService.SetSetting).
func (r *Remote) Set(ctx context.Context, key, value string) (string, error) {
	res, err := r.workspaces.SetSetting(ctx, connect.NewRequest(&pb.SetSettingRequest{Workspace: r.dir, Key: key, Value: value}))
	if err != nil {
		return strings.ToLower(strings.TrimSpace(key)), fromAPI(err)
	}
	return res.Msg.Key, nil
}

// ListCommands lists the workspace's custom slash commands
// (WorkspaceService.ListCommands) (on failure, warn is told and it returns nothing).
func (r *Remote) ListCommands() []api.CommandInfo {
	res, err := r.workspaces.ListCommands(context.Background(), connect.NewRequest(&pb.ListCommandsRequest{Workspace: r.dir}))
	if err != nil {
		r.failed("listing commands", err)
		return nil
	}
	var out []api.CommandInfo
	for _, c := range res.Msg.Commands {
		out = append(out, api.CommandInfo{Name: c.Name, Description: c.Description, ArgumentHint: c.ArgumentHint, Source: c.Source})
	}
	return out
}

// ListPermissionRules lists the allow, ask and deny rules in effect
// (WorkspaceService.ListPermissionRules) (on failure, warn is told and it returns nothing).
func (r *Remote) ListPermissionRules() []api.PermissionRule {
	res, err := r.workspaces.ListPermissionRules(context.Background(), connect.NewRequest(&pb.ListPermissionRulesRequest{Workspace: r.dir}))
	if err != nil {
		r.failed("listing permission rules", err)
		return nil
	}
	var out []api.PermissionRule
	for _, x := range res.Msg.Rules {
		out = append(out, api.PermissionRule{Effect: x.Effect, Rule: x.Rule, Source: x.Source})
	}
	return out
}

// AddPermissionRule adds a rule with its effect (allow, ask or deny), for
// the session or, with save, in the configuration (WorkspaceService.AddPermissionRule).
func (r *Remote) AddPermissionRule(effect, rule string, save api.Scope) (api.PermissionChange, error) {
	res, err := r.workspaces.AddPermissionRule(context.Background(), connect.NewRequest(&pb.AddPermissionRuleRequest{Workspace: r.dir, Effect: effect, Rule: rule, Save: save != api.ScopeSession, Scope: string(save)}))
	if err != nil {
		return api.PermissionChange{}, fromAPI(err)
	}
	return api.PermissionChange{Rule: res.Msg.Rule, NextStart: res.Msg.NextStart, Saved: saved(res.Msg.Saved)}, nil
}

// RemovePermissionRule removes a rule, from the session or, with save, from
// the configuration (WorkspaceService.RemovePermissionRule).
func (r *Remote) RemovePermissionRule(rule string, save api.Scope) (api.PermissionChange, error) {
	res, err := r.workspaces.RemovePermissionRule(context.Background(), connect.NewRequest(&pb.RemovePermissionRuleRequest{Workspace: r.dir, Rule: rule, Save: save != api.ScopeSession, Scope: string(save)}))
	if err != nil {
		return api.PermissionChange{}, fromAPI(err)
	}
	return api.PermissionChange{Rule: res.Msg.Rule, Removed: int(res.Msg.Removed), Saved: saved(res.Msg.Saved)}, nil
}

// SetPermissionMode sets the permission mode (default, accept-edits,
// plan, auto, dont-ask or bypass) and returns it (WorkspaceService.SetPermissionMode).
func (r *Remote) SetPermissionMode(mode string) (string, error) {
	res, err := r.workspaces.SetPermissionMode(context.Background(), connect.NewRequest(&pb.SetPermissionModeRequest{Workspace: r.dir, Mode: mode}))
	if err != nil {
		return "", fromAPI(err)
	}
	return res.Msg.Mode, nil
}

func (r *Remote) listSkills(query string) []api.SkillInfo {
	res, err := r.workspaces.ListSkills(context.Background(), connect.NewRequest(&pb.ListSkillsRequest{Workspace: r.dir, Query: query}))
	if err != nil {
		r.failed("listing skills", err)
		return nil
	}
	out := make([]api.SkillInfo, len(res.Msg.Skills))
	for i, s := range res.Msg.Skills {
		out[i] = skill(s)
	}
	return out
}

// ListSkills lists the skills the workspace offers (WorkspaceService.ListSkills).
func (r *Remote) ListSkills() []api.SkillInfo { return r.listSkills("") }

// SearchSkills lists the skills matching query (WorkspaceService.ListSkills).
func (r *Remote) SearchSkills(query string) []api.SkillInfo { return r.listSkills(query) }

// Skill returns the named skill, and whether it exists (WorkspaceService.GetSkill).
func (r *Remote) Skill(name string) (api.SkillInfo, bool) {
	res, err := r.workspaces.GetSkill(context.Background(), connect.NewRequest(&pb.GetSkillRequest{Workspace: r.dir, Name: name}))
	if err != nil {
		if connect.CodeOf(err) != connect.CodeNotFound {
			r.failed("reading a skill", err)
		}
		return api.SkillInfo{}, false
	}
	return skill(res.Msg.Skill), true
}

// ListEnvs lists the Python environments skills' scripts use (WorkspaceService.ListEnvs).
func (r *Remote) ListEnvs() ([]api.Env, error) {
	res, err := r.workspaces.ListEnvs(context.Background(), connect.NewRequest(&pb.ListEnvsRequest{Workspace: r.dir}))
	if err != nil {
		return nil, fromAPI(err)
	}
	var out []api.Env
	for _, e := range res.Msg.Envs {
		out = append(out, api.Env{Key: e.Key, Deps: e.Deps, Skills: e.Skills, Size: e.Size, LastUsed: timeOf(e.LastUsed), Ready: e.Ready})
	}
	return out, nil
}

// RemoveEnv deletes one skill environment by key (WorkspaceService.RemoveEnv).
func (r *Remote) RemoveEnv(key string) error {
	_, err := r.workspaces.RemoveEnv(context.Background(), connect.NewRequest(&pb.RemoveEnvRequest{Workspace: r.dir, Key: key}))
	return fromAPI(err)
}

// PruneEnvs deletes the skill environments no skill needs any more
// (WorkspaceService.PruneEnvs).
func (r *Remote) PruneEnvs() (api.PruneResult, error) {
	res, err := r.workspaces.PruneEnvs(context.Background(), connect.NewRequest(&pb.PruneEnvsRequest{Workspace: r.dir}))
	if err != nil {
		return api.PruneResult{}, fromAPI(err)
	}
	out := api.PruneResult{Removed: int(res.Msg.Removed), Freed: res.Msg.Freed}
	for _, f := range res.Msg.Failed {
		out.Failed = append(out.Failed, api.EnvError{Key: f.Key, Err: errors.New(f.Error)})
	}
	return out, nil
}

// ListMCPServers lists the configured MCP servers and their state
// (WorkspaceService.ListMCPServers) (on failure, warn is told and it returns nothing).
func (r *Remote) ListMCPServers() []api.MCPServer {
	res, err := r.workspaces.ListMCPServers(context.Background(), connect.NewRequest(&pb.ListMCPServersRequest{Workspace: r.dir}))
	if err != nil {
		r.failed("listing MCP servers", err)
		return nil
	}
	var out []api.MCPServer
	for _, m := range res.Msg.Servers {
		out = append(out, api.MCPServer{Name: m.Name, Target: m.Target, AutoApprove: m.AutoApprove, Disabled: m.Disabled, State: m.State, Error: m.Error, Tools: int(m.Tools)})
	}
	return out
}

// ActiveAgentTools lists the tools the active agent can call
// (WorkspaceService.ListTools) (on failure, warn is told and it returns nothing).
func (r *Remote) ActiveAgentTools() api.AgentTools {
	res, err := r.workspaces.ListTools(context.Background(), connect.NewRequest(&pb.ListToolsRequest{Workspace: r.dir}))
	if err != nil {
		r.failed("listing tools", err)
		return api.AgentTools{}
	}
	out := api.AgentTools{Agent: res.Msg.Agent}
	for _, t := range res.Msg.Tools {
		out.Tools = append(out.Tools, api.ToolInfo{Name: t.Name, Description: t.Description, PlanAllowed: t.PlanAllowed})
	}
	for _, m := range res.Msg.Mcp {
		out.MCP = append(out.MCP, api.MCPOffer{Server: m.Server, Tools: m.Tools, Prefix: m.Prefix})
	}
	return out
}

func (r *Remote) usage() (*pb.GetUsageResponse, error) {
	res, err := r.sessions.GetUsage(context.Background(), connect.NewRequest(&pb.GetUsageRequest{Workspace: r.dir}))
	if err != nil {
		return nil, fromAPI(err)
	}
	return res.Msg, nil
}

// SessionUsage is the active session's token use and cost (SessionService.GetUsage).
func (r *Remote) SessionUsage() (api.Usage, error) {
	u, err := r.usage()
	if err != nil {
		return api.Usage{}, err
	}
	return usage(u.Usage), nil
}

// SessionLedger is the active session's calls and their totals by model
// and purpose (SessionService.GetUsage with calls).
func (r *Remote) SessionLedger() ([]api.Call, api.Totals, error) {
	return r.SessionLedgerOf("")
}

// SessionLedgerOf is SessionLedger for saved session id ("": the active
// one).
func (r *Remote) SessionLedgerOf(id string) ([]api.Call, api.Totals, error) {
	res, err := r.sessions.GetUsage(context.Background(), connect.NewRequest(&pb.GetUsageRequest{Workspace: r.dir, Calls: true, SessionId: id}))
	if err != nil {
		return nil, api.Totals{}, fromAPI(err)
	}
	calls := make([]api.Call, len(res.Msg.Calls))
	for i, c := range res.Msg.Calls {
		calls[i] = usageCall(c)
	}
	return calls, api.Totals{All: usage(res.Msg.Usage), ByModel: usageGroups(res.Msg.ByModel), ByPurpose: usageGroups(res.Msg.ByPurpose)}, nil
}

// Context describes how full the active session's context is (from
// SessionService.GetUsage).
func (r *Remote) Context(parts bool) (api.ContextInfo, error) {
	res, err := r.sessions.GetUsage(context.Background(), connect.NewRequest(&pb.GetUsageRequest{Workspace: r.dir, Parts: parts}))
	if err != nil {
		return api.ContextInfo{}, fromAPI(err)
	}
	u := res.Msg
	info := api.ContextInfo{Tokens: u.Usage.GetLastPrompt(), AutoCompact: u.AutoCompact, Threshold: int(u.Threshold), Keep: int(u.Keep)}
	for _, p := range u.Parts {
		info.Parts = append(info.Parts, api.ContextPart{Name: p.Name, Tokens: p.Tokens})
	}
	return info, nil
}

// Compact summarizes the session's older events to free context, focusing
// the summary on focus if given (SessionService.Compact).
func (r *Remote) Compact(ctx context.Context, focus string) (api.CompactResult, error) {
	res, err := r.sessions.Compact(ctx, connect.NewRequest(&pb.CompactRequest{Workspace: r.dir, Focus: focus}))
	if err != nil {
		return api.CompactResult{}, fromAPI(err)
	}
	return api.CompactResult{EventsCompacted: int(res.Msg.EventsCompacted), SummaryChars: int(res.Msg.SummaryChars), Before: usage(res.Msg.Before), After: usage(res.Msg.After)}, nil
}

// SetGoal gives the active session a goal (SessionService.SetGoal).
func (r *Remote) SetGoal(condition string) (api.Goal, error) {
	res, err := r.sessions.SetGoal(context.Background(), connect.NewRequest(&pb.SetGoalRequest{Workspace: r.dir, Condition: condition}))
	if err != nil {
		return api.Goal{}, fromAPI(err)
	}
	return goal(res.Msg.Goal), nil
}

// Goal is the active session's goal (SessionService.GetGoal).
func (r *Remote) Goal() (api.Goal, error) {
	res, err := r.sessions.GetGoal(context.Background(), connect.NewRequest(&pb.GetGoalRequest{Workspace: r.dir}))
	if err != nil {
		return api.Goal{}, fromAPI(err)
	}
	return goal(res.Msg.Goal), nil
}

// ClearGoal removes it (SessionService.ClearGoal).
func (r *Remote) ClearGoal() error {
	_, err := r.sessions.ClearGoal(context.Background(), connect.NewRequest(&pb.ClearGoalRequest{Workspace: r.dir}))
	return fromAPI(err)
}

func goal(m *pb.Goal) api.Goal {
	if m == nil {
		return api.Goal{}
	}
	return api.Goal{Condition: m.Condition, Continues: int(m.Continues), Max: int(m.Max), Last: m.Last}
}

// RewindPoints lists the active session's prompts.
func (r *Remote) RewindPoints() ([]api.RewindPoint, error) {
	res, err := r.sessions.ListRewindPoints(context.Background(), connect.NewRequest(&pb.ListRewindPointsRequest{Workspace: r.dir}))
	if err != nil {
		return nil, fromAPI(err)
	}
	var out []api.RewindPoint
	for _, p := range res.Msg.Points {
		out = append(out, api.RewindPoint{Index: int(p.Index), Text: p.Text, Time: p.Time.AsTime(), Files: p.Files, Conversation: p.Conversation})
	}
	return out, nil
}

// Rewind takes the active session back to one of its prompts.
func (r *Remote) Rewind(ctx context.Context, index int, mode api.RewindMode, force bool) (api.RewindResult, error) {
	res, err := r.sessions.Rewind(ctx, connect.NewRequest(&pb.RewindRequest{Workspace: r.dir, Index: int32(index), Mode: string(mode), Force: force}))
	if err != nil {
		return api.RewindResult{}, fromAPI(err)
	}
	c := res.Msg.Compacted
	return api.RewindResult{Mode: api.RewindMode(res.Msg.Mode), Restored: res.Msg.Restored, Prompt: res.Msg.Prompt,
		Compacted: api.CompactResult{EventsCompacted: int(c.GetEventsCompacted()), SummaryChars: int(c.GetSummaryChars()), Before: usage(c.GetBefore()), After: usage(c.GetAfter())}}, nil
}

func (r *Remote) memory(ctx context.Context) (*pb.ReloadMemoryResponse, error) {
	res, err := r.workspaces.ReloadMemory(ctx, connect.NewRequest(&pb.ReloadMemoryRequest{Workspace: r.dir}))
	if err != nil {
		return nil, fromAPI(err)
	}
	return res.Msg, nil
}

// MemoryFiles lists the project memory files loaded (AGENTS.md and the
// like) (WorkspaceService.ReloadMemory) (on failure, warn is told and it returns nothing).
func (r *Remote) MemoryFiles() []string {
	m, err := r.memory(context.Background())
	if err != nil {
		r.failed("reading project memory", err)
		return nil
	}
	return m.Files
}

// ReloadMemory reads the project memory files again and lists them
// (WorkspaceService.ReloadMemory).
func (r *Remote) ReloadMemory(ctx context.Context) ([]string, error) {
	m, err := r.memory(ctx)
	if err != nil {
		return nil, err
	}
	return m.Paths, nil
}

// Reload reads the agents, skills, instruction files and rules again
// (WorkspaceService.ReloadAgentFiles).
func (r *Remote) Reload(ctx context.Context) (api.ReloadResult, error) {
	res, err := r.workspaces.ReloadAgentFiles(ctx, connect.NewRequest(&pb.ReloadAgentFilesRequest{Workspace: r.dir}))
	if err != nil {
		return api.ReloadResult{}, fromAPI(err)
	}
	return api.ReloadResult{Agents: int(res.Msg.Agents), Skills: int(res.Msg.Skills), Files: res.Msg.Files, Problems: res.Msg.Problems}, nil
}

// AddMemory appends a note to the project's memory file and returns the
// file (WorkspaceService.AddMemory).
func (r *Remote) AddMemory(ctx context.Context, text string) (string, error) {
	res, err := r.workspaces.AddMemory(ctx, connect.NewRequest(&pb.AddMemoryRequest{Workspace: r.dir, Text: text}))
	if err != nil {
		return "", fromAPI(err)
	}
	return res.Msg.Path, nil
}

// AvailableLocales lists the languages the model can reply in, and the
// folder of extra translations (WorkspaceService.ListLocales) (on failure, warn is told and it returns nothing).
func (r *Remote) AvailableLocales() ([]api.LocaleInfo, string) {
	res, err := r.workspaces.ListLocales(context.Background(), connect.NewRequest(&pb.ListLocalesRequest{Workspace: r.dir}))
	if err != nil {
		r.failed("listing languages", err)
		return nil, ""
	}
	var out []api.LocaleInfo
	for _, l := range res.Msg.Locales {
		out = append(out, api.LocaleInfo{Tag: l.Tag, Name: l.Name})
	}
	return out, res.Msg.CustomDir
}

// SetLocale sets the language the model replies in from input (a tag or a
// name) (WorkspaceService.SetLocale).
func (r *Remote) SetLocale(ctx context.Context, input string) (api.LocaleChange, error) {
	res, err := r.workspaces.SetLocale(ctx, connect.NewRequest(&pb.SetLocaleRequest{Workspace: r.dir, Input: input}))
	if err != nil {
		return api.LocaleChange{}, fromAPI(err)
	}
	m := res.Msg
	return api.LocaleChange{Tag: m.Tag, NativeName: m.NativeName, LanguageName: m.LanguageName, HasCatalog: m.HasCatalog, Saved: saved(m.Saved)}, nil
}

// SandboxSummary describes the workspace's file, command and OS sandbox
// policy, a line each (WorkspaceService.GetSandbox) (on failure, warn is told and it returns nothing).
func (r *Remote) SandboxSummary() []string {
	res, err := r.workspaces.GetSandbox(context.Background(), connect.NewRequest(&pb.GetSandboxRequest{Workspace: r.dir}))
	if err != nil {
		r.failed("describing the sandbox", err)
		return nil
	}
	return res.Msg.Summary
}

// ListCheckpoints lists the turns that changed files, newest first
// (WorkspaceService.ListCheckpoints) (on failure, warn is told and it returns nothing).
func (r *Remote) ListCheckpoints() []api.Checkpoint {
	res, err := r.workspaces.ListCheckpoints(context.Background(), connect.NewRequest(&pb.ListCheckpointsRequest{Workspace: r.dir}))
	if err != nil {
		r.failed("listing checkpoints", err)
		return nil
	}
	var out []api.Checkpoint
	for _, c := range res.Msg.Checkpoints {
		out = append(out, api.Checkpoint{ID: int(c.Id), Label: c.Label, Time: timeOf(c.Time), Files: c.Files})
	}
	return out
}

// Undo restores the files sessionID's last turn changed ("": the active
// session's); force overwrites files changed since (WorkspaceService.Undo).
func (r *Remote) Undo(sessionID string, force bool) (api.UndoResult, error) {
	res, err := r.workspaces.Undo(context.Background(), connect.NewRequest(&pb.UndoRequest{Workspace: r.dir, Force: force, SessionId: sessionID}))
	if err != nil {
		return api.UndoResult{}, fromAPI(err)
	}
	return api.UndoResult{Label: res.Msg.Label, Restored: res.Msg.Restored}, errorFromInfo(res.Msg.Error)
}

// SessionDiff is a unified diff of the files the session's turns changed
// (WorkspaceService.GetDiff) (on failure, warn is told and it returns nothing).
func (r *Remote) SessionDiff() string {
	res, err := r.workspaces.GetDiff(context.Background(), connect.NewRequest(&pb.GetDiffRequest{Workspace: r.dir}))
	if err != nil {
		r.failed("reading the diff", err)
		return ""
	}
	return res.Msg.Diff
}

// GitDiff is `git diff` of the workspace, with color if asked
// (WorkspaceService.GetDiff).
func (r *Remote) GitDiff(ctx context.Context, color bool) (string, error) {
	res, err := r.workspaces.GetDiff(ctx, connect.NewRequest(&pb.GetDiffRequest{Workspace: r.dir, Git: true, Color: color}))
	if err != nil {
		return "", fromAPI(err)
	}
	return res.Msg.Diff, nil
}

// ListApprovals lists the standing approvals the user gave
// (WorkspaceService.ListApprovals) (on failure, warn is told and it returns nothing).
func (r *Remote) ListApprovals() []api.Approval {
	res, err := r.workspaces.ListApprovals(context.Background(), connect.NewRequest(&pb.ListApprovalsRequest{Workspace: r.dir}))
	if err != nil {
		r.failed("listing approvals", err)
		return nil
	}
	var out []api.Approval
	for _, a := range res.Msg.Approvals {
		out = append(out, api.Approval{Key: a.Key, Kind: a.Kind, Subject: a.Subject, Dir: a.Dir, Always: a.Always, Added: timeOf(a.Added)})
	}
	return out
}

func (r *Remote) revoke(req *pb.RevokeApprovalsRequest) (int, error) {
	req.Workspace = r.dir
	res, err := r.workspaces.RevokeApprovals(context.Background(), connect.NewRequest(req))
	if err != nil {
		return 0, fromAPI(err)
	}
	return int(res.Msg.Revoked), errorFromInfo(res.Msg.Error)
}

// RevokeApprovals revokes the approvals with keys and returns how many
// went, and which stay saved (WorkspaceService.RevokeApprovals).
func (r *Remote) RevokeApprovals(keys ...string) (int, error) {
	return r.revoke(&pb.RevokeApprovalsRequest{Keys: keys})
}

// ClearApprovals revokes every standing approval and returns how many
// went, and which stay saved (WorkspaceService.RevokeApprovals).
func (r *Remote) ClearApprovals() (int, error) {
	return r.revoke(&pb.RevokeApprovalsRequest{All: true})
}

// LoadImage prepares the image at path (in the workspace) for a prompt
// (WorkspaceService.LoadImage).
func (r *Remote) LoadImage(path string) (*images.Image, error) {
	res, err := r.workspaces.LoadImage(context.Background(), connect.NewRequest(&pb.LoadImageRequest{Workspace: r.dir, Path: path}))
	if err != nil {
		return nil, fromAPI(err)
	}
	return imageOf(res.Msg.Image), nil
}

// AddImage prepares an image from its bytes (a paste) for a prompt
// (WorkspaceService.AddImage).
func (r *Remote) AddImage(name string, data []byte) (*images.Image, error) {
	res, err := r.workspaces.AddImage(context.Background(), connect.NewRequest(&pb.AddImageRequest{Workspace: r.dir, Name: name, Data: data}))
	if err != nil {
		return nil, fromAPI(err)
	}
	return imageOf(res.Msg.Image), nil
}

// LoadAttachments loads image files (failures are errors naming the path)
// and @image mentions in prompt (failures are warnings), as the local
// workspace does.
func (r *Remote) LoadAttachments(paths []string, prompt string, warn func(string)) ([]*images.Image, error) {
	var out []*images.Image
	seen := map[string]bool{}
	add := func(img *images.Image) {
		if !seen[img.SHA256] {
			seen[img.SHA256] = true
			out = append(out, img)
		}
	}
	for _, p := range paths {
		img, err := r.LoadImage(strings.TrimPrefix(p, "@"))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		add(img)
	}
	for _, p := range images.Mentions(prompt) {
		img, err := r.LoadImage(p)
		if err != nil {
			warn(i18n.T("attach.failed", "path", p, "error", err.Error()))
			continue
		}
		add(img)
	}
	return out, nil
}

// SearchProvider names the web search provider the workspace uses
// (WorkspaceService.GetSearchProvider).
func (r *Remote) SearchProvider() (string, error) {
	res, err := r.workspaces.GetSearchProvider(context.Background(), connect.NewRequest(&pb.GetSearchProviderRequest{Workspace: r.dir}))
	if err != nil {
		return "", fromAPI(err)
	}
	return res.Msg.Provider, nil
}

// SearchWeb searches the web for terms and returns the links and the
// prompt that hands them to the agent (WorkspaceService.SearchWeb).
func (r *Remote) SearchWeb(ctx context.Context, terms string) (api.WebSearch, error) {
	res, err := r.workspaces.SearchWeb(ctx, connect.NewRequest(&pb.SearchWebRequest{Workspace: r.dir, Terms: terms}))
	if err != nil {
		return api.WebSearch{}, fromAPI(err)
	}
	out := api.WebSearch{Prompt: res.Msg.Prompt}
	for _, l := range res.Msg.Links {
		out.Links = append(out.Links, api.Link{Title: l.Title, URL: l.Url})
	}
	return out, nil
}

// Search searches the workspace's index (WorkspaceService.SearchWorkspace).
func (r *Remote) Search(ctx context.Context, q api.SearchQuery) (api.SearchResult, error) {
	res, err := r.workspaces.SearchWorkspace(ctx, connect.NewRequest(&pb.SearchWorkspaceRequest{Workspace: r.dir, Query: q.Text, Sources: q.Sources, Limit: int32(q.Limit), Mode: q.Mode, Hidden: q.Hidden, Folder: q.Folder}))
	if err != nil {
		return api.SearchResult{}, fromAPI(err)
	}
	out := api.SearchResult{Sources: res.Msg.Sources}
	for _, h := range res.Msg.Hits {
		out.Hits = append(out.Hits, api.SearchHit{Source: h.Source, Ref: h.Ref, Title: h.Title, Line: int(h.Line), Section: h.Section, Snippet: h.Snippet, Score: h.Score, Summary: h.Summary, Tags: h.Tags})
	}
	return out, nil
}

// QueryGraph queries the workspace's knowledge graph (WorkspaceService.QueryGraph).
func (r *Remote) QueryGraph(ctx context.Context, q api.GraphQuery) (api.GraphResult, error) {
	res, err := r.workspaces.QueryGraph(ctx, connect.NewRequest(&pb.QueryGraphRequest{
		Workspace:   r.dir,
		Operation:   q.Operation,
		Query:       q.Query,
		Target:      q.Target,
		Relation:    q.Relation,
		Mode:        q.Mode,
		Depth:       int32(q.Depth),
		CommunityId: int32(q.CommunityID),
		TokenBudget: int32(q.TokenBudget),
	}))
	if err != nil {
		return api.GraphResult{}, fromAPI(err)
	}
	msg := res.Msg
	out := api.GraphResult{
		Operation: msg.Operation,
		Summary:   msg.Summary,
		Text:      msg.Text,
		Truncated: msg.Truncated,
	}
	for _, n := range msg.Nodes {
		out.Nodes = append(out.Nodes, api.GraphNode{
			ID:        n.Id,
			Label:     n.Label,
			Kind:      n.Kind,
			Source:    n.Source,
			Ref:       n.Ref,
			Line:      int(n.Line),
			EndLine:   int(n.EndLine),
			Lines:     n.Lines,
			Community: int(n.Community),
			Degree:    int(n.Degree),
		})
	}
	for _, e := range msg.Edges {
		out.Edges = append(out.Edges, api.GraphEdge{
			Source:     e.Source,
			Target:     e.Target,
			Relation:   e.Relation,
			Confidence: e.Confidence,
			Weight:     e.Weight,
		})
	}
	for _, hb := range msg.Hubs {
		out.Hubs = append(out.Hubs, api.GraphHub{
			ID:        hb.Id,
			Label:     hb.Label,
			Kind:      hb.Kind,
			Ref:       hb.Ref,
			Line:      int(hb.Line),
			Lines:     hb.Lines,
			Degree:    int(hb.Degree),
			Community: int(hb.Community),
		})
	}
	for _, b := range msg.Bridges {
		out.Bridges = append(out.Bridges, api.GraphBridge{
			ID:        b.Id,
			Label:     b.Label,
			Kind:      b.Kind,
			Ref:       b.Ref,
			Line:      int(b.Line),
			Lines:     b.Lines,
			Score:     b.Score,
			Community: int(b.Community),
		})
	}
	for _, s := range msg.Surprises {
		out.Surprises = append(out.Surprises, api.GraphSurprise{
			Source:     s.Source,
			Target:     s.Target,
			Relation:   s.Relation,
			Confidence: s.Confidence,
			Why:        s.Why,
			Score:      s.Score,
		})
	}
	for _, c := range msg.Communities {
		out.Communities = append(out.Communities, api.GraphCommunity{
			ID:       int(c.Id),
			Label:    c.Label,
			Cohesion: c.Cohesion,
			Size:     int(c.Size),
			TopNodes: c.TopNodes,
		})
	}
	if msg.Stats != nil {
		out.Stats = &api.GraphStats{
			Nodes:          int(msg.Stats.Nodes),
			Edges:          int(msg.Stats.Edges),
			Communities:    int(msg.Stats.Communities),
			Docs:           int(msg.Stats.Docs),
			ExtractedEdges: int(msg.Stats.ExtractedEdges),
			InferredEdges:  int(msg.Stats.InferredEdges),
			AmbiguousEdges: int(msg.Stats.AmbiguousEdges),
		}
	}
	return out, nil
}

// SearchStatus is how the workspace's search index is
// (WorkspaceService.GetSearchStatus); on failure, warn is told and it's
// the zero status.
func (r *Remote) SearchStatus() api.SearchStatus {
	res, err := r.workspaces.GetSearchStatus(context.Background(), connect.NewRequest(&pb.GetSearchStatusRequest{Workspace: r.dir}))
	if err != nil {
		r.failed("reading the search index's status", err)
		return api.SearchStatus{}
	}
	s := res.Msg.Status
	out := api.SearchStatus{Enabled: s.GetEnabled(), Scanning: s.GetScanning(), LastScan: timeOf(s.GetLastScan()), Unreadable: int(s.GetUnreadable()), Error: s.GetError(), Items: map[string]int{},
		EmbeddingModel: s.GetEmbeddingModel(), Embedded: int(s.GetEmbedded()), EmbedError: s.GetEmbedError(), Enriched: int(s.GetEnriched()), EnrichError: s.GetEnrichError(),
		Problem: s.GetProblem(), Settings: api.SearchSettings{Enabled: s.GetSettings().GetEnabled(), Sources: s.GetSettings().GetSources(), EmbeddingModel: s.GetSettings().GetEmbeddingModel(),
			Enrich: s.GetSettings().GetEnrich(), EnrichModel: s.GetSettings().GetEnrichModel(), EnrichDailyLimit: int(s.GetSettings().GetEnrichDailyLimit()), IncludeIgnored: s.GetSettings().GetIncludeIgnored()}}
	for k, v := range s.GetItems() {
		out.Items[k] = int(v)
	}
	return out
}

// Reindex starts a scan for search (WorkspaceService.Reindex).
func (r *Remote) Reindex() error {
	_, err := r.workspaces.Reindex(context.Background(), connect.NewRequest(&pb.ReindexRequest{Workspace: r.dir}))
	return fromAPI(err)
}

// SearchSession searches the session's history for terms and returns the
// number of passages found and a prompt with them
// (SessionService.SearchSession) (on failure, warn is told and it returns nothing).
func (r *Remote) SearchSession(terms string) (int, string) {
	res, err := r.sessions.SearchSession(context.Background(), connect.NewRequest(&pb.SearchSessionRequest{Workspace: r.dir, Terms: terms}))
	if err != nil {
		r.failed("searching the session", err)
		return 0, ""
	}
	return int(res.Msg.Found), res.Msg.Prompt
}

// RunEval runs the workspace's eval name (WorkspaceService.RunEval),
// telling o of the run's start and each result as they stream in.
func (r *Remote) RunEval(ctx context.Context, name string, o api.EvalOptions) (api.EvalRun, error) {
	stream, err := r.workspaces.RunEval(ctx, connect.NewRequest(&pb.RunEvalRequest{Workspace: r.dir, Name: name, Cases: o.Cases}))
	if err != nil {
		return api.EvalRun{}, fromAPI(err)
	}
	defer stream.Close()
	for stream.Receive() {
		switch k := stream.Msg().Event.(type) {
		case *pb.RunEvalResponse_Started:
			if o.OnStart != nil {
				o.OnStart(evalRunOf(k.Started, r.dir))
			}
		case *pb.RunEvalResponse_Result:
			if o.OnResult != nil {
				o.OnResult(evalResultOf(k.Result))
			}
		case *pb.RunEvalResponse_Finished:
			return evalRunOf(k.Finished, r.dir), nil
		}
	}
	if err := stream.Err(); err != nil {
		return api.EvalRun{}, fromAPI(err)
	}
	return api.EvalRun{}, errors.New(i18n.T("attached.eval_unfinished"))
}

// ValidateAssets checks the workspace's assets
// (WorkspaceService.ValidateAssets, spec_065 PK-14).
func (r *Remote) ValidateAssets(ctx context.Context) ([]api.AssetFinding, error) {
	res, err := r.workspaces.ValidateAssets(ctx, connect.NewRequest(&pb.ValidateAssetsRequest{Workspace: r.dir}))
	if err != nil {
		return nil, fromAPI(err)
	}
	out := make([]api.AssetFinding, 0, len(res.Msg.Findings))
	for _, f := range res.Msg.Findings {
		out = append(out, api.AssetFinding{Key: f.Asset, Problems: f.Problems, Warnings: f.Warnings})
	}
	return out, nil
}

// RunGitHook runs the workflows that run on the git hook event on input
// (WorkspaceService.RunGitHook, spec_043 WF-32).
func (r *Remote) RunGitHook(ctx context.Context, event, input string) ([]api.HookResult, error) {
	res, err := r.workspaces.RunGitHook(ctx, connect.NewRequest(&pb.RunGitHookRequest{Workspace: r.dir, Event: event, Input: input}))
	if err != nil {
		return nil, fromAPI(err)
	}
	out := make([]api.HookResult, 0, len(res.Msg.Results))
	for _, x := range res.Msg.Results {
		out = append(out, api.HookResult{Workflow: x.Workflow, Version: x.Version, Passed: x.Passed, Output: x.Output, Error: x.Error})
	}
	return out, nil
}

// ListModels is every chat model of every provider the workspace sets up,
// as the service lists them (spec_061_models MOD-01).
func (r *Remote) ListModels(ctx context.Context, refresh bool) (api.ModelList, error) {
	res, err := r.config.ListModels(ctx, connect.NewRequest(&pb.ListModelsRequest{Workspace: r.dir, Refresh: refresh, ChatOnly: true, Menu: true}))
	if err != nil {
		return api.ModelList{}, fromAPI(err)
	}
	out := api.ModelList{DefaultProvider: res.Msg.DefaultProvider, NotSetUp: res.Msg.NotSetUp}
	for _, p := range res.Msg.Providers {
		pm := api.ProviderModels{Provider: p.Provider, Error: p.Error, Note: p.Note}
		for _, m := range p.Models {
			lm := api.ListedModel{ID: m.Id, DisplayName: m.DisplayName, Default: m.IsDefault, HasPrice: m.HasPrice, InputPerMTok: m.InputPerMtok, OutputPerMTok: m.OutputPerMtok}
			if c := m.Capabilities; c != nil {
				lm.Tools, lm.Images, lm.Thinking, lm.Context = c.Tools, c.Images, c.Thinking, int(c.Context)
			}
			pm.Models = append(pm.Models, lm)
		}
		out.Providers = append(out.Providers, pm)
	}
	return out, nil
}

// RepoCodeTrust is whether the workspace's language servers may run its
// own code, and what it is (spec_037 VE-43a; LanguageService
// GetLanguageStatus): "" when they'd run none.
func (r *Remote) RepoCodeTrust() (string, []string, error) {
	res, err := r.languages.GetLanguageStatus(context.Background(), connect.NewRequest(&pb.GetLanguageStatusRequest{Workspace: r.dir}))
	if err != nil {
		return "", nil, fromAPI(err)
	}
	return res.Msg.RepoCode, res.Msg.RepoCodeFiles, nil
}

// TrustRepoCode records whether the workspace's language servers may run
// its own code (LanguageService.TrustLanguageCode).
func (r *Remote) TrustRepoCode(trusted bool) error {
	_, err := r.languages.TrustLanguageCode(context.Background(), connect.NewRequest(&pb.TrustLanguageCodeRequest{Workspace: r.dir, Trusted: trusted}))
	return fromAPI(err)
}
