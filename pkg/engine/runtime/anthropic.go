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
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"slices"
	"strings"
	"sync"

	"cloud.google.com/go/auth/oauth2adapt"
	"github.com/anthropics/anthropic-sdk-go"
	anthropicconfig "github.com/anthropics/anthropic-sdk-go/config"
	"github.com/anthropics/anthropic-sdk-go/lib/betafallback"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/anthropics/anthropic-sdk-go/packages/param"
	"github.com/anthropics/anthropic-sdk-go/shared/constant"
	"github.com/anthropics/anthropic-sdk-go/vertex"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/pdftext"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// DefaultAnthropicModel is used when no model is configured for the provider.
const DefaultAnthropicModel = "claude-opus-5"

const (
	anthropicDefaultMaxTokens = 16000
	// redactedPrefix marks a redacted_thinking block stored in a genai
	// ThoughtSignature, so it can be sent back unchanged.
	redactedPrefix = "redacted:"
)

// anthropicModel adapts the Claude Messages API to the ADK model.LLM
// interface, translating genai contents, tools and usage both ways.
type anthropicModel struct {
	client    anthropic.Client
	name      string
	fallbacks string // "default", "off", or a model ID
	cacheTTL  string // "", "5m", "1h", or "off"
	// clientFallback means refusals are retried client-side (Vertex AI, which
	// has no server-side fallback), each session keeping the model that
	// accepted in its own state.
	clientFallback bool
	states         sync.Map // session ID → *betafallback.BetaFallbackState
	// authHint says what to check when the API refuses the credentials,
	// for how this model signs in ("": [llm.anthropic]'s API key).
	authHint string
}

// defaultClientFallback is the fallback for fallbacks = "default" where
// it's done client-side: the Opus before Claude 5, which the server's
// default chain also falls back to.
const defaultClientFallback = "claude-opus-4-8"

// clientFallbackChain is the client-side chain for a fallbacks setting on
// model name: none when off, or when it would fall back to itself.
func clientFallbackChain(fb, name string) []anthropic.BetaFallbackParam {
	switch fb {
	case "off":
		return nil
	case "default":
		fb = defaultClientFallback
	}
	if fb == "" || fb == name {
		return nil
	}
	return []anthropic.BetaFallbackParam{{Model: fb}}
}

// fallbackState is the client-side fallback state of ctx's session (the
// ADK passes the invocation to the model), so a session that fell back
// stays on the fallback, and other sessions don't.
func (m *anthropicModel) fallbackState(ctx context.Context) option.RequestOption {
	st, _ := m.states.LoadOrStore(adkSessionID(ctx), &betafallback.BetaFallbackState{})
	return betafallback.WithBetaFallbackState(st.(*betafallback.BetaFallbackState))
}

// requestOptions are a call's options: the session's fallback state when
// refusals are retried client-side.
func (m *anthropicModel) requestOptions(ctx context.Context) []option.RequestOption {
	if !m.clientFallback {
		return nil
	}
	return []option.RequestOption{m.fallbackState(ctx)}
}

// newAnthropicModel builds the adapter. With auth = "oauth" it uses an `ant
// auth login` profile (the one named, else ant's active one) and nothing
// from the environment, so a stray ANTHROPIC_API_KEY can't take its place.
// With auth = "adc" it runs on Vertex AI with Application Default
// Credentials, where server-side refusal fallback doesn't exist: refusals
// are retried client-side instead (the SDK's betafallback middleware, a
// state per session). Otherwise, with no api_key the SDK resolves credentials itself
// (ANTHROPIC_API_KEY, ANTHROPIC_AUTH_TOKEN, `ant auth login` profiles,
// workload identity).
func newAnthropicModel(ctx context.Context, cfg config.AnthropicConfig, name string, opts ...option.RequestOption) (*anthropicModel, error) {
	switch cfg.CacheTTL {
	case "", "5m", "1h", "off":
	default:
		return nil, fmt.Errorf("unknown [llm.anthropic] cache_ttl %q (5m, 1h or off)", cfg.CacheTTL)
	}
	fb := cmp.Or(cfg.Fallbacks, "default")
	clientFB := false
	switch cfg.Auth {
	case "", config.AuthAPIKey:
		switch {
		case cfg.APIKey != "":
			opts = append(opts, option.WithAPIKey(cfg.APIKey))
		case cfg.APIKeyCommand != "":
			k, key, err := commandKeyNow(ctx, cfg.APIKeyCommand, cfg.APIKeyTTL)
			if err != nil {
				return nil, fmt.Errorf("[llm.anthropic] %w", err)
			}
			opts = append(opts, option.WithAPIKey(key), option.WithMiddleware(func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
				key, err := k.get(req.Context())
				if err != nil {
					return nil, err
				}
				req.Header.Set("X-Api-Key", key)
				return next(req)
			}))
		}
	case config.AuthOAuth:
		profile, err := anthropicProfile(cfg)
		if err != nil {
			return nil, err
		}
		opts = append(opts, option.WithoutEnvironmentDefaults(), option.WithConfig(profile))
	case config.AuthADC:
		vertexOpts, err := claudeOnVertex(ctx, cfg)
		if err != nil {
			return nil, err
		}
		// The fallback wraps Vertex's middleware, which moves the model
		// from the body into the path: a retry's model must reach it.
		if chain := clientFallbackChain(fb, cmp.Or(name, DefaultAnthropicModel)); chain != nil {
			opts = append(opts, option.WithMiddleware(betafallback.BetaRefusalFallbackMiddleware(chain)))
			clientFB = true
		}
		opts = append(opts, vertexOpts...)
		fb = "off"
	default:
		return nil, fmt.Errorf("unknown [llm.anthropic] auth %q (api_key, oauth or adc)", cfg.Auth)
	}
	if cfg.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(cfg.BaseURL))
	}
	if name == "" {
		name = DefaultAnthropicModel
	}
	return &anthropicModel{client: anthropic.NewClient(opts...), name: name, fallbacks: fb, cacheTTL: cfg.CacheTTL, clientFallback: clientFB, authHint: anthropicAuthHint(cfg)}, nil
}

