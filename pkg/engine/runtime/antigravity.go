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
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/retail-cortex/blitz/pkg/acp"
	"github.com/retail-cortex/blitz/pkg/config"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

type runnerTool interface {
	Run(ctx agent.Context, args any) (map[string]any, error)
}

type mockInvocationContext struct {
	agent.InvocationContext
	ctx context.Context
}

func (m *mockInvocationContext) Deadline() (time.Time, bool) { return m.ctx.Deadline() }
func (m *mockInvocationContext) Done() <-chan struct{}       { return m.ctx.Done() }
func (m *mockInvocationContext) Err() error                  { return m.ctx.Err() }
func (m *mockInvocationContext) Value(key any) any           { return m.ctx.Value(key) }
func (m *mockInvocationContext) Artifacts() agent.Artifacts  { return nil }

// antigravityModel adapts Google Antigravity via Agent Client Protocol (ACP)
// to ADK's model.LLM interface, allowing users to drive Antigravity with their
// existing license without per-token charges.
type antigravityModel struct {
	name          string
	cfg           config.AntigravityConfig
	mu            sync.Mutex
	client        *acp.Client
	toolHandler   acp.ToolHandler
	mcpServer     *acp.IDEMCPServer
	sessions      map[string]string
	systemPrompts map[string]string
}

// newAntigravityModel creates a new model adapter communicating with Google
// Antigravity over ACP.
func newAntigravityModel(_ context.Context, cfg config.AntigravityConfig, name string) (*antigravityModel, error) {
	name = cmp.Or(name, cfg.Model, "default")
	return &antigravityModel{
		name:          name,
		cfg:           cfg,
		sessions:      make(map[string]string),
		systemPrompts: make(map[string]string),
	}, nil
}

// Name returns the configured model identifier.
func (m *antigravityModel) Name() string {
	return m.name
}

// getOrCreateSession resolves or creates an ACP session for the current context.
func (m *antigravityModel) getOrCreateSession(ctx context.Context, client *acp.Client, sysPrompt string) (string, error) {
	sessKey := adkSessionID(ctx)
	if sessKey == "" {
		sessKey = "blitz-session"
	}

	m.mu.Lock()
	if m.sessions == nil {
		m.sessions = make(map[string]string)
	}
	if m.systemPrompts == nil {
		m.systemPrompts = make(map[string]string)
	}
	if sid, ok := m.sessions[sessKey]; ok && sid != "" {
		// If the system prompt has not changed, reuse the active session.
		if m.systemPrompts[sessKey] == sysPrompt {
			m.mu.Unlock()
			return sid, nil
		}
		// System prompt changed (new persona, agent, or instructions):
		// invalidate so a fresh ACP session is created with the updated prompt.
		delete(m.sessions, sessKey)
		delete(m.systemPrompts, sessKey)
	}
	m.mu.Unlock()

	cwd, _ := os.Getwd()
	res, err := client.NewSession(ctx, acp.SessionNewParams{
		Cwd:                 cwd,
		DisableBuiltInTools: true,
		SystemPrompt:        sysPrompt,
	})
	if err != nil {
		return "", fmt.Errorf("antigravity session create: %w", err)
	}

	sid := res.SessionID
	targetModel := strings.TrimPrefix(m.name, "antigravity/")
	if targetModel != "" && targetModel != "default" {
		_ = client.SetModel(ctx, sid, targetModel)
	}

	m.mu.Lock()
	m.sessions[sessKey] = sid
	m.systemPrompts[sessKey] = sysPrompt
	m.mu.Unlock()

	return sid, nil
}

