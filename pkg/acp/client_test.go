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
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClientInitializeAndPrompt(t *testing.T) {
	clientTransport, serverTransport := NewPipePair()
	t.Cleanup(func() { _ = serverTransport.Close() })

	client := NewClient(clientTransport)
	defer func() { _ = client.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)

	// Mock ACP Server
	go func() {
		defer wg.Done()

		// Handle initialize
		msg, err := serverTransport.Receive(ctx)
		if err != nil {
			return
		}
		var req Request
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "initialize", req.Method)

		initRes, _ := json.Marshal(InitializeResult{
			ProtocolVersion: ProtocolVersion,
			AgentInfo: AgentInfo{
				Name:    "antigravity",
				Version: "2.0",
				Vendor:  "google",
			},
			Capabilities: Capabilities{Streaming: true, Tools: true},
		})
		resp := Response{JSONRPC: "2.0", ID: req.ID, Result: initRes}
		b, _ := json.Marshal(resp)
		_ = serverTransport.Send(ctx, b)

		// Handle initialized notification
		_, _ = serverTransport.Receive(ctx)

		// Handle session/create
		msg, err = serverTransport.Receive(ctx)
		if err != nil {
			return
		}
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/create", req.Method)

		createRes, _ := json.Marshal(SessionCreateResult{
			SessionID: "test-sess",
			Status:    "ready",
		})
		resp = Response{JSONRPC: "2.0", ID: req.ID, Result: createRes}
		b, _ = json.Marshal(resp)
		_ = serverTransport.Send(ctx, b)

		// Handle session/prompt
		msg, err = serverTransport.Receive(ctx)
		if err != nil {
			return
		}
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/prompt", req.Method)

		// Send streaming event
		ev := Notification{
			JSONRPC: "2.0",
			Method:  "session/event",
		}
		evPayload, _ := json.Marshal(SessionEvent{
			SessionID: "test-sess",
			Type:      EventTextDelta,
			Text:      "Hello world",
		})
		ev.Params = evPayload
		b, _ = json.Marshal(ev)
		_ = serverTransport.Send(ctx, b)

		// Send prompt completion response
		promptRes, _ := json.Marshal(SessionPromptResult{
			Message: PromptMessage{
				Role:    "assistant",
				Content: "Hello world",
			},
			Usage: &Usage{
				InputTokens:  100,
				OutputTokens: 20,
			},
		})
		resp = Response{JSONRPC: "2.0", ID: req.ID, Result: promptRes}
		b, _ = json.Marshal(resp)
		_ = serverTransport.Send(ctx, b)
	}()

	initRes, err := client.Initialize(ctx, ClientInfo{Name: "blitz", Version: "1.3.5"})
	require.NoError(t, err)
	assert.Equal(t, "antigravity", initRes.AgentInfo.Name)

	sessRes, err := client.CreateSession(ctx, SessionCreateParams{SessionID: "test-sess"})
	require.NoError(t, err)
	assert.Equal(t, "test-sess", sessRes.SessionID)

	var streamTexts []string
	promptRes, err := client.Prompt(ctx, SessionPromptParams{
		SessionID: "test-sess",
		Prompt:    TextContent("hi"),
		Stream:    true,
	}, func(e SessionEvent) {
		if e.Type == EventTextDelta {
			streamTexts = append(streamTexts, e.Text)
		}
	})
	require.NoError(t, err)
	assert.Equal(t, "Hello world", promptRes.Message.Content)
	assert.Equal(t, int64(100), promptRes.Usage.InputTokens)
	assert.Contains(t, streamTexts, "Hello world")

	wg.Wait()
}

