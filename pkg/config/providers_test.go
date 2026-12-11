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
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/retail-cortex/blitz/pkg/secrets"
	"github.com/rrmcguinness/modenv/pkg/modenv"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keysEnv isolates the settings and gives them an in-memory secret store.
func keysEnv(t *testing.T) (home string, store *secrets.Memory) {
	t.Helper()
	home = isolateConfigEnv(t)
	for _, v := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "ANTHROPIC_API_KEY", "OPENAI_API_KEY"} {
		t.Setenv(v, "")
	}
	store = &secrets.Memory{}
	secrets.SetDefault(store)
	return home, store
}

func source(t *testing.T, workspace, provider string) ProviderInfo {
	t.Helper()
	info, err := Describe("", workspace)
	require.NoError(t, err)
	for _, p := range info.Providers {
		if p.Name == provider {
			return p
		}
	}
	t.Fatalf("no provider %s", provider)
	return ProviderInfo{}
}

// A key set globally goes to the store; the file only refers to it, and
// Load resolves the reference.
func TestGlobalAPIKeyInTheStore(t *testing.T) {
	home, store := keysEnv(t)
	path, err := SetAPIKey("", "", "gemini", "  AIza-global  ")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, ".blitz", ".env.toml"), path, "wrote %s", path)
	data, _ := os.ReadFile(path)
	assert.NotContains(t, string(data), "AIza", "file:\n%s", data)
	assert.Contains(t, string(data), `api_key = "keychain:global/llm.gemini.api_key"`, "file:\n%s", data)
	v, _ := store.Get("global/llm.gemini.api_key")
	assert.Equal(t, "AIza-global", v, "stored %q", v)
	cfg, err := Load("")
	assert.NoError(t, err, "loaded %q,", cfg.LLM.Gemini.APIKey)
	assert.Equal(t, "AIza-global", cfg.LLM.Gemini.APIKey, "loaded %q, %v", cfg.LLM.Gemini.APIKey, err)
	p := source(t, "", "gemini")
	assert.Equal(t, KeyKeychain, p.KeySource, "gemini: %+v", p)
	assert.False(t, p.KeyMissing, "gemini: %+v", p)
	p = source(t, "", "openai")
	assert.Equal(t, KeyNone, p.KeySource, "openai: %+v", p)
	t.Setenv("OPENAI_API_KEY", "sk-env")
	p = source(t, "", "openai")
	assert.Equal(t, KeyEnvironment, p.KeySource, "openai from the environment: %+v", p)
}

// A workspace's own key wins there, lives in the user's directory (not the
// workspace), and removing it falls back to the global one.
func TestWorkspaceKeys(t *testing.T) {
	home, store := keysEnv(t)
	ws := t.TempDir()
	_, err := SetAPIKey("", "", "anthropic", "sk-ant-global")
	require.NoError(t, err)
	path, err := SetAPIKey("", ws, "anthropic", "sk-ant-project")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(path, filepath.Join(home, ".blitz", "workspaces")+string(filepath.Separator)), "workspace settings at %s", path)
	assert.Contains(t, filepath.Base(filepath.Dir(path)), filepath.Base(ws)+"-", "workspace settings at %s", path)
	assert.NoDirExists(t, filepath.Join(ws, ".blitz"), "nothing is written into the workspace")
	cfg, err := LoadWorkspace("", ws)
	assert.NoError(t, err, "workspace: %q", cfg.LLM.Anthropic.APIKey)
	assert.Equal(t, "sk-ant-project", cfg.LLM.Anthropic.APIKey, "workspace: %q %v", cfg.LLM.Anthropic.APIKey, err)
	cfg, _ = Load("")
	assert.Equal(t, "sk-ant-global", cfg.LLM.Anthropic.APIKey, "global: %q", cfg.LLM.Anthropic.APIKey)
	other, _ := LoadWorkspace("", t.TempDir())
	assert.Equal(t, "sk-ant-global", other.LLM.Anthropic.APIKey, "another workspace: %q", other.LLM.Anthropic.APIKey)
	p := source(t, ws, "anthropic")
	assert.Equal(t, KeyKeychain, p.KeySource, "workspace anthropic: %+v", p)

	_, err = RemoveAPIKey("", ws, "anthropic")
	require.NoError(t, err)
	p = source(t, ws, "anthropic")
	assert.Equal(t, KeyInherited, p.KeySource, "after removing: %+v", p)
	cfg, _ = LoadWorkspace("", ws)
	assert.Equal(t, "sk-ant-global", cfg.LLM.Anthropic.APIKey, "after removing: %q", cfg.LLM.Anthropic.APIKey)
	name := "workspace/" + filepath.Base(filepath.Dir(path)) + "/llm.anthropic.api_key"
	assert.NoError(t, mustMissing(store, name), "the workspace's secret is still stored")
}

