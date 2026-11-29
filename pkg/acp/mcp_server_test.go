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
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeToolCall(t *testing.T) {
	tests := []struct {
		name         string
		inputName    string
		inputArgs    string
		wantName     string
		wantContains []string
	}{
		{
			name:         "run_command with CommandLine",
			inputName:    "default_api:run_command",
			inputArgs:    `{"CommandLine":"echo hi","WaitMsBeforeAsync":5000}`,
			wantName:     "run_shell_command",
			wantContains: []string{`"command":"echo hi"`},
		},
		{
			name:         "read_file with PascalCase",
			inputName:    "default_api:read_file",
			inputArgs:    `{"Path":"foo.go","StartLine":10,"EndLine":20}`,
			wantName:     "read_file",
			wantContains: []string{`"path":"foo.go"`, `"start_line":10`, `"end_line":20`},
		},
		{
			name:         "search_web alias",
			inputName:    "search_web",
			inputArgs:    `{"Query":"golang"}`,
			wantName:     "web_fetch",
			wantContains: []string{`"query":"golang"`},
		},
		{
			name:         "web_search alias",
			inputName:    "web_search",
			inputArgs:    `{"Query":"golang"}`,
			wantName:     "web_fetch",
			wantContains: []string{`"query":"golang"`},
		},
		{
			name:      "empty args",
			inputName: "foo",
			inputArgs: "",
			wantName:  "foo",
		},
		{
			name:      "invalid json args",
			inputName: "foo",
			inputArgs: "{invalid",
			wantName:  "foo",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotName, gotArgs := NormalizeToolCall(tt.inputName, json.RawMessage(tt.inputArgs))
			assert.Equal(t, tt.wantName, gotName)
			for _, sub := range tt.wantContains {
				assert.Contains(t, string(gotArgs), sub)
			}
		})
	}
}

