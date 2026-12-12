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

package bridge

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// Compile-time interface assertions for the ACP v1 wire adapter
// (Implements: ACP-02, ACP-03).
var (
	_ acp.Agent                        = (*v1Agent)(nil)
	_ acp.AgentLoader                  = (*v1Agent)(nil)
	_ acp.AgentUnstableSetSessionTitle = (*v1Agent)(nil)
)

// v1Agent adapts the protocol-agnostic bridge.Core to coder/acp-go-sdk's ACP
// v1 interfaces (Implements: ACP-02).
type v1Agent struct {
	core   *Core
	logger *slog.Logger

	mu         sync.Mutex
	conn       *acp.AgentSideConnection
	clientCaps acp.ClientCapabilities
}

func newV1Agent(core *Core, logger *slog.Logger) *v1Agent {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &v1Agent{core: core, logger: logger}
}

func (a *v1Agent) setConn(conn *acp.AgentSideConnection) {
	a.mu.Lock()
	a.conn = conn
	a.mu.Unlock()
}

func (a *v1Agent) connection() *acp.AgentSideConnection {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.conn
}

func (a *v1Agent) supportsFormElicitation() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.clientCaps.Elicitation != nil && a.clientCaps.Elicitation.Form != nil
}

// Initialize negotiates ACP v1 (protocolVersion: 1, falling back cleanly from
// v2 clients) and advertises Blitz's capabilities (Implements: ACP-02).
func (a *v1Agent) Initialize(ctx context.Context, params acp.InitializeRequest) (acp.InitializeResponse, error) {
	a.mu.Lock()
	a.clientCaps = params.ClientCapabilities
	a.mu.Unlock()

	info := a.core.ServiceInfo(ctx)
	return acp.InitializeResponse{
		ProtocolVersion: acp.ProtocolVersionNumber,
		AgentInfo: &acp.Implementation{
			Name:    "blitz",
			Title:   acp.Ptr("Blitz"),
			Version: info.Version,
		},
		AuthMethods: []acp.AuthMethod{},
		AgentCapabilities: acp.AgentCapabilities{
			LoadSession: true,
			PromptCapabilities: acp.PromptCapabilities{
				Image:           true,
				EmbeddedContext: true,
			},
			SessionCapabilities: acp.SessionCapabilities{
				List:   &acp.SessionListCapabilities{},
				Delete: &acp.SessionDeleteCapabilities{},
				Close:  &acp.SessionCloseCapabilities{},
				Resume: &acp.SessionResumeCapabilities{},
				Title:  &acp.SessionTitleCapabilities{},
			},
		},
	}, nil
}

// Authenticate succeeds immediately because blitzd is already authenticated
// locally (Implements: ACP-02).
func (a *v1Agent) Authenticate(_ context.Context, _ acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	return acp.AuthenticateResponse{}, nil
}

// Logout is a no-op for the local daemon bridge.
func (a *v1Agent) Logout(_ context.Context, _ acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, nil
}

// NewSession creates a Blitz session, emits available_commands_update, and
// returns initial modes and config options (Implements: ACP-03, ACP-05, ACP-07).
func (a *v1Agent) NewSession(ctx context.Context, params acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	res, err := a.core.NewSession(ctx, params.Cwd)
	if err != nil {
		return acp.NewSessionResponse{}, mapBridgeErr(err)
	}
	a.emitAvailableCommands(ctx, acp.SessionId(res.ID), res.Commands)
	return acp.NewSessionResponse{
		SessionId:     acp.SessionId(res.ID),
		Modes:         toACPModes(res.Options),
		ConfigOptions: toACPConfigOptions(res.Options),
	}, nil
}

// LoadSession loads an existing Blitz session, replays transcript history,
// emits available_commands_update, and returns modes and config options
// (Implements: ACP-03, ACP-05, ACP-07).
func (a *v1Agent) LoadSession(ctx context.Context, params acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	res, err := a.core.LoadSession(ctx, string(params.SessionId), params.Cwd)
	if err != nil {
		return acp.LoadSessionResponse{}, mapBridgeErr(err)
	}
	a.replayTranscript(ctx, acp.SessionId(res.ID), res.History)
	a.emitAvailableCommands(ctx, acp.SessionId(res.ID), res.Commands)
	return acp.LoadSessionResponse{
		Modes:         toACPModes(res.Options),
		ConfigOptions: toACPConfigOptions(res.Options),
	}, nil
}