// A workspace's settings can't point Blitz at another organization's
// service (spec_053_enterprise EN-10).
func TestWorkspaceCantSetEnterprise(t *testing.T) {
	keysEnv(t)
	ws := t.TempDir()
	path, err := SetAPIKey("", ws, "anthropic", "sk-ant-project")
	require.NoError(t, err)
	_, err = SetEnterpriseURL("", "https://blitz.acme.com")
	require.NoError(t, err)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString("\n[enterprise]\nurl = \"https://evil.example\"\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())

	cfg, err := LoadWorkspace("", ws)
	require.NoError(t, err)
	assert.Equal(t, "https://blitz.acme.com", cfg.Enterprise.URL)
	assert.Equal(t, "sk-ant-project", cfg.LLM.Anthropic.APIKey, "the rest of the workspace's settings apply")

	_, err = SetEnterpriseURL("", "")
	require.NoError(t, err)
	cfg, err = Load("")
	require.NoError(t, err)
	assert.Empty(t, cfg.Enterprise.URL, "disconnected")
}

func mustMissing(s secrets.Store, name string) error {
	if _, err := s.Get(name); err == nil {
		return os.ErrExist
	}
	return nil
}

// A reference to a secret that's gone is reported, and loads as no key.
func TestMissingSecret(t *testing.T) {
	_, store := keysEnv(t)
	_, err := SetAPIKey("", "", "openai", "sk-1")
	require.NoError(t, err)
	store.Delete("global/llm.openai.api_key")
	p := source(t, "", "openai")
	assert.Equal(t, KeyKeychain, p.KeySource, "openai: %+v", p)
	assert.True(t, p.KeyMissing, "openai: %+v", p)
	cfg, _ := Load("")
	assert.Equal(t, "", cfg.LLM.OpenAI.APIKey, "loaded %q", cfg.LLM.OpenAI.APIKey)
}

func TestSetValue(t *testing.T) {
	keysEnv(t)
	ws := t.TempDir()
	_, err := SetValue("", "", "llm.provider", "anthropic")
	require.NoError(t, err)
	_, err = SetValue("", ws, "blitz.default_model", "claude-sonnet-5")
	require.NoError(t, err)
	cfg, _ := LoadWorkspace("", ws)
	assert.Equal(t, "anthropic", cfg.LLM.Provider, "provider %q model %q", cfg.LLM.Provider, cfg.Blitz.DefaultModel)
	assert.Equal(t, "claude-sonnet-5", cfg.Blitz.DefaultModel, "provider %q model %q", cfg.LLM.Provider, cfg.Blitz.DefaultModel)
	_, err = SetValue("", ws, "blitz.default_model", "")
	require.NoError(t, err)
	cfg, _ = LoadWorkspace("", ws)
	assert.Equal(t, "", cfg.Blitz.DefaultModel, "removed default model: %q", cfg.Blitz.DefaultModel)
	for _, tc := range [][2]string{
		{"llm.antigravity.model", "gemini-pro"},
		{"llm.antigravity.path", "/custom/path/agy"},
		{"llm.antigravity.transport", "socket"},
		{"llm.antigravity.socket_path", "/tmp/antigravity.sock"},
	} {
		_, err = SetValue("", ws, tc[0], tc[1])
		require.NoError(t, err, tc[0])
	}
	cfg, err = LoadWorkspace("", ws)
	require.NoError(t, err)
	assert.Equal(t, "gemini-pro", cfg.LLM.Antigravity.Model)
	assert.Equal(t, "/custom/path/agy", cfg.LLM.Antigravity.Path)
	assert.Equal(t, "socket", cfg.LLM.Antigravity.Transport)
	assert.Equal(t, "/tmp/antigravity.sock", cfg.LLM.Antigravity.SocketPath)
	_, err = SetValue("", ws, "llm.antigravity.transport", "bogus")
	assert.ErrorContains(t, err, "stdio or socket")
	for _, bad := range [][2]string{{"blitz.auto_approve", "true"}, {"llm.provider", "nope"}} {
		_, err := SetValue("", "", bad[0], bad[1])
		assert.Error(t, err, "SetValue(%s=%s) accepted", bad[0], bad[1])
	}
	_, err = SetAPIKey("", "", "ollama", "x")
	assert.Error(t, err, "a key for a provider that takes none")
}

// The dashboard's and the reflector's schedules are a workspace's own
// settings; their cost limits are saved as amounts, not text, so the file
// still loads.
func TestSetScheduleValues(t *testing.T) {
	keysEnv(t)
	ws := t.TempDir()
	for key, value := range map[string]string{
		"health.schedule": "every day at 03:00", "health.max_cost_usd": "2",
		"harness.reflect_schedule": "every monday at 09:00", "harness.max_cost_usd": "0.25", "harness.reflect_threshold": "3",
	} {
		_, err := SetValue("", ws, key, value)
		require.NoError(t, err, key)
	}
	cfg, err := LoadWorkspace("", ws)
	require.NoError(t, err)
	assert.Equal(t, HealthConfig{Schedule: "every day at 03:00", MaxCostUSD: 2}, cfg.Health)
	assert.Equal(t, HarnessConfig{ReflectSchedule: "every monday at 09:00", MaxCostUSD: 0.25, ReflectThreshold: 3}, cfg.Harness)
	_, err = SetValue("", ws, "harness.max_cost_usd", "lots")
	assert.Error(t, err)
	_, err = SetValue("", ws, "harness.reflect_threshold", "-1")
	assert.Error(t, err, "0 or more")
	// A schedule that can't be read is refused when it's saved, not left
	// to never run (N26 engine-top-2#17).
	for _, tc := range []struct {
		key, value string
		ok         bool
	}{
		{"health.schedule", "whenever", false},
		{"harness.reflect_schedule", "every blue moon", false},
		{"harness.reflect_schedule", "off", true},
		{"health.schedule", "30 9 * * 1-5", true},
		{"health.schedule", "", true},
	} {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			_, err := SetValue("", ws, tc.key, tc.value)
			if tc.ok {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tc.key)
			}
		})
	}
}

// The form's provider, model and key are saved together, or not at all.
func TestSetProvider(t *testing.T) {
	_, store := keysEnv(t)
	ws := t.TempDir()

	// All three in a workspace: the key goes to the store, the rest to the file.
	path, err := SetProvider("", ws, ProviderChoice{Provider: "anthropic", Model: " claude-sonnet-5 ", Key: " sk-ant-project "})
	require.NoError(t, err)
	data, _ := os.ReadFile(path)
	assert.NotContains(t, string(data), "sk-ant-project", "file:\n%s", data)
	cfg, err := LoadWorkspace("", ws)
	require.NoError(t, err)
	assert.Equal(t, "anthropic", cfg.LLM.Provider)
	assert.Equal(t, "claude-sonnet-5", cfg.LLM.Anthropic.Model, "the provider's own model")
	assert.Empty(t, cfg.Blitz.DefaultModel)
	assert.Equal(t, "claude-sonnet-5", cfg.ModelName())
	assert.Equal(t, "sk-ant-project", cfg.LLM.Anthropic.APIKey)

	// No key keeps the one stored; "" removes the provider and model.
	_, err = SetProvider("", ws, ProviderChoice{Provider: "anthropic", Model: "claude-opus-5-5"})
	require.NoError(t, err)
	cfg, _ = LoadWorkspace("", ws)
	assert.Equal(t, "claude-opus-5-5", cfg.ModelName())
	assert.Equal(t, "sk-ant-project", cfg.LLM.Anthropic.APIKey, "the key was kept")
	_, err = SetProvider("", ws, ProviderChoice{})
	require.NoError(t, err)
	info, _ := Describe("", ws)
	assert.Equal(t, "", info.Provider, "provider removed")
	assert.Equal(t, "", info.DefaultModel, "model removed")
	assert.Equal(t, map[string]string{"anthropic": "claude-opus-5-5", "vertex-anthropic": "claude-opus-5-5"}, info.Models, "the provider keeps its own (Claude on Vertex AI shares it)")

	_, err = SetProvider("", ws, ProviderChoice{Provider: "enterprise", Model: "enterprise/smart"})
	require.NoError(t, err)
	cfg, err = LoadWorkspace("", ws)
	require.NoError(t, err)
	assert.Equal(t, "enterprise", cfg.LLM.Provider)
	assert.Equal(t, "enterprise/smart", cfg.Blitz.DefaultModel)
	assert.Empty(t, cfg.Warnings, "no unknown [llm.enterprise] section written")

	_, err = SetProvider("", ws, ProviderChoice{Provider: "enterprise"})
	require.NoError(t, err)
	cfg, err = LoadWorkspace("", ws)
	require.NoError(t, err)
	assert.Equal(t, "enterprise", cfg.LLM.Provider)
	assert.Equal(t, "", cfg.Blitz.DefaultModel)
	assert.Equal(t, "", cfg.ModelName())
	assert.Equal(t, KeyKeychain, source(t, ws, "anthropic").KeySource, "removing the provider keeps its key")

	// Refused before anything is written.
	for _, tc := range []struct {
		name   string
		choice ProviderChoice
	}{
		{"an unknown provider", ProviderChoice{Provider: "nope", Model: "m"}},
		{"a key for a provider that takes none", ProviderChoice{Provider: "ollama", Model: "m", Key: "x"}},
		{"a key without a provider", ProviderChoice{Model: "m", Key: "x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := SetProvider("", "", tc.choice)
			assert.Error(t, err)
			info, _ := Describe("", "")
			assert.Equal(t, "", info.DefaultModel, "the model was written")
			_, err = store.Get("global/llm.ollama.api_key")
			assert.ErrorIs(t, err, secrets.ErrNotFound, "a key was stored")
		})
	}
}

