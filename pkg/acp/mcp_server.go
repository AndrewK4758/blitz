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
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
)

// ToolDefinition describes a tool exposed to the agent host over MCP.
type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema"`
}

// IDEMCPServer serves tools over Model Context Protocol (MCP) to an external
// ACP agent host such as Google Antigravity via its --ide-mcp-port flag.
type IDEMCPServer struct {
	listener net.Listener
	mu       sync.RWMutex
	tools    []ToolDefinition
	handler  ToolHandler
	conns    map[net.Conn]struct{}
	closed   bool
	done     chan struct{}
}

// NewIDEMCPServer starts a TCP listener on localhost on an ephemeral port
// serving host tools over MCP to an ACP agent process.
func NewIDEMCPServer() (*IDEMCPServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen ide mcp port: %w", err)
	}

	s := &IDEMCPServer{
		listener: ln,
		conns:    make(map[net.Conn]struct{}),
		done:     make(chan struct{}),
	}
	go s.acceptLoop()
	return s, nil
}

// Port returns the TCP port the MCP server is listening on.
func (s *IDEMCPServer) Port() int {
	return s.listener.Addr().(*net.TCPAddr).Port
}

// SetTools updates the list of tools advertised to the MCP client.
func (s *IDEMCPServer) SetTools(tools []ToolDefinition) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tools = tools
}

// SetHandler configures the delegate for executing tools/call requests.
func (s *IDEMCPServer) SetHandler(h ToolHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handler = h
}

// Close closes the listener and terminates all active client connections.
func (s *IDEMCPServer) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.done)
	err := s.listener.Close()
	for conn := range s.conns {
		_ = conn.Close()
	}
	s.conns = make(map[net.Conn]struct{})
	s.mu.Unlock()
	return err
}

func (s *IDEMCPServer) acceptLoop() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			select {
			case <-s.done:
				return
			default:
				var netErr net.Error
				if errors.As(err, &netErr) && netErr.Timeout() {
					continue
				}
				return
			}
		}

		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = conn.Close()
			return
		}
		s.conns[conn] = struct{}{}
		s.mu.Unlock()

		go s.handleConn(conn)
	}
}

func (s *IDEMCPServer) handleConn(conn net.Conn) {
	defer func() {
		_ = conn.Close()
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
	}()

	scanner := bufio.NewScanner(conn)
	// Allow large tool inputs/outputs up to 10MB
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 10*1024*1024)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      any             `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			s.sendRawError(conn, nil, CodeParseError, "parse error")
			continue
		}

		// Notifications do not have an ID and do not expect a response
		if req.ID == nil {
			continue
		}

		switch req.Method {
		case "server/discover":
			// Method not supported; signals the client to fall back to standard initialize
			s.sendRawError(conn, req.ID, CodeMethodNotFound, "method not found")

		case "initialize":
			resp := map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities": map[string]any{
						"tools": map[string]any{},
					},
					"serverInfo": map[string]any{
						"name":    "blitz",
						"version": ClientVersion,
					},
				},
			}
			s.sendRawJSON(conn, resp)

		case "tools/list":
			s.mu.RLock()
			toolsList := s.tools
			if toolsList == nil {
				toolsList = []ToolDefinition{}
			}
			s.mu.RUnlock()

			resp := map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": toolsList,
				},
			}
			s.sendRawJSON(conn, resp)

		case "tools/call":
			var p struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				s.sendRawError(conn, req.ID, CodeInvalidParams, "invalid tool call params")
				continue
			}

			normName, normArgsRaw := NormalizeToolCall(p.Name, p.Arguments)

			s.mu.RLock()
			handler := s.handler
			s.mu.RUnlock()

			if handler == nil {
				resp := map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"content": []map[string]any{
							{
								"type": "text",
								"text": fmt.Sprintf("no tool handler configured for '%s'", normName),
							},
						},
						"isError": true,
					},
				}
				s.sendRawJSON(conn, resp)
				continue
			}

			callID := ""
			if req.ID != nil {
				callID = fmt.Sprintf("%v", req.ID)
			}

			call := ToolCall{
				ID:        callID,
				Name:      normName,
				Arguments: normArgsRaw,
			}

			res, err := handler(context.Background(), call)
			if err != nil {
				resp := map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"content": []map[string]any{
							{
								"type": "text",
								"text": "error: " + err.Error(),
							},
						},
						"isError": true,
					},
				}
				s.sendRawJSON(conn, resp)
				continue
			}

			textContent := res.Content
			if textContent == "" && res.Error != "" {
				textContent = "error: " + res.Error
			}

			resp := map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"content": []map[string]any{
						{
							"type": "text",
							"text": textContent,
						},
					},
					"isError": res.Error != "",
				},
			}
			s.sendRawJSON(conn, resp)

		default:
			s.sendRawError(conn, req.ID, CodeMethodNotFound, fmt.Sprintf("method %s not found", req.Method))
		}
	}
}

func (s *IDEMCPServer) sendRawJSON(conn net.Conn, val any) {
	b, err := json.Marshal(val)
	if err != nil {
		return
	}
	_, _ = conn.Write(append(b, '\n'))
}

func (s *IDEMCPServer) sendRawError(conn net.Conn, id any, code int, msg string) {
	resp := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    code,
			"message": msg,
		},
	}
	s.sendRawJSON(conn, resp)
}

// NormalizeToolCall normalizes tool names and argument casing from Antigravity/ACP
// hosts to match standard Blitz ADK tool signatures.
func NormalizeToolCall(name string, rawArgs json.RawMessage) (string, json.RawMessage) {
	cleanName := strings.TrimPrefix(name, "default_api:")
	switch cleanName {
	case "run_command":
		cleanName = "run_shell_command"
	case "search_web", "web_search":
		cleanName = "web_fetch"
	}

	if len(rawArgs) == 0 {
		return cleanName, rawArgs
	}

	var m map[string]any
	if err := json.Unmarshal(rawArgs, &m); err != nil {
		return cleanName, rawArgs
	}

	normMap := make(map[string]any, len(m))
	for k, v := range m {
		snakeKey := toSnakeCase(k)
		switch snakeKey {
		case "command_line":
			snakeKey = "command"
		case "wait_ms_before_async":
			continue // skip CLI internal timing flag
		}
		normMap[snakeKey] = v
	}

	normRaw, err := json.Marshal(normMap)
	if err != nil {
		return cleanName, rawArgs
	}
	return cleanName, normRaw
}

func toSnakeCase(s string) string {
	var sb strings.Builder
	for i, r := range s {
		if r >= 'A' && r <= 'Z' {
			if i > 0 && s[i-1] != '_' {
				sb.WriteByte('_')
			}
			sb.WriteRune(r + ('a' - 'A'))
		} else {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}