// claudeOnVertex are the client options for Claude on Vertex AI: the
// Application Default Credentials (found here, so that missing ones fail
// the model's build instead of panicking in the SDK's WithGoogleAuth),
// the project and location, and the quota project to bill. They come
// after the HTTP client, which the SDK then wraps rather than replaces.
func claudeOnVertex(ctx context.Context, cfg config.AnthropicConfig) ([]option.RequestOption, error) {
	project, location, err := vertexPlace("anthropic", cfg.ProjectID, cfg.Location)
	if err != nil {
		return nil, err
	}
	creds, err := googleCredentials()
	if err != nil {
		return nil, fmt.Errorf("claude on Vertex AI with Application Default Credentials: %w (sign in with `gcloud auth application-default login` on the machine running Blitz)", err)
	}
	opts := []option.RequestOption{vertex.WithCredentials(ctx, location, project, oauth2adapt.Oauth2CredentialsFromAuthCredentials(creds))}
	if quota, err := creds.QuotaProjectID(ctx); err == nil && quota != "" {
		opts = append(opts, option.WithHeader("X-Goog-User-Project", quota))
	}
	return opts, nil
}

// anthropicProfile loads the `ant auth login` profile Claude signs in with.
func anthropicProfile(cfg config.AnthropicConfig) (*anthropicconfig.Config, error) {
	dir, name := cfg.OAuthProfile()
	profile, err := anthropicconfig.LoadProfile(dir, name)
	if err != nil {
		return nil, fmt.Errorf("no Anthropic OAuth profile %q (sign in with `ant auth login`): %w", name, err)
	}
	return profile, nil
}

func (m *anthropicModel) Name() string { return m.name }

func (m *anthropicModel) Capabilities() model.Capabilities {
	return model.Capabilities{AcceptsOutputSchemaAndTools: true}
}

// GenerateContent sends one request. When streaming, text arrives as partial
// responses followed by one complete, non-partial response (the same shape
// the Gemini model produces), which is what the engine persists. A request
// the SDK won't send unstreamed (max_tokens a reply could take more than ten
// minutes to fill, as with a large thinking budget) is streamed anyway, with
// only the complete response given back.
func (m *anthropicModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		params, err := m.buildParams(req, effortFrom(ctx))
		if err != nil {
			yield(nil, err)
			return
		}
		opts := m.requestOptions(ctx)
		if _, long := anthropic.CalculateNonStreamingTimeout(int(params.MaxTokens), params.Model, opts); !stream && long == nil {
			msg, err := m.client.Beta.Messages.New(ctx, params, opts...)
			if err != nil {
				yield(nil, anthropicError(err, m.authHint))
				return
			}
			yield(messageToResponse(msg), nil)
			return
		}

		s := m.client.Beta.Messages.NewStreaming(ctx, params, opts...)
		defer s.Close()
		var msg anthropic.BetaMessage
		for s.Next() {
			ev := s.Current()
			if err := msg.Accumulate(ev); err != nil {
				yield(nil, fmt.Errorf("anthropic stream: %w", err))
				return
			}
			if delta, ok := ev.AsAny().(anthropic.BetaRawContentBlockDeltaEvent); ok && stream {
				if td, ok := delta.Delta.AsAny().(anthropic.BetaTextDelta); ok && td.Text != "" {
					partial := &model.LLMResponse{Content: genai.NewContentFromText(td.Text, genai.RoleModel), Partial: true}
					if !yield(partial, nil) {
						return
					}
				}
			}
		}
		if err := s.Err(); err != nil {
			yield(nil, anthropicError(err, m.authHint))
			return
		}
		yield(messageToResponse(&msg), nil)
	}
}

