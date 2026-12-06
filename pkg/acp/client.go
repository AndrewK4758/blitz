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

package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
)

// ToolHandler handles tool call requests dispatched from the agent host to the client.
type ToolHandler func(ctx context.Context, call ToolCall) (ToolResult, error)

// EventHandler receives streaming session event notifications.
type EventHandler func(event SessionEvent)

// Client is a JSON-RPC 2.0 client speaking the Agent Client Protocol (ACP).
type Client struct {
	transport Transport

	nextID atomic.Int64

	mu            sync.Mutex
	pending       map[string]chan *Response
	eventHandlers map[string]EventHandler
	toolHandler   ToolHandler
	closed        bool
	err           error
	done          chan struct{}
}

// NewClient creates an ACP client connected through transport.
func NewClient(transport Transport) *Client {
	c := &Client{
		transport:     transport,
		pending:       make(map[string]chan *Response),
		eventHandlers: make(map[string]EventHandler),
		done:          make(chan struct{}),
	}
	go c.readLoop()
	return c
}

// SetToolHandler configures the callback executed when the server issues a tool/call request.
func (c *Client) SetToolHandler(h ToolHandler) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.toolHandler = h
}

// Initialize performs the ACP handshake.
func (c *Client) Initialize(ctx context.Context, info ClientInfo) (*InitializeResult, error) {
	params := InitializeParams{
		ProtocolVersion: ProtocolVersion,
		ClientInfo:      info,
		Capabilities: Capabilities{
			Streaming:    true,
			Tools:        true,
			Thinking:     true,
			Cancellation: true,
		},
	}
	var res InitializeResult
	if err := c.Call(ctx, "initialize", params, &res); err != nil {
		return nil, err
	}
	_ = c.Notify(ctx, "initialized", map[string]any{})
	return &res, nil
}

// NewSession requests a new session from the ACP host via session/new (falling back to session/create).
func (c *Client) NewSession(ctx context.Context, params SessionNewParams) (*SessionNewResult, error) {
	var res SessionNewResult
	err := c.Call(ctx, "session/new", params, &res)
	if err != nil {
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == CodeMethodNotFound {
			var createRes SessionCreateResult
			cErr := c.Call(ctx, "session/create", SessionCreateParams{
				SessionID:           params.SessionID,
				Cwd:                 params.Cwd,
				Workspace:           params.Workspace,
				Model:               params.Model,
				SystemPrompt:        params.SystemPrompt,
				DisableBuiltInTools: params.DisableBuiltInTools,
			}, &createRes)
			if cErr != nil {
				return nil, cErr
			}
			return &SessionNewResult{
				SessionID: createRes.SessionID,
				Status:    createRes.Status,
			}, nil
		}
		return nil, err
	}
	return &res, nil
}

// CreateSession requests a new session from the ACP host.
func (c *Client) CreateSession(ctx context.Context, params SessionCreateParams) (*SessionCreateResult, error) {
	var res SessionCreateResult
	err := c.Call(ctx, "session/create", params, &res)
	if err != nil {
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == CodeMethodNotFound {
			var newRes SessionNewResult
			nErr := c.Call(ctx, "session/new", SessionNewParams{
				SessionID:           params.SessionID,
				Cwd:                 params.Cwd,
				Workspace:           params.Workspace,
				Model:               params.Model,
				SystemPrompt:        params.SystemPrompt,
				DisableBuiltInTools: params.DisableBuiltInTools,
			}, &newRes)
			if nErr != nil {
				return nil, nErr
			}
			return &SessionCreateResult{
				SessionID: newRes.SessionID,
				Status:    newRes.Status,
			}, nil
		}
		return nil, err
	}
	return &res, nil
}

// SetModel configures the active model for an ACP session via session/set_model.
func (c *Client) SetModel(ctx context.Context, sessionID, modelID string) error {
	return c.Call(ctx, "session/set_model", SetModelParams{
		SessionID: sessionID,
		ModelID:   modelID,
	}, nil)
}

