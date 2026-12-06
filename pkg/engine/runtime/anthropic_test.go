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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	anthropicconfig "github.com/anthropics/anthropic-sdk-go/config"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/agents"
	"github.com/retail-cortex/blitz/pkg/engine/skills"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

// fakeAnthropic is a minimal Messages API: it records request bodies and
// headers and replies with the queued responses in order. A whole message
// queued for a streamed request goes out as a stream, as the API sends it,
// so a test passes whichever way the adapter asks.
type fakeAnthropic struct {
	mu        sync.Mutex
	requests  []map[string]any
	headers   []http.Header
	responses []func(w http.ResponseWriter)
}

func (f *fakeAnthropic) handler(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req map[string]any
	_ = json.Unmarshal(body, &req)
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.headers = append(f.headers, r.Header.Clone())
	var respond func(http.ResponseWriter)
	if n := len(f.requests) - 1; n < len(f.responses) {
		respond = f.responses[n]
	}
	f.mu.Unlock()
	if strings.HasSuffix(r.URL.Path, "/messages") && r.Method == http.MethodPost {
		if why := invalidMessages(req); why != "" { // refused as the Messages API refuses it
			http.Error(w, `{"type":"error","error":{"type":"invalid_request_error","message":`+strconv.Quote(why)+`}}`, 400)
			return
		}
	}
	if respond == nil {
		http.Error(w, `{"type":"error","error":{"type":"invalid_request_error","message":"no more responses"}}`, 400)
		return
	}
	rec := httptest.NewRecorder()
	respond(rec)
	if req["stream"] == true && rec.Code == http.StatusOK && strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") && strings.Contains(rec.Body.String(), `"type":"message"`) {
		streamedReply(rec.Body.String())(w)
		return
	}
	maps.Copy(w.Header(), rec.Header())
	w.WriteHeader(rec.Code)
	w.Write(rec.Body.Bytes())
}

// invalidMessages is why the Messages API would refuse req with a 400
// ("" when it wouldn't): no messages, a first message not the user's, two
// in a row from one role, a tool_result whose tool_use isn't in the
// message before it, a temperature other than 1 with thinking on, or a thinking budget
// not below max_tokens.
func invalidMessages(req map[string]any) string {
	msgs, _ := req["messages"].([]any)
	if len(msgs) == 0 {
		return "messages: at least one message is required"
	}
	prevRole := ""
	var prevUses map[string]bool
	for i, raw := range msgs {
		m, _ := raw.(map[string]any)
		role, _ := m["role"].(string)
		if i == 0 && role != "user" {
			return "messages: the first message must use the user role"
		}
		if role == prevRole {
			return fmt.Sprintf("messages.%d: roles must alternate between user and assistant", i)
		}
		uses := map[string]bool{}
		blocks, _ := m["content"].([]any)
		for _, b := range blocks {
			block, _ := b.(map[string]any)
			switch block["type"] {
			case "tool_use":
				id, _ := block["id"].(string)
				uses[id] = true
			case "tool_result":
				if id, _ := block["tool_use_id"].(string); !prevUses[id] {
					return fmt.Sprintf("messages.%d: unexpected tool_use_id %q in tool_result blocks: each tool_result block must have a corresponding tool_use block in the previous message", i, id)
				}
			}
		}
		prevRole, prevUses = role, uses
	}
	if thinking, _ := req["thinking"].(map[string]any); thinking != nil && thinking["type"] == "enabled" {
		if t, ok := req["temperature"]; ok && t != 1.0 {
			return "temperature may only be set to 1 when thinking is enabled"
		}
		budget, _ := thinking["budget_tokens"].(float64)
		if maxTokens, _ := req["max_tokens"].(float64); budget >= maxTokens {
			return "max_tokens must be greater than thinking.budget_tokens"
		}
	}
	return ""
}

func jsonReply(body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, body)
	}
}

func newFake(t *testing.T, responses ...func(http.ResponseWriter)) (*fakeAnthropic, []option.RequestOption) {
	t.Helper()
	f, opts := newFakeWithoutKey(t, responses...)
	return f, append(opts, option.WithAPIKey("sk-ant-test"))
}

// newFakeWithoutKey is newFake whose options carry no API key.
func newFakeWithoutKey(t *testing.T, responses ...func(http.ResponseWriter)) (*fakeAnthropic, []option.RequestOption) {
	t.Helper()
	f := &fakeAnthropic{responses: responses}
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(srv.Close)
	// No request timeout: it would skip the SDK's check that refuses an
	// unstreamed request too long to wait for, which the adapter must
	// meet as it does in use.
	return f, []option.RequestOption{option.WithBaseURL(srv.URL), option.WithMaxRetries(0)}
}

