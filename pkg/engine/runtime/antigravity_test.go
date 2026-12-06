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

package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/retail-cortex/blitz/pkg/acp"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

func TestAntigravityModelAdapter(t *testing.T) {
	clientTransport, serverTransport := acp.NewPipePair()
	t.Cleanup(func() { _ = serverTransport.Close() })

	client := acp.NewClient(clientTransport)
	defer func() { _ = client.Close() }()

	m := &antigravityModel{
		name:   "antigravity/default",
		cfg:    config.AntigravityConfig{Model: "default"},
		client: client,
	}

	assert.Equal(t, "antigravity/default", m.Name())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)

	// Mock Antigravity ACP Host
	go func() {
		defer wg.Done()

		// Expect session/new request
		msg, err := serverTransport.Receive(ctx)
		if err != nil {
			return
		}
		var req acp.Request
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/new", req.Method)

		newRes, _ := json.Marshal(acp.SessionNewResult{
			SessionID: "blitz-session",
		})
		resp := acp.Response{JSONRPC: "2.0", ID: req.ID, Result: newRes}
		b, _ := json.Marshal(resp)
		_ = serverTransport.Send(ctx, b)

		// Expect session/prompt request
		msg, err = serverTransport.Receive(ctx)
		if err != nil {
			return
		}
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/prompt", req.Method)

		// Send streamed thought delta via session/update
		thPayload, _ := json.Marshal(map[string]any{
			"sessionId": "blitz-session",
			"update": map[string]any{
				"sessionUpdate": "agent_thought_chunk",
				"content":       map[string]string{"type": "text", "text": "Thinking deeply..."},
			},
		})
		evThought := acp.Notification{
			JSONRPC: "2.0",
			Method:  "session/update",
			Params:  thPayload,
		}
		b, _ = json.Marshal(evThought)
		_ = serverTransport.Send(ctx, b)

		// Send streamed text delta via session/update
		textPayload, _ := json.Marshal(map[string]any{
			"sessionId": "blitz-session",
			"update": map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"content":       map[string]string{"type": "text", "text": "Here is the answer from Antigravity."},
			},
		})
		evText := acp.Notification{
			JSONRPC: "2.0",
			Method:  "session/update",
			Params:  textPayload,
		}
		b, _ = json.Marshal(evText)
		_ = serverTransport.Send(ctx, b)

		// Send prompt completion response
		args, _ := json.Marshal(map[string]any{"path": "README.md"})
		promptRes, _ := json.Marshal(acp.SessionPromptResult{
			StopReason: "end_turn",
			Message: acp.PromptMessage{
				Role:    "assistant",
				Content: "Here is the answer from Antigravity.",
				Thought: "Thinking deeply...",
				ToolCalls: []acp.ToolCall{
					{
						ID:        "call-42",
						Name:      "read_file",
						Arguments: args,
					},
				},
			},
			Usage: &acp.Usage{
				InputTokens:     150,
				OutputTokens:    45,
				ReasoningTokens: 25,
			},
		})
		resp = acp.Response{JSONRPC: "2.0", ID: req.ID, Result: promptRes}
		b, _ = json.Marshal(resp)
		_ = serverTransport.Send(ctx, b)
	}()

	req := &model.LLMRequest{
		Contents: []*genai.Content{
			genai.NewContentFromText("Hello Antigravity", genai.RoleUser),
		},
	}

	var partials []*model.LLMResponse
	var finalResp *model.LLMResponse

	for resp, err := range m.GenerateContent(ctx, req, true) {
		require.NoError(t, err)
		if resp.Partial {
			partials = append(partials, resp)
		} else {
			finalResp = resp
		}
	}

	wg.Wait()

	assert.NotEmpty(t, partials, "expected streaming partial responses")
	require.NotNil(t, finalResp, "expected final response")

	// Verify thought and text accumulated in final response
	var hasThought, hasText, hasToolCall bool
	for _, p := range finalResp.Content.Parts {
		if p.Thought && p.Text == "Thinking deeply..." {
			hasThought = true
		}
		if !p.Thought && p.Text == "Here is the answer from Antigravity." {
			hasText = true
		}
		if p.FunctionCall != nil && p.FunctionCall.Name == "read_file" {
			hasToolCall = true
			assert.Equal(t, "call-42", p.FunctionCall.ID)
		}
	}

	assert.True(t, hasThought, "thought part preserved")
	assert.True(t, hasText, "text part preserved")
	assert.True(t, hasToolCall, "tool call inverted to genai.FunctionCall")

	// Verify token usage
	require.NotNil(t, finalResp.UsageMetadata)
	assert.Equal(t, int32(150), finalResp.UsageMetadata.PromptTokenCount)
	assert.Equal(t, int32(45), finalResp.UsageMetadata.CandidatesTokenCount)
	assert.Equal(t, int32(25), finalResp.UsageMetadata.ThoughtsTokenCount)

	// Verify origin stamp
	orig, ok := originOf(finalResp)
	assert.True(t, ok)
	assert.Equal(t, "antigravity", orig.Provider)
	assert.Equal(t, "antigravity", orig.API)
}

type testCustomTool struct {
	called bool
}

func (d *testCustomTool) Name() string        { return "custom_tool" }
func (d *testCustomTool) Description() string { return "a custom tool" }
func (d *testCustomTool) IsLongRunning() bool { return false }
func (d *testCustomTool) Run(_ agent.Context, args any) (map[string]any, error) {
	d.called = true
	return map[string]any{"result": "success"}, nil
}