// supportsSampling reports whether a model accepts temperature. Current
// models (Opus 5, Sonnet 5, Fable, Opus 4.7+, Sonnet 4.7+) reject sampling
// parameters with a 400, so only older families receive them.
func supportsSampling(model string) bool {
	model = canonicalModel(model) // Bedrock's and Vertex AI's IDs too (spec_056 CA-10)
	for _, p := range []string{
		"claude-haiku-4-5",
		"claude-sonnet-4-6", "claude-opus-4-6",
		"claude-sonnet-4-5", "claude-opus-4-5",
		"claude-opus-4-1",
		"claude-sonnet-4-0", "claude-sonnet-4-2025",
		"claude-opus-4-0", "claude-opus-4-2025",
		"claude-3",
	} {
		if strings.HasPrefix(model, p) {
			return true
		}
	}
	return false
}

// supportsFallbacks reports whether server-side refusal fallback applies.
func supportsFallbacks(model string) bool {
	model = canonicalModel(model)
	return strings.HasPrefix(model, "claude-opus-5") || strings.HasPrefix(model, "claude-fable-5")
}

// supportsEffort reports whether a model takes output_config.effort (the
// Claude 4.5 generation's Opus and later).
func supportsEffort(model string) bool {
	model = canonicalModel(model)
	for _, p := range []string{"claude-opus-4-5", "claude-opus-4-6", "claude-sonnet-4-6", "claude-opus-4-7", "claude-opus-4-8"} {
		if strings.HasPrefix(model, p) {
			return true
		}
	}
	return !supportsSampling(model) && strings.HasPrefix(model, "claude-")
}

// supportsThinking reports whether a model has extended thinking (Claude
// 3.7 Sonnet and later).
func supportsThinking(model string) bool {
	model = canonicalModel(model)
	for _, p := range []string{"claude-3-5", "claude-3-haiku", "claude-3-opus", "claude-3-sonnet"} {
		if strings.HasPrefix(model, p) {
			return false
		}
	}
	return strings.HasPrefix(model, "claude-")
}

// adaptiveThinking reports whether a model thinks adaptively and refuses a
// thinking budget (budget_tokens): the current models (Opus 4.7 and later,
// Sonnet 5, Fable), which also refuse sampling parameters.
func adaptiveThinking(model string) bool {
	return supportsThinking(model) && !supportsSampling(model)
}

// alwaysThinks reports whether a model refuses to have thinking turned off
// (Opus 5.5, Fable).
func alwaysThinks(model string) bool {
	model = canonicalModel(model)
	return strings.HasPrefix(model, "claude-opus-5-5") || strings.HasPrefix(model, "claude-fable")
}

// budgetEffort is the effort a thinking budget stands for, on models that
// take an effort instead of a budget.
func budgetEffort(budget int64) anthropic.BetaOutputConfigEffort {
	switch {
	case budget <= 4096:
		return anthropic.BetaOutputConfigEffortLow
	case budget <= 16384:
		return anthropic.BetaOutputConfigEffortMedium
	case budget <= 65536:
		return anthropic.BetaOutputConfigEffortHigh
	}
	return anthropic.BetaOutputConfigEffortMax
}

// anthropicEfforts maps Blitz's efforts to Claude's (which have no minimal;
// Implements: TIER-12).
var anthropicEfforts = map[string]anthropic.BetaOutputConfigEffort{
	"minimal": anthropic.BetaOutputConfigEffortLow, "low": anthropic.BetaOutputConfigEffortLow,
	"medium": anthropic.BetaOutputConfigEffortMedium, "high": anthropic.BetaOutputConfigEffortHigh,
	"xhigh": anthropic.BetaOutputConfigEffortXhigh, "max": anthropic.BetaOutputConfigEffortMax,
}

// minThinkingBudget is the smallest budget Claude accepts.
const minThinkingBudget = 1024

// staticCacheControl returns the cache_control parameter for static blocks
// (tools and static system prefix), or ok=false when caching is disabled.
func (m *anthropicModel) staticCacheControl() (anthropic.BetaCacheControlEphemeralParam, bool) {
	if m.cacheTTL == "off" {
		return anthropic.BetaCacheControlEphemeralParam{}, false
	}
	cc := anthropic.NewBetaCacheControlEphemeralParam()
	if m.cacheTTL == "1h" {
		cc.TTL = anthropic.BetaCacheControlEphemeralTTLTTL1h
	}
	return cc, true
}

// historyCacheControl returns the cache_control parameter for conversation
// history (always 5m ephemeral so TTLs remain monotonic with 1h static blocks
// and rapidly changing turns avoid 1h write surcharges), or ok=false when off.
func (m *anthropicModel) historyCacheControl() (anthropic.BetaCacheControlEphemeralParam, bool) {
	if m.cacheTTL == "off" {
		return anthropic.BetaCacheControlEphemeralParam{}, false
	}
	return anthropic.NewBetaCacheControlEphemeralParam(), true
}