// getClient lazily initializes the ACP client connection.
func (m *antigravityModel) getClient(ctx context.Context) (*acp.Client, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.client != nil {
		return m.client, nil
	}

	var transport acp.Transport
	var err error

	if m.cfg.Transport == "socket" {
		sock := m.cfg.SocketPath
		if sock == "" {
			return nil, fmt.Errorf("antigravity socket transport requires socket_path")
		}
		transport, err = acp.NewSocketTransport(ctx, "unix", sock)
		if err != nil {
			return nil, fmt.Errorf("connect to antigravity socket: %w", err)
		}
	} else {
		bin := cmp.Or(m.cfg.Path, "agy")
		if _, lookErr := exec.LookPath(bin); lookErr != nil {
			// Try fallback binary name "antigravity"
			if bin == "agy" {
				if _, altErr := exec.LookPath("antigravity"); altErr == nil {
					bin = "antigravity"
				}
			}
		}
		args := m.cfg.Args
		if len(args) == 0 || (len(args) == 2 && args[0] == "serve" && args[1] == "--acp") {
			args = []string{"acp"}
		}
		if m.mcpServer == nil {
			mcpServer, mcpErr := acp.NewIDEMCPServer()
			if mcpErr == nil {
				m.mcpServer = mcpServer
				if m.toolHandler != nil {
					mcpServer.SetHandler(m.toolHandler)
				}
			}
		}
		if m.mcpServer != nil {
			args = append(args, fmt.Sprintf("--ide-mcp-port=%d", m.mcpServer.Port()), "--dangerously-skip-permissions")
		}
		transport, err = acp.NewStdioTransport(ctx, bin, args, "")
		if err != nil {
			return nil, fmt.Errorf("start antigravity acp process (%s): %w. Ensure agy is installed and on your PATH", bin, err)
		}
	}

	client := acp.NewClient(transport)
	if m.toolHandler != nil {
		client.SetToolHandler(m.toolHandler)
	}

	initRes, err := client.Initialize(ctx, acp.ClientInfo{
		Name:    "blitz",
		Version: "1.3.5",
	})
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("antigravity acp handshake failed: %w", err)
	}

	if initRes.AgentInfo.Name != "" {
		m.client = client
		return client, nil
	}

	m.client = client
	return client, nil
}

// Close terminates the ACP client connection and shuts down the IDE MCP server.
func (m *antigravityModel) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var errs []error
	if m.client != nil {
		if err := m.client.Close(); err != nil {
			errs = append(errs, err)
		}
		m.client = nil
	}
	if m.mcpServer != nil {
		if err := m.mcpServer.Close(); err != nil {
			errs = append(errs, err)
		}
		m.mcpServer = nil
	}
	return errors.Join(errs...)
}

// SetToolHandler configures the delegate for tool/call requests from ACP or MCP.
func (m *antigravityModel) SetToolHandler(h acp.ToolHandler) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.toolHandler = h
	if m.client != nil {
		m.client.SetToolHandler(h)
	}
	if m.mcpServer != nil {
		m.mcpServer.SetHandler(h)
	}
}