type testErrorTool struct{}

func (d *testErrorTool) Name() string        { return "error_tool" }
func (d *testErrorTool) Description() string { return "a failing tool" }
func (d *testErrorTool) IsLongRunning() bool { return false }
func (d *testErrorTool) Run(_ agent.Context, args any) (map[string]any, error) {
	return nil, fmt.Errorf("tool failed intentionally")
}

func TestAntigravityModelWithIDEMCPServer(t *testing.T) {
	clientTransport, serverTransport := acp.NewPipePair()
	t.Cleanup(func() { _ = serverTransport.Close() })

	client := acp.NewClient(clientTransport)
	defer func() { _ = client.Close() }()

	mcpSrv, err := acp.NewIDEMCPServer()
	require.NoError(t, err)
	defer func() { _ = mcpSrv.Close() }()

	m := &antigravityModel{
		name:      "antigravity/default",
		cfg:       config.AntigravityConfig{Model: "default"},
		client:    client,
		mcpServer: mcpSrv,
	}
	defer func() { _ = m.Close() }()

	assert.Positive(t, mcpSrv.Port())

	tool := &testCustomTool{}
	errTool := &testErrorTool{}
	req := &model.LLMRequest{
		Contents: []*genai.Content{
			genai.NewContentFromText("Run tool", genai.RoleUser),
		},
		Config: &genai.GenerateContentConfig{
			Tools: []*genai.Tool{
				{
					FunctionDeclarations: []*genai.FunctionDeclaration{
						{
							Name:        "custom_tool",
							Description: "a custom tool",
							ParametersJsonSchema: map[string]any{
								"type": "object",
							},
						},
						{
							Name:        "error_tool",
							Description: "a failing tool",
							ParametersJsonSchema: map[string]any{
								"type": "object",
							},
						},
					},
				},
			},
		},
		Tools: map[string]any{
			"custom_tool": tool,
			"error_tool":  errTool,
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var statusMu sync.Mutex
	var reportedStatuses []string
	ctx = WithTurnStatus(ctx, func(s string) {
		statusMu.Lock()
		defer statusMu.Unlock()
		if s != "" {
			reportedStatuses = append(reportedStatuses, s)
		}
	})

	var wg sync.WaitGroup
	wg.Add(1)

	go func() {
		defer wg.Done()

		// Expect session/new
		msg, rErr := serverTransport.Receive(ctx)
		if rErr != nil {
			return
		}
		var r acp.Request
		_ = json.Unmarshal(msg, &r)
		newRes, _ := json.Marshal(acp.SessionNewResult{SessionID: "sess-1"})
		resp := acp.Response{JSONRPC: "2.0", ID: r.ID, Result: newRes}
		b, _ := json.Marshal(resp)
		_ = serverTransport.Send(ctx, b)

		// Expect session/prompt
		msg, rErr = serverTransport.Receive(ctx)
		if rErr != nil {
			return
		}
		_ = json.Unmarshal(msg, &r)

		// Simulate Antigravity calling the tool via MCP
		mcpConn, dErr := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", mcpSrv.Port()))
		if dErr == nil {
			callReq := map[string]any{
				"jsonrpc": "2.0",
				"id":      100,
				"method":  "tools/call",
				"params": map[string]any{
					"name":      "custom_tool",
					"arguments": map[string]any{},
				},
			}
			cb, _ := json.Marshal(callReq)
			_, _ = mcpConn.Write(append(cb, '\n'))

			reader := bufio.NewReader(mcpConn)
			line, _ := reader.ReadBytes('\n')
			var mcpCallRes map[string]any
			_ = json.Unmarshal(line, &mcpCallRes)
			_ = mcpConn.Close()
		}

		// Call failing tool
		mcpConn, dErr = net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", mcpSrv.Port()))
		if dErr == nil {
			callReq := map[string]any{
				"jsonrpc": "2.0",
				"id":      101,
				"method":  "tools/call",
				"params": map[string]any{
					"name":      "error_tool",
					"arguments": map[string]any{},
				},
			}
			cb, _ := json.Marshal(callReq)
			_, _ = mcpConn.Write(append(cb, '\n'))
			reader := bufio.NewReader(mcpConn)
			line, _ := reader.ReadBytes('\n')
			var mcpCallRes map[string]any
			_ = json.Unmarshal(line, &mcpCallRes)
			_ = mcpConn.Close()
		}

		// Call missing tool
		mcpConn, dErr = net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", mcpSrv.Port()))
		if dErr == nil {
			callReq := map[string]any{
				"jsonrpc": "2.0",
				"id":      102,
				"method":  "tools/call",
				"params": map[string]any{
					"name":      "non_existent_tool",
					"arguments": map[string]any{},
				},
			}
			cb, _ := json.Marshal(callReq)
			_, _ = mcpConn.Write(append(cb, '\n'))
			reader := bufio.NewReader(mcpConn)
			line, _ := reader.ReadBytes('\n')
			var mcpCallRes map[string]any
			_ = json.Unmarshal(line, &mcpCallRes)
			_ = mcpConn.Close()
		}

		// Prompt reply
		promptRes, _ := json.Marshal(acp.SessionPromptResult{
			StopReason: "end_turn",
			Message: acp.PromptMessage{
				Role:    "assistant",
				Content: "Tool execution finished.",
			},
		})
		resp = acp.Response{JSONRPC: "2.0", ID: r.ID, Result: promptRes}
		b, _ = json.Marshal(resp)
		_ = serverTransport.Send(ctx, b)
	}()

	var finalResp *model.LLMResponse
	for r, err := range m.GenerateContent(ctx, req, false) {
		require.NoError(t, err)
		finalResp = r
	}

	wg.Wait()
	require.NotNil(t, finalResp)
	assert.True(t, tool.called, "tool should have been executed through MCP")
	assert.Equal(t, "Tool execution finished.", finalResp.Content.Parts[0].Text)
	// When MCP handles tool execution, no redundant FunctionCalls are returned to ADK
	for _, p := range finalResp.Content.Parts {
		assert.Nil(t, p.FunctionCall, "should not have unexecuted FunctionCall")
	}

	statusMu.Lock()
	assert.Contains(t, reportedStatuses, "Running custom_tool...")
	statusMu.Unlock()
}

func TestAntigravitySystemPromptAndSessionInvalidation(t *testing.T) {
	clientTransport, serverTransport := acp.NewPipePair()
	t.Cleanup(func() { _ = serverTransport.Close() })

	client := acp.NewClient(clientTransport)
	defer func() { _ = client.Close() }()

	m := &antigravityModel{
		name:          "antigravity/default",
		cfg:           config.AntigravityConfig{Model: "default"},
		client:        client,
		sessions:      make(map[string]string),
		systemPrompts: make(map[string]string),
	}
	defer func() { _ = m.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)

	var receivedSystemPrompts []string
	var receivedPromptHistoryLengths []int
	var receivedPrompts []string

	go func() {
		defer wg.Done()

		// Turn 1: session/new for Bilby persona
		msg, err := serverTransport.Receive(ctx)
		if err != nil {
			return
		}
		var r acp.Request
		_ = json.Unmarshal(msg, &r)
		assert.Equal(t, "session/new", r.Method)
		var newParams acp.SessionNewParams
		_ = json.Unmarshal(r.Params, &newParams)
		receivedSystemPrompts = append(receivedSystemPrompts, newParams.SystemPrompt)

		newRes, _ := json.Marshal(acp.SessionNewResult{SessionID: "sess-bilby"})
		resp := acp.Response{JSONRPC: "2.0", ID: r.ID, Result: newRes}
		b, _ := json.Marshal(resp)
		_ = serverTransport.Send(ctx, b)

		// Turn 1: session/prompt
		msg, err = serverTransport.Receive(ctx)
		if err != nil {
			return
		}
		_ = json.Unmarshal(msg, &r)
		assert.Equal(t, "session/prompt", r.Method)
		var pParams acp.SessionPromptParams
		_ = json.Unmarshal(r.Params, &pParams)
		receivedPromptHistoryLengths = append(receivedPromptHistoryLengths, len(pParams.Messages))
		if len(pParams.Prompt) > 0 {
			receivedPrompts = append(receivedPrompts, pParams.Prompt[0].Text)
		}

		promptRes, _ := json.Marshal(acp.SessionPromptResult{
			StopReason: "end_turn",
			Message: acp.PromptMessage{
				Role:    "assistant",
				Content: "Yo dude, Bilby here.",
			},
		})
		resp = acp.Response{JSONRPC: "2.0", ID: r.ID, Result: promptRes}
		b, _ = json.Marshal(resp)
		_ = serverTransport.Send(ctx, b)

		// Turn 2: Persona changes to Skippy -> expects new session/new
		msg, err = serverTransport.Receive(ctx)
		if err != nil {
			return
		}
		_ = json.Unmarshal(msg, &r)
		assert.Equal(t, "session/new", r.Method)
		_ = json.Unmarshal(r.Params, &newParams)
		receivedSystemPrompts = append(receivedSystemPrompts, newParams.SystemPrompt)

		newRes, _ = json.Marshal(acp.SessionNewResult{SessionID: "sess-skippy"})
		resp = acp.Response{JSONRPC: "2.0", ID: r.ID, Result: newRes}
		b, _ = json.Marshal(resp)
		_ = serverTransport.Send(ctx, b)

		// Turn 2: session/prompt
		msg, err = serverTransport.Receive(ctx)
		if err != nil {
			return
		}
		_ = json.Unmarshal(msg, &r)
		assert.Equal(t, "session/prompt", r.Method)
		_ = json.Unmarshal(r.Params, &pParams)
		receivedPromptHistoryLengths = append(receivedPromptHistoryLengths, len(pParams.Messages))
		if len(pParams.Prompt) > 0 {
			receivedPrompts = append(receivedPrompts, pParams.Prompt[0].Text)
		}

		promptRes, _ = json.Marshal(acp.SessionPromptResult{
			StopReason: "end_turn",
			Message: acp.PromptMessage{
				Role:    "assistant",
				Content: "Bow before Skippy.",
			},
		})
		resp = acp.Response{JSONRPC: "2.0", ID: r.ID, Result: promptRes}
		b, _ = json.Marshal(resp)
		_ = serverTransport.Send(ctx, b)
	}()

	// Turn 1 with Bilby instructions
	req1 := &model.LLMRequest{
		Contents: []*genai.Content{
			genai.NewContentFromText("Hey Bilby", genai.RoleUser),
		},
		Config: &genai.GenerateContentConfig{
			SystemInstruction: genai.NewContentFromText("You are Bilby the surfer AI.", genai.RoleUser),
		},
	}
	var res1 *model.LLMResponse
	for r, err := range m.GenerateContent(ctx, req1, false) {
		require.NoError(t, err)
		res1 = r
	}
	require.NotNil(t, res1)
	assert.Equal(t, "Yo dude, Bilby here.", res1.Content.Parts[0].Text)

	// Turn 2 with Skippy instructions (persona changed) + history
	req2 := &model.LLMRequest{
		Contents: []*genai.Content{
			genai.NewContentFromText("Hey Bilby", genai.RoleUser),
			genai.NewContentFromText("Yo dude, Bilby here.", genai.RoleModel),
			genai.NewContentFromText("Now be Skippy", genai.RoleUser),
		},
		Config: &genai.GenerateContentConfig{
			SystemInstruction: genai.NewContentFromText("You are Skippy the Magnificent.", genai.RoleUser),
		},
	}
	var res2 *model.LLMResponse
	for r, err := range m.GenerateContent(ctx, req2, false) {
		require.NoError(t, err)
		res2 = r
	}
	require.NotNil(t, res2)
	assert.Equal(t, "Bow before Skippy.", res2.Content.Parts[0].Text)

	wg.Wait()

	require.Len(t, receivedSystemPrompts, 2)
	assert.Equal(t, "You are Bilby the surfer AI.", receivedSystemPrompts[0])
	assert.Equal(t, "You are Skippy the Magnificent.", receivedSystemPrompts[1])

	require.Len(t, receivedPromptHistoryLengths, 2)
	assert.Equal(t, 0, receivedPromptHistoryLengths[0]) // Turn 1 has 0 prior messages
	assert.Equal(t, 2, receivedPromptHistoryLengths[1]) // Turn 2 has 2 prior messages, prompt is 3rd

	require.Len(t, receivedPrompts, 2)
	assert.Equal(t, "Hey Bilby", receivedPrompts[0])
	assert.Equal(t, "Now be Skippy", receivedPrompts[1])
}

func TestNewClaudeACPModel(t *testing.T) {
	ctx := context.Background()
	m, err := newClaudeACPModel(ctx, config.ClaudeACPConfig{}, "")
	require.NoError(t, err)
	assert.Equal(t, "claude-sonnet-4-6", m.Name())
	assert.Equal(t, "claude", m.cfg.Path)
	assert.Equal(t, []string{"--acp"}, m.cfg.Args)

	m2, err := newClaudeACPModel(ctx, config.ClaudeACPConfig{
		Model: "claude-opus-4",
		Path:  "/usr/local/bin/claude",
		Args:  []string{"acp", "--verbose"},
	}, "custom-name")
	require.NoError(t, err)
	assert.Equal(t, "custom-name", m2.Name())
	assert.Equal(t, "/usr/local/bin/claude", m2.cfg.Path)
	assert.Equal(t, []string{"acp", "--verbose"}, m2.cfg.Args)
}

func TestAntigravityEnsureClientAndMockContext(t *testing.T) {
	ctx := context.Background()

	// 1. mockInvocationContext methods
	mockCtx := &mockInvocationContext{ctx: ctx}
	_, hasDl := mockCtx.Deadline()
	assert.False(t, hasDl)
	assert.Nil(t, mockCtx.Done())
	assert.Nil(t, mockCtx.Err())
	assert.Nil(t, mockCtx.Value("key"))
	assert.Nil(t, mockCtx.Artifacts())

	// 2. newAntigravityModel
	m, err := newAntigravityModel(ctx, config.AntigravityConfig{Model: "custom-ag"}, "")
	require.NoError(t, err)
	assert.Equal(t, "custom-ag", m.Name())

	// 3. getClient errors: socket without socket_path
	m.cfg.Transport = "socket"
	m.cfg.SocketPath = ""
	_, err = m.getClient(ctx)
	assert.ErrorContains(t, err, "socket transport requires socket_path")

	// 4. getClient errors: socket dial fail
	m.cfg.SocketPath = "/tmp/nonexistent_socket_12345.sock"
	_, err = m.getClient(ctx)
	assert.ErrorContains(t, err, "connect to antigravity socket")

	// 5. getClient errors: stdio command not found
	m.cfg.Transport = "stdio"
	m.cfg.Path = "non_existent_binary_98765"
	_, err = m.getClient(ctx)
	assert.ErrorContains(t, err, "start antigravity acp process")

	// 6. Close terminates cleanly
	assert.NoError(t, m.Close())
}

func TestConvertGenaiToACP(t *testing.T) {
	contents := []*genai.Content{
		{
			Role: genai.RoleUser,
			Parts: []*genai.Part{
				{Text: "regular prompt"},
				{Text: "thought content", Thought: true},
				{
					FunctionCall: &genai.FunctionCall{
						ID:   "call-1",
						Name: "grep",
						Args: map[string]any{"pattern": "foo"},
					},
				},
				{
					FunctionResponse: &genai.FunctionResponse{
						ID:       "call-1",
						Name:     "grep",
						Response: map[string]any{"output": "found foo"},
					},
				},
			},
		},
	}

	msgs := convertGenaiToACP(contents)
	require.Len(t, msgs, 1)
	assert.Equal(t, "regular prompt", msgs[0].Content)
	assert.Equal(t, "thought content", msgs[0].Thought)
	require.Len(t, msgs[0].ToolCalls, 1)
	assert.Equal(t, "grep", msgs[0].ToolCalls[0].Name)
	require.Len(t, msgs[0].ToolResults, 1)
	assert.Equal(t, "grep", msgs[0].ToolResults[0].Name)
	assert.Contains(t, msgs[0].ToolResults[0].Content, "found foo")
}

func TestAntigravityTargetModelSetModel(t *testing.T) {
	clientTransport, serverTransport := acp.NewPipePair()
	t.Cleanup(func() { _ = serverTransport.Close() })

	client := acp.NewClient(clientTransport)
	defer func() { _ = client.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)

	go func() {
		defer wg.Done()

		// Expect session/new
		msg, err := serverTransport.Receive(ctx)
		require.NoError(t, err)
		var req acp.Request
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/new", req.Method)

		newRes, _ := json.Marshal(acp.SessionNewResult{SessionID: "sess-target-model"})
		b, _ := json.Marshal(acp.Response{JSONRPC: "2.0", ID: req.ID, Result: newRes})
		_ = serverTransport.Send(ctx, b)

		// Expect session/set_model
		msg, err = serverTransport.Receive(ctx)
		require.NoError(t, err)
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/set_model", req.Method)
		b, _ = json.Marshal(acp.Response{JSONRPC: "2.0", ID: req.ID, Result: json.RawMessage(`{}`)})
		_ = serverTransport.Send(ctx, b)
	}()

	m := &antigravityModel{
		name:          "antigravity/gemini-2.5-flash",
		sessions:      make(map[string]string),
		systemPrompts: make(map[string]string),
	}

	sid, err := m.getOrCreateSession(ctx, client, "System prompt")
	require.NoError(t, err)
	assert.Equal(t, "sess-target-model", sid)

	// Calling again with the same prompt returns cached session
	sid2, err := m.getOrCreateSession(ctx, client, "System prompt")
	require.NoError(t, err)
	assert.Equal(t, sid, sid2)

	wg.Wait()
}

func TestAntigravityDirectToolCallAndSessionRetry(t *testing.T) {
	clientTransport, serverTransport := acp.NewPipePair()
	t.Cleanup(func() { _ = serverTransport.Close() })

	client := acp.NewClient(clientTransport)
	defer func() { _ = client.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)

	go func() {
		defer wg.Done()

		// 1. Expect session/new
		msg, err := serverTransport.Receive(ctx)
		require.NoError(t, err)
		var req acp.Request
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/new", req.Method)

		newRes, _ := json.Marshal(acp.SessionNewResult{SessionID: "sess-direct-call"})
		b, _ := json.Marshal(acp.Response{JSONRPC: "2.0", ID: req.ID, Result: newRes})
		_ = serverTransport.Send(ctx, b)

		// 2. Expect session/prompt -> Send ToolCall notification during prompt
		msg, err = serverTransport.Receive(ctx)
		require.NoError(t, err)
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/prompt", req.Method)

		toolCallEvent, _ := json.Marshal(acp.SessionEvent{
			ToolCall: &acp.ToolCall{
				ID:        "direct-call-1",
				Name:      "direct_tool",
				Arguments: json.RawMessage(`{"key":"value"}`),
			},
		})
		notif := acp.Notification{
			JSONRPC: "2.0",
			Method:  "session/event",
			Params:  toolCallEvent,
		}
		nb, _ := json.Marshal(notif)
		_ = serverTransport.Send(ctx, nb)

		// Prompt reply with tool call
		promptRes, _ := json.Marshal(acp.SessionPromptResult{
			Message: acp.PromptMessage{
				Role: "assistant",
				ToolCalls: []acp.ToolCall{
					{
						ID:        "direct-call-1",
						Name:      "direct_tool",
						Arguments: json.RawMessage(`{"key":"value"}`),
					},
				},
			},
			StopReason: "end_turn",
		})
		resp := acp.Response{JSONRPC: "2.0", ID: req.ID, Result: promptRes}
		b, _ = json.Marshal(resp)
		_ = serverTransport.Send(ctx, b)
	}()

	m := &antigravityModel{
		name:      "antigravity/default",
		cfg:       config.AntigravityConfig{Model: "default"},
		client:    client,
		mcpServer: nil, // no embedded MCP server
	}

	req := &model.LLMRequest{
		Contents: []*genai.Content{
			genai.NewContentFromText("Hello direct tool", genai.RoleUser),
		},
	}

	var responses []*model.LLMResponse
	for resp, err := range m.GenerateContent(ctx, req, false) {
		require.NoError(t, err)
		responses = append(responses, resp)
	}

	require.Len(t, responses, 1)
	require.NotNil(t, responses[0].Content)
	require.NotEmpty(t, responses[0].Content.Parts)
	fc := responses[0].Content.Parts[0].FunctionCall
	require.NotNil(t, fc)
	assert.Equal(t, "direct_tool", fc.Name)
	assert.Equal(t, "value", fc.Args["key"])

	wg.Wait()
}

func TestAntigravitySocketConfigErrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	m1 := &antigravityModel{
		cfg: config.AntigravityConfig{Transport: "socket", SocketPath: ""},
	}
	_, err := m1.getClient(ctx)
	assert.ErrorContains(t, err, "socket transport requires socket_path")

	m2 := &antigravityModel{
		cfg: config.AntigravityConfig{Transport: "socket", SocketPath: "/tmp/non_existent_antigravity_sock_9999.sock"},
	}
	_, err = m2.getClient(ctx)
	assert.ErrorContains(t, err, "connect to antigravity socket")
}

func TestAntigravityCloseAndSetToolHandler(t *testing.T) {
	p1, _ := acp.NewPipePair()
	client := acp.NewClient(p1)
	mcpSrv, err := acp.NewIDEMCPServer()
	require.NoError(t, err)

	m := &antigravityModel{
		client:    client,
		mcpServer: mcpSrv,
	}

	m.SetToolHandler(func(ctx context.Context, call acp.ToolCall) (acp.ToolResult, error) {
		return acp.ToolResult{CallID: call.ID}, nil
	})

	err = m.Close()
	assert.NoError(t, err)
	assert.Nil(t, m.client)
	assert.Nil(t, m.mcpServer)
}

func TestAntigravityGenerateContentSessionNotFoundRetry(t *testing.T) {
	clientTransport, serverTransport := acp.NewPipePair()
	defer func() { _ = serverTransport.Close() }()

	client := acp.NewClient(clientTransport)
	defer func() { _ = client.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	go func() {
		// First session/new
		msg, _ := serverTransport.Receive(ctx)
		var req acp.Request
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/new", req.Method)
		newRes, _ := json.Marshal(acp.SessionNewResult{SessionID: "stale-session"})
		b, _ := json.Marshal(acp.Response{JSONRPC: "2.0", ID: req.ID, Result: newRes})
		_ = serverTransport.Send(ctx, b)

		// First session/prompt -> return Session not found error
		msg, _ = serverTransport.Receive(ctx)
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/prompt", req.Method)
		errResp := acp.Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &acp.RPCError{Code: acp.CodeInternalError, Message: "Session not found: stale-session"},
		}
		b, _ = json.Marshal(errResp)
		_ = serverTransport.Send(ctx, b)

		// Second session/new (re-created session)
		msg, _ = serverTransport.Receive(ctx)
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/new", req.Method)
		newRes, _ = json.Marshal(acp.SessionNewResult{SessionID: "fresh-session"})
		b, _ = json.Marshal(acp.Response{JSONRPC: "2.0", ID: req.ID, Result: newRes})
		_ = serverTransport.Send(ctx, b)

		// Second session/prompt -> success with alternate token usage fields
		msg, _ = serverTransport.Receive(ctx)
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/prompt", req.Method)
		promptRes, _ := json.Marshal(acp.SessionPromptResult{
			Message: acp.PromptMessage{
				Role:    "assistant",
				Content: "Recovered from stale session",
			},
			StopReason: "end_turn",
			Usage: &acp.Usage{
				InputTokens:      100,
				OutputTokens:     20,
				ThoughtTokens:    15,
				CachedReadTokens: 50,
			},
		})
		b, _ = json.Marshal(acp.Response{JSONRPC: "2.0", ID: req.ID, Result: promptRes})
		_ = serverTransport.Send(ctx, b)
	}()

	m := &antigravityModel{
		name:          "antigravity/default",
		cfg:           config.AntigravityConfig{Model: "default"},
		client:        client,
		sessions:      make(map[string]string),
		systemPrompts: make(map[string]string),
	}

	req := &model.LLMRequest{
		Contents: []*genai.Content{
			genai.NewContentFromText("Hello after reset", genai.RoleUser),
		},
	}

	var responses []*model.LLMResponse
	for resp, err := range m.GenerateContent(ctx, req, false) {
		require.NoError(t, err)
		responses = append(responses, resp)
	}

	require.Len(t, responses, 1)
	require.NotNil(t, responses[0].Content)
	assert.Equal(t, "Recovered from stale session", responses[0].Content.Parts[0].Text)
	require.NotNil(t, responses[0].UsageMetadata)
	assert.Equal(t, int32(15), responses[0].UsageMetadata.ThoughtsTokenCount)
	assert.Equal(t, int32(50), responses[0].UsageMetadata.CachedContentTokenCount)
}

func TestAntigravityGenerateContentToolResults(t *testing.T) {
	clientTransport, serverTransport := acp.NewPipePair()
	defer func() { _ = serverTransport.Close() }()

	client := acp.NewClient(clientTransport)
	defer func() { _ = client.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	go func() {
		// session/new
		msg, _ := serverTransport.Receive(ctx)
		var req acp.Request
		_ = json.Unmarshal(msg, &req)
		newRes, _ := json.Marshal(acp.SessionNewResult{SessionID: "tool-res-session"})
		b, _ := json.Marshal(acp.Response{JSONRPC: "2.0", ID: req.ID, Result: newRes})
		_ = serverTransport.Send(ctx, b)

		// session/prompt
		msg, _ = serverTransport.Receive(ctx)
		_ = json.Unmarshal(msg, &req)
		var promptParams acp.SessionPromptParams
		_ = json.Unmarshal(req.Params, &promptParams)
		assert.Contains(t, promptParams.Prompt[0].Text, `Tool my_tool result: {"result":"tool output"}`)

		promptRes, _ := json.Marshal(acp.SessionPromptResult{
			Message: acp.PromptMessage{
				Role:    "assistant",
				Content: "Processed tool result",
			},
			StopReason: "end_turn",
		})
		b, _ = json.Marshal(acp.Response{JSONRPC: "2.0", ID: req.ID, Result: promptRes})
		_ = serverTransport.Send(ctx, b)
	}()

	m := &antigravityModel{
		name:          "antigravity/default",
		cfg:           config.AntigravityConfig{Model: "default"},
		client:        client,
		sessions:      make(map[string]string),
		systemPrompts: make(map[string]string),
	}

	req := &model.LLMRequest{
		Contents: []*genai.Content{
			{
				Role: genai.RoleUser,
				Parts: []*genai.Part{
					{
						FunctionResponse: &genai.FunctionResponse{
							Name: "my_tool",
							Response: map[string]any{
								"result": "tool output",
							},
						},
					},
				},
			},
		},
	}

	var responses []*model.LLMResponse
	for resp, err := range m.GenerateContent(ctx, req, false) {
		require.NoError(t, err)
		responses = append(responses, resp)
	}

	require.Len(t, responses, 1)
	assert.Equal(t, "Processed tool result", responses[0].Content.Parts[0].Text)
}

func TestConvertGenaiToACPNilElements(t *testing.T) {
	contents := []*genai.Content{
		nil,
		{
			Role: genai.RoleUser,
			Parts: []*genai.Part{
				nil,
				{Text: "Valid text"},
			},
		},
	}

	res := convertGenaiToACP(contents)
	require.Len(t, res, 1)
	assert.Equal(t, "Valid text", res[0].Content)
}

func TestAntigravityGenerateContentFailurePaths(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. getClient fails
	mBadClient := &antigravityModel{
		cfg: config.AntigravityConfig{Transport: "socket", SocketPath: ""},
	}
	for _, err := range mBadClient.GenerateContent(ctx, &model.LLMRequest{}, false) {
		assert.Error(t, err)
	}

	// 2. getOrCreateSession fails
	c1, s1 := acp.NewPipePair()
	defer func() { _ = s1.Close() }()
	cl1 := acp.NewClient(c1)
	defer func() { _ = cl1.Close() }()

	go func() {
		msg, _ := s1.Receive(ctx)
		var req acp.Request
		_ = json.Unmarshal(msg, &req)
		b, _ := json.Marshal(acp.Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &acp.RPCError{Code: acp.CodeInternalError, Message: "session create failed"},
		})
		_ = s1.Send(ctx, b)
	}()

	mBadSess := &antigravityModel{
		client:        cl1,
		sessions:      make(map[string]string),
		systemPrompts: make(map[string]string),
	}
	for _, err := range mBadSess.GenerateContent(ctx, &model.LLMRequest{}, false) {
		assert.ErrorContains(t, err, "session create failed")
	}

	// 3. Prompt returns error (non-session-not-found)
	c2, s2 := acp.NewPipePair()
	defer func() { _ = s2.Close() }()
	cl2 := acp.NewClient(c2)
	defer func() { _ = cl2.Close() }()

	go func() {
		// session/new
		msg, _ := s2.Receive(ctx)
		var req acp.Request
		_ = json.Unmarshal(msg, &req)
		b, _ := json.Marshal(acp.Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  json.RawMessage(`{"sessionId":"sess-err"}`),
		})
		_ = s2.Send(ctx, b)

		// session/prompt -> error
		msg, _ = s2.Receive(ctx)
		_ = json.Unmarshal(msg, &req)
		b, _ = json.Marshal(acp.Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &acp.RPCError{Code: acp.CodeInternalError, Message: "unhandled model failure"},
		})
		_ = s2.Send(ctx, b)
	}()

	mBadPrompt := &antigravityModel{
		client:        cl2,
		sessions:      make(map[string]string),
		systemPrompts: make(map[string]string),
	}
	for _, err := range mBadPrompt.GenerateContent(ctx, &model.LLMRequest{}, false) {
		assert.ErrorContains(t, err, "unhandled model failure")
	}
}

