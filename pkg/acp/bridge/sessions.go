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
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// ServiceInfo describes the connected blitzd daemon (Implements: ACP-02).
type ServiceInfo struct {
	Version string
}

// TranscriptMessage is a single user or model message replayed when loading a
// session (Implements: ACP-03).
type TranscriptMessage struct {
	Role string
	Text string
	Kind string
}

// CommandInfo describes a Blitz slash command advertised to ACP clients
// (Implements: ACP-03, ACP-05).
type CommandInfo struct {
	Name         string
	Description  string
	ArgumentHint string
	Source       string
}

// SessionRecord summarizes a persisted session for listing (Implements: ACP-03).
type SessionRecord struct {
	ID        string
	Cwd       string
	Title     string
	UpdatedAt time.Time
}

// SessionResult holds the created or loaded session metadata, options,
// available commands, and (for LoadSession) transcript history
// (Implements: ACP-03).
type SessionResult struct {
	ID       string
	Cwd      string
	Title    string
	Options  SessionOptions
	Commands []CommandInfo
	History  []TranscriptMessage
}

// ServiceInfo queries blitzd for its running version, falling back to the
// configured Options.Version when unavailable (Implements: ACP-02).
func (c *Core) ServiceInfo(ctx context.Context) ServiceInfo {
	if c == nil {
		return ServiceInfo{Version: "dev"}
	}
	resp, err := c.clients.Workspaces.GetServiceInfo(ctx, connect.NewRequest(&pb.GetServiceInfoRequest{}))
	if err == nil && resp.Msg != nil && strings.TrimSpace(resp.Msg.GetVersion()) != "" {
		return ServiceInfo{Version: resp.Msg.GetVersion()}
	}
	return ServiceInfo{Version: c.version}
}

// NewSession creates a new Blitz session in cwd (falling back to DefaultCwd),
// registers it on Core, and fetches its options and available slash commands
// (Implements: ACP-03).
func (c *Core) NewSession(ctx context.Context, cwd string) (*SessionResult, error) {
	if c == nil {
		return nil, ErrInvalidParams
	}
	dir, err := c.resolveCwd(cwd)
	if err != nil {
		return nil, err
	}
	resp, err := c.clients.Sessions.NewSession(ctx, connect.NewRequest(&pb.NewSessionRequest{
		Workspace: dir,
	}))
	if err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}
	info := resp.Msg.GetSession()
	if info == nil || info.GetId() == "" {
		return nil, fmt.Errorf("create session: empty session response")
	}
	c.trackSession(info.GetId(), dir, info.GetModel())
	opts, cmds := c.fetchSessionDetails(ctx, info.GetId(), dir)
	return &SessionResult{
		ID:       info.GetId(),
		Cwd:      dir,
		Title:    info.GetTitle(),
		Options:  opts,
		Commands: cmds,
	}, nil
}

// LoadSession loads an existing Blitz session by ID in cwd, returning its
// transcript history for replay along with options and available commands
// (Implements: ACP-03).
func (c *Core) LoadSession(ctx context.Context, sessionID, cwd string) (*SessionResult, error) {
	if c == nil {
		return nil, ErrInvalidParams
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, fmt.Errorf("%w: sessionId is required", ErrInvalidParams)
	}
	dir, err := c.resolveCwd(cwd)
	if err != nil {
		return nil, err
	}
	resp, err := c.clients.Sessions.LoadSession(ctx, connect.NewRequest(&pb.LoadSessionRequest{
		Workspace: dir,
		Ref:       sessionID,
	}))
	if err != nil {
		if isSessionNotFound(err) {
			return nil, fmt.Errorf("%w: %s", ErrSessionNotFound, sessionID)
		}
		return nil, fmt.Errorf("load session %s: %w", sessionID, err)
	}
	info := resp.Msg.GetSession()
	if info == nil || info.GetId() == "" {
		return nil, fmt.Errorf("%w: %s", ErrSessionNotFound, sessionID)
	}
	c.trackSession(info.GetId(), dir, info.GetModel())

	history := extractTranscript(info.GetMessages())
	opts, cmds := c.fetchSessionDetails(ctx, info.GetId(), dir)
	return &SessionResult{
		ID:       info.GetId(),
		Cwd:      dir,
		Title:    info.GetTitle(),
		Options:  opts,
		Commands: cmds,
		History:  history,
	}, nil
}