func TestClientToolCallDelegation(t *testing.T) {
	clientTransport, serverTransport := NewPipePair()
	t.Cleanup(func() { _ = serverTransport.Close() })

	client := NewClient(clientTransport)
	defer func() { _ = client.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client.SetToolHandler(func(_ context.Context, call ToolCall) (ToolResult, error) {
		assert.Equal(t, "read_file", call.Name)
		return ToolResult{
			CallID:  call.ID,
			Name:    call.Name,
			Content: "file contents",
		}, nil
	})

	var wg sync.WaitGroup
	wg.Add(1)

	go func() {
		defer wg.Done()

		// Server issues tool/call to client
		toolReq := Request{
			JSONRPC: "2.0",
			ID:      ID{Num: 99},
			Method:  "tool/call",
		}
		args, _ := json.Marshal(map[string]string{"path": "test.txt"})
		callPayload, _ := json.Marshal(ToolCall{
			ID:        "call-1",
			Name:      "read_file",
			Arguments: args,
		})
		toolReq.Params = callPayload
		b, _ := json.Marshal(toolReq)
		_ = serverTransport.Send(ctx, b)

		// Wait for response from client
		respRaw, err := serverTransport.Receive(ctx)
		if err != nil {
			return
		}
		var resp Response
		_ = json.Unmarshal(respRaw, &resp)
		assert.Equal(t, int64(99), resp.ID.Num)

		var tr ToolResult
		_ = json.Unmarshal(resp.Result, &tr)
		assert.Equal(t, "file contents", tr.Content)
	}()

	wg.Wait()
}

func TestClientSessionUpdateNotifications(t *testing.T) {
	clientTransport, serverTransport := NewPipePair()
	t.Cleanup(func() { _ = serverTransport.Close() })

	client := NewClient(clientTransport)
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
		var req Request
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/new", req.Method)

		newRes, _ := json.Marshal(SessionNewResult{
			SessionID: "sess-update-test",
		})
		resp := Response{JSONRPC: "2.0", ID: req.ID, Result: newRes}
		b, _ := json.Marshal(resp)
		_ = serverTransport.Send(ctx, b)

		// Expect session/prompt
		msg, err = serverTransport.Receive(ctx)
		require.NoError(t, err)
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/prompt", req.Method)

		// Send session/update notifications as emitted by agy acp
		sendUpdate := func(updateMap map[string]any) {
			payload, _ := json.Marshal(map[string]any{
				"sessionId": "sess-update-test",
				"update":    updateMap,
			})
			notif := Notification{
				JSONRPC: "2.0",
				Method:  "session/update",
				Params:  payload,
			}
			nb, _ := json.Marshal(notif)
			_ = serverTransport.Send(ctx, nb)
		}

		sendUpdate(map[string]any{
			"sessionUpdate": "agent_thought_chunk",
			"content":       map[string]string{"type": "text", "text": "pondering..."},
		})
		sendUpdate(map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]string{"type": "text", "text": "answer text"},
		})
		sendUpdate(map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    "c-1",
			"name":          "test_tool",
			"args":          map[string]string{"key": "val"},
		})
		sendUpdate(map[string]any{
			"sessionUpdate": "usage_update",
			"used":          1234,
		})

		// Send final prompt completion
		promptRes, _ := json.Marshal(SessionPromptResult{
			StopReason: "end_turn",
			Usage: &Usage{
				InputTokens:   1234,
				OutputTokens:  56,
				ThoughtTokens: 12,
			},
		})
		resp = Response{JSONRPC: "2.0", ID: req.ID, Result: promptRes}
		b, _ = json.Marshal(resp)
		_ = serverTransport.Send(ctx, b)
	}()

	newRes, err := client.NewSession(ctx, SessionNewParams{
		Cwd:                 "/test",
		DisableBuiltInTools: true,
	})
	require.NoError(t, err)
	assert.Equal(t, "sess-update-test", newRes.SessionID)

	var thoughts []string
	var texts []string
	var tools []*ToolCall
	var usages []int64

	promptRes, err := client.Prompt(ctx, SessionPromptParams{
		SessionID: newRes.SessionID,
		Prompt:    TextContent("test prompt"),
		Stream:    true,
	}, func(e SessionEvent) {
		switch e.Type {
		case EventThoughtDelta:
			thoughts = append(thoughts, e.Thought)
		case EventTextDelta:
			texts = append(texts, e.Text)
		case EventToolCall:
			tools = append(tools, e.ToolCall)
		case EventUsage:
			if e.Usage != nil {
				usages = append(usages, e.Usage.InputTokens)
			}
		}
	})

	require.NoError(t, err)
	assert.Equal(t, "end_turn", promptRes.StopReason)
	assert.Equal(t, int64(1234), promptRes.Usage.InputTokens)
	assert.Contains(t, thoughts, "pondering...")
	assert.Contains(t, texts, "answer text")
	require.Len(t, tools, 1)
	assert.Equal(t, "test_tool", tools[0].Name)
	assert.Contains(t, usages, int64(1234))

	wg.Wait()
}