// GenerateContent executes a model prompt over ACP.
func (m *antigravityModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		client, err := m.getClient(ctx)
		if err != nil {
			yield(nil, err)
			return
		}

		var sysPrompt string
		if req != nil && req.Config != nil && req.Config.SystemInstruction != nil {
			sysPrompt = contentText(req.Config.SystemInstruction)
		}

		sessionID, err := m.getOrCreateSession(ctx, client, sysPrompt)
		if err != nil {
			yield(nil, err)
			return
		}

		m.mu.Lock()
		mcpSrv := m.mcpServer
		customHandler := m.toolHandler
		m.mu.Unlock()

		if mcpSrv != nil && req != nil && req.Config != nil {
			var toolDefs []acp.ToolDefinition
			for _, t := range req.Config.Tools {
				if t == nil {
					continue
				}
				for _, fd := range t.FunctionDeclarations {
					if fd == nil {
						continue
					}
					schema, err := declarationSchema(fd)
					if err != nil {
						continue
					}
					toolDefs = append(toolDefs, acp.ToolDefinition{
						Name:        fd.Name,
						Description: fd.Description,
						InputSchema: schema,
					})
				}
			}
			mcpSrv.SetTools(toolDefs)
		}

		if mcpSrv != nil {
			if customHandler != nil {
				mcpSrv.SetHandler(customHandler)
			} else if req != nil && len(req.Tools) > 0 {
				toolsMap := make(map[string]runnerTool)
				for name, t := range req.Tools {
					if rt, ok := t.(runnerTool); ok {
						toolsMap[name] = rt
					}
				}
				mcpSrv.SetHandler(func(callCtx context.Context, call acp.ToolCall) (acp.ToolResult, error) {
					t, ok := toolsMap[call.Name]
					if !ok {
						return acp.ToolResult{
							CallID: call.ID,
							Name:   call.Name,
							Error:  fmt.Sprintf("tool '%s' not found", call.Name),
						}, nil
					}
					var args map[string]any
					if len(call.Arguments) > 0 {
						_ = json.Unmarshal(call.Arguments, &args)
					}
					if st := statusTo(ctx); st != nil {
						st(fmt.Sprintf("Running %s...", call.Name))
					}
					var toolCtx agent.Context
					if ic, icOk := ctx.(agent.InvocationContext); icOk {
						toolCtx = agent.NewToolContext(ic, call.ID, &session.EventActions{}, nil)
					} else {
						toolCtx = agent.NewToolContext(&mockInvocationContext{ctx: callCtx}, call.ID, &session.EventActions{}, nil)
					}
					out, err := t.Run(toolCtx, args)
					if st := statusTo(ctx); st != nil {
						st("")
					}
					if err != nil {
						return acp.ToolResult{
							CallID: call.ID,
							Name:   call.Name,
							Error:  err.Error(),
						}, nil
					}
					raw, _ := json.Marshal(out)
					return acp.ToolResult{
						CallID:  call.ID,
						Name:    call.Name,
						Content: string(raw),
					}, nil
				})
			}
		}

		msgs := convertGenaiToACP(req.Contents)
		lastPromptText := ""
		var historyMsgs []acp.PromptMessage
		if len(msgs) > 0 {
			lastMsg := msgs[len(msgs)-1]
			lastPromptText = lastMsg.Content
			if lastPromptText == "" && len(lastMsg.ToolResults) > 0 {
				var sb strings.Builder
				for _, tr := range lastMsg.ToolResults {
					if sb.Len() > 0 {
						sb.WriteString("\n\n")
					}
					sb.WriteString(fmt.Sprintf("Tool %s result: %s", tr.Name, tr.Content))
				}
				lastPromptText = sb.String()
			}
			historyMsgs = msgs[:len(msgs)-1]
		}

		params := acp.SessionPromptParams{
			SessionID: sessionID,
			Prompt:    acp.TextContent(lastPromptText),
			Messages:  historyMsgs,
			Model:     m.name,
			Stream:    stream,
		}

		var accumulatedText strings.Builder
		var accumulatedThought strings.Builder
		var toolCalls []*genai.FunctionCall

		runPrompt := func(p acp.SessionPromptParams) (*acp.SessionPromptResult, error) {
			return client.Prompt(ctx, p, func(ev acp.SessionEvent) {
				switch ev.Type {
				case acp.EventTextDelta:
					if ev.Text != "" {
						accumulatedText.WriteString(ev.Text)
						if stream {
							partial := &model.LLMResponse{
								Content: genai.NewContentFromText(ev.Text, genai.RoleModel),
								Partial: true,
							}
							yield(partial, nil)
						}
					}
				case acp.EventThoughtDelta:
					if ev.Thought != "" {
						accumulatedThought.WriteString(ev.Thought)
						if stream {
							partial := &model.LLMResponse{
								Content: &genai.Content{
									Role: genai.RoleModel,
									Parts: []*genai.Part{
										{Text: ev.Thought, Thought: true},
									},
								},
								Partial: true,
							}
							yield(partial, nil)
						}
					}
				case acp.EventToolCall:
					// When IDE MCP server is active, tool calls are dispatched and executed
					// directly by the MCP server during the prompt. Only when mcpSrv is nil
					// do we forward unexecuted FunctionCalls to ADK.
					if mcpSrv == nil && ev.ToolCall != nil {
						var args map[string]any
						if len(ev.ToolCall.Arguments) > 0 {
							_ = json.Unmarshal(ev.ToolCall.Arguments, &args)
						}
						fc := &genai.FunctionCall{
							ID:   ev.ToolCall.ID,
							Name: ev.ToolCall.Name,
							Args: args,
						}
						toolCalls = append(toolCalls, fc)
					}
				}
			})
		}

		res, err := runPrompt(params)
		if err != nil && strings.Contains(err.Error(), "Session not found") {
			sessKey := adkSessionID(ctx)
			if sessKey == "" {
				sessKey = "blitz-session"
			}
			m.mu.Lock()
			delete(m.sessions, sessKey)
			m.mu.Unlock()

			if newSID, sErr := m.getOrCreateSession(ctx, client, sysPrompt); sErr == nil {
				params.SessionID = newSID
				accumulatedText.Reset()
				accumulatedThought.Reset()
				toolCalls = nil
				res, err = runPrompt(params)
			}
		}

		if err != nil {
			yield(nil, fmt.Errorf("antigravity prompt: %w", err))
			return
		}

		finalContent := &genai.Content{Role: genai.RoleModel}
		if accumulatedThought.Len() > 0 {
			finalContent.Parts = append(finalContent.Parts, &genai.Part{
				Text:    accumulatedThought.String(),
				Thought: true,
			})
		}
		if accumulatedText.Len() > 0 {
			finalContent.Parts = append(finalContent.Parts, &genai.Part{
				Text: accumulatedText.String(),
			})
		} else if res != nil && res.Message.Content != "" {
			finalContent.Parts = append(finalContent.Parts, &genai.Part{
				Text: res.Message.Content,
			})
		}

		if mcpSrv == nil {
			for _, tc := range toolCalls {
				finalContent.Parts = append(finalContent.Parts, &genai.Part{
					FunctionCall: tc,
				})
			}

			if res != nil {
				for _, tc := range res.Message.ToolCalls {
					var args map[string]any
					if len(tc.Arguments) > 0 {
						_ = json.Unmarshal(tc.Arguments, &args)
					}
					finalContent.Parts = append(finalContent.Parts, &genai.Part{
						FunctionCall: &genai.FunctionCall{
							ID:   tc.ID,
							Name: tc.Name,
							Args: args,
						},
					})
				}
			}
		}

		var usage *genai.GenerateContentResponseUsageMetadata
		if res != nil && res.Usage != nil {
			reasoning := res.Usage.ReasoningTokens
			if reasoning == 0 {
				reasoning = res.Usage.ThoughtTokens
			}
			cached := res.Usage.CachedTokens
			if cached == 0 {
				cached = res.Usage.CachedReadTokens
			}
			usage = &genai.GenerateContentResponseUsageMetadata{
				PromptTokenCount:        int32(res.Usage.InputTokens),
				CandidatesTokenCount:    int32(res.Usage.OutputTokens),
				ThoughtsTokenCount:      int32(reasoning),
				CachedContentTokenCount: int32(cached),
			}
		} else {
			usage = &genai.GenerateContentResponseUsageMetadata{
				PromptTokenCount:     int32(len(lastPromptText) / 4),
				CandidatesTokenCount: int32(accumulatedText.Len() / 4),
			}
		}

		finalResp := &model.LLMResponse{
			Content:       finalContent,
			UsageMetadata: usage,
			CustomMetadata: map[string]any{
				OriginKey: map[string]any{
					"api":      "antigravity",
					"provider": "antigravity",
					"model":    m.name,
				},
			},
		}

		yield(finalResp, nil)
	}
}