func message(stop string, content string) string {
	return fmt.Sprintf(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5","content":[%s],
		"stop_reason":%q,"stop_sequence":null,
		"usage":{"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":400,"cache_creation_input_tokens":50}}`, content, stop)
}

func userText(s string) *genai.Content { return genai.NewContentFromText(s, genai.RoleUser) }

func collectResponses(t *testing.T, m model.LLM, req *model.LLMRequest, stream bool) ([]*model.LLMResponse, error) {
	t.Helper()
	var out []*model.LLMResponse
	for r, err := range m.GenerateContent(context.Background(), req, stream) {
		if err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}

func TestConvertContents(t *testing.T) {
	contents := []*genai.Content{
		userText("list the files"),
		{Role: genai.RoleModel, Parts: []*genai.Part{
			{Text: "reasoning", Thought: true, ThoughtSignature: []byte("sig-1")},
			{Thought: true, ThoughtSignature: []byte(redactedPrefix + "opaque")},
			{Text: "unsigned thought", Thought: true}, // dropped
			{Text: "Let me look."},
			{FunctionCall: &genai.FunctionCall{ID: "toolu_a", Name: "list_files", Args: map[string]any{"directory": "."}}},
			{FunctionCall: &genai.FunctionCall{ID: "toolu_b", Name: "grep"}},
		}},
		// ADK sends parallel results as separate user contents; they must merge.
		{Role: genai.RoleUser, Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "toolu_a", Name: "list_files", Response: map[string]any{"files": []any{"a.go"}}}}}},
		{Role: genai.RoleUser, Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "toolu_b", Name: "grep", Response: map[string]any{"error": "bad regex"}}}}},
	}
	msgs, err := convertContents(contents)
	require.NoError(t, err)
	raw, _ := json.Marshal(msgs)
	got := string(raw)
	require.Len(t, msgs, 3, "expected user/assistant/user, got %d messages: %s", len(msgs), got)
	for _, want := range []string{
		`{"signature":"sig-1","thinking":"reasoning","type":"thinking"}`,
		`{"data":"opaque","type":"redacted_thinking"}`,
		`{"id":"toolu_a","input":{"directory":"."},"name":"list_files","type":"tool_use"}`,
		`"input":{},"name":"grep"`,
		`"tool_use_id":"toolu_a"`,
		`"is_error":true`,
	} {
		t.Run(want, func(t *testing.T) {
			assert.Contains(t, got, want, "missing %s in\n%s", want, got)
		})
	}
	assert.NotContains(t, got, "unsigned thought", "unsigned thinking must be dropped")
	n := len(msgs[2].Content)
	assert.Equal(t, 2, n, "parallel tool results should share one user message, got %d blocks", n)

	// Negative: a conversation must begin with the user.
	_, err = convertContents([]*genai.Content{{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "hi"}}}})
	assert.Error(t, err, "expected error for assistant-first conversation")
}

func TestConvertToolsSchemas(t *testing.T) {
	tools := []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{
		{Name: "json_schema", Description: "raw schema", ParametersJsonSchema: map[string]any{
			"type": "object", "$schema": "https://json-schema.org/draft/2020-12/schema",
			"properties": map[string]any{"path": map[string]any{"type": "string"}},
			"required":   []string{"path"}, "additionalProperties": false,
		}},
		{Name: "genai_schema", Parameters: &genai.Schema{Type: genai.TypeObject, Properties: map[string]*genai.Schema{
			"n":    {Type: genai.TypeInteger, Description: "count"},
			"tags": {Type: genai.TypeArray, Items: &genai.Schema{Type: genai.TypeString}},
		}, Required: []string{"n"}}},
		{Name: "no_params"},
	}}}
	out, err := convertTools(tools)
	require.NoError(t, err)
	raw, _ := json.Marshal(out)
	got := string(raw)
	for _, want := range []string{
		`"name":"json_schema"`, `"description":"raw schema"`, `"required":["path"]`, `"additionalProperties":false`,
		`"n":{"description":"count","type":"integer"}`, `"items":{"type":"string"}`, `"type":"array"`,
		`"name":"no_params"`,
	} {
		t.Run(want, func(t *testing.T) {
			assert.Contains(t, got, want, "missing %s in\n%s", want, got)
		})
	}
	assert.NotContains(t, got, "INTEGER", "schema not normalised: %s", got)
	assert.NotContains(t, got, "$schema", "schema not normalised: %s", got)
}

func TestAnthropicRequestShape(t *testing.T) {
	temp := float32(0.2)
	req := func(name string) *model.LLMRequest {
		return &model.LLMRequest{
			Model:    name,
			Contents: []*genai.Content{userText("hi")},
			Config: &genai.GenerateContentConfig{
				SystemInstruction: genai.NewContentFromText("You are a puppy.", genai.RoleUser),
				Temperature:       &temp,
				MaxOutputTokens:   4096,
			},
		}
	}
	f, opts := newFake(t, jsonReply(message("end_turn", `{"type":"text","text":"a"}`)), jsonReply(message("end_turn", `{"type":"text","text":"b"}`)), jsonReply(message("end_turn", `{"type":"text","text":"c"}`)))
	m := mustAnthropicModel(t, config.AnthropicConfig{APIKey: "sk-ant-test"}, "claude-opus-5", opts...)

	_, err := collectResponses(t, m, req("claude-opus-5"), false)
	require.NoError(t, err)
	r := f.requests[0]
	assert.Equal(t, "claude-opus-5", r["model"], "model/max_tokens: %v", r)
	assert.Equal(t, float64(4096), r["max_tokens"], "model/max_tokens: %v", r)
	_, ok := r["temperature"]
	assert.False(t, ok, "temperature must not be sent to claude-opus-5 (400 on current models)")
	sys, _ := json.Marshal(r["system"])
	assert.Contains(t, string(sys), `"cache_control":{"type":"ephemeral"}`, "system not cached: %s", sys)
	assert.Contains(t, string(sys), "You are a puppy.", "system not cached: %s", sys)
	assert.Equal(t, "default", r["fallbacks"], "default fallbacks not enabled: %v / %q", r["fallbacks"], f.headers[0].Get("Anthropic-Beta"))
	assert.Contains(t, f.headers[0].Get("Anthropic-Beta"), "server-side-fallback-2026-07-01", "default fallbacks not enabled: %v / %q", r["fallbacks"], f.headers[0].Get("Anthropic-Beta"))
	assert.Equal(t, "sk-ant-test", f.headers[0].Get("X-Api-Key"), "api key header missing")

	// Older model: temperature allowed, no fallbacks.
	collectResponses(t, m, req("claude-haiku-4-5"), false)
	assert.NotNil(t, f.requests[1]["temperature"], "haiku request: %v", f.requests[1])
	assert.Nil(t, f.requests[1]["fallbacks"], "haiku request: %v", f.requests[1])

	// Fallbacks off.
	off := mustAnthropicModel(t, config.AnthropicConfig{Fallbacks: "off"}, "claude-opus-5", opts...)
	collectResponses(t, off, req("claude-opus-5"), false)
	assert.Nil(t, f.requests[2]["fallbacks"], "fallbacks should be omitted when off")
}

// Implements: MDL-21a, CA-28.
func TestAnthropicRollingCacheBreakpoint(t *testing.T) {
	f, opts := newFake(t, jsonReply(message("end_turn", `{"type":"text","text":"done"}`)))
	m := mustAnthropicModel(t, config.AnthropicConfig{APIKey: "sk-ant-test"}, "claude-opus-5", opts...)
	req := &model.LLMRequest{
		Model: "claude-opus-5",
		Contents: []*genai.Content{
			userText("first question"),
			{Role: genai.RoleModel, Parts: []*genai.Part{
				{FunctionCall: &genai.FunctionCall{ID: "toolu_1", Name: "list_files", Args: map[string]any{"directory": "."}}},
				{Text: "ignore thinking", Thought: true, ThoughtSignature: []byte("sig-1")},
			}},
			{Role: genai.RoleUser, Parts: []*genai.Part{
				{FunctionResponse: &genai.FunctionResponse{ID: "toolu_1", Name: "list_files", Response: map[string]any{"files": []any{"a.go"}}}},
			}},
		},
		Config: &genai.GenerateContentConfig{
			SystemInstruction: genai.NewContentFromText("You are helpful.", genai.RoleUser),
			Tools: []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{
				{Name: "list_files"},
				{Name: "read_file"},
			}}},
		},
	}
	_, err := collectResponses(t, m, req, false)
	require.NoError(t, err)
	toolsReq, ok := f.requests[0]["tools"].([]any)
	require.True(t, ok)
	require.Len(t, toolsReq, 2)
	t0, _ := json.Marshal(toolsReq[0])
	assert.NotContains(t, string(t0), `"cache_control"`, "first tool should not carry cache_control: %s", t0)
	t1, _ := json.Marshal(toolsReq[1])
	assert.Contains(t, string(t1), `"cache_control":{"type":"ephemeral"}`, "last tool should carry cache_control: %s", t1)

	for _, st := range []anthropic.BetaToolUnionParam{
		{OfWebSearchTool20250305: &anthropic.BetaWebSearchTool20250305Param{}},
		{OfWebFetchTool20250910: &anthropic.BetaWebFetchTool20250910Param{}},
		{OfCodeExecutionTool20250825: &anthropic.BetaCodeExecutionTool20250825Param{}},
	} {
		list := []anthropic.BetaToolUnionParam{st}
		cacheLastTool(list)
		raw, _ := json.Marshal(list[0])
		assert.Contains(t, string(raw), `"cache_control":{"type":"ephemeral"}`)
	}

	msgs, ok := f.requests[0]["messages"].([]any)
	require.True(t, ok)
	require.Len(t, msgs, 3)

	// The second-to-last message (assistant turn with tool_use + thinking)
	// gets cache_control on its last cacheable block (tool_use, skipping thinking).
	m1, _ := json.Marshal(msgs[1])
	assert.Contains(t, string(m1), `"cache_control":{"type":"ephemeral"}`, "second-to-last turn should carry cache_control: %s", m1)
	m0, _ := json.Marshal(msgs[0])
	assert.NotContains(t, string(m0), `"cache_control"`, "first turn should not carry cache_control: %s", m0)
	m2, _ := json.Marshal(msgs[2])
	assert.NotContains(t, string(m2), `"cache_control"`, "last turn should not carry cache_control: %s", m2)

	// Also verify tool_result, text, image, and document blocks in cacheLastStableTurn.
	for _, tc := range []struct {
		name  string
		block anthropic.BetaContentBlockParamUnion
	}{
		{"text", anthropic.NewBetaTextBlock("hello")},
		{"tool_result", anthropic.NewBetaToolResultBlock("id", "ok", false)},
		{"image", anthropic.NewBetaImageBlock(anthropic.BetaBase64ImageSourceParam{Data: "AA==", MediaType: anthropic.BetaBase64ImageSourceMediaTypeImagePNG})},
		{"document", anthropic.NewBetaDocumentBlock(anthropic.BetaBase64PDFSourceParam{Data: "AA=="})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pair := []anthropic.BetaMessageParam{
				{Role: anthropic.BetaMessageParamRoleUser, Content: []anthropic.BetaContentBlockParamUnion{tc.block}},
				{Role: anthropic.BetaMessageParamRoleAssistant, Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaTextBlock("next")}},
			}
			cacheLastStableTurn(pair)
			raw, _ := json.Marshal(pair[0])
			assert.Contains(t, string(raw), `"cache_control":{"type":"ephemeral"}`)
		})
	}
}

func mustAnthropicModel(t *testing.T, cfg config.AnthropicConfig, name string, opts ...option.RequestOption) *anthropicModel {
	t.Helper()
	m, err := newAnthropicModel(context.Background(), cfg, name, opts...)
	require.NoError(t, err)
	return m
}

// auth = "oauth" sends an `ant auth login` profile's token, never an API
// key from the settings or the environment.
func TestAnthropicOAuthProfile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ANTHROPIC_CONFIG_DIR", dir)
	t.Setenv("ANTHROPIC_PROFILE", "")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-from-env")
	expires := time.Now().Add(time.Hour)
	for _, p := range []struct{ name, token string }{{"default", "tok-default"}, {"work", "tok-work"}} {
		require.NoError(t, anthropicconfig.SaveProfile(dir, p.name, &anthropicconfig.Config{AuthenticationInfo: anthropicconfig.NewUserOAuthAuthentication("client")}))
		require.NoError(t, anthropicconfig.WriteCredentials(anthropicconfig.ProfileCredentialsPath(dir, p.name), anthropicconfig.Credentials{AccessToken: p.token, RefreshToken: "refresh", ExpiresAt: &expires}))
	}
	req := &model.LLMRequest{Contents: []*genai.Content{userText("hi")}}

	for _, tc := range []struct {
		name    string
		profile string
		token   string
	}{
		{"the active profile", "", "tok-default"},
		{"a named profile", "work", "tok-work"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, opts := newFakeWithoutKey(t, jsonReply(message("end_turn", `{"type":"text","text":"ok"}`)))
			m := mustAnthropicModel(t, config.AnthropicConfig{Auth: config.AuthOAuth, Profile: tc.profile, APIKey: "sk-ant-in-settings"}, "claude-opus-5", opts...)
			_, err := collectResponses(t, m, req, false)
			require.NoError(t, err)
			assert.Equal(t, "Bearer "+tc.token, f.headers[0].Get("Authorization"))
			assert.Empty(t, f.headers[0].Get("X-Api-Key"), "an API key was sent with the OAuth token")
		})
	}

	_, err := newAnthropicModel(context.Background(), config.AnthropicConfig{Auth: config.AuthOAuth, Profile: "missing"}, "claude-opus-5")
	assert.ErrorContains(t, err, "ant auth login")
	_, err = newAnthropicModel(context.Background(), config.AnthropicConfig{Auth: "password"}, "claude-opus-5")
	assert.ErrorContains(t, err, "unknown [llm.anthropic] auth")
}

// auth = "adc" runs Claude on Vertex AI: the request goes to the model's
// Vertex path with Application Default Credentials' token and quota
// project, no API key, and no server-side fallback (Vertex has none).
func TestClaudeOnVertex(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-from-env")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("GOOGLE_CLOUD_LOCATION", "")
	fakeADC(t, nil)
	var (
		path    string
		headers http.Header
		body    map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, headers = r.URL.Path, r.Header.Clone()
		json.NewDecoder(r.Body).Decode(&body)
		if strings.HasSuffix(r.URL.Path, ":streamRawPredict") {
			sseReply(
				`{"type":"message_start","message":{"id":"msg_v","type":"message","role":"assistant","model":"claude-opus-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"streamed"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":2}}`,
				`{"type":"message_stop"}`,
			)(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, message("end_turn", `{"type":"text","text":"from vertex"}`))
	}))
	defer srv.Close()
	pol := retryPolicy{maxRetries: 0, stall: time.Minute}
	cfg := config.AnthropicConfig{Auth: config.AuthADC, ProjectID: "claude-p", APIKey: "sk-ant-in-settings", BaseURL: srv.URL}

	m := mustAnthropicModel(t, cfg, "claude-opus-5", pol.anthropicOptions()...)
	out, err := collectResponses(t, m, &model.LLMRequest{Contents: []*genai.Content{userText("hi")}}, false)
	require.NoError(t, err)
	require.Len(t, out, 1)
	assert.Equal(t, "from vertex", out[0].Content.Parts[0].Text)
	assert.Equal(t, "/v1/projects/claude-p/locations/global/publishers/anthropic/models/claude-opus-5:rawPredict", path)
	assert.Equal(t, "Bearer adc-token", headers.Get("Authorization"))
	assert.Equal(t, "quota-p", headers.Get("X-Goog-User-Project"))
	assert.Empty(t, headers.Get("X-Api-Key"), "an API key was sent to Vertex AI")
	assert.NotContains(t, body, "fallbacks", "server-side fallback isn't on Vertex AI")
	assert.Contains(t, body, "anthropic_version")

	// Streaming goes to the model's streaming path.
	_, err = collectResponses(t, m, &model.LLMRequest{Contents: []*genai.Content{userText("hi")}}, true)
	require.NoError(t, err)
	assert.Equal(t, "/v1/projects/claude-p/locations/global/publishers/anthropic/models/claude-opus-5:streamRawPredict", path)
	assert.Equal(t, "Bearer adc-token", headers.Get("Authorization"))

	for _, tc := range []struct {
		name string
		cfg  config.AnthropicConfig
		adc  error
		err  string
	}{
		{"no project", config.AnthropicConfig{Auth: config.AuthADC}, nil, "anthropic on Vertex AI with Application Default Credentials needs a Google Cloud project"},
		{"no credentials", config.AnthropicConfig{Auth: config.AuthADC, ProjectID: "p"}, errors.New("could not find default credentials"), "gcloud auth application-default login"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeADC(t, tc.adc)
			_, err := newAnthropicModel(context.Background(), tc.cfg, "claude-opus-5")
			assert.ErrorContains(t, err, tc.err)
		})
	}
}

// sessionCtx is a model call's context as the ADK makes it: it names the
// session.
type sessionCtx struct {
	context.Context
	id string
}

func (c sessionCtx) Session() session.Session { return fakeSession{id: c.id} }

type fakeSession struct {
	session.Session
	id string
}

func (s fakeSession) ID() string { return s.id }

// On Vertex AI a refusal is retried client-side on the fallback model
// (BL-ENG-22), and the session that fell back stays on it.
func TestClaudeOnVertexFallsBackClientSide(t *testing.T) {
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	fakeADC(t, nil)
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/models/claude-opus-5:") {
			io.WriteString(w, `{"id":"msg_r","type":"message","role":"assistant","model":"claude-opus-5","content":[],"stop_reason":"refusal","stop_sequence":null,"stop_details":{"type":"refusal","category":null,"explanation":null,"fallback_credit_token":null,"recommended_model":null},"usage":{"input_tokens":1,"output_tokens":1}}`)
			return
		}
		io.WriteString(w, message("end_turn", `{"type":"text","text":"answered"}`))
	}))
	defer srv.Close()
	pol := retryPolicy{maxRetries: 0, stall: time.Minute}
	tests := []struct {
		name, fallbacks, want string
	}{
		{"default", "", "claude-opus-4-8"},
		{"a model", "claude-sonnet-5-5", "claude-sonnet-5-5"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			paths = nil
			cfg := config.AnthropicConfig{Auth: config.AuthADC, ProjectID: "p", BaseURL: srv.URL, Fallbacks: tt.fallbacks}
			m := mustAnthropicModel(t, cfg, "claude-opus-5", pol.anthropicOptions()...)
			req := &model.LLMRequest{Contents: []*genai.Content{userText("hi")}}
			var text string
			for resp, err := range m.GenerateContent(sessionCtx{context.Background(), "s1"}, req, false) {
				require.NoError(t, err)
				text += contentText(resp.Content)
			}
			assert.Equal(t, "answered", text)
			require.Len(t, paths, 2)
			assert.Contains(t, paths[1], "/models/"+tt.want+":")
			// The session stays on the fallback; another starts on the primary.
			for range m.GenerateContent(sessionCtx{context.Background(), "s1"}, req, false) {
			}
			assert.Contains(t, paths[2], "/models/"+tt.want+":")
			for range m.GenerateContent(sessionCtx{context.Background(), "s2"}, req, false) {
			}
			assert.Contains(t, paths[3], "/models/claude-opus-5:")
		})
	}

	m := mustAnthropicModel(t, config.AnthropicConfig{Auth: config.AuthADC, ProjectID: "p", BaseURL: srv.URL, Fallbacks: "off"}, "claude-opus-5", pol.anthropicOptions()...)
	assert.False(t, m.clientFallback, "off")
}

func TestClientFallbackChain(t *testing.T) {
	tests := []struct {
		fb, name string
		want     []string
	}{
		{"off", "claude-opus-5", nil},
		{"default", "claude-opus-5", []string{"claude-opus-4-8"}},
		{"default", "claude-opus-4-8", nil},
		{"claude-sonnet-5-5", "claude-opus-5", []string{"claude-sonnet-5-5"}},
	}
	for _, tt := range tests {
		t.Run(tt.fb+" "+tt.name, func(t *testing.T) {
			var got []string
			for _, f := range clientFallbackChain(tt.fb, tt.name) {
				got = append(got, f.Model)
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestAnthropicResponseConversion(t *testing.T) {
	_, opts := newFake(t,
		jsonReply(message("tool_use", `{"type":"thinking","thinking":"hmm","signature":"sig-9"},{"type":"text","text":"Checking."},{"type":"tool_use","id":"toolu_1","name":"list_files","input":{"recursive":true}}`)),
		jsonReply(message("refusal", `{"type":"text","text":"I can't"}`)),
		jsonReply(message("max_tokens", `{"type":"text","text":"cut"}`)),
	)
	m := mustAnthropicModel(t, config.AnthropicConfig{}, "claude-opus-5", opts...)
	req := &model.LLMRequest{Contents: []*genai.Content{userText("go")}}

	out, err := collectResponses(t, m, req, false)
	require.NoError(t, err, "%v", out)
	require.Len(t, out, 1, "%v %v", out, err)
	r := out[0]
	parts := r.Content.Parts
	require.Len(t, parts, 3, "parts %+v", parts)
	require.True(t, parts[0].Thought, "parts %+v", parts)
	require.Equal(t, "sig-9", string(parts[0].ThoughtSignature), "parts %+v", parts)
	require.Equal(t, "Checking.", parts[1].Text, "parts %+v", parts)
	fc := parts[2].FunctionCall
	assert.NotNil(t, fc, "function call %+v", fc)
	assert.Equal(t, "toolu_1", fc.ID, "function call %+v", fc)
	assert.Equal(t, "list_files", fc.Name, "function call %+v", fc)
	assert.Equal(t, true, fc.Args["recursive"], "function call %+v", fc)
	u := r.UsageMetadata
	assert.Equal(t, int32(550), u.PromptTokenCount, "usage/finish %+v %v", u, r.FinishReason)
	assert.Equal(t, int32(400), u.CachedContentTokenCount, "usage/finish %+v %v", u, r.FinishReason)
	assert.Equal(t, int32(20), u.CandidatesTokenCount, "usage/finish %+v %v", u, r.FinishReason)
	assert.Equal(t, genai.FinishReasonStop, r.FinishReason, "usage/finish %+v %v", u, r.FinishReason)

	out, _ = collectResponses(t, m, req, false)
	assert.Equal(t, genai.FinishReasonSafety, out[0].FinishReason, "refusal not surfaced: %+v", out[0])
	assert.Contains(t, out[0].Content.Parts[len(out[0].Content.Parts)-1].Text, "declined", "refusal not surfaced: %+v", out[0])
	out, _ = collectResponses(t, m, req, false)
	assert.Equal(t, genai.FinishReasonMaxTokens, out[0].FinishReason, "max_tokens finish: %v", out[0].FinishReason)
}

func sseReply(events ...string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range events {
			var m map[string]any
			json.Unmarshal([]byte(e), &m)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", m["type"], e)
		}
	}
}

// streamedReply is a whole message as a stream: message_start carrying it
// (on one line, as an event's data is), then message_stop.
func streamedReply(msg string) func(http.ResponseWriter) {
	var b bytes.Buffer
	if err := json.Compact(&b, []byte(msg)); err != nil {
		panic(err)
	}
	return sseReply(`{"type":"message_start","message":`+b.String()+`}`, `{"type":"message_stop"}`)
}

func TestAnthropicStreaming(t *testing.T) {
	_, opts := newFake(t, sseReply(
		`{"type":"message_start","message":{"id":"msg_s","type":"message","role":"assistant","model":"claude-opus-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_s","name":"grep","input":{}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"query\":"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"TODO\"}"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":42}}`,
		`{"type":"message_stop"}`,
	))
	m := mustAnthropicModel(t, config.AnthropicConfig{}, "claude-opus-5", opts...)
	out, err := collectResponses(t, m, &model.LLMRequest{Contents: []*genai.Content{userText("go")}}, true)
	require.NoError(t, err)
	require.Len(t, out, 3, "expected 2 partials + final, got %d: %+v", len(out), out)
	require.True(t, out[0].Partial, "expected 2 partials + final, got %d: %+v", len(out), out)
	require.True(t, out[1].Partial, "expected 2 partials + final, got %d: %+v", len(out), out)
	require.False(t, out[2].Partial, "expected 2 partials + final, got %d: %+v", len(out), out)
	assert.Equal(t, "Hello", out[0].Content.Parts[0].Text+out[1].Content.Parts[0].Text, "partial text wrong")
	final := out[2]
	assert.Equal(t, "Hello", final.Content.Parts[0].Text, "final text %q", final.Content.Parts[0].Text)
	fc := final.Content.Parts[1].FunctionCall
	assert.NotNil(t, fc, "streamed tool call %+v", fc)
	assert.Equal(t, "toolu_s", fc.ID, "streamed tool call %+v", fc)
	assert.Equal(t, "TODO", fc.Args["query"], "streamed tool call %+v", fc)
	assert.Equal(t, int32(42), final.UsageMetadata.CandidatesTokenCount, "streamed usage %+v", final.UsageMetadata)
	assert.Equal(t, int32(10), final.UsageMetadata.PromptTokenCount, "streamed usage %+v", final.UsageMetadata)
}

