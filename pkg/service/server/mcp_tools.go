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
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/retail-cortex/blitz/pkg/api"
)

// Implements: SRV-08

type mcpThreadStartIn struct {
	Workspace    string `json:"workspace" jsonschema:"Absolute path to the workspace directory"`
	Worktree     bool   `json:"worktree,omitempty" jsonschema:"Create an isolated git worktree for this thread"`
	WorktreeName string `json:"worktree_name,omitempty" jsonschema:"Optional short name for the worktree"`
	WorktreeRef  string `json:"worktree_ref,omitempty" jsonschema:"Optional git ref to branch the worktree from"`
	Title        string `json:"title,omitempty" jsonschema:"Optional initial title for the thread"`
}

type mcpThreadSummary struct {
	SessionID      string `json:"session_id"`
	Title          string `json:"title,omitempty"`
	Agent          string `json:"agent,omitempty"`
	Workspace      string `json:"workspace,omitempty"`
	Worktree       string `json:"worktree,omitempty"`
	WorktreePath   string `json:"worktree_path,omitempty"`
	WorktreeBranch string `json:"worktree_branch,omitempty"`
	Lifecycle      string `json:"lifecycle,omitempty"`
	Pinned         bool   `json:"pinned,omitempty"`
	MessageCount   int    `json:"message_count"`
	Created        string `json:"created,omitempty"`
	Updated        string `json:"updated,omitempty"`
}

type mcpMessage struct {
	Role string `json:"role"`
	Text string `json:"text"`
	Kind string `json:"kind,omitempty"`
	Time string `json:"time,omitempty"`
}

type mcpUsageSummary struct {
	Calls      int     `json:"calls"`
	Input      int64   `json:"input"`
	Cached     int64   `json:"cached"`
	CacheWrite int64   `json:"cache_write,omitempty"`
	Output     int64   `json:"output"`
	CostUSD    float64 `json:"cost_usd"`
	Priced     bool    `json:"priced"`
}

type mcpThreadSendIn struct {
	Workspace  string  `json:"workspace" jsonschema:"Absolute path to the workspace directory"`
	SessionID  string  `json:"session_id,omitempty" jsonschema:"Target thread session ID (defaults to active session or creates one)"`
	Prompt     string  `json:"prompt" jsonschema:"Prompt text to send to the agent"`
	Wait       *bool   `json:"wait,omitempty" jsonschema:"Wait for the turn to complete (default true); false runs in the background"`
	Plan       bool    `json:"plan,omitempty" jsonschema:"Run in read-only plan mode"`
	MaxTurns   int     `json:"max_turns,omitempty" jsonschema:"Optional maximum number of model calls"`
	MaxCostUSD float64 `json:"max_cost_usd,omitempty" jsonschema:"Optional cost limit in USD"`
}

type mcpThreadSendOut struct {
	SessionID string           `json:"session_id"`
	RunID     string           `json:"run_id,omitempty"`
	Status    string           `json:"status"`
	Output    string           `json:"output,omitempty"`
	Error     string           `json:"error,omitempty"`
	Usage     *mcpUsageSummary `json:"usage,omitempty"`
}

type mcpThreadShowIn struct {
	Workspace       string `json:"workspace" jsonschema:"Absolute path to the workspace directory"`
	SessionID       string `json:"session_id,omitempty" jsonschema:"Thread session ID (empty returns the active session)"`
	IncludeMessages *bool  `json:"include_messages,omitempty" jsonschema:"Include transcript messages (default true)"`
}

type mcpThreadShowOut struct {
	Thread   mcpThreadSummary `json:"thread"`
	Messages []mcpMessage     `json:"messages,omitempty"`
}

type mcpThreadListIn struct {
	Workspace string `json:"workspace" jsonschema:"Absolute path to the workspace directory"`
	All       bool   `json:"all,omitempty" jsonschema:"Include sessions from every workspace"`
	Limit     int    `json:"limit,omitempty" jsonschema:"Optional maximum number of threads to return"`
}

type mcpThreadListOut struct {
	Threads []mcpThreadSummary `json:"threads"`
}

type mcpWorkflowRunIn struct {
	Workspace string `json:"workspace" jsonschema:"Absolute path to the workspace directory"`
	Workflow  string `json:"workflow" jsonschema:"Workflow name (without leading /)"`
	Input     string `json:"input,omitempty" jsonschema:"Optional input text passed to the workflow"`
	SessionID string `json:"session_id,omitempty" jsonschema:"Optional thread session ID to run the workflow in"`
	Wait      *bool  `json:"wait,omitempty" jsonschema:"Wait for the workflow to complete (default true); false runs in the background"`
}