func TestClientSessionFallbacks(t *testing.T) {
	clientTransport, serverTransport := NewPipePair()
	t.Cleanup(func() { _ = serverTransport.Close() })

	client := NewClient(clientTransport)
	defer func() { _ = client.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)

	go func() {
		defer wg.Done()

		// 1. NewSession sends session/new -> respond with CodeMethodNotFound
		msg, err := serverTransport.Receive(ctx)
		require.NoError(t, err)
		var req Request
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/new", req.Method)

		errResp := Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: CodeMethodNotFound, Message: "Method not found"},
		}
		b, _ := json.Marshal(errResp)
		_ = serverTransport.Send(ctx, b)

		// 2. Client falls back to session/create -> respond with success
		msg, err = serverTransport.Receive(ctx)
		require.NoError(t, err)
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/create", req.Method)

		createRes, _ := json.Marshal(SessionCreateResult{SessionID: "fallback-sess-1", Status: "ok"})
		b, _ = json.Marshal(Response{JSONRPC: "2.0", ID: req.ID, Result: createRes})
		_ = serverTransport.Send(ctx, b)

		// 3. CreateSession sends session/create -> respond with CodeMethodNotFound
		msg, err = serverTransport.Receive(ctx)
		require.NoError(t, err)
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/create", req.Method)

		errResp = Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: CodeMethodNotFound, Message: "Method not found"},
		}
		b, _ = json.Marshal(errResp)
		_ = serverTransport.Send(ctx, b)

		// 4. Client falls back to session/new -> respond with success
		msg, err = serverTransport.Receive(ctx)
		require.NoError(t, err)
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/new", req.Method)

		newRes, _ := json.Marshal(SessionNewResult{SessionID: "fallback-sess-2", Status: "ok"})
		b, _ = json.Marshal(Response{JSONRPC: "2.0", ID: req.ID, Result: newRes})
		_ = serverTransport.Send(ctx, b)
	}()

	res1, err := client.NewSession(ctx, SessionNewParams{SessionID: "s1"})
	require.NoError(t, err)
	assert.Equal(t, "fallback-sess-1", res1.SessionID)

	res2, err := client.CreateSession(ctx, SessionCreateParams{SessionID: "s2"})
	require.NoError(t, err)
	assert.Equal(t, "fallback-sess-2", res2.SessionID)

	wg.Wait()
}

func TestClientSetModelAndCancel(t *testing.T) {
	clientTransport, serverTransport := NewPipePair()
	t.Cleanup(func() { _ = serverTransport.Close() })

	client := NewClient(clientTransport)
	defer func() { _ = client.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)

	go func() {
		defer wg.Done()

		// 1. SetModel
		msg, err := serverTransport.Receive(ctx)
		require.NoError(t, err)
		var req Request
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/set_model", req.Method)
		b, _ := json.Marshal(Response{JSONRPC: "2.0", ID: req.ID, Result: json.RawMessage(`{}`)})
		_ = serverTransport.Send(ctx, b)

		// 2. Cancel
		msg, err = serverTransport.Receive(ctx)
		require.NoError(t, err)
		_ = json.Unmarshal(msg, &req)
		assert.Equal(t, "session/cancel", req.Method)
		b, _ = json.Marshal(Response{JSONRPC: "2.0", ID: req.ID, Result: json.RawMessage(`{}`)})
		_ = serverTransport.Send(ctx, b)
	}()

	require.NoError(t, client.SetModel(ctx, "sess-x", "model-y"))
	require.NoError(t, client.Cancel(ctx, "sess-x"))

	wg.Wait()
}