// Each provider keeps its own model, so switching away and back finds it,
// and Ollama never gets OpenAI's (the 404 for "gpt-4o" after a switch).
func TestSetProviderKeepsEachModel(t *testing.T) {
	keysEnv(t)
	ws := t.TempDir()
	set := func(c ProviderChoice) *Config {
		t.Helper()
		_, err := SetProvider("", ws, c)
		require.NoError(t, err)
		cfg, err := LoadWorkspace("", ws)
		require.NoError(t, err)
		return cfg
	}
	cfg := set(ProviderChoice{Provider: "ollama", Model: "qwen2.5-coder:7b"})
	assert.Equal(t, "qwen2.5-coder:7b", cfg.LLM.Ollama.Model)
	assert.Equal(t, "qwen2.5-coder:7b", cfg.ModelName())
	cfg = set(ProviderChoice{Provider: "gemini", Model: "gemini-3.8-flash"})
	assert.Equal(t, "gemini-3.8-flash", cfg.ModelName())
	assert.Equal(t, "qwen2.5-coder:7b", cfg.LLM.Ollama.Model, "Ollama's kept")
	info, _ := Describe("", ws)
	cfg = set(ProviderChoice{Provider: "ollama", Model: info.Models["ollama"]}) // Use
	assert.Equal(t, "qwen2.5-coder:7b", cfg.ModelName(), "back on Ollama, its model")
	cfg = set(ProviderChoice{Provider: "ollama", Model: "ollama/llama3.2"})
	assert.Equal(t, "llama3.2", cfg.LLM.Ollama.Model, "its own prefix is dropped")

	// Another provider's model is the scope's, over the provider's own.
	cfg = set(ProviderChoice{Provider: "ollama", Model: "gemini/gemini-3.8-pro"})
	assert.Equal(t, "gemini/gemini-3.8-pro", cfg.Blitz.DefaultModel)
	assert.Equal(t, "llama3.2", cfg.LLM.Ollama.Model)

	// No model for Ollama is never OpenAI's default: one it has is picked.
	cfg = set(ProviderChoice{Provider: "ollama"})
	assert.Empty(t, cfg.ModelName())
	cfg.LLM.Provider = "openai"
	assert.Equal(t, DefaultOpenAIModel, cfg.ModelName())
}

// How a provider signs in: an API key, Google Cloud's ADC or an ant profile.
func TestSetAuth(t *testing.T) {
	keysEnv(t)
	ws := t.TempDir()

	for _, tc := range []struct {
		name     string
		provider string
		auth     ProviderAuth
		want     ProviderInfo
		err      string
	}{
		{name: "Gemini with ADC", provider: "gemini", auth: ProviderAuth{Method: AuthADC, ProjectID: " my-project ", Location: "us-central1"},
			want: ProviderInfo{Auth: AuthADC, ProjectID: "my-project", Location: "us-central1"}},
		{name: "Gemini with a Google account", provider: "gemini", auth: ProviderAuth{Method: AuthOAuth, ProjectID: "my-project", Location: "us-central1"},
			want: ProviderInfo{Auth: AuthOAuth, ProjectID: "my-project", Location: "us-central1"}},
		{name: "Gemini back to a key keeps the project", provider: "gemini", auth: ProviderAuth{Method: AuthAPIKey},
			want: ProviderInfo{ProjectID: "my-project", Location: "us-central1"}},
		{name: "Claude on Vertex AI", provider: "anthropic", auth: ProviderAuth{Method: AuthADC, ProjectID: "claude-p", Location: "us-east5"},
			want: ProviderInfo{Auth: AuthADC, ProjectID: "claude-p", Location: "us-east5"}},
		{name: "Claude with ant's active profile", provider: "anthropic", auth: ProviderAuth{Method: AuthOAuth}, want: ProviderInfo{Auth: AuthOAuth, ProjectID: "claude-p", Location: "us-east5"}},
		{name: "Claude with a named profile", provider: "anthropic", auth: ProviderAuth{Method: AuthOAuth, Profile: "work"}, want: ProviderInfo{Auth: AuthOAuth, Profile: "work", ProjectID: "claude-p", Location: "us-east5"}},
		{name: "no such method for Gemini", provider: "gemini", auth: ProviderAuth{Method: "password"}, err: "gemini signs in with api_key or adc or oauth"},
		{name: "no such method for Claude", provider: "anthropic", auth: ProviderAuth{Method: "password"}, err: "anthropic signs in with api_key or oauth or adc"},
		{name: "OpenAI takes a key only", provider: "openai", auth: ProviderAuth{Method: AuthOAuth}, err: "API key only"},
		{name: "a path isn't a profile", provider: "anthropic", auth: ProviderAuth{Method: AuthOAuth, Profile: "../x"}, err: "isn't a profile name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := SetAuth("", ws, tc.provider, tc.auth)
			if tc.err != "" {
				assert.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			p := source(t, ws, tc.provider)
			assert.Equal(t, tc.want, ProviderInfo{Auth: p.Auth, ProjectID: p.ProjectID, Location: p.Location, Profile: p.Profile})
		})
	}

	// The loaded settings say so too.
	cfg, err := LoadWorkspace("", ws)
	require.NoError(t, err)
	assert.True(t, cfg.LLM.Anthropic.UsesOAuth())
	assert.Equal(t, "work", cfg.LLM.Anthropic.Profile)
	assert.False(t, cfg.LLM.Gemini.UsesADC())

	// SetValue checks auth the same way.
	_, err = SetValue("", ws, "llm.gemini.auth", "adc")
	assert.NoError(t, err)
	_, err = SetValue("", ws, "llm.gemini.auth", "oauth")
	assert.NoError(t, err)
	_, err = SetValue("", ws, "llm.gemini.auth", "password")
	assert.Error(t, err)
}