type mcpWorkflowStep struct {
	ID     string `json:"id"`
	Title  string `json:"title,omitempty"`
	Type   string `json:"type,omitempty"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

type mcpWorkflowRunOut struct {
	Workflow    string            `json:"workflow"`
	SessionID   string            `json:"session_id"`
	RunID       string            `json:"run_id,omitempty"`
	WorkflowRun string            `json:"workflow_run,omitempty"`
	Status      string            `json:"status"`
	Output      string            `json:"output,omitempty"`
	Error       string            `json:"error,omitempty"`
	Steps       []mcpWorkflowStep `json:"steps,omitempty"`
}

func mcpSummaryOf(info api.SessionInfo) mcpThreadSummary {
	out := mcpThreadSummary{
		SessionID:      info.ID,
		Title:          info.Title,
		Agent:          info.Agent,
		Workspace:      info.Workspace,
		Worktree:       info.Worktree,
		WorktreePath:   info.WorktreePath,
		WorktreeBranch: info.WorktreeBranch,
		Lifecycle:      info.Lifecycle,
		Pinned:         info.Pinned,
		MessageCount:   info.MessageCount,
	}
	if !info.Created.IsZero() {
		out.Created = info.Created.UTC().Format(time.RFC3339)
	}
	if !info.Updated.IsZero() {
		out.Updated = info.Updated.UTC().Format(time.RFC3339)
	}
	return out
}

func mcpUsageOf(u api.Usage) *mcpUsageSummary {
	return &mcpUsageSummary{
		Calls:      u.Calls,
		Input:      u.Input,
		Cached:     u.Cached,
		CacheWrite: u.CacheWrite,
		Output:     u.Output,
		CostUSD:    u.CostUSD,
		Priced:     u.Priced,
	}
}

func (s *Server) newMCPServer() *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "blitzd", Version: s.version}, nil)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "blitz_thread_start",
		Description: "Start a new Blitz thread (session) in a workspace, optionally in an isolated git worktree.",
	}, s.mcpThreadStart)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "blitz_thread_send",
		Description: "Send a prompt to a Blitz thread, waiting for the turn to complete or launching it in the background.",
	}, s.mcpThreadSend)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "blitz_thread_show",
		Description: "Show a Blitz thread's metadata and transcript messages.",
	}, s.mcpThreadShow)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "blitz_thread_list",
		Description: "List saved Blitz threads in a workspace (or across all workspaces), newest first.",
	}, s.mcpThreadList)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "blitz_workflow_run",
		Description: "Run a named Studio workflow in a workspace, either synchronously or in the background.",
	}, s.mcpWorkflowRun)

	return srv
}

func (s *Server) mcpThreadStart(ctx context.Context, _ *mcp.CallToolRequest, in mcpThreadStartIn) (*mcp.CallToolResult, mcpThreadSummary, error) {
	if strings.TrimSpace(in.Workspace) == "" {
		return nil, mcpThreadSummary{}, errors.New("workspace is required")
	}
	w, err := s.workspace(ctx, in.Workspace)
	if err != nil {
		return nil, mcpThreadSummary{}, err
	}
	var info api.SessionInfo
	if in.Worktree {
		wt, wtW, _, err := s.createAndOpenWorktree(ctx, w, in.WorktreeName, in.WorktreeRef)
		if err != nil {
			return nil, mcpThreadSummary{}, err
		}
		info, err = wtW.NewWorktreeSession(wt.Name, wt.Path, wt.Branch)
		if err != nil {
			return nil, mcpThreadSummary{}, err
		}
		w = wtW
	} else {
		info, err = w.NewSession()
		if err != nil {
			return nil, mcpThreadSummary{}, err
		}
	}
	if title := strings.TrimSpace(in.Title); title != "" {
		if renamed, rerr := w.RenameSession(title); rerr == nil {
			info = renamed
		}
	}
	return nil, mcpSummaryOf(info), nil
}

func resolveMCPSession(w *workspace, sessionID string, allowActive bool) (string, error) {
	if sid := strings.TrimSpace(sessionID); sid != "" {
		return sid, nil
	}
	if allowActive {
		if active, ok := w.ActiveSession(); ok {
			return active.ID, nil
		}
	}
	created, err := w.NewSession()
	if err != nil {
		return "", err
	}
	return created.ID, nil
}

func (s *Server) runMCPForegroundTurn(ctx context.Context, w *workspace, sessionID string, turn api.Turn, onEvent func(api.Event)) (api.TurnResult, error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	sid, title, wt, prNum := sessionMeta(w, sessionID)
	tp := s.threads.start(threadProcSpec{
		workspace: w.Dir(),
		sessionID: sid,
		prompt:    turn.Text,
		title:     title,
		worktree:  wt,
		prNumber:  prNum,
		kind:      threadKindForeground,
		cancel:    cancel,
	})
	s.notifyProcWatchers()
	defer func() {
		if s.threads.finish(tp, "failed", errors.New("thread failed unexpectedly")) {
			s.notifyProcWatchers()
		}
	}()
	res, runErr := w.Run(runCtx, sessionID, turn, func(e api.Event) {
		tp.recordEvent(eventMsg(e))
		if onEvent != nil {
			onEvent(e)
		}
	})
	status := "done"
	if runCtx.Err() != nil {
		status = "stopped"
	} else if runErr != nil {
		status = "failed"
	}
	if s.threads.finish(tp, status, runErr) {
		s.notifyProcWatchers()
	}
	return res, runErr
}

func (s *Server) mcpThreadSend(ctx context.Context, _ *mcp.CallToolRequest, in mcpThreadSendIn) (*mcp.CallToolResult, mcpThreadSendOut, error) {
	if strings.TrimSpace(in.Workspace) == "" {
		return nil, mcpThreadSendOut{}, errors.New("workspace is required")
	}
	if strings.TrimSpace(in.Prompt) == "" {
		return nil, mcpThreadSendOut{}, errors.New("prompt is required")
	}
	w, err := s.workspace(ctx, in.Workspace)
	if err != nil {
		return nil, mcpThreadSendOut{}, err
	}
	sessionID, err := resolveMCPSession(w, in.SessionID, true)
	if err != nil {
		return nil, mcpThreadSendOut{}, err
	}
	turn := api.Turn{
		Text:       in.Prompt,
		Plan:       in.Plan,
		MaxTurns:   in.MaxTurns,
		MaxCostUSD: in.MaxCostUSD,
	}
	if in.Wait != nil && !*in.Wait {
		run, rerr := s.startSessionRun(w, sessionID, turn)
		if rerr != nil {
			return nil, mcpThreadSendOut{}, rerr
		}
		info := run.info(s.broker)
		return nil, mcpThreadSendOut{
			SessionID: sessionID,
			RunID:     info.Id,
			Status:    info.State,
		}, nil
	}
	res, runErr := s.runMCPForegroundTurn(ctx, w, sessionID, turn, nil)
	out := mcpThreadSendOut{
		SessionID: sessionID,
		Status:    "done",
		Output:    res.Output,
		Usage:     mcpUsageOf(res.After),
	}
	if runErr != nil {
		out.Status = "failed"
		out.Error = runErr.Error()
	}
	return nil, out, nil
}

func (s *Server) mcpThreadShow(ctx context.Context, _ *mcp.CallToolRequest, in mcpThreadShowIn) (*mcp.CallToolResult, mcpThreadShowOut, error) {
	if strings.TrimSpace(in.Workspace) == "" {
		return nil, mcpThreadShowOut{}, errors.New("workspace is required")
	}
	w, err := s.workspace(ctx, in.Workspace)
	if err != nil {
		return nil, mcpThreadShowOut{}, err
	}
	var info api.SessionInfo
	if id := strings.TrimSpace(in.SessionID); id != "" {
		loaded, _, lerr := w.LoadSession(id)
		if lerr != nil {
			return nil, mcpThreadShowOut{}, fmt.Errorf("session %q not found: %w", id, lerr)
		}
		info = loaded
	} else {
		active, ok := w.ActiveSession()
		if !ok {
			return nil, mcpThreadShowOut{}, api.ErrNoActiveSession
		}
		info = active
	}
	out := mcpThreadShowOut{Thread: mcpSummaryOf(info)}
	if in.IncludeMessages == nil || *in.IncludeMessages {
		for _, m := range info.Messages {
			msg := mcpMessage{Role: m.Role, Text: m.Text, Kind: m.Kind}
			if !m.Time.IsZero() {
				msg.Time = m.Time.UTC().Format(time.RFC3339)
			}
			out.Messages = append(out.Messages, msg)
		}
	}
	return nil, out, nil
}

func (s *Server) mcpThreadList(ctx context.Context, _ *mcp.CallToolRequest, in mcpThreadListIn) (*mcp.CallToolResult, mcpThreadListOut, error) {
	if strings.TrimSpace(in.Workspace) == "" {
		return nil, mcpThreadListOut{}, errors.New("workspace is required")
	}
	w, err := s.workspace(ctx, in.Workspace)
	if err != nil {
		return nil, mcpThreadListOut{}, err
	}
	list, err := w.ListSessions(in.All)
	if err != nil {
		return nil, mcpThreadListOut{}, err
	}
	if in.Limit > 0 && len(list) > in.Limit {
		list = list[:in.Limit]
	}
	threads := make([]mcpThreadSummary, len(list))
	for i, item := range list {
		threads[i] = mcpSummaryOf(item)
	}
	return nil, mcpThreadListOut{Threads: threads}, nil
}

func hasWorkspaceWorkflow(w *workspace, name string) bool {
	for _, f := range w.Workflows() {
		if f.Name == name {
			return true
		}
	}
	return false
}

type mcpWorkflowStepTracker struct {
	runID   string
	steps   []mcpWorkflowStep
	stepIdx map[string]int
}

func (t *mcpWorkflowStepTracker) record(e api.Event) {
	if e.Step == nil {
		return
	}
	if t.runID == "" && e.Step.Run != "" {
		t.runID = e.Step.Run
	}
	st := mcpWorkflowStep{
		ID:     e.Step.ID,
		Title:  e.Step.Title,
		Type:   e.Step.Type,
		Status: e.Step.Status,
		Error:  e.Step.Error,
	}
	if i, ok := t.stepIdx[e.Step.ID]; ok {
		t.steps[i] = st
		return
	}
	if t.stepIdx == nil {
		t.stepIdx = map[string]int{}
	}
	t.stepIdx[e.Step.ID] = len(t.steps)
	t.steps = append(t.steps, st)
}

func (s *Server) startMCPWorkflowBackground(w *workspace, name, sessionID string, turn api.Turn) (mcpWorkflowRunOut, error) {
	var (
		run *bgRun
		err error
	)
	if sid := strings.TrimSpace(sessionID); sid != "" {
		run, err = s.startSessionRun(w, sid, turn)
	} else {
		run, err = s.startRun(w, turn)
	}
	if err != nil {
		return mcpWorkflowRunOut{}, err
	}
	info := run.info(s.broker)
	return mcpWorkflowRunOut{
		Workflow:    name,
		SessionID:   info.SessionId,
		RunID:       info.Id,
		WorkflowRun: info.WorkflowRun,
		Status:      info.State,
	}, nil
}

func (s *Server) mcpWorkflowRun(ctx context.Context, _ *mcp.CallToolRequest, in mcpWorkflowRunIn) (*mcp.CallToolResult, mcpWorkflowRunOut, error) {
	if strings.TrimSpace(in.Workspace) == "" {
		return nil, mcpWorkflowRunOut{}, errors.New("workspace is required")
	}
	name := strings.TrimPrefix(strings.TrimSpace(in.Workflow), "/")
	if name == "" {
		return nil, mcpWorkflowRunOut{}, errors.New("workflow name is required")
	}
	w, err := s.workspace(ctx, in.Workspace)
	if err != nil {
		return nil, mcpWorkflowRunOut{}, err
	}
	if !hasWorkspaceWorkflow(w, name) {
		return nil, mcpWorkflowRunOut{}, fmt.Errorf("workflow %q not found", name)
	}
	cmdText := "/" + name
	if input := strings.TrimSpace(in.Input); input != "" {
		cmdText += " " + input
	}
	turn := api.Turn{Text: cmdText, Command: true}
	if in.Wait != nil && !*in.Wait {
		out, berr := s.startMCPWorkflowBackground(w, name, in.SessionID, turn)
		return nil, out, berr
	}
	sessionID, err := resolveMCPSession(w, in.SessionID, false)
	if err != nil {
		return nil, mcpWorkflowRunOut{}, err
	}
	var tracker mcpWorkflowStepTracker
	res, runErr := s.runMCPForegroundTurn(ctx, w, sessionID, turn, tracker.record)
	out := mcpWorkflowRunOut{
		Workflow:    name,
		SessionID:   sessionID,
		WorkflowRun: tracker.runID,
		Status:      "done",
		Output:      res.Output,
		Steps:       tracker.steps,
	}
	if runErr != nil {
		out.Status = "failed"
		out.Error = runErr.Error()
	}
	return nil, out, nil
}
