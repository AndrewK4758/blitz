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

package config

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// validAPI is api provider settings that pass Check, for cases to break.
func validAPI() APIConfig {
	return APIConfig{
		BaseURL:     "https://gateway.example.com",
		Headers:     map[string]string{"X-Api-Key": TokenPlaceholder},
		TokenScript: "echo t",
	}
}

// Check refuses each of MDL-100's broken settings, naming the rule.
func TestAPIConfigCheck(t *testing.T) {
	cases := map[string]struct {
		edit func(*APIConfig)
		want string // "" for valid
	}{
		"valid":                    {func(*APIConfig) {}, ""},
		"static headers, no token": {func(a *APIConfig) { a.Headers = map[string]string{"X-Tenant": "t"}; a.TokenScript = "" }, ""},
		"token in the path":        {func(a *APIConfig) { a.BaseURL = "https://g.example.com/v1/" + TokenPlaceholder }, ""},
		"token in the query":       {func(a *APIConfig) { a.BaseURL = "https://g.example.com/?k=" + TokenPlaceholder }, ""},
		"python":                   {func(a *APIConfig) { a.TokenScriptLanguage = ScriptPython }, ""},
		"typescript":               {func(a *APIConfig) { a.TokenScriptLanguage = ScriptTypeScript }, ""},
		"no base URL":              {func(a *APIConfig) { a.BaseURL = "" }, "needs a base_url"},
		"relative URL":             {func(a *APIConfig) { a.BaseURL = "/responses" }, "isn't an absolute http or https URL"},
		"other scheme":             {func(a *APIConfig) { a.BaseURL = "ftp://g.example.com" }, "isn't an absolute http or https URL"},
		"token in the host":        {func(a *APIConfig) { a.BaseURL = "https://" + TokenPlaceholder + ".example.com" }, "not its host"},
		"token in the user":        {func(a *APIConfig) { a.BaseURL = "https://" + TokenPlaceholder + "@g.example.com" }, "not its host"},
		"no headers":               {func(a *APIConfig) { a.Headers = nil }, "at least one header"},
		"bad header name":          {func(a *APIConfig) { a.Headers["X Api"] = "v" }, "isn't a valid HTTP header name"},
		"same header twice":        {func(a *APIConfig) { a.Headers["x-api-key"] = "v" }, "are the same header"},
		"line break in a value":    {func(a *APIConfig) { a.Headers["X-Tenant"] = "a\r\nX-Evil: 1" }, "has a line break"},
		"placeholder, no script":   {func(a *APIConfig) { a.TokenScript = "  " }, "has no token_script"},
		"script nothing uses":      {func(a *APIConfig) { a.Headers = map[string]string{"X-Tenant": "t"} }, "no header or base_url uses"},
		"unknown language":         {func(a *APIConfig) { a.TokenScriptLanguage = "ruby" }, `token_script_language "ruby"`},
		// Each model's API, each API's path, the model list (MDL-114–114).
		"apis and paths": {func(a *APIConfig) {
			a.APIs = map[string]string{"glm-5": GatewayMessages, "*": GatewayChatCompletions}
			a.Paths = map[string]string{GatewayMessages: "/v1/messages", GatewayVertex: "/v1/projects/p/locations/global/publishers/google/models/{model}:{method}"}
			a.ModelsPath = "/v1/models"
		}, ""},
		"no list":               {func(a *APIConfig) { a.ModelsPath = NoModelsList }, ""},
		"unknown API":           {func(a *APIConfig) { a.APIs = map[string]string{"m": "grpc"} }, `"m"'s API "grpc" isn't one of responses, chat_completions, messages, gemini, vertex`},
		"path for no API":       {func(a *APIConfig) { a.Paths = map[string]string{"grpc": "/x"} }, `paths: "grpc" isn't an API`},
		"relative path":         {func(a *APIConfig) { a.Paths = map[string]string{GatewayResponses: "responses"} }, "must start with /"},
		"path with a query":     {func(a *APIConfig) { a.Paths = map[string]string{GatewayResponses: "/r?x=1"} }, "a path alone"},
		"token in a path":       {func(a *APIConfig) { a.Paths = map[string]string{GatewayResponses: "/" + TokenPlaceholder} }, "can't use {{TOKEN_SCRIPT}}"},
		"unknown fill-in":       {func(a *APIConfig) { a.Paths = map[string]string{GatewayChatCompletions: "/{deployment}/chat"} }, "{deployment} isn't something Blitz fills in ({model})"},
		"method beyond Google":  {func(a *APIConfig) { a.Paths = map[string]string{GatewayMessages: "/{method}"} }, "{method} isn't something Blitz fills in ({model})"},
		"Google without method": {func(a *APIConfig) { a.Paths = map[string]string{GatewayGemini: "/models/{model}"} }, ""},
		"Google, a fixed path":  {func(a *APIConfig) { a.Paths = map[string]string{GatewayVertex: "/gemini/generate"} }, ""},
		"relative models path":  {func(a *APIConfig) { a.ModelsPath = "models" }, "models_path \"models\" must start with / (a path under base_url) or be an http or https URL"},
		// Another server's list, with its own headers (MDL-115).
		"models URL":                {func(a *APIConfig) { a.ModelsPath = "https://catalog.example.com/v1/models?k=" + TokenPlaceholder }, ""},
		"models URL, token in host": {func(a *APIConfig) { a.ModelsPath = "https://" + TokenPlaceholder + ".example.com/models" }, "models_path can use {{TOKEN_SCRIPT}} only in its path or query"},
		"models URL, no host":       {func(a *APIConfig) { a.ModelsPath = "https:///models" }, "isn't a path starting with / or an absolute http or https URL"},
		"models URL, fragment":      {func(a *APIConfig) { a.ModelsPath = "https://c.example.com/models#x" }, "has a fragment"},
		"models headers":            {func(a *APIConfig) { a.ModelsHeaders = map[string]string{"Authorization": "Bearer " + TokenPlaceholder} }, ""},
		"bad models header":         {func(a *APIConfig) { a.ModelsHeaders = map[string]string{"X Bad": "v"} }, `models_headers "X Bad" isn't a valid HTTP header name`},
		"models header line break":  {func(a *APIConfig) { a.ModelsHeaders = map[string]string{"X-A": "a\nb"} }, `models_headers "X-A"'s value has a line break`},
		"only the list uses the token": {func(a *APIConfig) {
			a.Headers = map[string]string{"X-Tenant": "t"}
			a.ModelsHeaders = map[string]string{"Authorization": TokenPlaceholder}
		}, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			a := validAPI()
			tc.edit(&a)
			err := a.Check()
			if tc.want == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

// The language defaults to shell; the placeholder is found in headers and
// the URL.
func TestAPIConfigHelpers(t *testing.T) {
	assert.Equal(t, ScriptShell, APIConfig{}.Language())
	assert.Equal(t, ScriptPython, APIConfig{TokenScriptLanguage: ScriptPython}.Language())
	assert.False(t, APIConfig{Headers: map[string]string{"A": "b"}}.UsesToken())
	assert.True(t, APIConfig{Headers: map[string]string{"A": "Bearer " + TokenPlaceholder}}.UsesToken(), "inside a longer value")
	assert.True(t, APIConfig{BaseURL: "https://g/" + TokenPlaceholder}.UsesToken())
}

// A model's API is the settings' (by name, then "*"), else its name's; a
// path is the settings', else the API's default; the list is at /models
// unless it's none (MDL-114–114).
func TestAPIConfigRoutes(t *testing.T) {
	guessed := APIConfig{}
	for model, want := range map[string]string{
		"claude-sonnet-5-5":                                            GatewayMessages,
		"Claude-Opus-5":                                                GatewayMessages,
		"anthropic/claude-opus-4-7":                                    GatewayMessages,
		"anthropic/claude-opus-4.7":                                    GatewayMessages,
		"us.anthropic.claude-sonnet-4-6-v1:0":                          GatewayMessages,
		"eu.anthropic.claude-opus-4-7-v1:0":                            GatewayMessages,
		"global.anthropic.claude-opus-4-1-20250805-v1:0":               GatewayMessages,
		"anthropic.claude-3-5-sonnet":                                  GatewayMessages,
		"bedrock/us.anthropic.claude-opus-4-7-v1:0":                    GatewayMessages,
		"vertex_ai/claude-opus-4-7@20260101":                           GatewayMessages,
		"gemini-3-pro":                                                 GatewayGemini,
		"google/gemini-2.5-pro":                                        GatewayGemini,
		"vertex/gemini-3-pro":                                          GatewayGemini,
		"models/gemini-3-pro":                                          GatewayGemini,
		"projects/p/locations/l/publishers/google/models/gemini-3-pro": GatewayGemini,
		"gpt-6-luna":                                                   GatewayResponses,
		"openai/gpt-5.4":                                               GatewayResponses,
		"azure/gpt-5":                                                  GatewayResponses,
		"llama-4":                                                      GatewayResponses,
	} {
		assert.Equal(t, want, guessed.APIOf(model), model)
	}
	set := APIConfig{APIs: map[string]string{"claude-sonnet-5-5": GatewayChatCompletions, "*": GatewayVertex}}
	assert.Equal(t, GatewayChatCompletions, set.APIOf("claude-sonnet-5-5"))
	assert.Equal(t, GatewayVertex, set.APIOf("gpt-6-luna"), "*: every other model")

	assert.Equal(t, "/responses", guessed.PathOf(GatewayMessages), "Claude's go where the others' do")
	assert.Equal(t, "/chat/completions", guessed.PathOf(GatewayChatCompletions))
	assert.Equal(t, "/v1/messages", APIConfig{Paths: map[string]string{GatewayMessages: "/v1/messages"}}.PathOf(GatewayMessages))

	assert.Equal(t, "/models", guessed.ModelsURLPath())
	assert.Equal(t, "/v1/models", APIConfig{ModelsPath: "/v1/models"}.ModelsURLPath())
	assert.Empty(t, APIConfig{ModelsPath: NoModelsList}.ModelsURLPath())
}

// The model list's URL and headers (MDL-114, MDL-115): a path is under
// base_url, with its query, signed as the gateway's calls are unless
// models_headers says; another server's URL gets models_headers alone,
// never the gateway's.
func TestAPIConfigModelsList(t *testing.T) {
	gateway := map[string]string{"X-Api-Key": TokenPlaceholder}
	own := map[string]string{"Authorization": "Bearer " + TokenPlaceholder}
	tests := []struct {
		name        string
		base, where string
		modelsHdrs  map[string]string
		wantURL     string
		wantHeaders map[string]string
	}{
		{"default path", "https://g.example.com/gw/?tenant=r", "", nil, "https://g.example.com/gw/models?tenant=r", gateway},
		{"a path, its own headers", "https://g.example.com/gw", "/v1/models", own, "https://g.example.com/gw/v1/models", own},
		{"the gateway's server by URL", "https://g.example.com/gw", "https://G.example.com/catalog", nil, "https://G.example.com/catalog", gateway},
		{"another server", "https://g.example.com/gw", "https://catalog.example.com/models?k=" + TokenPlaceholder, nil, "https://catalog.example.com/models?k=" + TokenPlaceholder, nil},
		{"another port", "https://g.example.com", "https://g.example.com:8443/models", nil, "https://g.example.com:8443/models", nil},
		{"another server, its own headers", "https://g.example.com/gw", "https://catalog.example.com/models", own, "https://catalog.example.com/models", own},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := APIConfig{BaseURL: tc.base, ModelsPath: tc.where, Headers: gateway, ModelsHeaders: tc.modelsHdrs, TokenScript: "echo t", TokenScriptLanguage: ScriptPython}
			list, ok := a.ModelsList()
			require.True(t, ok)
			assert.Equal(t, tc.wantURL, list.BaseURL)
			assert.Equal(t, tc.wantHeaders, list.Headers)
			assert.Equal(t, "echo t", list.TokenScript, "the gateway's script: its token")
			assert.Equal(t, ScriptPython, list.Language())
		})
	}
	_, ok := APIConfig{BaseURL: "https://g.example.com", ModelsPath: NoModelsList}.ModelsList()
	assert.False(t, ok, "none")
	_, ok = APIConfig{}.ModelsList()
	assert.False(t, ok, "no base_url")
	assert.True(t, APIConfig{ModelsPath: "https://c/?k=" + TokenPlaceholder}.UsesToken(), "the list's URL")
	assert.True(t, APIConfig{ModelsHeaders: own}.UsesToken(), "the list's headers")
}

// SetProvider writes the api provider's settings; Describe shows them with
// header values withheld; a header saved without a value keeps its own.
func TestSetProviderAPI(t *testing.T) {
	keysEnv(t)
	save := func(s APIProviderSettings) error {
		_, err := SetProvider("", "", ProviderChoice{Provider: "api", Model: "gpt-5", API: &s})
		return err
	}
	require.NoError(t, save(APIProviderSettings{
		BaseURL:             " https://gateway.example.com ",
		TokenScript:         "curl -s https://auth.example.com/token\n| jq -r .token",
		TokenScriptLanguage: ScriptShell,
		Headers: []APIHeader{
			{Name: "Authorization", Value: "Bearer " + TokenPlaceholder},
			{Name: "X-Api-Key", Value: TokenPlaceholder},
			{Name: "X-Tenant", Value: "secret-tenant"},
			{Name: "X.Odd", Value: "quoted key"},
		},
	}))
	cfg, err := Load("")
	require.NoError(t, err)
	assert.Equal(t, "api", cfg.LLM.Provider)
	assert.Equal(t, "gpt-5", cfg.ModelName())
	assert.Equal(t, "https://gateway.example.com", cfg.LLM.API.BaseURL, "trimmed")
	assert.Equal(t, "curl -s https://auth.example.com/token\n| jq -r .token", cfg.LLM.API.TokenScript, "a multi-line script round-trips")
	assert.Equal(t, map[string]string{"Authorization": "Bearer " + TokenPlaceholder, "X-Api-Key": TokenPlaceholder, "X-Tenant": "secret-tenant", "X.Odd": "quoted key"}, cfg.LLM.API.Headers)

	info, err := Describe("", "")
	require.NoError(t, err)
	assert.Equal(t, "https://gateway.example.com", info.API.BaseURL)
	assert.Equal(t, ScriptShell, info.API.TokenScriptLanguage)
	assert.Equal(t, []APIHeaderInfo{
		{Name: "Authorization", Value: "Bearer " + TokenPlaceholder, HasValue: true},
		{Name: "X-Api-Key", Value: TokenPlaceholder, HasValue: true},
		{Name: "X-Tenant", HasValue: true},
		{Name: "X.Odd", HasValue: true},
	}, info.API.Headers, "only values using the token are shown, with the text around it")

	t.Run("each model's API, the paths and the list", func(t *testing.T) {
		require.NoError(t, save(APIProviderSettings{
			BaseURL: "https://gateway.example.com", TokenScript: "echo t",
			Headers:    []APIHeader{{Name: "X-Api-Key", Value: TokenPlaceholder}, {Name: "X-Tenant"}},
			ModelsPath: " /v1/models ",
			APIs:       map[string]string{"claude-sonnet-4.5": GatewayMessages, "*": GatewayChatCompletions, " ": GatewayGemini},
			Paths:      map[string]string{GatewayMessages: "/v1/messages", GatewayGemini: ""},
		}))
		cfg, err := Load("")
		require.NoError(t, err)
		assert.Equal(t, "/v1/models", cfg.LLM.API.ModelsPath)
		assert.Equal(t, map[string]string{"claude-sonnet-4.5": GatewayMessages, "*": GatewayChatCompletions}, cfg.LLM.API.APIs, "a model name with a dot, and *, are quoted keys; empty ones dropped")
		assert.Equal(t, map[string]string{GatewayMessages: "/v1/messages"}, cfg.LLM.API.Paths)
		info, err := Describe("", "")
		require.NoError(t, err)
		assert.Equal(t, "/v1/models", info.API.ModelsPath)
		assert.Equal(t, cfg.LLM.API.APIs, info.API.APIs)
		assert.Equal(t, cfg.LLM.API.Paths, info.API.Paths)

		// Another server's list, with headers of its own (MDL-115): saved,
		// described as the gateway's are, values withheld but the token's.
		require.NoError(t, save(APIProviderSettings{
			BaseURL: "https://gateway.example.com", TokenScript: "echo t",
			Headers:       []APIHeader{{Name: "X-Api-Key", Value: TokenPlaceholder}, {Name: "X-Tenant"}},
			ModelsPath:    "https://catalog.example.com/v1/models",
			ModelsHeaders: []APIHeader{{Name: "Authorization", Value: "Bearer " + TokenPlaceholder}, {Name: "X-Catalog", Value: "secret-catalog"}},
		}))
		cfg, err = Load("")
		require.NoError(t, err)
		assert.Equal(t, "https://catalog.example.com/v1/models", cfg.LLM.API.ModelsPath)
		assert.Equal(t, map[string]string{"Authorization": "Bearer " + TokenPlaceholder, "X-Catalog": "secret-catalog"}, cfg.LLM.API.ModelsHeaders)
		info, err = Describe("", "")
		require.NoError(t, err)
		assert.Equal(t, []APIHeaderInfo{{Name: "Authorization", Value: "Bearer " + TokenPlaceholder, HasValue: true}, {Name: "X-Catalog", HasValue: true}}, info.API.ModelsHeaders)
		// One left without a value keeps its own; one left out is removed.
		require.NoError(t, save(APIProviderSettings{
			BaseURL: "https://gateway.example.com", TokenScript: "echo t",
			Headers:       []APIHeader{{Name: "X-Api-Key", Value: TokenPlaceholder}, {Name: "X-Tenant"}},
			ModelsPath:    "https://catalog.example.com/v1/models",
			ModelsHeaders: []APIHeader{{Name: "X-Catalog"}},
		}))
		cfg, err = Load("")
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"X-Catalog": "secret-catalog"}, cfg.LLM.API.ModelsHeaders)
		assert.ErrorContains(t, save(APIProviderSettings{
			BaseURL: "https://gateway.example.com", TokenScript: "echo t",
			Headers:       []APIHeader{{Name: "X-Api-Key", Value: TokenPlaceholder}},
			ModelsHeaders: []APIHeader{{Name: "X-New"}},
		}), `models_headers "X-New" needs a value`)

		// Saving again replaces them: what's left out is removed.
		require.NoError(t, save(APIProviderSettings{
			BaseURL: "https://gateway.example.com", TokenScript: "echo t",
			Headers: []APIHeader{{Name: "X-Api-Key", Value: TokenPlaceholder}, {Name: "X-Tenant"}},
			APIs:    map[string]string{"*": GatewayResponses},
		}))
		cfg, err = Load("")
		require.NoError(t, err)
		assert.Empty(t, cfg.LLM.API.ModelsPath)
		assert.Equal(t, map[string]string{"*": GatewayResponses}, cfg.LLM.API.APIs)
		assert.Empty(t, cfg.LLM.API.Paths)
	})

	t.Run("empty value keeps it, missing header is removed", func(t *testing.T) {
		require.NoError(t, save(APIProviderSettings{
			BaseURL:     "https://gateway.example.com",
			TokenScript: "echo t",
			Headers:     []APIHeader{{Name: "X-Api-Key", Value: TokenPlaceholder}, {Name: "X-Tenant"}},
		}))
		cfg, err := Load("")
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"X-Api-Key": TokenPlaceholder, "X-Tenant": "secret-tenant"}, cfg.LLM.API.Headers)
		assert.Empty(t, cfg.LLM.API.TokenScriptLanguage, "\"\" removes the language: shell")
	})

	refused := map[string]struct {
		choice ProviderChoice
		want   string
	}{
		"new header without a value": {ProviderChoice{Provider: "api", API: &APIProviderSettings{
			BaseURL: "https://g.example.com", Headers: []APIHeader{{Name: "X-New"}}}}, `header "X-New" needs a value`},
		"header twice": {ProviderChoice{Provider: "api", API: &APIProviderSettings{
			BaseURL: "https://g.example.com", Headers: []APIHeader{{Name: "A", Value: "1"}, {Name: "A", Value: "2"}}}}, "given twice"},
		"settings that can't build": {ProviderChoice{Provider: "api", API: &APIProviderSettings{
			BaseURL: "https://g.example.com", Headers: []APIHeader{{Name: "A", Value: TokenPlaceholder}}}}, "has no token_script"},
		"an API that isn't": {ProviderChoice{Provider: "api", API: &APIProviderSettings{
			BaseURL: "https://g.example.com", Headers: []APIHeader{{Name: "A", Value: "1"}}, APIs: map[string]string{"m": "soap"}}}, `"m"'s API "soap"`},
		"another provider": {ProviderChoice{Provider: "openai", API: &APIProviderSettings{}}, "need provider api"},
		"a key":            {ProviderChoice{Provider: "api", Key: "k"}, "takes an API key"},
	}
	for name, tc := range refused {
		t.Run(name, func(t *testing.T) {
			before, err := os.ReadFile(info.Path)
			require.NoError(t, err)
			_, err = SetProvider("", "", tc.choice)
			assert.ErrorContains(t, err, tc.want)
			after, err := os.ReadFile(info.Path)
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after), "a refused change was written")
		})
	}
}

// The api and enterprise providers are valid in llm.provider and named in its errors.
func TestAPIProviderIsValid(t *testing.T) {
	assert.True(t, ValidProvider("api"))
	assert.True(t, ValidProvider("enterprise"))
	keysEnv(t)
	_, err := SetValue("", "", "llm.provider", "nope")
	assert.ErrorContains(t, err, "antigravity or claude-acp")
	_, err = SetAPIKey("", "", "api", "k")
	assert.Error(t, err, "the api provider takes no key")
}