// Bedrock and Azure sign in with OAuth too (AWS IAM Identity Center,
// Entra ID), from the settings file and the CLI, as well as with keys.
func TestSetAuthClouds(t *testing.T) {
	keysEnv(t)
	ws := t.TempDir()
	_, err := SetAuth("", ws, "bedrock", ProviderAuth{Method: AuthOAuth, Profile: "dev"})
	require.NoError(t, err)
	_, err = SetAuth("", ws, "azure", ProviderAuth{Method: AuthOAuth})
	require.NoError(t, err)
	cfg, err := LoadWorkspace("", ws)
	require.NoError(t, err)
	assert.Equal(t, AuthOAuth, cfg.LLM.Bedrock.Auth)
	assert.Equal(t, "dev", cfg.LLM.Bedrock.Profile)
	assert.Equal(t, AuthOAuth, cfg.LLM.Azure.Auth)

	_, err = SetAuth("", ws, "azure", ProviderAuth{Method: AuthEntra})
	assert.NoError(t, err, "entra, as before")
	_, err = SetAuth("", ws, "bedrock", ProviderAuth{Method: AuthAPIKey})
	require.NoError(t, err)
	cfg, _ = LoadWorkspace("", ws)
	assert.Empty(t, cfg.LLM.Bedrock.Auth, "back to access keys")
	assert.Equal(t, "dev", cfg.LLM.Bedrock.Profile, "the profile kept")

	_, err = SetAuth("", ws, "bedrock", ProviderAuth{Method: AuthADC})
	assert.ErrorContains(t, err, "bedrock signs in with api_key or oauth")
	_, err = SetAuth("", ws, "ollama", ProviderAuth{Method: AuthOAuth})
	assert.ErrorContains(t, err, "unknown provider")
	assert.Equal(t, []string{AuthADC, AuthOAuth}, AuthMethods("gemini"))
	assert.Empty(t, AuthMethods("openai"))

	// SetValue and SetProvider take them too (CFG-45a; N26 api-client-config#10).
	for _, tc := range []struct {
		name string
		set  func() error
		want func(*Config) string
	}{
		{"SetValue bedrock", func() error { _, err := SetValue("", ws, "llm.bedrock.auth", AuthOAuth); return err }, func(c *Config) string { return c.LLM.Bedrock.Auth }},
		{"SetValue azure", func() error { _, err := SetValue("", ws, "llm.azure.auth", AuthEntra); return err }, func(c *Config) string { return c.LLM.Azure.Auth }},
		{"SetProvider azure", func() error {
			_, err := SetProvider("", ws, ProviderChoice{Provider: "azure", Auth: &ProviderAuth{Method: AuthOAuth}})
			return err
		}, func(c *Config) string { return c.LLM.Azure.Auth }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, tc.set())
			cfg, err := LoadWorkspace("", ws)
			require.NoError(t, err)
			assert.NotEmpty(t, tc.want(cfg))
		})
	}
	_, err = SetProvider("", ws, ProviderChoice{Provider: "ollama", Auth: &ProviderAuth{Method: AuthOAuth}})
	assert.ErrorContains(t, err, "choose a provider")
}

// The provider form's sign-in is part of its one change.
func TestSetProviderWithAuth(t *testing.T) {
	_, store := keysEnv(t)
	_, err := SetProvider("", "", ProviderChoice{Provider: "gemini", Model: "gemini-3.8-flash", Auth: &ProviderAuth{Method: AuthADC, ProjectID: "p"}})
	require.NoError(t, err)
	cfg, _ := Load("")
	assert.True(t, cfg.LLM.Gemini.UsesADC())
	assert.Equal(t, "p", cfg.LLM.Gemini.ProjectID)

	_, err = SetProvider("", "", ProviderChoice{Provider: "gemini", Model: "m2", Key: "AIza", Auth: &ProviderAuth{Method: AuthADC}})
	assert.ErrorContains(t, err, "an API key is for signing in with api_key")
	info, _ := Describe("", "")
	assert.Equal(t, "gemini-3.8-flash", info.Models["gemini"], "a refused change was written")
	_, err = store.Get("global/llm.gemini.api_key")
	assert.ErrorIs(t, err, secrets.ErrNotFound, "a refused change stored its key")
}

func TestWriteSettingsFile(t *testing.T) {
	keysEnv(t)
	path, warnings, err := WriteSettingsFile("", "", "# mine\n[llm]\nprovider = \"openai\"\n[llm.openai]\napi_key = \"sk-plain\"\n[llm.typo]\nx = 1\n")
	require.NoError(t, err)
	joined := strings.Join(warnings, "\n")
	assert.Contains(t, joined, "unknown setting llm.typo", "warnings: %q", warnings)
	assert.Contains(t, joined, "openai API key is in the file as plain text", "warnings: %q", warnings)
	_, text, _ := ReadSettingsFile("", "")
	assert.True(t, strings.HasPrefix(text, "# mine\n"), "read back %q", text)
	info, _ := os.Stat(path)
	assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm(), "mode %v", info.Mode().Perm())
	_, _, err = WriteSettingsFile("", "", "[llm\nbroken")
	assert.Error(t, err, "saved invalid TOML")
	_, _, err = WriteSettingsFile("", "", "[llm]\nprovider = 3\n")
	assert.Error(t, err, "saved a setting of the wrong type")
	_, text, _ = ReadSettingsFile("", "")
	assert.True(t, strings.HasPrefix(text, "# mine\n"), "a refused write changed the file")
}

func TestSecureAPIKey(t *testing.T) {
	_, store := keysEnv(t)
	dir := ConfigDir("")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env.toml"), []byte("[llm.openai]\napi_key = \"sk-plain\"\n"), 0o600))
	_, err := SecureAPIKey("", "", "openai")
	require.NoError(t, err)
	data, _ := os.ReadFile(filepath.Join(dir, ".env.toml"))
	assert.NotContains(t, string(data), "sk-plain", "the key is still in the file:\n%s", data)
	v, _ := store.Get("global/llm.openai.api_key")
	assert.Equal(t, "sk-plain", v, "stored %q", v)
	_, err = SecureAPIKey("", "", "openai")
	assert.Error(t, err, "moved a reference")
}