// A request the SDK won't send unstreamed (here a thinking budget that
// raises max_tokens past ten minutes' worth) is streamed, and the caller who
// didn't ask for a stream gets only the complete response.
func TestAnthropicLongRequestStreams(t *testing.T) {
	f, opts := newFake(t, sseReply(
		`{"type":"message_start","message":{"id":"msg_l","type":"message","role":"assistant","model":"claude-haiku-4-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":5,"output_tokens":1,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Do"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ne"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":7}}`,
		`{"type":"message_stop"}`,
	))
	m := mustAnthropicModel(t, config.AnthropicConfig{Fallbacks: "off"}, "claude-haiku-4-5", opts...)
	req := &model.LLMRequest{Contents: []*genai.Content{userText("go")}, Config: &genai.GenerateContentConfig{
		ThinkingConfig: &genai.ThinkingConfig{ThinkingBudget: genai.Ptr[int32](30000)},
	}}
	out, err := collectResponses(t, m, req, false)
	require.NoError(t, err)
	require.Len(t, out, 1, "only the complete response: %+v", out)
	assert.False(t, out[0].Partial, "only the complete response: %+v", out)
	assert.Equal(t, "Done", out[0].Content.Parts[0].Text, "text %+v", out[0].Content.Parts)
	assert.Equal(t, true, f.requests[0]["stream"], "sent streamed: %v", f.requests[0])
	assert.Equal(t, float64(30000+anthropicDefaultMaxTokens), f.requests[0]["max_tokens"], "max_tokens %v", f.requests[0]["max_tokens"])
}