func TestIDEMCPServer(t *testing.T) {
	srv, err := NewIDEMCPServer()
	require.NoError(t, err)
	defer srv.Close()

	srv.SetTools([]ToolDefinition{
		{
			Name:        "test_tool",
			Description: "A sample tool",
			InputSchema: map[string]any{"type": "object"},
		},
	})

	srv.SetHandler(func(ctx context.Context, call ToolCall) (ToolResult, error) {
		if call.Name == "error_tool" {
			return ToolResult{CallID: call.ID, Name: call.Name, Error: "tool execution failure"}, nil
		}
		return ToolResult{CallID: call.ID, Name: call.Name, Content: "execution success: " + string(call.Arguments)}, nil
	})

	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", srv.Port()))
	require.NoError(t, err)
	defer conn.Close()

	reader := bufio.NewReader(conn)
	sendRPC := func(req map[string]any) map[string]any {
		b, err := json.Marshal(req)
		require.NoError(t, err)
		_, err = conn.Write(append(b, '\n'))
		require.NoError(t, err)

		line, err := reader.ReadBytes('\n')
		require.NoError(t, err)

		var resp map[string]any
		require.NoError(t, json.Unmarshal(line, &resp))
		return resp
	}

	// 1. server/discover -> Method not found
	discResp := sendRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "server/discover",
	})
	assert.Equal(t, float64(1), discResp["id"])
	assert.NotNil(t, discResp["error"])

	// 2. initialize -> result with capabilities and protocolVersion
	initResp := sendRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": "2024-11-05"},
	})
	assert.Equal(t, float64(2), initResp["id"])
	resMap, ok := initResp["result"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "2024-11-05", resMap["protocolVersion"])

	// 3. tools/list -> lists configured tools
	listResp := sendRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/list",
	})
	assert.Equal(t, float64(3), listResp["id"])
	toolsRes, ok := listResp["result"].(map[string]any)
	require.True(t, ok)
	toolsList, ok := toolsRes["tools"].([]any)
	require.True(t, ok)
	require.Len(t, toolsList, 1)

	// 4. tools/call with alias and normalization
	callResp := sendRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "test_tool",
			"arguments": map[string]any{"Path": "sample.go"},
		},
	})
	assert.Equal(t, float64(4), callResp["id"])
	callRes, ok := callResp["result"].(map[string]any)
	require.True(t, ok)
	assert.False(t, callRes["isError"].(bool))
	contentSlice := callRes["content"].([]any)
	require.Len(t, contentSlice, 1)
	firstContent := contentSlice[0].(map[string]any)
	assert.Contains(t, firstContent["text"], "sample.go")

	// 5. tools/call with error response
	errCallResp := sendRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      5,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "error_tool",
		},
	})
	assert.Equal(t, float64(5), errCallResp["id"])
	errCallRes, ok := errCallResp["result"].(map[string]any)
	require.True(t, ok)
	assert.True(t, errCallRes["isError"].(bool))
	errContentSlice := errCallRes["content"].([]any)
	assert.Contains(t, errContentSlice[0].(map[string]any)["text"], "tool execution failure")

	// 6. tools/call with handler error
	srv.SetHandler(func(ctx context.Context, call ToolCall) (ToolResult, error) {
		return ToolResult{}, fmt.Errorf("fatal handler crash")
	})
	crashResp := sendRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      6,
		"method":  "tools/call",
		"params":  map[string]any{"name": "any"},
	})
	assert.Equal(t, float64(6), crashResp["id"])
	crashRes := crashResp["result"].(map[string]any)
	assert.True(t, crashRes["isError"].(bool))

	// 7. tools/call without handler
	srv.SetHandler(nil)
	noHandlerResp := sendRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      7,
		"method":  "tools/call",
		"params":  map[string]any{"name": "any"},
	})
	assert.Equal(t, float64(7), noHandlerResp["id"])
	noHandlerRes := noHandlerResp["result"].(map[string]any)
	assert.True(t, noHandlerRes["isError"].(bool))

	// 8. Unknown method
	unknownResp := sendRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      8,
		"method":  "unknown/method",
	})
	assert.Equal(t, float64(8), unknownResp["id"])
	assert.NotNil(t, unknownResp["error"])

	// 9. Parse error on invalid JSON
	_, err = conn.Write([]byte("not valid json\n"))
	require.NoError(t, err)
	errLine, err := reader.ReadBytes('\n')
	require.NoError(t, err)
	var parseErrResp map[string]any
	require.NoError(t, json.Unmarshal(errLine, &parseErrResp))
	assert.NotNil(t, parseErrResp["error"])

	// 10. Invalid params in tools/call
	invalidParamsResp := sendRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      10,
		"method":  "tools/call",
		"params":  "invalid-not-object",
	})
	assert.Equal(t, float64(10), invalidParamsResp["id"])
	assert.NotNil(t, invalidParamsResp["error"])

	// 11. Notification with no ID is ignored and empty line is skipped
	_, err = conn.Write([]byte("\n"))
	require.NoError(t, err)
	_, err = conn.Write([]byte(`{"jsonrpc":"2.0","method":"some/notification"}` + "\n"))
	require.NoError(t, err)

	// 12. tools/list when tools is nil
	srv.SetTools(nil)
	nilToolsResp := sendRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      12,
		"method":  "tools/list",
	})
	assert.Equal(t, float64(12), nilToolsResp["id"])
	require.Empty(t, nilToolsResp["result"].(map[string]any)["tools"])
}

func TestIDEMCPServerClose(t *testing.T) {
	srv, err := NewIDEMCPServer()
	require.NoError(t, err)

	port := srv.Port()
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
	require.NoError(t, err)

	err = srv.Close()
	require.NoError(t, err)
	assert.NoError(t, srv.Close()) // idempotent

	_ = conn.Close()
	_, err = net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 100*time.Millisecond)
	assert.Error(t, err)
}