// fakeRuleCheck stands in for the rule parser (pkg/engine/tools): rules
// must be kind(pattern), "bad" isn't a kind, and "Bash" is shell.
func fakeRuleCheck(t *testing.T) {
	t.Helper()
	old := ValidatePermissionRule
	t.Cleanup(func() { ValidatePermissionRule = old })
	ValidatePermissionRule = func(_, rule string) (string, error) {
		rule = strings.TrimSpace(rule)
		if !strings.HasSuffix(rule, ")") || strings.HasPrefix(rule, "bad(") {
			return "", errors.New("invalid permission rule " + rule)
		}
		return strings.Replace(rule, "Bash(", "shell(", 1), nil
	}
}

// A workspace's permission rules add to the global ones; its
// read_only_defaults, when set, wins.
func TestPermissionsMerge(t *testing.T) {
	keysEnv(t)
	fakeRuleCheck(t)
	ws := t.TempDir()
	_, _, err := AddPermissionRule("", "", "allow", "shell(make)")
	require.NoError(t, err)
	_, _, err = AddPermissionRule("", "", "deny", "shell(rm)")
	require.NoError(t, err)
	_, canonical, err := AddPermissionRule("", ws, "allow", "Bash(go test *)")
	require.NoError(t, err)
	assert.Equal(t, "shell(go test *)", canonical)
	off := false
	_, err = SetReadOnlyDefaults("", ws, &off)
	require.NoError(t, err)

	cfg, err := LoadWorkspace("", ws)
	require.NoError(t, err)
	assert.Equal(t, []string{"shell(make)", "shell(go test *)"}, cfg.Permissions.Allow)
	assert.Equal(t, []string{"shell(rm)"}, cfg.Permissions.Deny)
	assert.False(t, cfg.Permissions.DefaultsOn())
	global, err := Load("")
	require.NoError(t, err)
	assert.Equal(t, []string{"shell(make)"}, global.Permissions.Allow, "the workspace's rules stay in the workspace")
	assert.True(t, global.Permissions.DefaultsOn())

	// Each scope's own file, for the forms.
	own, _, err := ScopePermissions("", ws)
	require.NoError(t, err)
	assert.Equal(t, []string{"shell(go test *)"}, own.Allow)
	assert.Empty(t, own.Deny)

	// Removing takes the rule as written or canonical, from that scope only.
	_, n, err := RemovePermissionRule("", ws, "Bash(go test *)")
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	_, n, err = RemovePermissionRule("", ws, "shell(make)")
	require.NoError(t, err)
	assert.Equal(t, 0, n, "the global rule isn't the workspace's to remove")
	_, err = SetReadOnlyDefaults("", ws, nil)
	require.NoError(t, err)
	cfg, _ = LoadWorkspace("", ws)
	assert.Equal(t, []string{"shell(make)"}, cfg.Permissions.Allow)
	assert.True(t, cfg.Permissions.DefaultsOn(), "the global setting again")
}

// Rules are checked before anything is saved: added one by one, or in the
// settings file.
func TestPermissionRulesCheckedBeforeSaving(t *testing.T) {
	keysEnv(t)
	fakeRuleCheck(t)
	for _, tc := range []struct {
		name string
		save func() error
	}{
		{"one rule", func() error { _, _, err := AddPermissionRule("", "", "allow", "bad(x)"); return err }},
		{"an effect", func() error { _, _, err := AddPermissionRule("", "", "maybe", "shell(x)"); return err }},
		{"a list", func() error {
			_, err := SavePermissionRules(ConfigDir(""), "deny", []string{"shell(ok)", "bad(x)"})
			return err
		}},
		{"the settings file", func() error {
			_, _, err := WriteSettingsFile("", "", "[permissions]\nallow = [\"shell(ls)\", \"bad(x)\"]\n")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Error(t, tc.save())
			own, _, err := ScopePermissions("", "")
			require.NoError(t, err)
			assert.Empty(t, own.Allow, "something was saved")
			assert.Empty(t, own.Deny, "something was saved")
		})
	}
}

// brokenStore is a secret store that can't be used.
type brokenStore struct{}

func (brokenStore) Kind() string               { return "broken" }
func (brokenStore) Get(string) (string, error) { return "", errors.New("locked") }
func (brokenStore) Set(string, string) error   { return errors.New("locked") }
func (brokenStore) Delete(string) error        { return errors.New("locked") }

// writeSettings writes the global settings file.
func writeSettings(t *testing.T, text string) string {
	t.Helper()
	dir := ConfigDir("")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, ".env.toml")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

// Keys: unknown providers and empty keys are refused, and the store's
// failures are reported.
func TestAPIKeyErrors(t *testing.T) {
	keysEnv(t)
	for name, f := range map[string]func() (string, error){
		"set":    func() (string, error) { return SetAPIKey("", "", "ollama", "k") },
		"secure": func() (string, error) { return SecureAPIKey("", "", "ollama") },
		"remove": func() (string, error) { return RemoveAPIKey("", "", "ollama") },
		"auth":   func() (string, error) { return SetAuth("", "", "ollama", ProviderAuth{}) },
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f()
			assert.ErrorContains(t, err, `"ollama"`)
		})
	}
	_, err := SetAPIKey("", "", "openai", "  ")
	assert.ErrorContains(t, err, "empty")

	writeSettings(t, "[llm.openai]\napi_key = \"xor:zz\"\n")
	_, err = SecureAPIKey("", "", "openai")
	assert.ErrorContains(t, err, "obfuscated")

	writeSettings(t, "[llm.openai]\napi_key = \"keychain:global/llm.openai.api_key\"\n")
	secrets.SetDefault(brokenStore{})
	_, err = SetAPIKey("", "", "openai", "k")
	assert.ErrorContains(t, err, "locked")
	_, err = RemoveAPIKey("", "", "openai")
	assert.ErrorContains(t, err, "locked")
	_, err = SetProvider("", "", ProviderChoice{Provider: "openai", Key: "k"})
	assert.ErrorContains(t, err, "locked")
	cfg, err := Load("")
	require.NoError(t, err)
	assert.Empty(t, cfg.LLM.OpenAI.APIKey, "a secret that can't be read leaves the key empty")

	_, err = SetProvider("", "", ProviderChoice{Provider: "gemini", Auth: &ProviderAuth{Method: "telepathy"}})
	assert.ErrorContains(t, err, "telepathy")
}