// ResumeSession resumes an existing Blitz session without replaying transcript
// chunks (Implements: ACP-03).
func (a *v1Agent) ResumeSession(ctx context.Context, params acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	res, err := a.core.LoadSession(ctx, string(params.SessionId), params.Cwd)
	if err != nil {
		return acp.ResumeSessionResponse{}, mapBridgeErr(err)
	}
	a.emitAvailableCommands(ctx, acp.SessionId(res.ID), res.Commands)
	return acp.ResumeSessionResponse{
		Modes:         toACPModes(res.Options),
		ConfigOptions: toACPConfigOptions(res.Options),
	}, nil
}

// ListSessions lists persisted sessions for params.Cwd or across all
// workspaces (Implements: ACP-03).
func (a *v1Agent) ListSessions(ctx context.Context, params acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	var cwd string
	if params.Cwd != nil {
		cwd = *params.Cwd
	}
	records, err := a.core.ListSessions(ctx, cwd)
	if err != nil {
		return acp.ListSessionsResponse{}, mapBridgeErr(err)
	}
	out := make([]acp.SessionInfo, 0, len(records))
	for _, r := range records {
		info := acp.SessionInfo{
			SessionId: acp.SessionId(r.ID),
			Cwd:       r.Cwd,
		}
		if r.Title != "" {
			info.Title = acp.Ptr(r.Title)
		}
		if !r.UpdatedAt.IsZero() {
			info.UpdatedAt = acp.Ptr(r.UpdatedAt.UTC().Format(time.RFC3339))
		}
		out = append(out, info)
	}
	return acp.ListSessionsResponse{Sessions: out}, nil
}

// UnstableSetSessionTitle renames a session and emits a session_info_update
// (Implements: ACP-03).
func (a *v1Agent) UnstableSetSessionTitle(ctx context.Context, params acp.UnstableSetSessionTitleRequest) (acp.UnstableSetSessionTitleResponse, error) {
	stored, err := a.core.RenameSession(ctx, string(params.SessionId), params.Title)
	if err != nil {
		return acp.UnstableSetSessionTitleResponse{}, mapBridgeErr(err)
	}
	a.sendUpdate(ctx, params.SessionId, acp.SessionUpdate{
		SessionInfoUpdate: &acp.SessionSessionInfoUpdate{
			Title: acp.PatchSet(stored),
		},
	})
	return acp.UnstableSetSessionTitleResponse{Title: stored}, nil
}

// DeleteSession deletes a saved session (Implements: ACP-03).
func (a *v1Agent) DeleteSession(ctx context.Context, params acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	if err := a.core.DeleteSession(ctx, string(params.SessionId)); err != nil {
		return acp.DeleteSessionResponse{}, mapBridgeErr(err)
	}
	return acp.DeleteSessionResponse{}, nil
}

// CloseSession cancels active turns for a session and frees tracking state
// (Implements: ACP-03).
func (a *v1Agent) CloseSession(ctx context.Context, params acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	if err := a.core.CloseSession(ctx, string(params.SessionId)); err != nil {
		return acp.CloseSessionResponse{}, mapBridgeErr(err)
	}
	return acp.CloseSessionResponse{}, nil
}

// SetSessionMode updates the workspace permission mode and emits
// current_mode_update and config_option_update (Implements: ACP-07).
func (a *v1Agent) SetSessionMode(ctx context.Context, params acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	opts, err := a.core.SetConfigOption(ctx, string(params.SessionId), "mode", string(params.ModeId))
	if err != nil {
		return acp.SetSessionModeResponse{}, mapBridgeErr(err)
	}
	a.sendUpdate(ctx, params.SessionId, acp.SessionUpdate{
		CurrentModeUpdate: &acp.SessionCurrentModeUpdate{
			CurrentModeId: acp.SessionModeId(opts.CurrentMode),
		},
	})
	a.sendUpdate(ctx, params.SessionId, acp.SessionUpdate{
		ConfigOptionUpdate: &acp.SessionConfigOptionUpdate{
			ConfigOptions: toACPConfigOptions(opts),
		},
	})
	return acp.SetSessionModeResponse{}, nil
}

// SetSessionConfigOption updates mode, model, or thought_level and emits
// config_option_update (plus current_mode_update for mode) (Implements: ACP-07).
func (a *v1Agent) SetSessionConfigOption(ctx context.Context, params acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	if params.ValueId == nil {
		return acp.SetSessionConfigOptionResponse{}, acp.NewInvalidParams(map[string]any{"error": "string config option value is required"})
	}
	sessionID := params.ValueId.SessionId
	configID := string(params.ValueId.ConfigId)
	value := string(params.ValueId.Value)

	opts, err := a.core.SetConfigOption(ctx, string(sessionID), configID, value)
	if err != nil {
		return acp.SetSessionConfigOptionResponse{}, mapBridgeErr(err)
	}
	if configID == "mode" {
		a.sendUpdate(ctx, sessionID, acp.SessionUpdate{
			CurrentModeUpdate: &acp.SessionCurrentModeUpdate{
				CurrentModeId: acp.SessionModeId(opts.CurrentMode),
			},
		})
	}
	acpOpts := toACPConfigOptions(opts)
	a.sendUpdate(ctx, sessionID, acp.SessionUpdate{
		ConfigOptionUpdate: &acp.SessionConfigOptionUpdate{
			ConfigOptions: acpOpts,
		},
	})
	return acp.SetSessionConfigOptionResponse{ConfigOptions: acpOpts}, nil
}