func TestClientServerErrors(t *testing.T) {
	clientTransport, serverTransport := NewPipePair()
	t.Cleanup(func() { _ = serverTransport.Close() })

	client := NewClient(clientTransport)
	defer func() { _ = client.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)

	go func() {
		defer wg.Done()

		// 1. Tool call without handler -> client should send error response
		req := Request{
			JSONRPC: "2.0",
			ID:      ID{Num: 101},
			Method:  "tool/call",
			Params:  json.RawMessage(`{"id":"call-1","name":"foo"}`),
		}
		b, _ := json.Marshal(req)
		_ = serverTransport.Send(ctx, b)

		respMsg, err := serverTransport.Receive(ctx)
		require.NoError(t, err)
		var resp Response
		_ = json.Unmarshal(respMsg, &resp)
		assert.Equal(t, int64(101), resp.ID.Num)
		require.NotNil(t, resp.Error)
		assert.Equal(t, CodeMethodNotFound, resp.Error.Code)

		// 2. Unsupported method -> client should send method not supported error
		req2 := Request{
			JSONRPC: "2.0",
			ID:      ID{Num: 102},
			Method:  "some/unknown/method",
		}
		b, _ = json.Marshal(req2)
		_ = serverTransport.Send(ctx, b)

		respMsg, err = serverTransport.Receive(ctx)
		require.NoError(t, err)
		_ = json.Unmarshal(respMsg, &resp)
		assert.Equal(t, int64(102), resp.ID.Num)
		require.NotNil(t, resp.Error)
		assert.Equal(t, CodeMethodNotFound, resp.Error.Code)
	}()

	wg.Wait()
}

func TestClientCallContextTimeoutAndErrors(t *testing.T) {
	clientTransport, serverTransport := NewPipePair()
	t.Cleanup(func() { _ = serverTransport.Close() })

	client := NewClient(clientTransport)
	defer func() { _ = client.Close() }()

	// 1. Pre-canceled context returns error immediately
	cancCtx, cancel := context.WithCancel(context.Background())
	cancel()
	err := client.Call(cancCtx, "test", nil, nil)
	assert.ErrorIs(t, err, context.Canceled)

	// 2. Notify
	ctx, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()

	var wg sync.WaitGroup
	wg.Add(1)

	go func() {
		defer wg.Done()
		msg, rErr := serverTransport.Receive(ctx)
		require.NoError(t, rErr)
		assert.Contains(t, string(msg), "custom/notify")

		// Expect Call that returns error
		msg, rErr = serverTransport.Receive(ctx)
		require.NoError(t, rErr)
		var req Request
		_ = json.Unmarshal(msg, &req)

		errResp := Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: -32000, Message: "custom server error"},
		}
		b, _ := json.Marshal(errResp)
		_ = serverTransport.Send(ctx, b)
	}()

	require.NoError(t, client.Notify(ctx, "custom/notify", map[string]string{"foo": "bar"}))

	err = client.Call(ctx, "custom/call", nil, nil)
	assert.ErrorContains(t, err, "custom server error")

	wg.Wait()
}

func TestClientClosedAndInvalidParams(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	p1, _ := NewPipePair()
	client := NewClient(p1)
	_ = client.Close()

	assert.ErrorContains(t, client.Call(ctx, "test", nil, nil), "closed")
	assert.Error(t, client.Call(ctx, "test", make(chan int), nil))
	assert.Error(t, client.Notify(ctx, "test", make(chan int)))

	cancCtx, cancelCanc := context.WithCancel(context.Background())
	cancelCanc()
	assert.ErrorIs(t, client.Notify(cancCtx, "test", nil), context.Canceled)
}

func TestClientInitializeAndFallbackErrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	clientTransport, serverTransport := NewPipePair()
	defer func() { _ = serverTransport.Close() }()

	client := NewClient(clientTransport)
	defer func() { _ = client.Close() }()

	go func() {
		// Initialize failure
		msg, _ := serverTransport.Receive(ctx)
		var req Request
		_ = json.Unmarshal(msg, &req)
		b, _ := json.Marshal(Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: CodeInternalError, Message: "init failed"},
		})
		_ = serverTransport.Send(ctx, b)

		// NewSession -> MethodNotFound -> CreateSession -> error
		msg, _ = serverTransport.Receive(ctx)
		_ = json.Unmarshal(msg, &req)
		b, _ = json.Marshal(Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: CodeMethodNotFound, Message: "method not found"},
		})
		_ = serverTransport.Send(ctx, b)

		msg, _ = serverTransport.Receive(ctx)
		_ = json.Unmarshal(msg, &req)
		b, _ = json.Marshal(Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: CodeInternalError, Message: "create failed"},
		})
		_ = serverTransport.Send(ctx, b)

		// CreateSession -> MethodNotFound -> NewSession -> error
		msg, _ = serverTransport.Receive(ctx)
		_ = json.Unmarshal(msg, &req)
		b, _ = json.Marshal(Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: CodeMethodNotFound, Message: "method not found"},
		})
		_ = serverTransport.Send(ctx, b)

		msg, _ = serverTransport.Receive(ctx)
		_ = json.Unmarshal(msg, &req)
		b, _ = json.Marshal(Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: CodeInternalError, Message: "new failed"},
		})
		_ = serverTransport.Send(ctx, b)

		// Unmarshal result error
		msg, _ = serverTransport.Receive(ctx)
		_ = json.Unmarshal(msg, &req)
		b, _ = json.Marshal(Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  json.RawMessage(`"not-an-int"`),
		})
		_ = serverTransport.Send(ctx, b)
	}()

	_, err := client.Initialize(ctx, ClientInfo{Name: "test"})
	assert.ErrorContains(t, err, "init failed")

	_, err = client.NewSession(ctx, SessionNewParams{SessionID: "s1"})
	assert.ErrorContains(t, err, "create failed")

	_, err = client.CreateSession(ctx, SessionCreateParams{SessionID: "s2"})
	assert.ErrorContains(t, err, "new failed")

	var intRes int
	err = client.Call(ctx, "give/int", nil, &intRes)
	assert.ErrorContains(t, err, "unmarshal acp result")
}

func TestClientToolCallErrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	clientTransport, serverTransport := NewPipePair()
	defer func() { _ = serverTransport.Close() }()

	client := NewClient(clientTransport)
	defer func() { _ = client.Close() }()

	client.SetToolHandler(func(_ context.Context, call ToolCall) (ToolResult, error) {
		if call.Name == "failing_tool" {
			return ToolResult{}, assert.AnError
		}
		return ToolResult{CallID: call.ID, Name: call.Name}, nil
	})

	// Send malformed JSON line (ignored by client)
	require.NoError(t, serverTransport.Send(ctx, []byte("{invalid-json\n")))

	// Tool call with invalid params
	b, _ := json.Marshal(Request{
		JSONRPC: "2.0",
		ID:      ID{Num: 501},
		Method:  "tool/call",
		Params:  json.RawMessage(`"not an object"`),
	})
	require.NoError(t, serverTransport.Send(ctx, b))

	respMsg, err := serverTransport.Receive(ctx)
	require.NoError(t, err)
	var resp Response
	require.NoError(t, json.Unmarshal(respMsg, &resp))
	assert.Equal(t, int64(501), resp.ID.Num)
	require.NotNil(t, resp.Error)
	assert.Equal(t, CodeInvalidParams, resp.Error.Code)

	// Tool call where handler fails
	b, _ = json.Marshal(Request{
		JSONRPC: "2.0",
		ID:      ID{Num: 502},
		Method:  "tool/call",
		Params:  json.RawMessage(`{"id":"err-call","name":"failing_tool"}`),
	})
	require.NoError(t, serverTransport.Send(ctx, b))

	respMsg, err = serverTransport.Receive(ctx)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(respMsg, &resp))
	assert.Equal(t, int64(502), resp.ID.Num)
	require.NotNil(t, resp.Error)
	assert.Equal(t, CodeInternalError, resp.Error.Code)
}