func TestAnthropicErrors(t *testing.T) {
	status := func(code int) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			io.WriteString(w, `{"type":"error","error":{"type":"x","message":"nope"}}`)
		}
	}
	_, opts := newFake(t, status(401), status(429), status(529))
	m := mustAnthropicModel(t, config.AnthropicConfig{}, "claude-opus-5", opts...)
	req := &model.LLMRequest{Contents: []*genai.Content{userText("x")}}
	for _, want := range []string{"authentication failed", "rate limited", "API error (529)"} {
		t.Run(want, func(t *testing.T) {
			_, err := collectResponses(t, m, req, false)
			assert.Error(t, err, "want %q, got", want)
			assert.Contains(t, err.Error(), want, "want %q, got %v", want, err)
		})
	}
	// Empty requests are rejected before any network call.
	_, err := collectResponses(t, m, &model.LLMRequest{}, false)
	assert.Error(t, err, "expected error for empty request")
}

func TestModelNameResolution(t *testing.T) {
	cfg := config.DefaultConfig()
	for provider, want := range map[string]string{"gemini": "gemini-4-argon", "anthropic": "claude-opus-5", "openai": "gpt-4o", "ollama": ""} {
		t.Run(provider, func(t *testing.T) {
			cfg.LLM.Provider = provider
			got := cfg.ModelName()
			assert.Equal(t, want, got, "%s: ModelName = %q, want %q", provider, got, want)
		})
	}
	cfg.Blitz.DefaultModel = "claude-sonnet-5"
	assert.Equal(t, "claude-sonnet-5", cfg.ModelName(), "default_model should override the provider model")

	cfg = config.DefaultConfig()
	cfg.LLM.Provider = "anthropic"
	m, err := NewModel(context.Background(), cfg, "")
	require.NoError(t, err, "NewModel(anthropic) = %v,", m)
	require.Equal(t, "claude-opus-5", m.Name(), "NewModel(anthropic) = %v, %v", m, err)
	m2, _ := NewModel(context.Background(), cfg, "claude-haiku-4-5")
	assert.Equal(t, "claude-haiku-4-5", m2.Name(), "override ignored")
}