func TestAntigravityGenerateContentWithoutMCPServer(t *testing.T) {
	c, s := acp.NewPipePair()
	defer func() { _ = s.Close() }()
	cl := acp.NewClient(c)
	defer func() { _ = cl.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	go func() {
		// session/new
		msg, _ := s.Receive(ctx)
		var req acp.Request
		_ = json.Unmarshal(msg, &req)
		b, _ := json.Marshal(acp.Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  json.RawMessage(`{"sessionId":"no-mcp-sess"}`),
		})
		_ = s.Send(ctx, b)

		// session/prompt
		msg, _ = s.Receive(ctx)
		_ = json.Unmarshal(msg, &req)

		// Stream tool call event
		tcArgs, _ := json.Marshal(map[string]any{"filepath": "main.go"})
		_ = s.Send(ctx, []byte(fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"no-mcp-sess","update":{"sessionUpdate":"tool_call","toolCallId":"call-99","name":"read_file","args":%s}}}`+"\n", string(tcArgs))))

		// Finish prompt
		b, _ = json.Marshal(acp.Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  json.RawMessage(`{"stopReason":"tool_use"}`),
		})
		_ = s.Send(ctx, b)
	}()

	m := &antigravityModel{
		name:          "antigravity/default",
		cfg:           config.AntigravityConfig{Model: "default"},
		client:        cl,
		mcpServer:     nil, // explicitly nil!
		sessions:      make(map[string]string),
		systemPrompts: make(map[string]string),
	}

	req := &model.LLMRequest{
		Contents: []*genai.Content{
			{
				Role: genai.RoleUser,
				Parts: []*genai.Part{
					{
						FunctionResponse: &genai.FunctionResponse{
							Name:     "tool1",
							Response: map[string]any{"k1": "v1"},
						},
					},
					{
						FunctionResponse: &genai.FunctionResponse{
							Name:     "tool2",
							Response: map[string]any{"k2": "v2"},
						},
					},
				},
			},
		},
		Config: &genai.GenerateContentConfig{
			Tools: []*genai.Tool{
				nil, // nil tool
				{
					FunctionDeclarations: []*genai.FunctionDeclaration{
						nil, // nil fd
					},
				},
			},
		},
	}

	var responses []*model.LLMResponse
	for resp, err := range m.GenerateContent(ctx, req, false) {
		require.NoError(t, err)
		responses = append(responses, resp)
	}

	require.Len(t, responses, 1)
	require.NotNil(t, responses[0].Content)
	var fc *genai.FunctionCall
	for _, p := range responses[0].Content.Parts {
		if p.FunctionCall != nil {
			fc = p.FunctionCall
			break
		}
	}
	require.NotNil(t, fc)
	assert.Equal(t, "read_file", fc.Name)
	assert.Equal(t, "main.go", fc.Args["filepath"])
}

func TestAntigravityStreamingEarlyBreakAndClaudeProvider(t *testing.T) {
	c, s := acp.NewPipePair()
	defer func() { _ = s.Close() }()
	cl := acp.NewClient(c)
	defer func() { _ = cl.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	go func() {
		// session/new
		msg, _ := s.Receive(ctx)
		var req acp.Request
		_ = json.Unmarshal(msg, &req)
		b, _ := json.Marshal(acp.Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  json.RawMessage(`{"sessionId":"claude-sess"}`),
		})
		_ = s.Send(ctx, b)

		// session/set_model
		msg, _ = s.Receive(ctx)
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/set_model", req.Method)
		b, _ = json.Marshal(acp.Response{JSONRPC: "2.0", ID: req.ID, Result: json.RawMessage(`{}`)})
		_ = s.Send(ctx, b)

		// session/prompt
		msg, _ = s.Receive(ctx)
		_ = json.Unmarshal(msg, &req)

		// Two streamed chunks
		_ = s.Send(ctx, []byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"claude-sess","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"chunk-1"}}}}`+"\n"))
		_ = s.Send(ctx, []byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"claude-sess","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"chunk-2"}}}}`+"\n"))

		b, _ = json.Marshal(acp.Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  json.RawMessage(`{"stopReason":"end_turn"}`),
		})
		_ = s.Send(ctx, b)
	}()

	m := &antigravityModel{
		name:          "claude-acp/claude-sonnet-4-6",
		provider:      "claude-acp",
		skipIDEMCP:    true,
		client:        cl,
		sessions:      make(map[string]string),
		systemPrompts: make(map[string]string),
	}

	req := &model.LLMRequest{
		Contents: []*genai.Content{
			genai.NewContentFromText("hi", genai.RoleUser),
		},
	}

	count := 0
	for resp, err := range m.GenerateContent(ctx, req, true) {
		require.NoError(t, err)
		require.NotNil(t, resp)
		count++
		break // early termination after first partial
	}
	assert.Equal(t, 1, count)
}