// mutableSystemHeadings mark the start of the tail Blitz appends to a system
// prompt whose contents can change across turns or sessions (saved notes,
// personality, communication style, reply locale). Splitting before the
// earliest heading lets Anthropic cache the static prefix independently.
var mutableSystemHeadings = []string{
	"\n\n## Notes you saved in earlier sessions of this workspace",
	"\n\n## Your personality",
	"\n\n## Communication style",
	"\n\nReply in ",
}

func splitSystemPrompt(sys string) (static, dynamic string) {
	cut := -1
	for _, h := range mutableSystemHeadings {
		if i := strings.Index(sys, h); i >= 0 && (cut < 0 || i < cut) {
			cut = i
		}
	}
	if cut <= 0 {
		return sys, ""
	}
	return sys[:cut], strings.TrimPrefix(sys[cut:], "\n\n")
}

func (m *anthropicModel) buildParams(req *model.LLMRequest, effort string) (anthropic.BetaMessageNewParams, error) {
	p := anthropic.BetaMessageNewParams{Model: m.name, MaxTokens: anthropicDefaultMaxTokens}
	if req.Model != "" {
		p.Model = req.Model
	}
	cfg := req.Config
	if cfg != nil {
		if cfg.MaxOutputTokens > 0 {
			p.MaxTokens = int64(cfg.MaxOutputTokens)
		}
		if cfg.Temperature != nil && supportsSampling(string(p.Model)) {
			p.Temperature = anthropic.Float(float64(*cfg.Temperature))
		}
		if sys := contentText(cfg.SystemInstruction); sys != "" {
			// Split the system prompt into its stable static prefix (cached)
			// and any mutable tail (notes, personality, style, locale) so
			// changes to the tail do not invalidate the cached prefix.
			static, dynamic := splitSystemPrompt(sys)
			first := anthropic.BetaTextBlockParam{Text: static}
			if cc, ok := m.staticCacheControl(); ok {
				first.CacheControl = cc
			}
			if dynamic != "" {
				p.System = []anthropic.BetaTextBlockParam{first, {Text: dynamic}}
			} else {
				p.System = []anthropic.BetaTextBlockParam{first}
			}
		}
		// Reasoning: the effort level, and a thinking budget (which must be
		// below max_tokens, and rules out temperature). Models that think
		// adaptively take no budget: a budget turns adaptive thinking on,
		// at the effort it stands for unless one is set.
		if e, ok := anthropicEfforts[effort]; ok && supportsEffort(string(p.Model)) {
			p.OutputConfig.Effort = e
		}
		if tc := cfg.ThinkingConfig; tc != nil && tc.ThinkingBudget != nil && supportsThinking(string(p.Model)) {
			switch b := int64(*tc.ThinkingBudget); {
			case b == 0 && alwaysThinks(string(p.Model)):
				// Refused; the settings wrapper reports it unsupported.
			case b == 0:
				p.Thinking = anthropic.BetaThinkingConfigParamUnion{OfDisabled: &anthropic.BetaThinkingConfigDisabledParam{}}
			case adaptiveThinking(string(p.Model)):
				p.Thinking = anthropic.BetaThinkingConfigParamUnion{OfAdaptive: &anthropic.BetaThinkingConfigAdaptiveParam{}}
				if p.OutputConfig.Effort == "" {
					p.OutputConfig.Effort = budgetEffort(b)
				}
			case b > 0:
				b = max(b, minThinkingBudget)
				p.Thinking = anthropic.BetaThinkingConfigParamUnion{OfEnabled: &anthropic.BetaThinkingConfigEnabledParam{BudgetTokens: b}}
				if p.MaxTokens <= b {
					p.MaxTokens = b + anthropicDefaultMaxTokens
				}
			}
		}
		if p.Thinking.OfEnabled != nil || p.Thinking.OfAdaptive != nil || p.OutputConfig.Effort != "" {
			p.Temperature = param.Opt[float64]{}
		}
		tools, err := convertTools(cfg.Tools)
		if err != nil {
			return p, err
		}
		if cc, ok := m.staticCacheControl(); ok {
			cacheLastToolWith(tools, cc)
		}
		p.Tools = tools
		for _, kind := range builtinKinds(cfg) {
			switch kind {
			case ptWebFetch:
				p.Betas = append(p.Betas, "web-fetch-2025-09-10")
			case ptCodeExecution:
				p.Betas = append(p.Betas, "code-execution-2025-08-25")
			}
		}
	}

	msgs, err := convertContents(req.Contents)
	if err != nil {
		return p, err
	}
	if len(msgs) == 0 {
		return p, errors.New("anthropic: request has no messages")
	}
	if cc, ok := m.historyCacheControl(); ok {
		cacheLastStableTurnWith(msgs, cc)
	}
	p.Messages = msgs

	if m.cacheTTL == "1h" && !slices.Contains(p.Betas, anthropic.AnthropicBetaExtendedCacheTTL2025_04_11) {
		p.Betas = append(p.Betas, anthropic.AnthropicBetaExtendedCacheTTL2025_04_11)
	}

	switch fb := m.fallbacks; {
	case fb == "off" || !supportsFallbacks(string(p.Model)):
	case fb == "default":
		p.Betas = append(p.Betas, anthropic.AnthropicBetaServerSideFallback2026_07_01)
		p.Fallbacks = anthropic.BetaFallbacksParamUnion{OfDefault: constant.ValueOf[constant.Default]()}
	default:
		p.Betas = append(p.Betas, anthropic.AnthropicBetaServerSideFallback2026_06_01)
		p.Fallbacks = anthropic.BetaFallbacksParamUnion{OfBetaFallbackArray: []anthropic.BetaFallbackParam{{Model: fb}}}
	}
	return p, nil
}