// Prompt sends a prompt to the ACP host, streaming events to onEvent if provided.
func (c *Client) Prompt(ctx context.Context, params SessionPromptParams, onEvent EventHandler) (*SessionPromptResult, error) {
	if onEvent != nil {
		c.mu.Lock()
		c.eventHandlers[params.SessionID] = onEvent
		c.mu.Unlock()
		defer func() {
			c.mu.Lock()
			delete(c.eventHandlers, params.SessionID)
			c.mu.Unlock()
		}()
	}

	var res SessionPromptResult
	if err := c.Call(ctx, "session/prompt", params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// Cancel sends a cancellation notification for a running session prompt.
func (c *Client) Cancel(ctx context.Context, sessionID string) error {
	return c.Notify(ctx, "session/cancel", map[string]string{"sessionId": sessionID})
}

// Call performs a synchronous JSON-RPC request and unmarshals result.
func (c *Client) Call(ctx context.Context, method string, params any, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rawParams, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("marshal acp params: %w", err)
	}

	idVal := c.nextID.Add(1)
	reqID := ID{Num: idVal}

	req := Request{
		JSONRPC: "2.0",
		ID:      reqID,
		Method:  method,
		Params:  rawParams,
	}

	rawReq, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("marshal acp request: %w", err)
	}

	ch := make(chan *Response, 1)

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errors.New("acp client closed")
	}
	c.pending[reqID.String()] = ch
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.pending, reqID.String())
		c.mu.Unlock()
	}()

	if err := c.transport.Send(ctx, rawReq); err != nil {
		return fmt.Errorf("acp send: %w", err)
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return c.err
	case resp := <-ch:
		if resp == nil {
			return errors.New("acp client closed without response")
		}
		if resp.Error != nil {
			return resp.Error
		}
		if result != nil && len(resp.Result) > 0 {
			if err := json.Unmarshal(resp.Result, result); err != nil {
				return fmt.Errorf("unmarshal acp result: %w", err)
			}
		}
		return nil
	}
}

// Notify sends a one-way JSON-RPC notification.
func (c *Client) Notify(ctx context.Context, method string, params any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rawParams, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("marshal acp notification params: %w", err)
	}

	notif := Notification{
		JSONRPC: "2.0",
		Method:  method,
		Params:  rawParams,
	}

	rawNotif, err := json.Marshal(notif)
	if err != nil {
		return fmt.Errorf("marshal acp notification: %w", err)
	}

	return c.transport.Send(ctx, rawNotif)
}

// Closed reports whether the client connection has been closed.
func (c *Client) Closed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// Close terminates the client and transport.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()

	close(c.done)
	return c.transport.Close()
}

func (c *Client) readLoop() {
	ctx := context.Background()
	for {
		msg, err := c.transport.Receive(ctx)
		if err != nil {
			c.mu.Lock()
			if !c.closed {
				c.closed = true
				c.err = err
				close(c.done)
				for _, ch := range c.pending {
					close(ch)
				}
				c.pending = make(map[string]chan *Response)
			}
			c.mu.Unlock()
			return
		}

		c.handleMessage(msg)
	}
}

func (c *Client) handleMessage(raw []byte) {
	// Probe for response (has ID) vs notification vs incoming request
	var probe struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      *ID             `json:"id"`
		Method  string          `json:"method"`
		Result  json.RawMessage `json:"result"`
		Error   *RPCError       `json:"error"`
		Params  json.RawMessage `json:"params"`
	}

	if err := json.Unmarshal(raw, &probe); err != nil {
		return
	}

	// Incoming request from server (e.g. tool/call)
	if probe.ID != nil && probe.Method != "" {
		c.handleServerRequest(*probe.ID, probe.Method, probe.Params)
		return
	}

	// Response to a client request
	if probe.ID != nil {
		idStr := probe.ID.String()
		c.mu.Lock()
		ch, ok := c.pending[idStr]
		c.mu.Unlock()

		if ok {
			resp := &Response{
				JSONRPC: probe.JSONRPC,
				ID:      *probe.ID,
				Result:  probe.Result,
				Error:   probe.Error,
			}
			select {
			case ch <- resp:
			default:
			}
		}
		return
	}

	// Server notification
	if probe.Method != "" {
		c.handleServerNotification(probe.Method, probe.Params)
	}
}