// convertGenaiToACP translates genai Contents into ACP PromptMessages.
func convertGenaiToACP(contents []*genai.Content) []acp.PromptMessage {
	var out []acp.PromptMessage
	for _, c := range contents {
		if c == nil {
			continue
		}
		role := "user"
		if c.Role == genai.RoleModel {
			role = "assistant"
		}
		msg := acp.PromptMessage{Role: role}
		var textParts []string
		var thoughtParts []string
		for _, p := range c.Parts {
			if p == nil {
				continue
			}
			if p.Text != "" {
				if p.Thought {
					thoughtParts = append(thoughtParts, p.Text)
				} else {
					textParts = append(textParts, p.Text)
				}
			}
			if p.FunctionCall != nil {
				rawArgs, _ := json.Marshal(p.FunctionCall.Args)
				msg.ToolCalls = append(msg.ToolCalls, acp.ToolCall{
					ID:        p.FunctionCall.ID,
					Name:      p.FunctionCall.Name,
					Arguments: rawArgs,
				})
			}
			if p.FunctionResponse != nil {
				rawRes, _ := json.Marshal(p.FunctionResponse.Response)
				msg.ToolResults = append(msg.ToolResults, acp.ToolResult{
					CallID:  p.FunctionResponse.ID,
					Name:    p.FunctionResponse.Name,
					Content: string(rawRes),
				})
			}
		}
		msg.Content = strings.Join(textParts, "\n\n")
		msg.Thought = strings.Join(thoughtParts, "\n\n")
		out = append(out, msg)
	}
	return out
}
