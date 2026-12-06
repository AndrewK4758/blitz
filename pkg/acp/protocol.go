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

// Package acp implements the Agent Client Protocol (ACP) for driving
// external agent hosts and models such as Google Antigravity.
package acp

import (
	"encoding/json"
	"fmt"
	"strconv"
)

// ProtocolVersion is the supported ACP version.
const ProtocolVersion = 1

// ClientVersion is the Blitz ACP/MCP client version reported during handshakes.
const ClientVersion = "1.3.7"

// JSON-RPC 2.0 error codes.
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
)

// ID represents a JSON-RPC 2.0 request or response identifier (number or string).
type ID struct {
	Num   int64
	Str   string
	IsStr bool
}

// String returns the string representation of the ID.
func (id ID) String() string {
	if id.IsStr {
		return id.Str
	}
	return strconv.FormatInt(id.Num, 10)
}

// MarshalJSON encodes the ID as a JSON number or string.
func (id ID) MarshalJSON() ([]byte, error) {
	if id.IsStr {
		return json.Marshal(id.Str)
	}
	return json.Marshal(id.Num)
}

// UnmarshalJSON decodes the ID from a JSON number or string.
func (id *ID) UnmarshalJSON(b []byte) error {
	var num int64
	if err := json.Unmarshal(b, &num); err == nil {
		id.Num = num
		id.IsStr = false
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		id.Str = s
		id.IsStr = true
		return nil
	}
	return fmt.Errorf("invalid json-rpc id: %s", string(b))
}