func (c *Core) fetchSessionDetails(ctx context.Context, sessionID, dir string) (SessionOptions, []CommandInfo) {
	opts, optsErr := c.SessionOptions(ctx, sessionID, dir)
	if optsErr != nil {
		c.logger.Warn("failed to load session options", "session_id", sessionID, "error", optsErr)
	}
	cmds, cmdsErr := c.AvailableCommands(ctx, dir)
	if cmdsErr != nil {
		c.logger.Warn("failed to list available commands", "session_id", sessionID, "error", cmdsErr)
	}
	return opts, cmds
}

func extractTranscript(msgs []*pb.Message) []TranscriptMessage {
	history := make([]TranscriptMessage, 0, len(msgs))
	for _, m := range msgs {
		if m == nil || m.GetText() == "" {
			continue
		}
		history = append(history, TranscriptMessage{
			Role: m.GetRole(),
			Text: m.GetText(),
			Kind: m.GetKind(),
		})
	}
	return history
}

// ListSessions lists saved sessions for cwd, or across all workspaces when cwd
// is empty (Implements: ACP-03).
func (c *Core) ListSessions(ctx context.Context, cwd string) ([]SessionRecord, error) {
	if c == nil {
		return nil, ErrInvalidParams
	}
	req := &pb.ListSessionsRequest{}
	if strings.TrimSpace(cwd) == "" {
		dir, err := c.resolveCwd("")
		if err != nil {
			return nil, err
		}
		req.Workspace = dir
		req.All = true
	} else {
		dir, err := c.resolveCwd(cwd)
		if err != nil {
			return nil, err
		}
		req.Workspace = dir
	}
	resp, err := c.clients.Sessions.ListSessions(ctx, connect.NewRequest(req))
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	out := make([]SessionRecord, 0, len(resp.Msg.GetSessions()))
	for _, s := range resp.Msg.GetSessions() {
		if s == nil || s.GetId() == "" {
			continue
		}
		recCwd := s.GetWorkspace()
		if recCwd == "" {
			recCwd = req.Workspace
		}
		var updated time.Time
		if ts := s.GetUpdated(); ts != nil {
			updated = ts.AsTime()
		}
		out = append(out, SessionRecord{
			ID:        s.GetId(),
			Cwd:       recCwd,
			Title:     s.GetTitle(),
			UpdatedAt: updated,
		})
	}
	return out, nil
}

// RenameSession sets the title of sessionID and returns the stored title.
// Because blitzd's RenameSession operates on the workspace's active session,
// Core locates and activates sessionID first when necessary (Implements: ACP-03).
func (c *Core) RenameSession(ctx context.Context, sessionID, title string) (string, error) {
	if c == nil {
		return "", ErrInvalidParams
	}
	sessionID = strings.TrimSpace(sessionID)
	title = strings.TrimSpace(title)
	if sessionID == "" {
		return "", fmt.Errorf("%w: sessionId is required", ErrInvalidParams)
	}
	if title == "" {
		return "", fmt.Errorf("%w: title is required", ErrInvalidParams)
	}
	dir, err := c.locateSessionCwd(ctx, sessionID)
	if err != nil {
		return "", err
	}
	activeResp, err := c.clients.Sessions.GetActiveSession(ctx, connect.NewRequest(&pb.GetActiveSessionRequest{
		Workspace: dir,
	}))
	if err != nil || activeResp.Msg.GetSession().GetId() != sessionID {
		if _, err := c.clients.Sessions.LoadSession(ctx, connect.NewRequest(&pb.LoadSessionRequest{
			Workspace: dir,
			Ref:       sessionID,
		})); err != nil {
			if isSessionNotFound(err) {
				return "", fmt.Errorf("%w: %s", ErrSessionNotFound, sessionID)
			}
			return "", fmt.Errorf("activate session %s for rename: %w", sessionID, err)
		}
	}
	resp, err := c.clients.Sessions.RenameSession(ctx, connect.NewRequest(&pb.RenameSessionRequest{
		Workspace: dir,
		Title:     title,
	}))
	if err != nil {
		return "", fmt.Errorf("rename session %s: %w", sessionID, err)
	}
	stored := strings.TrimSpace(resp.Msg.GetSession().GetTitle())
	if stored == "" {
		stored = title
	}
	return stored, nil
}