func TestAntigravityGetClientSocketHandshakeAndFailure(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "agysock")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Successful handshake over unix socket
	sockOK := dir + "/ok.sock"
	lOK, err := net.Listen("unix", sockOK)
	require.NoError(t, err)
	defer func() { _ = lOK.Close() }()

	go func() {
		conn, aErr := lOK.Accept()
		if aErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		rd := bufio.NewReader(conn)
		for {
			line, rErr := rd.ReadBytes('\n')
			if rErr != nil {
				return
			}
			var req acp.Request
			_ = json.Unmarshal(line, &req)
			if req.ID.Num == 0 && !req.ID.IsStr {
				continue
			}
			resp, _ := json.Marshal(acp.Response{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result:  json.RawMessage(`{"protocolVersion":1,"agentInfo":{"name":"agy","version":"1.0"}}`),
			})
			_, _ = conn.Write(append(resp, '\n'))
		}
	}()

	mOK := &antigravityModel{
		name:     "antigravity/default",
		provider: "antigravity",
		cfg:      config.AntigravityConfig{Transport: "socket", SocketPath: sockOK},
		toolHandler: func(ctx context.Context, call acp.ToolCall) (acp.ToolResult, error) {
			return acp.ToolResult{CallID: call.ID}, nil
		},
	}
	cl, err := mOK.getClient(ctx)
	require.NoError(t, err)
	require.NotNil(t, cl)
	// Cached on second call
	cl2, err := mOK.getClient(ctx)
	require.NoError(t, err)
	assert.Same(t, cl, cl2)
	require.NoError(t, mOK.Close())

	// 2. Handshake failure over unix socket
	sockFail := dir + "/fail.sock"
	lFail, err := net.Listen("unix", sockFail)
	require.NoError(t, err)
	defer func() { _ = lFail.Close() }()

	go func() {
		conn, aErr := lFail.Accept()
		if aErr != nil {
			return
		}
		_ = conn.Close()
	}()

	mFail := &antigravityModel{
		name:       "antigravity/default",
		provider:   "antigravity",
		cfg:        config.AntigravityConfig{Transport: "socket", SocketPath: sockFail},
		procCancel: func() {},
	}
	_, err = mFail.getClient(ctx)
	require.Error(t, err)
	assert.ErrorContains(t, err, "handshake failed")
}