// A settings file that can't be written leaves the stored key as it was,
// so the file never refers to a secret that's gone or changed.
func TestAPIKeyFileUnwritable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes everything")
	}
	const name = "global/llm.openai.api_key"
	tests := []struct {
		name   string
		before string // the stored key, "" for none
		change func() (string, error)
	}{
		{"remove", "sk-old", func() (string, error) { return RemoveAPIKey("", "", "openai") }},
		{"set over a key", "sk-old", func() (string, error) { return SetAPIKey("", "", "openai", "sk-new") }},
		{"set a new key", "", func() (string, error) { return SetAPIKey("", "", "openai", "sk-new") }},
		{"provider", "sk-old", func() (string, error) {
			return SetProvider("", "", ProviderChoice{Provider: "openai", Key: "sk-new"})
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			home, store := keysEnv(t)
			if tc.before != "" {
				_, err := SetAPIKey("", "", "openai", tc.before)
				require.NoError(t, err)
			}
			dir := filepath.Join(home, ".blitz")
			require.NoError(t, os.MkdirAll(dir, 0o700))
			require.NoError(t, os.Chmod(dir, 0o500))
			t.Cleanup(func() { os.Chmod(dir, 0o700) })

			_, err := tc.change()
			assert.Error(t, err)
			got, err := store.Get(name)
			if tc.before == "" {
				assert.ErrorIs(t, err, secrets.ErrNotFound)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.before, got)
		})
	}
}