// TestAnthropicEngineToolLoop drives a full tool round trip through the ADK
// engine: the second request must carry the assistant's thinking block with
// its signature and the tool_result for the same tool_use ID.
// An engine turn asks for Claude's full max_tokens, more than the SDK sends
// unstreamed, so its requests are streamed.
func TestAnthropicEngineToolLoop(t *testing.T) {
	f, opts := newFake(t,
		streamedReply(message("tool_use", `{"type":"thinking","thinking":"need files","signature":"sig-loop"},{"type":"tool_use","id":"toolu_loop","name":"list_files","input":{}}`)),
		streamedReply(message("end_turn", `{"type":"text","text":"Found them."}`)),
	)
	cfg := config.DefaultConfig()
	cfg.LLM.Provider = "anthropic"
	cfg.Tools.WorkspaceDir = t.TempDir()
	cfg.Tools.ApprovalsFile = filepath.Join(t.TempDir(), "a.json")
	agentReg, _ := agents.NewRegistry()
	skillProv, _ := skills.NewProvider()
	reg, err := tools.NewRegistry(cfg, agentReg, skillProv)
	require.NoError(t, err)
	defer reg.Close()
	llm := mustAnthropicModel(t, cfg.LLM.Anthropic, "claude-opus-5", opts...)
	eng, err := NewEngine(context.Background(), cfg, agentReg, skillProv, reg, llm)
	require.NoError(t, err)

	var text strings.Builder
	err = eng.Execute(context.Background(), "s", "list files", func(ev *session.Event) error {
		if ev.Content != nil && !ev.Partial {
			for _, p := range ev.Content.Parts {
				if !p.Thought {
					text.WriteString(p.Text)
				}
			}
		}
		return nil
	})
	require.NoError(t, err)
	assert.Contains(t, text.String(), "Found them.", "final text %q", text.String())
	require.Len(t, f.requests, 2, "expected 2 API calls, got %d", len(f.requests))
	second, _ := json.Marshal(f.requests[1]["messages"])
	for _, want := range []string{`"signature":"sig-loop"`, `"id":"toolu_loop"`, `"tool_use_id":"toolu_loop"`} {
		t.Run(want, func(t *testing.T) {
			assert.Contains(t, string(second), want, "second request missing %s:\n%s", want, second)
		})
	}
	tools, _ := json.Marshal(f.requests[0]["tools"])
	assert.Contains(t, string(tools), `"name":"list_files"`, "tools not sent: %s", tools)
	assert.Contains(t, string(tools), `"input_schema"`, "tools not sent: %s", tools)
	u := eng.Usage("s")
	assert.Equal(t, 2, u.Calls, "usage not recorded/priced: %+v", u)
	assert.Equal(t, int64(800), u.Cached, "usage not recorded/priced: %+v", u)
	assert.Equal(t, int64(100), u.CacheWrite, "usage not recorded/priced: %+v", u)
	assert.True(t, u.Priced, "usage not recorded/priced: %+v", u)
}

// The handoff to the coder on Claude (0.8.9): the sub-agent's turn asks for
// its reply unstreamed with an engine turn's max_tokens, more than the SDK
// sends that way, so it must stream and still hand its answer back.
func TestAnthropicHandoffToCoder(t *testing.T) {
	f, opts := newFake(t,
		jsonReply(message("tool_use", `{"type":"tool_use","id":"toolu_h","name":"invoke_agent","input":{"agent_name":"coder","prompt":"fix the typo"}}`)),
		jsonReply(message("end_turn", `{"type":"text","text":"Fixed the typo in README.md."}`)),
		jsonReply(message("end_turn", `{"type":"text","text":"Done: the coder fixed it."}`)),
	)
	cfg := config.DefaultConfig()
	cfg.LLM.Provider = "anthropic"
	cfg.Tools.WorkspaceDir = t.TempDir()
	cfg.Tools.ApprovalsFile = filepath.Join(t.TempDir(), "a.json")
	agentReg, _ := agents.NewRegistry()
	skillProv, _ := skills.NewProvider()
	reg, err := tools.NewRegistry(cfg, agentReg, skillProv)
	require.NoError(t, err)
	defer reg.Close()
	llm := mustAnthropicModel(t, cfg.LLM.Anthropic, "claude-opus-5", opts...)
	eng, err := NewEngine(context.Background(), cfg, agentReg, skillProv, reg, llm)
	require.NoError(t, err)

	var text strings.Builder
	err = eng.Execute(context.Background(), "s", "fix the typo", func(ev *session.Event) error {
		if ev.Content != nil && !ev.Partial && ev.Author == "blitz" {
			for _, p := range ev.Content.Parts {
				if !p.Thought {
					text.WriteString(p.Text)
				}
			}
		}
		return nil
	})
	require.NoError(t, err)
	assert.Contains(t, text.String(), "Done: the coder fixed it.", "final text %q", text.String())
	require.Len(t, f.requests, 3, "the handoff, the coder's reply, the answer")
	assert.Equal(t, true, f.requests[1]["stream"], "the coder's request is streamed: %v", f.requests[1]["max_tokens"])
	third, _ := json.Marshal(f.requests[2]["messages"])
	assert.Contains(t, string(third), "Fixed the typo in README.md.", "the coder's answer went back to blitz")
}

// Effort goes to output_config.effort on models that take it; a thinking
// budget turns thinking on (at least 1024, below max_tokens, without a
// temperature) or, at 0, off. Models that think adaptively take no budget:
// it turns adaptive thinking on at the effort it stands for (unless one is
// set), and 0 isn't sent to those that always think.
func TestAnthropicReasoning(t *testing.T) {
	temp := float32(0.2)
	req := func(name string, budget *int32) *model.LLMRequest {
		cfg := &genai.GenerateContentConfig{Temperature: &temp, MaxOutputTokens: 4096}
		if budget != nil {
			cfg.ThinkingConfig = &genai.ThinkingConfig{ThinkingBudget: budget}
		}
		return &model.LLMRequest{Model: name, Contents: []*genai.Content{userText("hi")}, Config: cfg}
	}
	cases := []struct {
		model    string
		effort   string
		budget   *int32
		effortIs any
		thinking string
		maxTok   float64
		temp     bool
	}{
		{"claude-opus-5-5", "max", nil, "max", "", 4096, false},
		{"claude-opus-5-5", "minimal", genai.Ptr[int32](0), "low", "", 4096, false},
		{"claude-fable-5", "", genai.Ptr[int32](0), nil, "", 4096, false},
		{"claude-sonnet-5", "", genai.Ptr[int32](0), nil, `{"type":"disabled"}`, 4096, false},
		{"claude-opus-5-5", "", genai.Ptr[int32](8000), "medium", `{"type":"adaptive"}`, 4096, false},
		{"claude-opus-5-5", "high", genai.Ptr[int32](2000), "high", `{"type":"adaptive"}`, 4096, false},
		{"claude-fable-5", "", genai.Ptr[int32](2048), "low", `{"type":"adaptive"}`, 4096, false},
		{"claude-sonnet-5", "", genai.Ptr[int32](100000), "max", `{"type":"adaptive"}`, 4096, false},
		{"claude-opus-4-7", "", genai.Ptr[int32](30000), "high", `{"type":"adaptive"}`, 4096, false},
		{"claude-sonnet-4-7", "", genai.Ptr[int32](30000), "high", `{"type":"adaptive"}`, 4096, false},
		{"claude-sonnet-4-8", "xhigh", nil, "xhigh", "", 4096, false},
		{"claude-sonnet-4-8", "max", nil, "max", "", 4096, false},
		{"claude-opus-4.7", "high", nil, "high", "", 4096, false},
		{"anthropic/claude-opus-4-7", "medium", nil, "medium", "", 4096, false},
		{"claude-opus-4-6", "high", nil, "high", "", 4096, false},
		{"claude-sonnet-4-6", "", nil, nil, "", 4096, true},
		{"claude-haiku-4-5", "high", genai.Ptr[int32](100), nil, `{"budget_tokens":1024,"type":"enabled"}`, 4096, false},
		{"claude-haiku-4-5", "", genai.Ptr[int32](8000), nil, `{"budget_tokens":8000,"type":"enabled"}`, 8000 + anthropicDefaultMaxTokens, false},
		{"claude-haiku-4-5", "", nil, nil, "", 4096, true},
		{"claude-3-5-haiku-latest", "high", genai.Ptr[int32](2048), nil, "", 4096, true},
	}
	var replies []func(http.ResponseWriter)
	for range cases {
		replies = append(replies, jsonReply(message("end_turn", `{"type":"text","text":"a"}`)))
	}
	f, opts := newFake(t, replies...)
	m := mustAnthropicModel(t, config.AnthropicConfig{Fallbacks: "off"}, "claude-opus-5-5", opts...)
	for i, c := range cases {
		ctx := context.Background()
		if c.effort != "" {
			ctx = context.WithValue(ctx, effortKey{}, c.effort)
		}
		for _, err := range m.GenerateContent(ctx, req(c.model, c.budget), false) {
			require.NoError(t, err)
		}
		r := f.requests[i]
		var effort any
		if oc, ok := r["output_config"].(map[string]any); ok {
			effort = oc["effort"]
		}
		thinking := ""
		if th, ok := r["thinking"]; ok {
			b, _ := json.Marshal(th)
			thinking = string(b)
		}
		_, hasTemp := r["temperature"]
		assert.Equal(t, c.effortIs, effort, "%s effort=%q budget=%v: effort %v thinking %s max_tokens %v temperature %v", c.model, c.effort, c.budget, effort, thinking, r["max_tokens"], hasTemp)
		assert.Equal(t, c.thinking, thinking, "%s effort=%q budget=%v: effort %v thinking %s max_tokens %v temperature %v", c.model, c.effort, c.budget, effort, thinking, r["max_tokens"], hasTemp)
		assert.Equal(t, c.maxTok, r["max_tokens"], "%s effort=%q budget=%v: effort %v thinking %s max_tokens %v temperature %v", c.model, c.effort, c.budget, effort, thinking, r["max_tokens"], hasTemp)
		assert.Equal(t, c.temp, hasTemp, "%s effort=%q budget=%v: effort %v thinking %s max_tokens %v temperature %v", c.model, c.effort, c.budget, effort, thinking, r["max_tokens"], hasTemp)
	}
}