func contentText(c *genai.Content) string {
	if c == nil {
		return ""
	}
	var parts []string
	for _, p := range c.Parts {
		if p != nil && p.Text != "" && !p.Thought {
			parts = append(parts, p.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// convertContents maps genai contents to Messages API turns. Consecutive
// contents with the same role are merged, which also keeps all parallel
// tool results in one user message as the API expects.
func convertContents(contents []*genai.Content) ([]anthropic.BetaMessageParam, error) {
	var out []anthropic.BetaMessageParam
	for _, c := range contents {
		if c == nil {
			continue
		}
		role := anthropic.BetaMessageParamRoleUser
		if c.Role == genai.RoleModel {
			role = anthropic.BetaMessageParamRoleAssistant
		}
		var blocks []anthropic.BetaContentBlockParamUnion
		for _, p := range c.Parts {
			if p == nil {
				continue
			}
			switch {
			case p.ToolCall != nil || p.ToolResponse != nil:
				// Claude's own server tool blocks, as it sent them (spec_056
				// CA-82); another model's reach here as client calls.
				var block anthropic.BetaContentBlockParamUnion
				if role == anthropic.BetaMessageParamRoleAssistant && len(p.ThoughtSignature) > 0 && json.Unmarshal(p.ThoughtSignature, &block) == nil {
					blocks = append(blocks, block)
				}
			case p.Thought:
				// Thinking blocks go back unchanged (signature intact) so tool
				// loops with thinking keep working; unsigned ones are dropped.
				if role != anthropic.BetaMessageParamRoleAssistant || len(p.ThoughtSignature) == 0 {
					continue
				}
				sig := string(p.ThoughtSignature)
				if strings.HasPrefix(sig, redactedPrefix) {
					blocks = append(blocks, anthropic.NewBetaRedactedThinkingBlock(strings.TrimPrefix(sig, redactedPrefix)))
				} else {
					blocks = append(blocks, anthropic.NewBetaThinkingBlock(sig, p.Text))
				}
			case p.FunctionCall != nil:
				args := p.FunctionCall.Args
				if args == nil {
					args = map[string]any{}
				}
				blocks = append(blocks, anthropic.NewBetaToolUseBlock(p.FunctionCall.ID, args, p.FunctionCall.Name))
			case p.FunctionResponse != nil:
				blocks = append(blocks, toolResult(p.FunctionResponse))
			case p.InlineData != nil && p.InlineData.MIMEType == pdftext.MIME:
				// A PDF right after a tool result belongs to that result
				// (view_document); elsewhere it is a document block.
				doc := pdfDocument(p.InlineData)
				if n := len(blocks); n > 0 && blocks[n-1].OfToolResult != nil {
					tr := blocks[n-1].OfToolResult
					tr.Content = append(tr.Content, anthropic.BetaToolResultBlockParamContentUnion{OfDocument: doc.OfDocument})
					continue
				}
				blocks = append(blocks, doc)
			case p.InlineData != nil:
				img, ok := imageSource(p.InlineData)
				if !ok {
					blocks = append(blocks, anthropic.NewBetaTextBlock(fmt.Sprintf("[%s attachment omitted: unsupported type]", p.InlineData.MIMEType)))
					continue
				}
				// An image right after a tool result belongs to that result
				// (view_image); elsewhere it is a plain image block.
				if n := len(blocks); n > 0 && blocks[n-1].OfToolResult != nil {
					tr := blocks[n-1].OfToolResult
					tr.Content = append(tr.Content, anthropic.BetaToolResultBlockParamContentUnion{OfImage: &anthropic.BetaImageBlockParam{
						Source: anthropic.BetaImageBlockParamSourceUnion{OfBase64: &img}}})
					continue
				}
				blocks = append(blocks, anthropic.NewBetaImageBlock(img))
			case p.Text != "":
				blocks = append(blocks, anthropic.NewBetaTextBlock(p.Text))
			}
		}
		if len(blocks) == 0 {
			continue
		}
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Content = append(out[n-1].Content, blocks...)
			continue
		}
		out = append(out, anthropic.BetaMessageParam{Role: role, Content: blocks})
	}
	if len(out) > 0 && out[0].Role != anthropic.BetaMessageParamRoleUser {
		return nil, errors.New("anthropic: conversation must start with a user message")
	}
	return out, nil
}

// cacheLastTool places an ephemeral cache_control breakpoint on the last
// tool declaration so the tool prefix is cached independently of the system
// prompt and conversation history (Implements: MDL-21a, CA-28).
func cacheLastTool(tools []anthropic.BetaToolUnionParam) {
	cacheLastToolWith(tools, anthropic.NewBetaCacheControlEphemeralParam())
}

func cacheLastToolWith(tools []anthropic.BetaToolUnionParam, cc anthropic.BetaCacheControlEphemeralParam) {
	if len(tools) == 0 {
		return
	}
	t := &tools[len(tools)-1]
	switch {
	case t.OfTool != nil:
		t.OfTool.CacheControl = cc
	case t.OfWebSearchTool20250305 != nil:
		t.OfWebSearchTool20250305.CacheControl = cc
	case t.OfWebFetchTool20250910 != nil:
		t.OfWebFetchTool20250910.CacheControl = cc
	case t.OfCodeExecutionTool20250825 != nil:
		t.OfCodeExecutionTool20250825.CacheControl = cc
	}
}

// volatileTools are single-use / prunable tools whose large outputs should
// not be anchored at the rolling cache breakpoint when a prior stable turn
// is available.
var volatileTools = map[string]bool{
	"run_shell_command":         true,
	"manage_background_process": true,
	"web_fetch":                 true,
}

// isVolatileToolResultMsg reports whether msg is a user message whose blocks
// are exclusively tool_result blocks matching volatile tool_use blocks in prev.
func isVolatileToolResultMsg(prev, msg anthropic.BetaMessageParam) bool {
	if msg.Role != anthropic.BetaMessageParamRoleUser || len(msg.Content) == 0 {
		return false
	}
	toolNames := map[string]string{}
	for _, b := range prev.Content {
		if b.OfToolUse != nil && b.OfToolUse.ID != "" {
			toolNames[b.OfToolUse.ID] = b.OfToolUse.Name
		}
	}
	if len(toolNames) == 0 {
		return false
	}
	for _, b := range msg.Content {
		if b.OfToolResult == nil {
			return false
		}
		name, ok := toolNames[b.OfToolResult.ToolUseID]
		if !ok || !volatileTools[name] {
			return false
		}
	}
	return true
}

// cacheLastStableTurn places an ephemeral cache_control breakpoint on the
// last cacheable block of the conversation's last stable turn (the
// second-to-last message, when len(msgs) >= 2), so earlier turns and tool
// results are read from the prompt cache as the conversation grows
// (Implements: MDL-21a, CA-28). When len(msgs) >= 4 and msgs[len(msgs)-2]
// contains exclusively volatile tool results, it anchors on msgs[len(msgs)-3]
// instead.
func cacheLastStableTurn(msgs []anthropic.BetaMessageParam) {
	cacheLastStableTurnWith(msgs, anthropic.NewBetaCacheControlEphemeralParam())
}

func cacheLastStableTurnWith(msgs []anthropic.BetaMessageParam, cc anthropic.BetaCacheControlEphemeralParam) {
	if len(msgs) < 2 {
		return
	}
	target := len(msgs) - 2
	if len(msgs) >= 4 && isVolatileToolResultMsg(msgs[target-1], msgs[target]) {
		target--
	}
	content := msgs[target].Content
	for i := len(content) - 1; i >= 0; i-- {
		b := &content[i]
		switch {
		case b.OfText != nil:
			b.OfText.CacheControl = cc
			return
		case b.OfToolUse != nil:
			b.OfToolUse.CacheControl = cc
			return
		case b.OfToolResult != nil:
			b.OfToolResult.CacheControl = cc
			return
		case b.OfImage != nil:
			b.OfImage.CacheControl = cc
			return
		case b.OfDocument != nil:
			b.OfDocument.CacheControl = cc
			return
		}
	}
}

// imageSource converts inline image bytes; other media types aren't
// accepted as images by the API.
func imageSource(b *genai.Blob) (anthropic.BetaBase64ImageSourceParam, bool) {
	mt := anthropic.BetaBase64ImageSourceMediaType(b.MIMEType)
	switch mt {
	case anthropic.BetaBase64ImageSourceMediaTypeImageJPEG, anthropic.BetaBase64ImageSourceMediaTypeImagePNG,
		anthropic.BetaBase64ImageSourceMediaTypeImageGIF, anthropic.BetaBase64ImageSourceMediaTypeImageWebP:
		return anthropic.BetaBase64ImageSourceParam{Data: base64.StdEncoding.EncodeToString(b.Data), MediaType: mt}, true
	}
	return anthropic.BetaBase64ImageSourceParam{}, false
}

// pdfDocument is a document block for inline PDF bytes.
func pdfDocument(b *genai.Blob) anthropic.BetaContentBlockParamUnion {
	return anthropic.NewBetaDocumentBlock(anthropic.BetaBase64PDFSourceParam{Data: base64.StdEncoding.EncodeToString(b.Data)})
}

// toolResult encodes an ADK function response. Tools report failures in an
// "error" field, which becomes an error tool_result so the model sees it.
func toolResult(fr *genai.FunctionResponse) anthropic.BetaContentBlockParamUnion {
	body, err := json.Marshal(fr.Response)
	if err != nil {
		body = []byte(fmt.Sprintf(`{"error":%q}`, err.Error()))
	}
	isErr := false
	if msg, ok := fr.Response["error"].(string); ok && msg != "" {
		isErr = true
	}
	return anthropic.NewBetaToolResultBlock(fr.ID, string(body), isErr)
}

// convertTools maps function declarations to tools with JSON Schema input.
func convertTools(tools []*genai.Tool) ([]anthropic.BetaToolUnionParam, error) {
	var out []anthropic.BetaToolUnionParam
	for _, t := range tools {
		if t == nil {
			continue
		}
		// The provider's own tools (spec_056 CA-80): genai's built-in
		// fields, as Anthropic's server tools.
		switch {
		case t.GoogleSearch != nil:
			out = append(out, anthropic.BetaToolUnionParam{OfWebSearchTool20250305: &anthropic.BetaWebSearchTool20250305Param{}})
		case t.URLContext != nil:
			out = append(out, anthropic.BetaToolUnionParam{OfWebFetchTool20250910: &anthropic.BetaWebFetchTool20250910Param{}})
		case t.CodeExecution != nil:
			out = append(out, anthropic.BetaToolUnionParam{OfCodeExecutionTool20250825: &anthropic.BetaCodeExecutionTool20250825Param{}})
		}
		for _, fd := range t.FunctionDeclarations {
			if fd == nil {
				continue
			}
			schema, err := declarationSchema(fd)
			if err != nil {
				return nil, fmt.Errorf("tool %s: %w", fd.Name, err)
			}
			tp := anthropic.BetaToolParam{Name: fd.Name, InputSchema: toInputSchema(schema)}
			if fd.Description != "" {
				tp.Description = anthropic.String(fd.Description)
			}
			out = append(out, anthropic.BetaToolUnionParam{OfTool: &tp})
		}
	}
	return out, nil
}

// declarationSchema returns a JSON Schema object for a declaration, using
// the raw JSON schema when present and converting genai.Schema otherwise.
func declarationSchema(fd *genai.FunctionDeclaration) (map[string]any, error) {
	var src any = fd.ParametersJsonSchema
	if src == nil && fd.Parameters != nil {
		src = genaiSchemaToJSON(fd.Parameters)
	}
	if src == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}, nil
	}
	raw, err := json.Marshal(src)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("schema is not an object: %w", err)
	}
	return m, nil
}