// Request is a JSON-RPC 2.0 request message.
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      ID              `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response is a JSON-RPC 2.0 response message.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      ID              `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// Notification is a JSON-RPC 2.0 notification message (no ID).
type Notification struct {
	JSONRPC string          `json:"jsonrpc"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// RPCError is a JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// Error implements the error interface.
func (e *RPCError) Error() string {
	return fmt.Sprintf("acp error %d: %s", e.Code, e.Message)
}

// ClientInfo describes the client implementation.
type ClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// AgentInfo describes the agent or host implementation.
type AgentInfo struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
	Vendor      string `json:"vendor,omitempty"`
}

// Capabilities describes the supported features.
type Capabilities struct {
	Streaming    bool `json:"streaming,omitempty"`
	Tools        bool `json:"tools,omitempty"`
	Thinking     bool `json:"thinking,omitempty"`
	Cancellation bool `json:"cancellation,omitempty"`
}

// InitializeParams are parameters for the initialize method.
type InitializeParams struct {
	ProtocolVersion int          `json:"protocolVersion"`
	ClientInfo      ClientInfo   `json:"clientInfo"`
	Capabilities    Capabilities `json:"capabilities"`
}

// InitializeResult is the result of the initialize method.
type InitializeResult struct {
	ProtocolVersion int          `json:"protocolVersion"`
	AgentInfo       AgentInfo    `json:"agentInfo"`
	Capabilities    Capabilities `json:"capabilities"`
}

// SessionCreateParams are parameters for creating an ACP session.
type SessionCreateParams struct {
	SessionID           string `json:"sessionId"`
	Cwd                 string `json:"cwd,omitempty"`
	Workspace           string `json:"workspace,omitempty"`
	Model               string `json:"model,omitempty"`
	SystemPrompt        string `json:"systemPrompt,omitempty"`
	DisableBuiltInTools bool   `json:"disableBuiltInTools,omitempty"`
}

// SessionCreateResult is the result of session creation.
type SessionCreateResult struct {
	SessionID string `json:"sessionId"`
	Status    string `json:"status"`
}

// SessionNewParams are parameters for creating an ACP session via session/new.
type SessionNewParams struct {
	SessionID           string   `json:"sessionId,omitempty"`
	Cwd                 string   `json:"cwd,omitempty"`
	Workspace           string   `json:"workspace,omitempty"`
	Model               string   `json:"model,omitempty"`
	SystemPrompt        string   `json:"systemPrompt,omitempty"`
	DisableBuiltInTools bool     `json:"disableBuiltInTools,omitempty"`
	AdditionalDirs      []string `json:"additionalDirectories,omitempty"`
}

// SessionNewResult is the result of session/new.
type SessionNewResult struct {
	SessionID string `json:"sessionId"`
	Status    string `json:"status,omitempty"`
}

// SetModelParams are parameters for session/set_model.
type SetModelParams struct {
	SessionID string `json:"sessionId"`
	ModelID   string `json:"modelId"`
}

// ContentBlock represents a rich content chunk in an ACP prompt or message.
type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// PromptContent represents ACP prompt content: always serializes as a JSON array
// of ContentBlock ([]ContentBlock), satisfying hosts that require []jsontext.Value,
// but can unmarshal from either a string or []ContentBlock.
type PromptContent []ContentBlock

// MarshalJSON encodes PromptContent as a JSON array of ContentBlock.
func (p PromptContent) MarshalJSON() ([]byte, error) {
	if len(p) == 0 {
		return json.Marshal([]ContentBlock{})
	}
	return json.Marshal([]ContentBlock(p))
}

// UnmarshalJSON decodes PromptContent from a JSON string or array of ContentBlock.
func (p *PromptContent) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*p = []ContentBlock{{Type: "text", Text: s}}
		return nil
	}
	var blocks []ContentBlock
	if err := json.Unmarshal(b, &blocks); err == nil {
		*p = blocks
		return nil
	}
	return fmt.Errorf("invalid acp prompt content: %s", string(b))
}

// TextContent creates a PromptContent slice with a single text block.
func TextContent(text string) PromptContent {
	return PromptContent{{Type: "text", Text: text}}
}

// ToolCall represents a tool invocation requested by the agent.
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// ToolResult represents the outcome of a tool execution.
type ToolResult struct {
	CallID  string `json:"callId"`
	Name    string `json:"name"`
	Content string `json:"content,omitempty"`
	Error   string `json:"error,omitempty"`
}

// PromptMessage represents a chat message passed to/from ACP.
type PromptMessage struct {
	Role        string       `json:"role"`
	Content     string       `json:"content"`
	Thought     string       `json:"thought,omitempty"`
	ToolCalls   []ToolCall   `json:"toolCalls,omitempty"`
	ToolResults []ToolResult `json:"toolResults,omitempty"`
}

// Usage reports token counts from ACP prompt execution.
type Usage struct {
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	ReasoningTokens  int64 `json:"reasoningTokens,omitempty"`
	ThoughtTokens    int64 `json:"thoughtTokens,omitempty"`
	CachedTokens     int64 `json:"cachedTokens,omitempty"`
	CachedReadTokens int64 `json:"cachedReadTokens,omitempty"`
	TotalTokens      int64 `json:"totalTokens,omitempty"`
}

// SessionPromptParams are parameters for session/prompt.
type SessionPromptParams struct {
	SessionID string          `json:"sessionId"`
	Prompt    PromptContent   `json:"prompt"`
	Messages  []PromptMessage `json:"messages,omitempty"`
	Model     string          `json:"model,omitempty"`
	Stream    bool            `json:"stream,omitempty"`
}

// SessionPromptResult is the result of session/prompt when complete.
type SessionPromptResult struct {
	Message      PromptMessage `json:"message,omitempty"`
	StopReason   string        `json:"stopReason,omitempty"`
	FinishReason string        `json:"finishReason,omitempty"`
	Usage        *Usage        `json:"usage,omitempty"`
}

// EventType defines streaming delta kinds for session/event notifications.
type EventType string

// EventType values.
const (
	// EventTextDelta is streamed candidate text delta.
	EventTextDelta EventType = "text_delta"
	// EventThoughtDelta is streamed reasoning or thinking delta.
	EventThoughtDelta EventType = "thought_delta"
	// EventToolCall is a tool execution request event.
	EventToolCall EventType = "tool_call"
	// EventUsage reports token usage deltas or totals.
	EventUsage EventType = "usage"
	// EventDone marks prompt stream completion.
	EventDone EventType = "done"
	// EventError marks prompt stream error.
	EventError EventType = "error"
)

// SessionEvent is an event notification payload sent while prompt streaming.
type SessionEvent struct {
	SessionID string    `json:"sessionId"`
	Type      EventType `json:"type"`
	Text      string    `json:"text,omitempty"`
	Thought   string    `json:"thought,omitempty"`
	ToolCall  *ToolCall `json:"toolCall,omitempty"`
	Usage     *Usage    `json:"usage,omitempty"`
	Error     string    `json:"error,omitempty"`
}