// Responses the adapter maps specially: redacted thinking keeps its data,
// a refusal says so with its category, and an empty reply still has a part.
func TestAnthropicResponseShapes(t *testing.T) {
	refusal := `{"id":"msg_r","type":"message","role":"assistant","model":"claude-opus-5","content":[],
		"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber","explanation":"no"},"stop_sequence":null,
		"usage":{"input_tokens":1,"output_tokens":1}}`
	_, opts := newFake(t,
		jsonReply(message("end_turn", `{"type":"redacted_thinking","data":"opaque"},{"type":"text","text":""}`)),
		jsonReply(refusal),
	)
	m := mustAnthropicModel(t, config.AnthropicConfig{Fallbacks: "off"}, "claude-opus-5", opts...)
	req := &model.LLMRequest{Contents: []*genai.Content{userText("hi")}}

	out, err := collectResponses(t, m, req, false)
	require.NoError(t, err)
	parts := out[0].Content.Parts
	require.Len(t, parts, 1)
	assert.True(t, parts[0].Thought)
	assert.Equal(t, redactedPrefix+"opaque", string(parts[0].ThoughtSignature))

	out, err = collectResponses(t, m, req, false)
	require.NoError(t, err)
	assert.Equal(t, genai.FinishReasonSafety, out[0].FinishReason)
	assert.Equal(t, "refusal", out[0].ErrorCode)
	assert.Contains(t, out[0].ErrorMessage, "(cyber)")
}

// A named fallback model goes in the request with its beta; requests that
// can't be converted fail before they're sent.
func TestAnthropicRequestFallbacksAndErrors(t *testing.T) {
	f, opts := newFake(t, jsonReply(message("end_turn", `{"type":"text","text":"ok"}`)))
	m := mustAnthropicModel(t, config.AnthropicConfig{Fallbacks: "claude-opus-4-8"}, "claude-opus-5", opts...)
	_, err := collectResponses(t, m, &model.LLMRequest{Contents: []*genai.Content{userText("hi")}}, false)
	require.NoError(t, err)
	assert.Equal(t, []any{map[string]any{"model": "claude-opus-4-8"}}, f.requests[0]["fallbacks"])

	badTool := &genai.GenerateContentConfig{Tools: []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{{Name: "t", ParametersJsonSchema: "not an object"}}}}}
	_, err = collectResponses(t, m, &model.LLMRequest{Contents: []*genai.Content{userText("hi")}, Config: badTool}, false)
	assert.ErrorContains(t, err, "tool t")
	_, err = collectResponses(t, m, &model.LLMRequest{Contents: []*genai.Content{textContent("I start")}}, false)
	assert.ErrorContains(t, err, "must start with a user message")
	assert.Len(t, f.requests, 1, "nothing more was sent")
}

// A streaming consumer may stop after the first piece of text, and a
// stream that fails reports the API's error.
func TestAnthropicStreamingStopsAndFails(t *testing.T) {
	start := `{"type":"message_start","message":{"id":"msg_s","type":"message","role":"assistant","model":"claude-opus-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1}}}`
	_, opts := newFake(t,
		sseReply(start, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}`),
		sseReply(start, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`),
	)
	m := mustAnthropicModel(t, config.AnthropicConfig{Fallbacks: "off"}, "claude-opus-5", opts...)
	req := &model.LLMRequest{Contents: []*genai.Content{userText("hi")}}
	n := 0
	for resp, err := range m.GenerateContent(context.Background(), req, true) {
		require.NoError(t, err)
		assert.True(t, resp.Partial)
		n++
		break
	}
	assert.Equal(t, 1, n)

	_, err := collectResponses(t, m, req, true)
	assert.ErrorContains(t, err, "anthropic")
}

// The adapter's conversions on their own.
func TestAnthropicConversions(t *testing.T) {
	t.Run("schema", func(t *testing.T) {
		assert.Nil(t, genaiSchemaToJSON(nil))
		got := genaiSchemaToJSON(&genai.Schema{Type: genai.TypeString, Format: "date", Enum: []string{"a"}, Nullable: genai.Ptr(true)})
		assert.Equal(t, map[string]any{"type": []string{"string", "null"}, "format": "date", "enum": []string{"a"}}, got)
		_, err := declarationSchema(&genai.FunctionDeclaration{ParametersJsonSchema: func() {}})
		assert.Error(t, err, "a schema that can't be encoded")
	})
	t.Run("tools", func(t *testing.T) {
		got, err := convertTools([]*genai.Tool{nil, {FunctionDeclarations: []*genai.FunctionDeclaration{nil, {Name: "t"}}}})
		require.NoError(t, err)
		assert.Len(t, got, 1)
	})
	t.Run("contents", func(t *testing.T) {
		got, err := convertContents([]*genai.Content{nil, {Role: genai.RoleUser, Parts: []*genai.Part{nil, {Text: "unsigned", Thought: true}}}, userText("hi")})
		require.NoError(t, err)
		assert.Len(t, got, 1, "nil and empty contents are skipped")
	})
	t.Run("tool result", func(t *testing.T) {
		b, err := json.Marshal(toolResult(&genai.FunctionResponse{ID: "x", Response: map[string]any{"f": func() {}}}))
		require.NoError(t, err)
		assert.Contains(t, string(b), "unsupported type", "the encoding error goes to the model")
	})
	t.Run("errors and effort", func(t *testing.T) {
		assert.EqualError(t, anthropicError(errors.New("boom"), ""), "anthropic: boom")
		assert.True(t, supportsEffort("claude-opus-4-6-20260101"))
		assert.True(t, supportsEffort("claude-sonnet-4-7"))
		assert.True(t, supportsEffort("claude-sonnet-4-8"))
		assert.True(t, supportsEffort("anthropic/claude-opus-4.7"))
		assert.False(t, supportsEffort("claude-haiku-4-5"))
		assert.False(t, supportsSampling("claude-sonnet-4-7"))
		assert.False(t, supportsSampling("claude-sonnet-4-8"))
		assert.False(t, supportsSampling("anthropic/claude-opus-4.7"))
		assert.True(t, supportsSampling("claude-sonnet-4-6"))
		assert.True(t, supportsSampling("claude-sonnet-4-20250514"))
		assert.True(t, supportsSampling("claude-opus-4-20250514"))
		assert.True(t, supportsFallbacks("anthropic/claude-opus-5"))
		assert.True(t, supportsFallbacks("us.anthropic.claude-fable-5-v1:0"))
		assert.False(t, supportsFallbacks("claude-sonnet-4-7"))
	})
	t.Run("defaults and key command", func(t *testing.T) {
		m, err := newAnthropicModel(context.Background(), config.AnthropicConfig{APIKey: "k"}, "")
		require.NoError(t, err)
		assert.Equal(t, DefaultAnthropicModel, m.Name())
		_, err = newAnthropicModel(context.Background(), config.AnthropicConfig{APIKeyCommand: "exit 4"}, "")
		assert.ErrorContains(t, err, "[llm.anthropic]")
	})
}