func toInputSchema(m map[string]any) anthropic.BetaToolInputSchemaParam {
	s := anthropic.BetaToolInputSchemaParam{Properties: m["properties"], ExtraFields: map[string]any{}}
	if s.Properties == nil {
		s.Properties = map[string]any{}
	}
	if req, ok := m["required"].([]any); ok {
		for _, r := range req {
			if name, ok := r.(string); ok {
				s.Required = append(s.Required, name)
			}
		}
	}
	for k, v := range m {
		switch k {
		case "type", "properties", "required", "$schema":
		default:
			s.ExtraFields[k] = v
		}
	}
	return s
}

// genaiSchemaToJSON converts genai's Schema (upper-case OpenAPI types) to
// standard JSON Schema.
func genaiSchemaToJSON(s *genai.Schema) map[string]any {
	if s == nil {
		return nil
	}
	out := map[string]any{}
	if s.Type != "" {
		out["type"] = strings.ToLower(string(s.Type))
	}
	if s.Description != "" {
		out["description"] = s.Description
	}
	if len(s.Enum) > 0 {
		out["enum"] = s.Enum
	}
	if s.Format != "" {
		out["format"] = s.Format
	}
	if s.Items != nil {
		out["items"] = genaiSchemaToJSON(s.Items)
	}
	if len(s.Properties) > 0 {
		props := map[string]any{}
		for k, v := range s.Properties {
			props[k] = genaiSchemaToJSON(v)
		}
		out["properties"] = props
	}
	if len(s.Required) > 0 {
		out["required"] = s.Required
	}
	if s.Nullable != nil && *s.Nullable {
		if t, ok := out["type"].(string); ok {
			out["type"] = []string{t, "null"}
		}
	}
	return out
}