func (c *Client) handleServerRequest(id ID, method string, rawParams json.RawMessage) {
	if method == "tool/call" {
		c.mu.Lock()
		handler := c.toolHandler
		c.mu.Unlock()

		if handler == nil {
			c.sendError(id, CodeMethodNotFound, "no tool handler registered")
			return
		}

		var call ToolCall
		if err := json.Unmarshal(rawParams, &call); err != nil {
			c.sendError(id, CodeInvalidParams, "invalid tool call params")
			return
		}

		go func() {
			res, err := handler(context.Background(), call)
			if err != nil {
				c.sendError(id, CodeInternalError, err.Error())
				return
			}
			rawRes, _ := json.Marshal(res)
			resp := Response{
				JSONRPC: "2.0",
				ID:      id,
				Result:  rawRes,
			}
			b, _ := json.Marshal(resp)
			_ = c.transport.Send(context.Background(), b)
		}()
	} else {
		c.sendError(id, CodeMethodNotFound, fmt.Sprintf("method %s not supported by client", method))
	}
}

func (c *Client) sendError(id ID, code int, msg string) {
	resp := Response{
		JSONRPC: "2.0",
		ID:      id,
		Error: &RPCError{
			Code:    code,
			Message: msg,
		},
	}
	b, _ := json.Marshal(resp)
	_ = c.transport.Send(context.Background(), b)
}

func (c *Client) handleServerNotification(method string, rawParams json.RawMessage) {
	if method == "session/event" {
		var ev SessionEvent
		if err := json.Unmarshal(rawParams, &ev); err != nil {
			return
		}
		c.mu.Lock()
		handler := c.eventHandlers[ev.SessionID]
		c.mu.Unlock()

		if handler != nil {
			handler(ev)
		}
		return
	}

	if method == "session/update" {
		var rawUpdate struct {
			SessionID string `json:"sessionId"`
			Update    struct {
				SessionUpdate string          `json:"sessionUpdate"`
				Content       *ContentBlock   `json:"content,omitempty"`
				ToolCallID    string          `json:"toolCallId,omitempty"`
				Name          string          `json:"name,omitempty"`
				Args          json.RawMessage `json:"args,omitempty"`
				Used          int64           `json:"used,omitempty"`
				Size          int64           `json:"size,omitempty"`
			} `json:"update"`
		}
		if err := json.Unmarshal(rawParams, &rawUpdate); err != nil {
			return
		}

		c.mu.Lock()
		handler := c.eventHandlers[rawUpdate.SessionID]
		c.mu.Unlock()

		if handler == nil {
			return
		}

		ev := SessionEvent{SessionID: rawUpdate.SessionID}
		switch rawUpdate.Update.SessionUpdate {
		case "agent_message_chunk":
			ev.Type = EventTextDelta
			if rawUpdate.Update.Content != nil {
				ev.Text = rawUpdate.Update.Content.Text
			}
		case "agent_thought_chunk":
			ev.Type = EventThoughtDelta
			if rawUpdate.Update.Content != nil {
				ev.Thought = rawUpdate.Update.Content.Text
			}
		case "tool_call":
			ev.Type = EventToolCall
			ev.ToolCall = &ToolCall{
				ID:        rawUpdate.Update.ToolCallID,
				Name:      rawUpdate.Update.Name,
				Arguments: rawUpdate.Update.Args,
			}
		case "usage_update":
			ev.Type = EventUsage
			ev.Usage = &Usage{
				InputTokens: rawUpdate.Update.Used,
			}
		default:
			return
		}

		handler(ev)
	}
}