// A refused sign-in says what to check for how the model signs in, not
// always the API key (N26 engine-runtime#15).
func TestAnthropicAuthHints(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	client := anthropic.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("k"), option.WithMaxRetries(0))
	_, refused := client.Models.Get(context.Background(), "claude-x", anthropic.ModelGetParams{})
	require.Error(t, refused)
	cases := []struct {
		name string
		hint string
		want string
	}{
		{name: "an API key", hint: anthropicAuthHint(config.AnthropicConfig{APIKey: "k"}), want: "check llm.anthropic.api_key or ANTHROPIC_API_KEY"},
		{name: "a key command", hint: anthropicAuthHint(config.AnthropicConfig{APIKeyCommand: "pass show k"}), want: "check llm.anthropic.api_key_command"},
		{name: "ant auth login", hint: anthropicAuthHint(config.AnthropicConfig{Auth: config.AuthOAuth}), want: "sign in again with ant auth login"},
		{name: "Vertex AI", hint: anthropicAuthHint(config.AnthropicConfig{Auth: config.AuthADC}), want: "check Google Cloud's credentials (gcloud auth application-default login)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := anthropicError(refused, c.hint)
			assert.ErrorContains(t, err, "authentication failed (401); "+c.want)
			if c.name != "an API key" {
				assert.NotContains(t, err.Error(), "ANTHROPIC_API_KEY")
			}
		})
	}
}

// A tool call cut off at max_tokens mid-arguments isn't run with empty
// arguments: the reply says it was cut off (N26 engine-runtime#23).
func TestAnthropicCutOffToolCall(t *testing.T) {
	cases := []struct {
		name    string
		partial string
		stop    string
		call    bool
	}{
		{name: "cut off", partial: `{\"path\": \"a`, stop: "max_tokens"},
		{name: "whole", partial: `{\"path\": \"a.go\"}`, stop: "tool_use", call: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			events := []string{
				`{"type":"message_start","message":{"id":"msg_c","type":"message","role":"assistant","model":"claude-opus-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_c","name":"read_file","input":{}}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"` + c.partial + `"}}`,
				`{"type":"content_block_stop","index":0}`, // the API closes a cut-off block too
			}
			events = append(events,
				`{"type":"message_delta","delta":{"stop_reason":"`+c.stop+`","stop_sequence":null},"usage":{"output_tokens":42}}`,
				`{"type":"message_stop"}`)
			_, opts := newFake(t, sseReply(events...))
			m := mustAnthropicModel(t, config.AnthropicConfig{}, "claude-opus-5", opts...)
			out, err := collectResponses(t, m, &model.LLMRequest{Contents: []*genai.Content{userText("go")}}, true)
			require.NoError(t, err)
			final := out[len(out)-1]
			var calls []*genai.FunctionCall
			text := ""
			for _, p := range final.Content.Parts {
				if p.FunctionCall != nil {
					calls = append(calls, p.FunctionCall)
				}
				text += p.Text
			}
			if c.call {
				require.Len(t, calls, 1)
				assert.Equal(t, "a.go", calls[0].Args["path"])
				return
			}
			assert.Empty(t, calls, "a cut-off call would run with no arguments")
			assert.Contains(t, text, "The call to read_file was cut off")
			assert.Equal(t, genai.FinishReasonMaxTokens, final.FinishReason)
		})
	}
}

func TestSplitSystemPrompt(t *testing.T) {
	t.Run("no mutable heading", func(t *testing.T) {
		static, dynamic := splitSystemPrompt("Base prompt\n\n## Project Instructions\nDo stuff.")
		assert.Equal(t, "Base prompt\n\n## Project Instructions\nDo stuff.", static)
		assert.Empty(t, dynamic)
	})

	t.Run("splits at earliest mutable heading", func(t *testing.T) {
		sys := "Base prompt\n\n## Available Agent Skills:\n- go" +
			"\n\n## Notes you saved in earlier sessions of this workspace\n\n- (fact) one" +
			"\n\n## Your personality\nCheerful." +
			"\n\nReply in French."
		static, dynamic := splitSystemPrompt(sys)
		assert.Equal(t, "Base prompt\n\n## Available Agent Skills:\n- go", static)
		assert.True(t, strings.HasPrefix(dynamic, "## Notes you saved in earlier sessions of this workspace"))
		assert.Contains(t, dynamic, "## Your personality")
		assert.Contains(t, dynamic, "Reply in French.")
	})

	t.Run("each mutable heading", func(t *testing.T) {
		for _, h := range []string{
			"## Notes you saved in earlier sessions of this workspace\n\n- (fact) x",
			"## Your personality\nCalm",
			"## Communication style\nBrief",
			"Reply in Spanish.",
		} {
			static, dynamic := splitSystemPrompt("Base\n\n" + h)
			assert.Equal(t, "Base", static)
			assert.Equal(t, h, dynamic)
		}
	})

	t.Run("mutable heading at start stays single block", func(t *testing.T) {
		sys := "\n\nReply in Japanese."
		static, dynamic := splitSystemPrompt(sys)
		assert.Equal(t, sys, static)
		assert.Empty(t, dynamic)
	})
}