// messageToResponse converts a Messages API response to an ADK response.
func messageToResponse(msg *anthropic.BetaMessage) *model.LLMResponse {
	content := &genai.Content{Role: genai.RoleModel}
	var cites []Citation
	var unshown []map[string]any
	for i, block := range msg.Content {
		switch b := block.AsAny().(type) {
		case anthropic.BetaTextBlock:
			if b.Text != "" {
				content.Parts = append(content.Parts, &genai.Part{Text: b.Text})
			}
			cites = append(cites, anthropicCitations(b)...)
		case anthropic.BetaServerToolUseBlock:
			content.Parts = append(content.Parts, anthropicServerToolUse(b))
		case anthropic.BetaThinkingBlock:
			content.Parts = append(content.Parts, &genai.Part{Text: b.Thinking, Thought: true, ThoughtSignature: []byte(b.Signature)})
		case anthropic.BetaRedactedThinkingBlock:
			content.Parts = append(content.Parts, &genai.Part{Thought: true, ThoughtSignature: []byte(redactedPrefix + b.Data)})
		case anthropic.BetaToolUseBlock:
			args := map[string]any{}
			var bad error
			if raw := b.JSON.Input.Raw(); raw != "" {
				bad = json.Unmarshal([]byte(raw), &args)
			}
			// A call the reply stopped in (max_tokens; a stream's cut-off
			// input becomes {}) isn't run with arguments it never
			// finished: the reply says so.
			if bad != nil || msg.StopReason == anthropic.BetaStopReasonMaxTokens && i == len(msg.Content)-1 {
				content.Parts = append(content.Parts, &genai.Part{Text: fmt.Sprintf("\n\n(The call to %s was cut off before its arguments were complete, so it wasn't run.)", b.Name)})
				continue
			}
			content.Parts = append(content.Parts, &genai.Part{FunctionCall: &genai.FunctionCall{ID: b.ID, Name: b.Name, Args: args}})
		default:
			if p := anthropicServerToolResult(block.Type, block.RawJSON()); p != nil {
				content.Parts = append(content.Parts, p) // a server tool's call or result (CA-82)
			} else {
				// A block Blitz has no form for: kept with the answer and
				// noted (spec_056 CA-30).
				var raw map[string]any
				_ = json.Unmarshal([]byte(block.RawJSON()), &raw)
				unshown = append(unshown, map[string]any{"type": string(block.Type), "raw": raw})
			}
		}
	}

	resp := &model.LLMResponse{Content: content, TurnComplete: true, ModelVersion: string(msg.Model)}
	switch msg.StopReason {
	case anthropic.BetaStopReasonMaxTokens:
		resp.FinishReason = genai.FinishReasonMaxTokens
	case anthropic.BetaStopReasonRefusal:
		resp.FinishReason = genai.FinishReasonSafety
		note := "The model declined to continue this request."
		if cat := string(msg.StopDetails.Category); cat != "" {
			note += " (" + cat + ")"
		}
		resp.ErrorCode, resp.ErrorMessage = "refusal", note
		content.Parts = append(content.Parts, &genai.Part{Text: "\n\n" + note})
	default:
		resp.FinishReason = genai.FinishReasonStop
	}
	if len(content.Parts) == 0 {
		// The engine expects content on a final response.
		content.Parts = []*genai.Part{{Text: ""}}
	}

	u := msg.Usage
	prompt := u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
	resp.CustomMetadata = map[string]any{CacheWriteTokensKey: u.CacheCreationInputTokens}
	attachUnshown(resp, unshown)
	resp.UsageMetadata = &genai.GenerateContentResponseUsageMetadata{
		PromptTokenCount:        int32(prompt),
		CachedContentTokenCount: int32(u.CacheReadInputTokens),
		CandidatesTokenCount:    int32(u.OutputTokens),
		TotalTokenCount:         int32(prompt + u.OutputTokens),
	}
	addCitations(resp, cites)
	countRequests(resp, ptWebSearch, int(u.ServerToolUse.WebSearchRequests))
	countRequests(resp, ptWebFetch, int(u.ServerToolUse.WebFetchRequests))
	code := 0
	for _, p := range content.Parts {
		if p.ToolCall != nil && p.PartMetadata[providerToolKey] == ptCodeExecution {
			code++
		}
	}
	countRequests(resp, ptCodeExecution, code)
	return resp
}