// Cancel interrupts the active turn for params.SessionId (Implements: ACP-04).
func (a *v1Agent) Cancel(ctx context.Context, params acp.CancelNotification) error {
	return mapBridgeErr(a.core.CancelSession(ctx, string(params.SessionId)))
}

// Prompt runs a prompt turn synchronously, streaming session/update
// notifications and bridging permissions and questions to the client
// (Implements: ACP-04, ACP-05, ACP-06).
func (a *v1Agent) Prompt(ctx context.Context, params acp.PromptRequest) (acp.PromptResponse, error) {
	cwd, _ := a.core.sessionCwd(string(params.SessionId))
	sink := &v1Sink{
		agent:     a,
		sessionID: params.SessionId,
		cwd:       cwd,
	}
	input := toPromptInput(params.Prompt)
	res, err := a.core.RunTurn(ctx, string(params.SessionId), input, sink)
	if err != nil {
		return acp.PromptResponse{}, mapBridgeErr(err)
	}
	resp := acp.PromptResponse{
		StopReason: toACPStopReason(res.StopReason),
	}
	if res.Usage != nil {
		resp.Usage = toACPUsage(*res.Usage)
	}
	return resp, nil
}

func (a *v1Agent) sendUpdate(ctx context.Context, sessionID acp.SessionId, update acp.SessionUpdate) {
	conn := a.connection()
	if conn == nil {
		return
	}
	if err := conn.SessionUpdate(ctx, acp.SessionNotification{
		SessionId: sessionID,
		Update:    update,
	}); err != nil {
		a.logger.Debug("send session/update failed", "session_id", string(sessionID), "error", err)
	}
}

func (a *v1Agent) emitAvailableCommands(ctx context.Context, sessionID acp.SessionId, cmds []CommandInfo) {
	available := make([]acp.AvailableCommand, 0, len(cmds))
	for _, c := range cmds {
		ac := acp.AvailableCommand{
			Name:        c.Name,
			Description: c.Description,
		}
		if hint := strings.TrimSpace(c.ArgumentHint); hint != "" {
			ac.Input = &acp.AvailableCommandInput{
				Unstructured: &acp.UnstructuredCommandInput{Hint: hint},
			}
		}
		available = append(available, ac)
	}
	a.sendUpdate(ctx, sessionID, acp.SessionUpdate{
		AvailableCommandsUpdate: &acp.SessionAvailableCommandsUpdate{
			AvailableCommands: available,
		},
	})
}

func (a *v1Agent) replayTranscript(ctx context.Context, sessionID acp.SessionId, history []TranscriptMessage) {
	for _, m := range history {
		if m.Text == "" {
			continue
		}
		switch strings.ToLower(m.Role) {
		case "user":
			a.sendUpdate(ctx, sessionID, acp.UpdateUserMessageText(m.Text))
		default:
			a.sendUpdate(ctx, sessionID, acp.UpdateAgentMessageText(m.Text))
		}
	}
}

// v1Sink implements TurnEventSink for an active ACP v1 Prompt call
// (Implements: ACP-05, ACP-06).
type v1Sink struct {
	agent     *v1Agent
	sessionID acp.SessionId
	cwd       string
}

func (s *v1Sink) OnText(ctx context.Context, text string, thought bool) error {
	if thought {
		s.agent.sendUpdate(ctx, s.sessionID, acp.UpdateAgentThoughtText(text))
		return nil
	}
	s.agent.sendUpdate(ctx, s.sessionID, acp.UpdateAgentMessageText(text))
	return nil
}

func (s *v1Sink) OnToolCall(ctx context.Context, ev ToolCallEvent) error {
	kind := inferToolKind(ev.Name)
	title := formatToolTitle(ev.Name, ev.Args)
	locs := extractToolLocations(s.cwd, ev.Args)

	opts := []acp.ToolCallStartOpt{
		acp.WithStartName(ev.Name),
		acp.WithStartKind(kind),
		acp.WithStartStatus(acp.ToolCallStatusInProgress),
	}
	if len(locs) > 0 {
		opts = append(opts, acp.WithStartLocations(locs))
	}
	if len(ev.Args) > 0 {
		opts = append(opts, acp.WithStartRawInput(ev.Args))
	}
	s.agent.sendUpdate(ctx, s.sessionID, acp.StartToolCall(acp.ToolCallId(ev.ID), title, opts...))
	return nil
}