func TestAnthropicStructuredSystemAndCacheTTL(t *testing.T) {
	sysWithTail := "Static instructions.\n\n## Notes you saved in earlier sessions of this workspace\n\n- (fact) hello"
	mkReq := func(sys string) *model.LLMRequest {
		return &model.LLMRequest{
			Model: "claude-opus-5",
			Contents: []*genai.Content{
				userText("q1"),
				{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "a1"}}},
				userText("q2"),
			},
			Config: &genai.GenerateContentConfig{
				SystemInstruction: genai.NewContentFromText(sys, genai.RoleUser),
				Tools:             []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{{Name: "read_file"}}}},
			},
		}
	}

	t.Run("split system caches static block only", func(t *testing.T) {
		f, opts := newFake(t, jsonReply(message("end_turn", `{"type":"text","text":"ok"}`)))
		m := mustAnthropicModel(t, config.AnthropicConfig{APIKey: "sk-ant-test"}, "claude-opus-5", opts...)
		_, err := collectResponses(t, m, mkReq(sysWithTail), false)
		require.NoError(t, err)
		sysBlocks, ok := f.requests[0]["system"].([]any)
		require.True(t, ok)
		require.Len(t, sysBlocks, 2)
		b0, _ := json.Marshal(sysBlocks[0])
		b1, _ := json.Marshal(sysBlocks[1])
		assert.Contains(t, string(b0), `"cache_control":{"type":"ephemeral"}`)
		assert.Contains(t, string(b0), "Static instructions.")
		assert.NotContains(t, string(b1), `"cache_control"`)
		assert.Contains(t, string(b1), "## Notes you saved")
		assert.NotContains(t, f.headers[0].Get("Anthropic-Beta"), "extended-cache-ttl-2025-04-11")
	})

	t.Run("5m explicit matches default", func(t *testing.T) {
		f, opts := newFake(t, jsonReply(message("end_turn", `{"type":"text","text":"ok"}`)))
		m := mustAnthropicModel(t, config.AnthropicConfig{APIKey: "sk-ant-test", CacheTTL: "5m"}, "claude-opus-5", opts...)
		_, err := collectResponses(t, m, mkReq("Static only."), false)
		require.NoError(t, err)
		sys, _ := json.Marshal(f.requests[0]["system"])
		assert.Contains(t, string(sys), `"cache_control":{"type":"ephemeral"}`)
		assert.NotContains(t, string(sys), `"ttl"`)
		assert.NotContains(t, f.headers[0].Get("Anthropic-Beta"), "extended-cache-ttl-2025-04-11")
	})

	t.Run("1h sets monotonic TTL and extended-cache-ttl beta", func(t *testing.T) {
		f, opts := newFake(t, jsonReply(message("end_turn", `{"type":"text","text":"ok"}`)))
		m := mustAnthropicModel(t, config.AnthropicConfig{APIKey: "sk-ant-test", CacheTTL: "1h"}, "claude-opus-5", opts...)
		_, err := collectResponses(t, m, mkReq(sysWithTail), false)
		require.NoError(t, err)

		toolsRaw, _ := json.Marshal(f.requests[0]["tools"])
		assert.Contains(t, string(toolsRaw), `"cache_control":{"ttl":"1h","type":"ephemeral"}`)

		sysBlocks, ok := f.requests[0]["system"].([]any)
		require.True(t, ok)
		require.Len(t, sysBlocks, 2)
		b0, _ := json.Marshal(sysBlocks[0])
		b1, _ := json.Marshal(sysBlocks[1])
		assert.Contains(t, string(b0), `"cache_control":{"ttl":"1h","type":"ephemeral"}`)
		assert.NotContains(t, string(b1), `"cache_control"`)

		// Conversation history uses 5m ephemeral (no "1h" ttl) for monotonic TTL ordering.
		msgs, ok := f.requests[0]["messages"].([]any)
		require.True(t, ok)
		m1, _ := json.Marshal(msgs[1])
		assert.Contains(t, string(m1), `"cache_control":{"type":"ephemeral"}`)
		assert.NotContains(t, string(m1), `"1h"`)

		betaHeader := f.headers[0].Get("Anthropic-Beta")
		assert.Contains(t, betaHeader, "extended-cache-ttl-2025-04-11")
		assert.Equal(t, 1, strings.Count(betaHeader, "extended-cache-ttl-2025-04-11"))
	})

	t.Run("off omits all cache_control breakpoints", func(t *testing.T) {
		f, opts := newFake(t, jsonReply(message("end_turn", `{"type":"text","text":"ok"}`)))
		m := mustAnthropicModel(t, config.AnthropicConfig{APIKey: "sk-ant-test", CacheTTL: "off"}, "claude-opus-5", opts...)
		_, err := collectResponses(t, m, mkReq(sysWithTail), false)
		require.NoError(t, err)
		raw, _ := json.Marshal(f.requests[0])
		assert.NotContains(t, string(raw), `"cache_control"`)
		assert.NotContains(t, f.headers[0].Get("Anthropic-Beta"), "extended-cache-ttl-2025-04-11")
	})

	t.Run("invalid cache_ttl fails", func(t *testing.T) {
		_, err := newAnthropicModel(context.Background(), config.AnthropicConfig{CacheTTL: "2h"}, "claude-opus-5")
		assert.ErrorContains(t, err, "unknown [llm.anthropic] cache_ttl")
	})
}

func TestAnthropicCacheLastStableTurnSkipsVolatileToolResults(t *testing.T) {
	toolUseBlock := func(id, name string) anthropic.BetaContentBlockParamUnion {
		return anthropic.BetaContentBlockParamUnion{
			OfToolUse: &anthropic.BetaToolUseBlockParam{ID: id, Name: name, Input: map[string]any{}},
		}
	}

	for _, volatileTool := range []string{"run_shell_command", "manage_background_process", "web_fetch"} {
		t.Run("skips "+volatileTool, func(t *testing.T) {
			msgs := []anthropic.BetaMessageParam{
				{Role: anthropic.BetaMessageParamRoleUser, Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaTextBlock("run cmd")}},
				{Role: anthropic.BetaMessageParamRoleAssistant, Content: []anthropic.BetaContentBlockParamUnion{toolUseBlock("tu_1", volatileTool)}},
				{Role: anthropic.BetaMessageParamRoleUser, Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaToolResultBlock("tu_1", "big volatile output", false)}},
				{Role: anthropic.BetaMessageParamRoleAssistant, Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaTextBlock("done")}},
			}
			cacheLastStableTurn(msgs)
			m1, _ := json.Marshal(msgs[1])
			m2, _ := json.Marshal(msgs[2])
			assert.Contains(t, string(m1), `"cache_control":{"type":"ephemeral"}`, "breakpoint should step back to msgs[len-3]")
			assert.NotContains(t, string(m2), `"cache_control"`, "volatile tool_result should not carry cache_control")
		})
	}

	t.Run("does not skip non-volatile tool", func(t *testing.T) {
		msgs := []anthropic.BetaMessageParam{
			{Role: anthropic.BetaMessageParamRoleUser, Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaTextBlock("read file")}},
			{Role: anthropic.BetaMessageParamRoleAssistant, Content: []anthropic.BetaContentBlockParamUnion{toolUseBlock("tu_1", "read_file")}},
			{Role: anthropic.BetaMessageParamRoleUser, Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaToolResultBlock("tu_1", "file contents", false)}},
			{Role: anthropic.BetaMessageParamRoleAssistant, Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaTextBlock("done")}},
		}
		cacheLastStableTurn(msgs)
		m1, _ := json.Marshal(msgs[1])
		m2, _ := json.Marshal(msgs[2])
		assert.NotContains(t, string(m1), `"cache_control"`)
		assert.Contains(t, string(m2), `"cache_control":{"type":"ephemeral"}`)
	})

	t.Run("does not skip mixed volatile and non-volatile", func(t *testing.T) {
		msgs := []anthropic.BetaMessageParam{
			{Role: anthropic.BetaMessageParamRoleUser, Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaTextBlock("both")}},
			{Role: anthropic.BetaMessageParamRoleAssistant, Content: []anthropic.BetaContentBlockParamUnion{
				toolUseBlock("tu_1", "run_shell_command"),
				toolUseBlock("tu_2", "read_file"),
			}},
			{Role: anthropic.BetaMessageParamRoleUser, Content: []anthropic.BetaContentBlockParamUnion{
				anthropic.NewBetaToolResultBlock("tu_1", "out", false),
				anthropic.NewBetaToolResultBlock("tu_2", "file", false),
			}},
			{Role: anthropic.BetaMessageParamRoleAssistant, Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaTextBlock("done")}},
		}
		cacheLastStableTurn(msgs)
		m2, _ := json.Marshal(msgs[2])
		assert.Contains(t, string(m2), `"cache_control":{"type":"ephemeral"}`)
	})

	t.Run("does not skip when user message has text block too", func(t *testing.T) {
		msgs := []anthropic.BetaMessageParam{
			{Role: anthropic.BetaMessageParamRoleUser, Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaTextBlock("run")}},
			{Role: anthropic.BetaMessageParamRoleAssistant, Content: []anthropic.BetaContentBlockParamUnion{toolUseBlock("tu_1", "run_shell_command")}},
			{Role: anthropic.BetaMessageParamRoleUser, Content: []anthropic.BetaContentBlockParamUnion{
				anthropic.NewBetaToolResultBlock("tu_1", "out", false),
				anthropic.NewBetaTextBlock("follow up"),
			}},
			{Role: anthropic.BetaMessageParamRoleAssistant, Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaTextBlock("done")}},
		}
		cacheLastStableTurn(msgs)
		m2, _ := json.Marshal(msgs[2])
		assert.Contains(t, string(m2), `"cache_control":{"type":"ephemeral"}`)
	})

	t.Run("isVolatileToolResultMsg edge cases", func(t *testing.T) {
		assert.False(t, isVolatileToolResultMsg(
			anthropic.BetaMessageParam{Role: anthropic.BetaMessageParamRoleAssistant},
			anthropic.BetaMessageParam{Role: anthropic.BetaMessageParamRoleAssistant, Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaToolResultBlock("tu_1", "x", false)}},
		))
		assert.False(t, isVolatileToolResultMsg(
			anthropic.BetaMessageParam{Role: anthropic.BetaMessageParamRoleAssistant, Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaTextBlock("no tools")}},
			anthropic.BetaMessageParam{Role: anthropic.BetaMessageParamRoleUser, Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaToolResultBlock("tu_1", "x", false)}},
		))
	})
}