// anthropicAuthHint is what to check when Anthropic refuses cfg's
// credentials.
func anthropicAuthHint(cfg config.AnthropicConfig) string {
	switch cfg.Auth {
	case config.AuthOAuth:
		return "sign in again with ant auth login ([llm.anthropic] auth = \"oauth\")"
	case config.AuthADC:
		return "check Google Cloud's credentials (gcloud auth application-default login) and the Vertex AI project"
	}
	if cfg.APIKey == "" && cfg.APIKeyCommand != "" {
		return "check llm.anthropic.api_key_command"
	}
	return ""
}

// anthropicError adds the status code to API errors for clearer messages;
// a refused sign-in says what to check (hint, else the API key).
func anthropicError(err error, hint string) error {
	if hint == "" {
		hint = "check llm.anthropic.api_key or ANTHROPIC_API_KEY"
	}
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case 401, 403:
			return fmt.Errorf("anthropic: authentication failed (%d); %s: %w", apiErr.StatusCode, hint, err)
		case 429:
			if q := asQuota(err); q != err {
				return fmt.Errorf("anthropic: %w", q)
			}
			return fmt.Errorf("anthropic: rate limited (429): %w", err)
		default:
			return fmt.Errorf("anthropic: API error (%d): %w", apiErr.StatusCode, err)
		}
	}
	return fmt.Errorf("anthropic: %w", err)
}