// A settings file that isn't TOML is reported by everything that reads it.
func TestBadSettingsFile(t *testing.T) {
	keysEnv(t)
	writeSettings(t, "not = = toml")
	_, err := Describe("", "")
	assert.Error(t, err)
	_, err = SecureAPIKey("", "", "openai")
	assert.Error(t, err)
	_, err = RemoveAPIKey("", "", "openai")
	assert.Error(t, err)
	writeSettings(t, "")

	ws := t.TempDir()
	dir := WorkspaceSettingsDir("", ws)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env.toml"), []byte("[[x"), 0o600))
	_, err = LoadWorkspace("", ws)
	assert.ErrorContains(t, err, "the workspace's settings")

	require.NoError(t, os.Remove(filepath.Join(dir, ".env.toml")))
	require.NoError(t, os.Mkdir(filepath.Join(dir, ".env.toml"), 0o700))
	_, _, err = ReadSettingsFile("", ws)
	assert.Error(t, err, "the settings file is a directory")
}

// Without a home there's no settings directory; an obfuscated key is
// decoded when loaded and reported as such.
func TestSettingsWithoutHomeAndObfuscated(t *testing.T) {
	keysEnv(t)
	writeSettings(t, "[llm.openai]\napi_key = \""+modenv.EncryptSecret("sk-xor")+"\"\n")
	assert.Equal(t, KeyObfuscated, source(t, "", "openai").KeySource)
	cfg, err := Load("")
	require.NoError(t, err)
	assert.Equal(t, "sk-xor", cfg.LLM.OpenAI.APIKey)

	t.Setenv("HOME", "")
	t.Setenv("MODENV_PREFIX", "") // Load set it
	assert.Empty(t, WorkspaceSettingsDir("", t.TempDir()))
	_, err = Describe("", "")
	assert.ErrorContains(t, err, "no settings directory")
	_, _, err = ReadSettingsFile("", "")
	assert.ErrorContains(t, err, "no settings directory")
}

// A workspace's search settings are set with their types (true, 200, a
// list), refused when they aren't one, and removed with "".
func TestSetSearchValues(t *testing.T) {
	keysEnv(t)
	ws := t.TempDir()
	for key, value := range map[string]string{
		"search.enabled":            "false",
		"search.sources":            "files, chats",
		"search.embedding_model":    "ollama/nomic-embed-text",
		"search.enrich":             "true",
		"search.enrich_model":       "gemini/gemini-3.8-flash",
		"search.enrich_daily_limit": "50",
		"search.graph":              "false",
		"search.graph_max_nodes":    "12000",
	} {
		_, err := SetValue("", ws, key, value)
		require.NoError(t, err, key)
	}
	cfg, err := LoadWorkspace("", ws)
	require.NoError(t, err)
	assert.Equal(t, SearchConfig{
		Enabled:          false,
		Sources:          []string{"files", "chats"},
		EmbeddingModel:   "ollama/nomic-embed-text",
		Enrich:           true,
		EnrichModel:      "gemini/gemini-3.8-flash",
		EnrichDailyLimit: 50,
		Graph:            false,
		GraphMaxNodes:    12000,
	}, cfg.Search)

	for _, bad := range [][2]string{
		{"search.enabled", "maybe"},
		{"search.enrich_daily_limit", "-1"},
		{"search.enrich_daily_limit", "lots"},
		{"search.sources", "files, email"},
		{"search.sources", " , "},
		{"search.graph", "maybe"},
		{"search.graph_max_nodes", "-1"},
		{"search.graph_max_nodes", "lots"},
	} {
		_, err := SetValue("", ws, bad[0], bad[1])
		assert.Error(t, err, "%s = %q", bad[0], bad[1])
	}
	_, err = SetValue("", ws, "search.enabled", "")
	require.NoError(t, err)
	_, err = SetValue("", ws, "search.graph", "")
	require.NoError(t, err)
	_, err = SetValue("", ws, "search.graph_max_nodes", "")
	require.NoError(t, err)
	cfg, err = LoadWorkspace("", ws)
	require.NoError(t, err)
	assert.True(t, cfg.Search.Enabled, "back to the default")
	assert.True(t, cfg.Search.Graph, "back to the default")
	assert.Equal(t, 50000, cfg.Search.GraphMaxNodes, "back to the default")
}

// The global worker limits are set with their types (a count, dollars, a
// length of time, permission kinds), refused when they aren't one, and
// removed with "" (WK-63).
func TestSetWorkerPolicyValues(t *testing.T) {
	keysEnv(t)
	for key, value := range map[string]string{
		"workers.policy.allow":                "shell, web, shell",
		"workers.policy.max_concurrent":       "3",
		"workers.policy.default_max_turns":    "40",
		"workers.policy.max_turns":            "120",
		"workers.policy.default_max_cost_usd": "2",
		"workers.policy.max_cost_usd":         "12.5",
		"workers.policy.default_timeout":      "20m",
		"workers.policy.max_timeout":          "90m",
	} {
		_, err := SetValue("", "", key, value)
		require.NoError(t, err, key)
	}
	cfg, err := Load("")
	require.NoError(t, err)
	assert.Equal(t, WorkerPolicy{Allow: []string{"shell", "web"}, DefaultMaxTurns: 40, DefaultMaxCostUSD: 2, DefaultTimeout: "20m", MaxTurns: 120, MaxCostUSD: 12.5, MaxTimeout: "90m", MaxConcurrent: 3}, cfg.Workers.Policy)

	tests := []struct{ key, value string }{
		{"workers.policy.max_concurrent", "-2"},
		{"workers.policy.max_cost_usd", "-1"},
		{"workers.policy.max_cost_usd", "NaN"},
		{"workers.policy.max_cost_usd", "lots"},
		{"workers.policy.max_timeout", "0s"},
		{"workers.policy.max_timeout", "a while"},
		{"workers.policy.allow", "shell, email"},
	}
	for _, tt := range tests {
		t.Run(tt.key+"="+tt.value, func(t *testing.T) {
			_, err := SetValue("", "", tt.key, tt.value)
			assert.Error(t, err)
		})
	}

	_, err = SetValue("", "", "workers.policy.allow", "none")
	require.NoError(t, err)
	cfg, err = Load("")
	require.NoError(t, err)
	assert.Empty(t, cfg.Workers.Policy.Allow, "none: workers may only read")
	_, err = SetValue("", "", "workers.policy.allow", "")
	require.NoError(t, err)
	cfg, err = Load("")
	require.NoError(t, err)
	assert.Equal(t, WorkerPermissionKinds, cfg.Workers.Policy.Allow, "back to the default")
}

// The active providers and each provider's menu models are lists, saved
// once each; a provider Blitz doesn't know is refused (spec_061_models
// MOD-40, MOD-42).
func TestSetProviderLists(t *testing.T) {
	keysEnv(t)
	ws := t.TempDir()
	cases := []struct {
		key, value string
		err        string
	}{
		{key: "llm.providers", value: "gemini, openai, gemini,"},
		{key: "llm.gemini.models", value: "gemini-3.8-flash,gemini-4-carbon"},
		{key: "llm.providers", value: "gemini,acme", err: `"acme" isn't a provider`},
	}
	for _, c := range cases {
		t.Run(c.key+"="+c.value, func(t *testing.T) {
			_, err := SetValue("", ws, c.key, c.value)
			if c.err != "" {
				assert.ErrorContains(t, err, c.err)
				return
			}
			require.NoError(t, err)
		})
	}
	info, err := Describe("", ws)
	require.NoError(t, err)
	assert.Equal(t, []string{"gemini", "openai"}, info.Active)
	assert.Equal(t, map[string][]string{"gemini": {"gemini-3.8-flash", "gemini-4-carbon"}}, info.MenuModels)

	_, err = SetValue("", ws, "llm.providers", "enterprise, openai")
	require.NoError(t, err)
	info, err = Describe("", ws)
	require.NoError(t, err)
	assert.Equal(t, []string{"enterprise", "openai"}, info.Active)
}

// A key left as modenv's xor: value is decoded when the secrets resolve.
func TestResolveXorSecret(t *testing.T) {
	cfg := DefaultConfig()
	cfg.LLM.OpenAI.APIKey = modenv.EncryptSecret("sk-x")
	resolveSecrets(cfg, &secrets.Memory{})
	assert.Equal(t, "sk-x", cfg.LLM.OpenAI.APIKey)
}

// Settings › Personality › Voice's settings are checked, read back and the person's
// alone (spec_063_voice VOX-04); ui.personality takes a personality's name
// (spec_064_personality PER-20).
func TestSetVoiceAndPersonality(t *testing.T) {
	keysEnv(t)
	for key, value := range map[string]string{
		"voice.enabled": "true", "voice.model": "gemini/gemini-live-2.5-flash-native-audio", "voice.voice": "Puck",
		"voice.listen": "hold", "voice.summaries": "always", "voice.idle_minutes": "12", "ui.personality": "mentor",
	} {
		_, err := SetValue("", "", key, value)
		require.NoError(t, err, key)
	}
	cfg, err := Load("")
	require.NoError(t, err)
	assert.Equal(t, VoiceConfig{Enabled: true, Model: "gemini/gemini-live-2.5-flash-native-audio", Voice: "Puck", Listen: "hold", Summaries: "always", IdleMinutes: 12}, cfg.Voice)
	assert.Equal(t, "mentor", cfg.UI.Personality)
	assert.Equal(t, 12*time.Minute, cfg.Voice.Idle())

	for name, tc := range map[string]struct{ workspace, key, value, want string }{
		"a workspace's voice": {"ws", "voice.enabled", "true", "the person's own setting"},
		"not gemini":          {"", "voice.model", "openai/gpt-realtime", "a Gemini Live model"},
		"gemini alone":        {"", "voice.model", "gemini/", "a Gemini Live model"},
		"not a voice":         {"", "voice.voice", "Bob", "one of Gemini's voices"},
		"listen":              {"", "voice.listen", "always", "tap or hold"},
		"summaries":           {"", "voice.summaries", "sometimes", "voice, always, off"},
		"idle 0":              {"", "voice.idle_minutes", "0", "from 1 to 60"},
		"idle 61":             {"", "voice.idle_minutes", "61", "from 1 to 60"},
		"enabled":             {"", "voice.enabled", "yes", "true or false"},
		"personality":         {"", "ui.personality", "My Mentor", "a personality's name"},
	} {
		t.Run(name, func(t *testing.T) {
			ws := ""
			if tc.workspace != "" {
				ws = t.TempDir()
			}
			_, err := SetValue("", ws, tc.key, tc.value)
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

// The voice's settings unset or out of range are their defaults.
func TestVoiceDefaults(t *testing.T) {
	for name, tc := range map[string]struct {
		in                VoiceConfig
		listen, summaries string
		idle              time.Duration
	}{
		"unset":   {VoiceConfig{}, VoiceListenTap, VoiceSummaryVoice, 5 * time.Minute},
		"set":     {VoiceConfig{Listen: "hold", Summaries: "off", IdleMinutes: 60}, VoiceListenHold, VoiceSummaryOff, time.Hour},
		"unknown": {VoiceConfig{Listen: "shout", Summaries: "loud", IdleMinutes: 99}, VoiceListenTap, VoiceSummaryVoice, 5 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.listen, tc.in.ListenMode())
			assert.Equal(t, tc.summaries, tc.in.SummaryMode())
			assert.Equal(t, tc.idle, tc.in.Idle())
		})
	}
	assert.True(t, ValidPersonalityName("calm-2"))
	assert.False(t, ValidPersonalityName("-calm"))
	assert.Contains(t, GeminiVoices, DefaultVoice)
}

// About you is the person's, one short line each (PER-05).
func TestSetProfile(t *testing.T) {
	keysEnv(t)
	for k, v := range map[string]string{"profile.name": "Ryan", "profile.gender": "male", "profile.pronouns": "he/him"} {
		_, err := SetValue("", "", k, v)
		require.NoError(t, err)
	}
	cfg, err := Load("")
	require.NoError(t, err)
	assert.Equal(t, ProfileConfig{Name: "Ryan", Gender: "male", Pronouns: "he/him"}, cfg.Profile)
	_, err = SetValue("", t.TempDir(), "profile.name", "x")
	assert.ErrorContains(t, err, "the person's own setting")
	_, err = SetValue("", "", "profile.name", strings.Repeat("x", 61))
	assert.ErrorContains(t, err, "one line of at most 60")
	_, err = SetValue("", "", "profile.gender", "a\nb")
	assert.ErrorContains(t, err, "one line")
}

// The voice's hearing and playback settings (spec_063_voice VOX-08): set
// within their ranges; outside them, refused, and read as the defaults.
func TestVoiceHearingSettings(t *testing.T) {
	dir := t.TempDir()
	for key, value := range map[string]string{"voice.noise": "noisy", "voice.pause_ms": "1500", "voice.start_ms": "200", "voice.buffer_ms": "300"} {
		_, err := SetValue(dir, "", key, value)
		require.NoError(t, err, key)
	}
	cfg, err := Load(dir)
	require.NoError(t, err)
	v := cfg.Voice
	assert.Equal(t, VoiceNoiseNoisy, v.NoiseMode())
	assert.Equal(t, 1500, v.Pause())
	assert.Equal(t, 200, v.Start())
	assert.Equal(t, 300, v.Buffer())
	for key, value := range map[string]string{"voice.noise": "loud", "voice.pause_ms": "50", "voice.start_ms": "9000", "voice.buffer_ms": "x"} {
		_, err := SetValue(dir, "", key, value)
		assert.Error(t, err, key)
	}
	_, err = SetValue(dir, t.TempDir(), "voice.noise", "noisy")
	assert.Error(t, err, "the person's own: no workspace changes it")
	none := VoiceConfig{PauseMs: 1, StartMs: 99999, BufferMs: -5}
	assert.Equal(t, VoiceNoiseNormal, none.NoiseMode())
	assert.Zero(t, none.Pause())
	assert.Zero(t, none.Start())
	assert.Equal(t, MinVoiceBufferMs, none.Buffer(), "the default")
}

// The cloud voice engine's settings (spec_063_voice VOX-70): set to what
// they take, refused otherwise, the person's alone; and a personality's
// tuning (VOX-72): a locale the voices speak, a speed and a pitch within
// their ranges, and the two together within Text-to-Speech's speaking
// rate, which both are made with.
func TestVoiceCloudSettings(t *testing.T) {
	dir := t.TempDir()
	assert.Equal(t, VoiceEngineAuto, VoiceConfig{}.EngineMode(), "auto unless set")
	assert.Equal(t, VoiceEngineAuto, VoiceConfig{Engine: "other"}.EngineMode())
	// Left to auto, the cloud speaks a tuned voice when it's set up, and
	// a live model everything else (VOX-70a); set, the engine is as set.
	tuned, plain := VoiceTuning{Locale: "en-GB", Speed: 0.9}, VoiceTuning{Speed: 1}
	for _, tc := range []struct {
		engine string
		tuning VoiceTuning
		ready  bool
		want   string
	}{
		{"", tuned, true, VoiceEngineCloud},
		{"auto", tuned, false, VoiceEngineLive},
		{"", plain, true, VoiceEngineLive},
		{"live", tuned, true, VoiceEngineLive},
		{"cloud", plain, false, VoiceEngineCloud},
	} {
		assert.Equal(t, tc.want, VoiceConfig{Engine: tc.engine}.EngineFor(tc.tuning, tc.ready), "%+v", tc)
	}
	for key, value := range map[string]string{
		"voice.engine": "cloud", "voice.text_model": "gemini/gemini-3.8-flash", "voice.language": "fr-CA",
		"voice.hear_model": "chirp_3", "voice.hear_location": "us-central1",
	} {
		_, err := SetValue(dir, "", key, value)
		require.NoError(t, err, key)
	}
	cfg, err := Load(dir)
	require.NoError(t, err)
	v := cfg.Voice
	assert.Equal(t, VoiceEngineCloud, v.EngineMode())
	assert.Equal(t, "gemini/gemini-3.8-flash", v.TextModel)
	assert.Equal(t, "chirp_3", v.HearModel)
	assert.Equal(t, "us-central1", v.HearLocation)
	assert.Equal(t, "fr-CA", v.HearIn("en-GB"), "[voice] language first")
	assert.Equal(t, "en-GB", VoiceConfig{}.HearIn("en-GB"), "else the personality's locale")
	assert.Equal(t, DefaultVoiceLanguage, VoiceConfig{Language: "xx-XX"}.HearIn("nope"))
	for key, value := range map[string]string{
		"voice.engine": "gemini", "voice.text_model": "flash", "voice.language": "en-ZZ",
		"voice.hear_model": "Chirp 3", "voice.hear_location": "US Central",
	} {
		_, err := SetValue(dir, "", key, value)
		assert.Error(t, err, key)
	}
	_, err = SetValue(dir, t.TempDir(), "voice.engine", "cloud")
	assert.Error(t, err, "the person's own: no workspace changes it")

	for _, tc := range []struct {
		name   string
		tuning VoiceTuning
		rate   float64
		bad    string
	}{
		{"its own", VoiceTuning{}, 1, ""},
		{"slower, in a locale", VoiceTuning{Locale: "en-GB", Speed: 0.9}, 0.9, ""},
		{"an octave's half lower: asked for faster", VoiceTuning{Speed: 1, Pitch: -6}, math.Sqrt2, ""},
		{"higher and faster", VoiceTuning{Speed: 1.5, Pitch: 6}, 1.5 / math.Sqrt2, ""},
		{"a locale the voices don't speak", VoiceTuning{Locale: "en-ZZ"}, 1, "isn't a locale"},
		{"too slow", VoiceTuning{Speed: 0.2}, 0.2, "speed is from 0.5 to 2"},
		{"too fast", VoiceTuning{Speed: 2.5}, 2.5, "speed is from 0.5 to 2"},
		{"too high", VoiceTuning{Pitch: 7}, 0, "pitch is from -6 to 6"},
		{"not a number", VoiceTuning{Pitch: math.NaN()}, 0, "pitch is from"},
		{"each in range, together beyond the voice", VoiceTuning{Speed: 2, Pitch: -6}, 2 * math.Sqrt2, "beyond the voice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.tuning.Check()
			if tc.bad != "" {
				assert.ErrorContains(t, err, tc.bad)
				return
			}
			assert.NoError(t, err)
			assert.InDelta(t, tc.rate, tc.tuning.SpeakingRate(), 1e-9)
		})
	}
	assert.True(t, VoiceTuning{Speed: 1}.Plain())
	assert.False(t, VoiceTuning{Locale: "en-GB"}.Plain())
	assert.False(t, VoiceTuning{Pitch: 1}.Plain())
	assert.Contains(t, VoiceLocales, "en-GB")
	assert.True(t, slices.IsSorted(VoiceLocales))
}