func (s *v1Sink) OnToolResult(ctx context.Context, ev ToolResultEvent) error {
	status := acp.ToolCallStatusCompleted
	if isToolError(ev.Result) {
		status = acp.ToolCallStatusFailed
	}
	opts := []acp.ToolCallUpdateOpt{
		acp.WithUpdateStatus(status),
	}
	if content := extractToolResultContent(s.cwd, ev.Result); len(content) > 0 {
		opts = append(opts, acp.WithUpdateContent(content))
	}
	if len(ev.Result) > 0 {
		opts = append(opts, acp.WithUpdateRawOutput(ev.Result))
	}
	s.agent.sendUpdate(ctx, s.sessionID, acp.UpdateToolCall(acp.ToolCallId(ev.ID), opts...))
	return nil
}

func (s *v1Sink) OnTasks(ctx context.Context, tasks []TaskItem) error {
	entries := make([]acp.PlanEntry, 0, len(tasks))
	for _, t := range tasks {
		entries = append(entries, acp.PlanEntry{
			Content:  t.Content,
			Priority: acp.PlanEntryPriorityMedium,
			Status:   toACPPlanStatus(t.Status),
		})
	}
	s.agent.sendUpdate(ctx, s.sessionID, acp.UpdatePlan(entries...))
	return nil
}

func (s *v1Sink) OnNotice(_ context.Context, ev NoticeEvent) error {
	s.agent.logger.Info("blitz turn notice", "session_id", string(s.sessionID), "text", ev.Text, "error", ev.Error)
	return nil
}

func (s *v1Sink) OnUsage(ctx context.Context, usage TurnUsage) error {
	if usage.ContextUsed == 0 && usage.ContextSize == 0 && usage.CostUSD == 0 {
		return nil
	}
	upd := &acp.SessionUsageUpdate{
		Used: usage.ContextUsed,
		Size: usage.ContextSize,
	}
	if usage.Priced && usage.CostUSD > 0 {
		upd.Cost = &acp.Cost{Amount: usage.CostUSD, Currency: "USD"}
	}
	s.agent.sendUpdate(ctx, s.sessionID, acp.SessionUpdate{UsageUpdate: upd})
	return nil
}

// RequestApproval bridges a blitzd ApprovalRequest to ACP's
// session/request_permission, failing closed (DECISION_DENY) on any error,
// cancellation, or unrecognized outcome (Implements: ACP-06).
func (s *v1Sink) RequestApproval(ctx context.Context, ev ApprovalEvent) (pb.Decision, error) {
	conn := s.agent.connection()
	if conn == nil {
		return pb.Decision_DECISION_DENY, errors.New("no active ACP connection")
	}
	req := buildPermissionRequest(s.sessionID, s.cwd, ev)
	resp, err := conn.RequestPermission(ctx, req)
	if err != nil {
		return pb.Decision_DECISION_DENY, err
	}
	if resp.Outcome.Selected == nil {
		return pb.Decision_DECISION_DENY, nil
	}
	switch string(resp.Outcome.Selected.OptionId) {
	case "allow_once":
		return pb.Decision_DECISION_ONCE, nil
	case "allow_session":
		return pb.Decision_DECISION_SESSION, nil
	case "allow_always":
		return pb.Decision_DECISION_ALWAYS, nil
	default:
		return pb.Decision_DECISION_DENY, nil
	}
}

// AskQuestion bridges a blitzd Question to ACP's elicitation/create when the
// client advertises form elicitation support, and returns cleanly without
// hanging when unsupported (Implements: ACP-06).
func (s *v1Sink) AskQuestion(ctx context.Context, ev QuestionEvent) (string, error) {
	if !s.agent.supportsFormElicitation() {
		return "", nil
	}
	conn := s.agent.connection()
	if conn == nil {
		return "", errors.New("no active ACP connection")
	}
	req := buildElicitationRequest(s.sessionID, ev)
	resp, err := conn.CreateElicitation(ctx, req)
	if err != nil {
		return "", err
	}
	return extractElicitationAnswer(resp), nil
}

func mapBridgeErr(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, ErrInvalidParams):
		return acp.NewInvalidParams(map[string]any{"error": err.Error()})
	case errors.Is(err, ErrSessionNotFound):
		return acp.NewRequestError(-32002, "Session not found", map[string]any{"error": err.Error()})
	case errors.Is(err, context.Canceled):
		return acp.NewRequestCancelled(map[string]any{"error": err.Error()})
	default:
		return acp.NewInternalError(map[string]any{"error": err.Error()})
	}
}