// DeleteSession cancels any active turn for sessionID and deletes the saved
// session from blitzd (Implements: ACP-03).
func (c *Core) DeleteSession(ctx context.Context, sessionID string) error {
	if c == nil {
		return ErrInvalidParams
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return fmt.Errorf("%w: sessionId is required", ErrInvalidParams)
	}
	_ = c.CancelSession(ctx, sessionID)
	dir, err := c.locateSessionCwd(ctx, sessionID)
	if err != nil {
		return err
	}
	if _, err := c.clients.Sessions.DeleteSession(ctx, connect.NewRequest(&pb.DeleteSessionRequest{
		Workspace: dir,
		SessionId: sessionID,
	})); err != nil {
		if isSessionNotFound(err) {
			return fmt.Errorf("%w: %s", ErrSessionNotFound, sessionID)
		}
		return fmt.Errorf("delete session %s: %w", sessionID, err)
	}
	c.mu.Lock()
	delete(c.sessions, sessionID)
	c.mu.Unlock()
	return nil
}

// CloseSession cancels any ongoing work for sessionID and releases in-memory
// tracking state for it (Implements: ACP-03).
func (c *Core) CloseSession(ctx context.Context, sessionID string) error {
	if c == nil {
		return ErrInvalidParams
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return fmt.Errorf("%w: sessionId is required", ErrInvalidParams)
	}
	err := c.CancelSession(ctx, sessionID)
	c.mu.Lock()
	delete(c.sessions, sessionID)
	c.mu.Unlock()
	return err
}

// AvailableCommands queries blitzd for custom and bundled slash commands in cwd
// (Implements: ACP-03, ACP-05).
func (c *Core) AvailableCommands(ctx context.Context, cwd string) ([]CommandInfo, error) {
	if c == nil {
		return nil, ErrInvalidParams
	}
	dir, err := c.resolveCwd(cwd)
	if err != nil {
		return nil, err
	}
	resp, err := c.clients.Workspaces.ListCommands(ctx, connect.NewRequest(&pb.ListCommandsRequest{
		Workspace: dir,
	}))
	if err != nil {
		return nil, fmt.Errorf("list commands: %w", err)
	}
	out := make([]CommandInfo, 0, len(resp.Msg.GetCommands()))
	for _, cmd := range resp.Msg.GetCommands() {
		if cmd == nil || strings.TrimSpace(cmd.GetName()) == "" {
			continue
		}
		out = append(out, CommandInfo{
			Name:         cmd.GetName(),
			Description:  cmd.GetDescription(),
			ArgumentHint: cmd.GetArgumentHint(),
			Source:       cmd.GetSource(),
		})
	}
	return out, nil
}

// locateSessionCwd finds the workspace directory of sessionID from tracked
// sessions, falling back to ListSessions across all workspaces.
func (c *Core) locateSessionCwd(ctx context.Context, sessionID string) (string, error) {
	c.mu.Lock()
	st := c.sessions[sessionID]
	var cwd string
	if st != nil {
		cwd = st.cwd
	}
	c.mu.Unlock()
	if cwd != "" {
		return cwd, nil
	}
	sessions, err := c.ListSessions(ctx, "")
	if err == nil {
		for _, s := range sessions {
			if s.ID == sessionID && s.Cwd != "" {
				return s.Cwd, nil
			}
		}
	}
	return c.resolveCwd("")
}

func isSessionNotFound(err error) bool {
	if err == nil {
		return false
	}
	if connect.CodeOf(err) == connect.CodeNotFound {
		return true
	}
	var ce *connect.Error
	if errors.As(err, &ce) {
		for _, d := range ce.Details() {
			if v, verr := d.Value(); verr == nil {
				if info, ok := v.(*pb.ErrorInfo); ok {
					switch info.GetReason() {
					case "SESSION_NOT_FOUND", "RESUME_FAILED":
						return true
					}
				}
			}
		}
	}
	return false
}