func TestClientPromptNotifications(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	clientTransport, serverTransport := NewPipePair()
	defer func() { _ = serverTransport.Close() }()

	client := NewClient(clientTransport)
	defer func() { _ = client.Close() }()

	var receivedEvents []SessionEvent
	var evMu sync.Mutex

	go func() {
		// Read prompt request
		pMsg, pErr := serverTransport.Receive(ctx)
		if pErr != nil {
			return
		}
		var pReq Request
		_ = json.Unmarshal(pMsg, &pReq)

		// Notifications: invalid JSON and unknown actions (all ignored)
		_ = serverTransport.Send(ctx, []byte(`{"jsonrpc":"2.0","method":"session/event","params":"bad"}`+"\n"))
		_ = serverTransport.Send(ctx, []byte(`{"jsonrpc":"2.0","method":"session/update","params":"bad"}`+"\n"))
		_ = serverTransport.Send(ctx, []byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"unknown","update":{"sessionUpdate":"default"}}}`+"\n"))
		_ = serverTransport.Send(ctx, []byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"notif-sess","update":{"sessionUpdate":"unknown_action"}}}`+"\n"))

		// Stream valid notifications
		_ = serverTransport.Send(ctx, []byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"notif-sess","update":{"sessionUpdate":"usage_update","used":10}}}`+"\n"))
		_ = serverTransport.Send(ctx, []byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"notif-sess","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"thinking"}}}}`+"\n"))
		_ = serverTransport.Send(ctx, []byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"notif-sess","update":{"sessionUpdate":"tool_call","toolCallId":"tc-1","name":"toolA","args":{"k":"v"}}}}`+"\n"))

		// Complete prompt
		b, _ := json.Marshal(Response{
			JSONRPC: "2.0",
			ID:      pReq.ID,
			Result:  json.RawMessage(`{"stopReason":"end_turn"}`),
		})
		_ = serverTransport.Send(ctx, b)
	}()

	res, err := client.Prompt(ctx, SessionPromptParams{SessionID: "notif-sess"}, func(ev SessionEvent) {
		evMu.Lock()
		receivedEvents = append(receivedEvents, ev)
		evMu.Unlock()
	})
	require.NoError(t, err)
	require.NotNil(t, res)

	evMu.Lock()
	types := make([]EventType, len(receivedEvents))
	for i, ev := range receivedEvents {
		types[i] = ev.Type
	}
	evMu.Unlock()

	assert.Contains(t, types, EventUsage)
	assert.Contains(t, types, EventThoughtDelta)
	assert.Contains(t, types, EventToolCall)
}

func TestClientSessionBothMethodsNotFoundNoRecursion(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	clientTransport, serverTransport := NewPipePair()
	defer func() { _ = serverTransport.Close() }()

	client := NewClient(clientTransport)
	assert.False(t, client.Closed())

	go func() {
		for {
			msg, err := serverTransport.Receive(ctx)
			if err != nil {
				return
			}
			var req Request
			_ = json.Unmarshal(msg, &req)
			b, _ := json.Marshal(Response{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &RPCError{Code: CodeMethodNotFound, Message: "Method not found"},
			})
			_ = serverTransport.Send(ctx, b)
		}
	}()

	_, err := client.NewSession(ctx, SessionNewParams{SessionID: "s1", Cwd: "/tmp", DisableBuiltInTools: true})
	require.Error(t, err)
	assert.ErrorContains(t, err, "Method not found")

	_, err = client.CreateSession(ctx, SessionCreateParams{SessionID: "s2", Cwd: "/tmp", DisableBuiltInTools: true})
	require.Error(t, err)
	assert.ErrorContains(t, err, "Method not found")

	require.NoError(t, client.Close())
	assert.True(t, client.Closed())
}
