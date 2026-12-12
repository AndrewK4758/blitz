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
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

var (
	// ErrInvalidParams indicates a caller supplied invalid or missing parameters.
	ErrInvalidParams = errors.New("invalid parameters")
	// ErrSessionNotFound indicates the requested session does not exist.
	ErrSessionNotFound = errors.New("session not found")
	// ErrClosed indicates the bridge core has been closed.
	ErrClosed = errors.New("bridge core is closed")
)

// stopTurnTimeout bounds best-effort StopTurn and fail-closed Approve/Answer
// RPCs after a turn is cancelled or the connection closes.
const stopTurnTimeout = 5 * time.Second

// DaemonClients holds the Connect RPC clients used to communicate with blitzd
// (Implements: ACP-01).
type DaemonClients struct {
	Sessions   pb.SessionServiceClient
	Workspaces pb.WorkspaceServiceClient
	Config     pb.ConfigServiceClient
}

// Options configures a bridge Core or ACP Serve loop.
type Options struct {
	// DefaultCwd is the fallback workspace directory when a client omits cwd.
	// If empty, os.Getwd() is used.
	DefaultCwd string
	// Version is the fallback agent version reported when GetServiceInfo is
	// unavailable (defaults to "dev").
	Version string
	// Logger receives structured diagnostic logs. When nil, a discard logger is
	// used so nothing is ever written to stdout (Implements: ACP-08).
	Logger *slog.Logger
}

// toolSnapshot records metadata for an in-flight tool call so approval requests
// can correlate back to the originating tool call.
type toolSnapshot struct {
	id   string
	name string
}

// sessionState tracks per-session workspace binding, active turn state, and
// in-flight tool calls.
type sessionState struct {
	cwd        string
	model      string
	turnID     string
	cancelTurn context.CancelFunc
	seenTools  map[string]toolSnapshot
	toolOrder  []string
}

// Core is the protocol-agnostic blitzd bridge core shared across ACP wire
// adapters (v1 now, v2 later) (Implements: ACP-01, ACP-02).
type Core struct {
	clients    DaemonClients
	defaultCwd string
	version    string
	logger     *slog.Logger

	mu       sync.Mutex
	sessions map[string]*sessionState
	closed   bool

	wg workGroup
}

// NewCore constructs a protocol-agnostic bridge Core backed by clients
// (Implements: ACP-01, ACP-02).
func NewCore(clients DaemonClients, opts Options) (*Core, error) {
	if clients.Sessions == nil {
		return nil, fmt.Errorf("%w: Sessions client is required", ErrInvalidParams)
	}
	if clients.Workspaces == nil {
		return nil, fmt.Errorf("%w: Workspaces client is required", ErrInvalidParams)
	}
	defaultCwd := strings.TrimSpace(opts.DefaultCwd)
	if defaultCwd == "" {
		if wd, err := os.Getwd(); err == nil {
			defaultCwd = wd
		}
	}
	if defaultCwd != "" {
		if abs, err := filepath.Abs(defaultCwd); err == nil {
			defaultCwd = abs
		}
	}
	version := strings.TrimSpace(opts.Version)
	if version == "" {
		version = "dev"
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Core{
		clients:    clients,
		defaultCwd: defaultCwd,
		version:    version,
		logger:     logger,
		sessions:   make(map[string]*sessionState),
		wg:         newWorkGroup(logger),
	}, nil
}

// Close cancels all active turns, notifies blitzd via StopTurn, and waits for
// all tracked background goroutines to finish (Implements: ACP-04, ACP-08).
func (c *Core) Close() {
	if c == nil {
		return
	}
	type activeTurn struct {
		cwd    string
		turnID string
		cancel context.CancelFunc
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		c.wg.Wait()
		return
	}
	c.closed = true
	var active []activeTurn
	for _, st := range c.sessions {
		if st.cancelTurn != nil || st.turnID != "" {
			active = append(active, activeTurn{
				cwd:    st.cwd,
				turnID: st.turnID,
				cancel: st.cancelTurn,
			})
			st.turnID = ""
			st.cancelTurn = nil
		}
	}
	c.mu.Unlock()

	for _, at := range active {
		if at.cancel != nil {
			at.cancel()
		}
		c.stopTurnBestEffort(at.cwd, at.turnID)
	}
	c.wg.Wait()
}

// resolveCwd validates cwd as an absolute path, falling back to DefaultCwd
// when cwd is empty (Implements: ACP-03).
func (c *Core) resolveCwd(cwd string) (string, error) {
	dir := strings.TrimSpace(cwd)
	if dir == "" {
		dir = c.defaultCwd
	}
	if dir == "" {
		return "", fmt.Errorf("%w: working directory is required", ErrInvalidParams)
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("%w: cwd %q must be an absolute path", ErrInvalidParams, dir)
	}
	return filepath.Clean(dir), nil
}

// sessionCwd returns the tracked workspace directory for sessionID, falling
// back to DefaultCwd when the session was not created through this Core.
func (c *Core) sessionCwd(sessionID string) (string, error) {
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
	return c.resolveCwd("")
}

// trackSession records or updates the tracked state for sessionID.
func (c *Core) trackSession(sessionID, cwd, model string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.sessions[sessionID]
	if !ok {
		st = &sessionState{seenTools: make(map[string]toolSnapshot)}
		c.sessions[sessionID] = st
	}
	if cwd != "" {
		st.cwd = cwd
	}
	if model != "" {
		st.model = model
	}
}

func (c *Core) registerTurn(sessionID, dir, turnID string, cancel context.CancelFunc) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return ErrClosed
	}
	st, ok := c.sessions[sessionID]
	if !ok {
		st = &sessionState{cwd: dir, seenTools: make(map[string]toolSnapshot)}
		c.sessions[sessionID] = st
	}
	if st.cwd == "" {
		st.cwd = dir
	}
	st.turnID = turnID
	st.cancelTurn = cancel
	st.seenTools = make(map[string]toolSnapshot)
	st.toolOrder = nil
	return nil
}

func (c *Core) clearTurn(sessionID, turnID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.sessions[sessionID]
	if st == nil || st.turnID != turnID {
		return
	}
	st.turnID = ""
	st.cancelTurn = nil
	st.seenTools = make(map[string]toolSnapshot)
	st.toolOrder = nil
}

func (c *Core) stopTurnBestEffort(dir, turnID string) {
	if dir == "" || turnID == "" {
		return
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), stopTurnTimeout)
	defer cancel()
	_, err := c.clients.Sessions.StopTurn(stopCtx, connect.NewRequest(&pb.StopTurnRequest{
		Workspace: dir,
		TurnId:    turnID,
	}))
	if err != nil && connect.CodeOf(err) != connect.CodeNotFound {
		c.logger.Debug("best-effort stop turn failed", "turn_id", turnID, "error", err)
	}
}
