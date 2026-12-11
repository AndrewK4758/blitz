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

package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/retail-cortex/blitz/pkg/i18n"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genai"
)

func TestViableLinks(t *testing.T) {
	in := []tools.SearchResult{
		{URL: "https://a.example/doc#intro"},
		{URL: "https://A.example/doc"}, // same page
		{URL: "https://b.example/paper.PDF"},
		{URL: "ftp://c.example/"},
		{URL: "https://vertexaisearch.cloud.google.com/grounding-api-redirect/x"},
		{URL: "https://d.example/"},
		{URL: "https://e.example/"},
		{URL: "https://f.example/"},
		{URL: "https://g.example/"},
		{URL: "https://h.example/"},
	}
	got := viableLinks(in, 5)
	var urls []string
	for _, r := range got {
		urls = append(urls, r.URL)
	}
	want := "https://a.example/doc#intro https://d.example/ https://e.example/ https://f.example/ https://g.example/"
	require.Equal(t, want, strings.Join(urls, " "), "got %v", urls)
}

func TestUsageContextAndSessionSearch(t *testing.T) {
	w, llm := openTestWith(t, nil, text("pineapple noted"))
	llm.Usage = &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 100, CandidatesTokenCount: 10}
	_, err := w.SessionUsage()
	assert.ErrorIs(t, err, api.ErrNoActiveSession, "usage without a session: %v", err)
	_, err = w.Context(false)
	assert.ErrorIs(t, err, api.ErrNoActiveSession, "context without a session: %v", err)
	sid := newSession(t, w).ID
	_, err = w.Run(context.Background(), sid, api.Turn{Text: "remember pineapple"}, ignore)
	require.NoError(t, err)
	u, err := w.SessionUsage()
	assert.NoError(t, err, "usage %+v", u)
	assert.Equal(t, 1, u.Calls, "usage %+v %v", u, err)
	assert.Equal(t, int64(100), u.Input, "usage %+v %v", u, err)
	c, err := w.Context(true)
	assert.NoError(t, err, "context %+v", c)
	assert.Equal(t, int64(100), c.Tokens, "context %+v %v", c, err)
	var sum int64
	names := map[string]bool{}
	for _, p := range c.Parts {
		sum += p.Tokens
		names[p.Name] = true
	}
	assert.InDelta(t, 100, sum, float64(len(c.Parts)), "the parts add up to the total: %+v", c.Parts)
	for _, want := range []string{"system_prompt", "tool_declarations", "user_messages", "replies"} {
		assert.True(t, names[want], "no %s in %+v", want, c.Parts)
	}
	found, prompt := w.SearchSession("pineapple")
	assert.NotEqual(t, 0, found, "session search: %d %q", found, prompt)
	assert.Contains(t, prompt, "pineapple", "session search: %d %q", found, prompt)
	found, _ = w.SearchSession("mango")
	assert.Equal(t, 0, found, "found %d passages for mango", found)
}

func TestMemoryAndLocale(t *testing.T) {
	defer i18n.SetCurrent(nil)
	w := openTest(t)
	ctx := context.Background()
	paths, err := w.ReloadMemory(ctx)
	require.NoError(t, err, "memory before: %v", paths)
	require.Len(t, paths, 0, "memory before: %v %v", paths, err)
	p, err := w.AddMemory(ctx, "always run go vet")
	require.NoError(t, err, "add: %q", p)
	require.Equal(t, "BLITZ.md", filepath.Base(p), "add: %q %v", p, err)
	paths, _ = w.ReloadMemory(ctx)
	assert.Len(t, paths, 1, "memory after: %v", paths)

	_, localeErr := w.SetLocale(ctx, "zz-top-9")
	assert.ErrorIs(t, localeErr, api.ErrUnknownLocale)
	res, err := w.SetLocale(ctx, "japanese")
	require.NoError(t, err, "ja: %+v", res)
	require.Equal(t, "ja", res.Tag, "ja: %+v %v", res, err)
	require.False(t, res.HasCatalog, "ja: %+v %v", res, err)
	require.NoError(t, res.Saved.Err, "ja: %+v %v", res, err)
	require.Equal(t, "ja", w.Settings().Locale, "ja: %+v %v", res, err)
	// The interface language is the client's; the workspace leaves it alone.
	got := i18n.Current().Tag().String()
	assert.Equal(t, "en-US", got, "interface language changed to %s", got)
	got = savedConfig(t).UI.Locale
	assert.Equal(t, "ja", got, "saved locale %q", got)
	list, _ := w.AvailableLocales()
	assert.GreaterOrEqual(t, len(list), 3, "locales %v", list)
}

// Search queries count in the session's usage, apart from the tokens, and
// are kept with it (BL-WEB-01).
func TestSearchQueriesInUsage(t *testing.T) {
	w, _ := openTestWith(t, nil)
	sid := newSession(t, w).ID
	w.engine.RecordSearch(context.Background(), sid, 2, 0.028)
	w.engine.RecordSearch(context.Background(), sid, 1, 0.014)
	u, err := w.SessionUsage()
	require.NoError(t, err)
	assert.Equal(t, 3, u.SearchQueries)
	assert.InDelta(t, 0.042, u.SearchCostUSD, 1e-9)
	assert.Zero(t, u.CostUSD, "search cost mixed into the token cost")
	saved, ok := w.storage.Usage(sid)
	require.True(t, ok)
	assert.Equal(t, 3, saved.SearchQueries, "not saved with the session")
}

// /search web asks the configured provider and turns the results it can
// read into the agent's prompt; with no results there is nothing to send,
// and without web access nothing is searched.
func TestSearchWeb(t *testing.T) {
	results := `{"results":[{"title":"Go","url":"https://go.dev/doc","content":"docs"},{"title":"PDF","url":"https://x.example/a.pdf"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("q") {
		case "nothing":
			fmt.Fprint(rw, `{"results":[]}`)
		case "broken":
			http.Error(rw, "down", http.StatusInternalServerError)
		default:
			fmt.Fprint(rw, results)
		}
	}))
	t.Cleanup(srv.Close)
	w, _ := openTestWith(t, func(c *config.Config) {
		c.Web.Enabled, c.Web.AllowPrivate = true, true
		c.Web.SearchProvider, c.Web.SearchURL = "searxng", srv.URL
	})
	newSession(t, w)
	p, err := w.SearchProvider()
	require.NoError(t, err)
	assert.Equal(t, "searxng", p)
	ctx := context.Background()
	res, err := w.SearchWeb(ctx, "golang")
	require.NoError(t, err)
	assert.Equal(t, []api.Link{{Title: "Go", URL: "https://go.dev/doc"}}, res.Links, "the PDF can't be read")
	assert.Contains(t, res.Prompt, "https://go.dev/doc")
	res, err = w.SearchWeb(ctx, "nothing")
	require.NoError(t, err)
	assert.Equal(t, api.WebSearch{}, res)
	_, err = w.SearchWeb(ctx, "broken")
	assert.ErrorContains(t, err, "HTTP 500")

	off, _ := openTestWith(t, func(c *config.Config) { c.Web.Enabled = false })
	_, err = off.SearchProvider()
	assert.ErrorIs(t, err, api.ErrNoFetch)
	_, err = off.SearchWeb(ctx, "golang")
	assert.ErrorIs(t, err, api.ErrNoFetch)
}

// Path-scoped rules are listed with their paths when memory is reloaded.
func TestReloadMemoryListsScopedRules(t *testing.T) {
	w := openTest(t)
	assert.Equal(t, w.cfg.Memory.Files, w.MemoryFiles())
	write(t, w.Dir(), ".blitz/rules/go.md", "---\npaths: [\"**/*.go\"]\n---\nUse gofmt.\n")
	paths, err := w.ReloadMemory(context.Background())
	require.NoError(t, err)
	require.Len(t, paths, 1)
	assert.Contains(t, paths[0], "go.md (**/*.go)")
}

// Compacting needs an active session.
func TestCompactNeedsASession(t *testing.T) {
	w := openTest(t)
	_, err := w.Compact(context.Background(), "")
	assert.ErrorIs(t, err, api.ErrNoActiveSession)
}

// The sandbox summary and image loading pass through to the tools.
func TestSandboxSummaryAndLoadImage(t *testing.T) {
	w := openTest(t)
	assert.NotEmpty(t, w.SandboxSummary())
	assert.NotContains(t, w.instructions(), "<external-directories>")
	assert.Empty(t, w.ExternalRoots())
	writePNG(t, filepath.Join(w.Dir(), "a.png"))
	img, err := w.LoadImage("a.png")
	require.NoError(t, err)
	assert.Equal(t, "a.png", img.Name)
	_, err = w.LoadImage("missing.png")
	assert.Error(t, err)
	_, err = os.Stat(filepath.Join(w.Dir(), "a.png"))
	assert.NoError(t, err)
}

// Instruction files, rules and skills edited while the workspace is open
// apply from the next message, in the same conversation, without a
// reload; Reload reads them regardless and says what it loaded.
func TestAgentFilesApplyFromTheNextMessage(t *testing.T) {
	w, llm := openTestWith(t, nil, text("one"), text("two"), text("three"), text("four"))
	ctx := context.Background()
	past := time.Now().Add(-time.Hour)
	put := func(rel, content string, at time.Time) {
		t.Helper()
		write(t, w.Dir(), rel, content)
		require.NoError(t, os.Chtimes(filepath.Join(w.Dir(), rel), at, at))
	}
	skill := func(description string) string {
		return "---\nname: tidy\ndescription: " + description + "\n---\nbody\n"
	}
	put("AGENTS.md", "Rule one: use tabs.", past)
	put(".agents/rules/style.md", "No globals.", past)
	put(".agents/skills/tidy/SKILL.md", skill("Tidies the first way"), past)
	s, _, err := w.OpenSession("", false)
	require.NoError(t, err)
	turn := func() string {
		t.Helper()
		_, err := w.Run(ctx, s.ID, api.Turn{Text: "hi"}, func(api.Event) {})
		require.NoError(t, err)
		return systemText(llm.Requests[len(llm.Requests)-1].Config)
	}

	sys := turn()
	assert.Contains(t, sys, "Rule one: use tabs.", "created after the workspace opened")
	assert.Contains(t, sys, "No globals.")
	assert.Contains(t, sys, "Tidies the first way")

	later := past.Add(time.Minute)
	put("AGENTS.md", "Rule two: use spaces.", later)
	put(".agents/rules/style.md", "No globals, ever.", later)
	put(".agents/skills/tidy/SKILL.md", skill("Tidies the second way"), later)
	sys = turn()
	assert.Contains(t, sys, "Rule two: use spaces.", "edited mid-conversation")
	assert.NotContains(t, sys, "Rule one")
	assert.Contains(t, sys, "No globals, ever.")
	assert.Contains(t, sys, "Tidies the second way")

	put(".agents/skills/tidy/SKILL.md", skill("Tidies a third way"), later.Add(time.Minute))
	sys = turn()
	assert.Contains(t, sys, "Tidies a third way", "a skill edited on its own")
	assert.Contains(t, sys, "Rule two: use spaces.")

	put(".agents/agents/reviewer.md", "---\nname: reviewer\ndescription: Reviews\n---\nReview.\n", later)
	res, err := w.Reload(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, res.Skills)
	assert.Equal(t, 1, res.Agents)
	assert.Len(t, res.Files, 2, "AGENTS.md and the rule: %v", res.Files)
	assert.Empty(t, res.Problems)

	put(".agents/skills/broken/SKILL.md", "no frontmatter", later)
	put(".agents/agents/broken.md", "no frontmatter", later)
	res, err = w.Reload(ctx)
	require.NoError(t, err)
	require.Len(t, res.Problems, 2, "%v", res.Problems)
	assert.Contains(t, strings.Join(res.Problems, "\n"), "skills/broken")
	assert.Contains(t, strings.Join(res.Problems, "\n"), "broken.md")
}

func TestWorkspaceInstructionsDisclosesExternalDirectories(t *testing.T) {
	wsDir := t.TempDir()
	rwDir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	roDir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	cfg := config.DefaultConfig()
	cfg.Tools.WorkspaceDir = wsDir
	cfg.Sandbox.AllowedPaths = []string{rwDir}
	cfg.Sandbox.ReadOnlyPaths = []string{roDir}
	cfg.Sandbox.Shell = "off"
	cfg.UI.Style = "default"
	cfg.Session.StorageDir = filepath.Join(t.TempDir(), "sessions")
	cfg.Audit.Enabled = false

	w, err := Open(context.Background(), cfg, Options{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = w.Close() })

	assert.Equal(t, []tools.ExternalRoot{
		{Dir: rwDir, Writable: true},
		{Dir: roDir, Writable: false},
	}, w.ExternalRoots())
	inst := w.instructions()
	assert.Contains(t, inst, "<external-directories>")
	assert.Contains(t, inst, fmt.Sprintf(`<directory path=%q mode="rw" />`, rwDir))
	assert.Contains(t, inst, fmt.Sprintf(`<directory path=%q mode="ro" />`, roDir))
}

func TestConcurrentReloadVsLocaleModelsPermissionsRaceFree(t *testing.T) {
	defer i18n.SetCurrent(nil)
	base := evalTempRoot(t)
	home := filepath.Join(base, "home")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MODENV_PREFIX", "")

	primary := filepath.Join(base, "primary")
	extDir := filepath.Join(base, "ext")
	require.NoError(t, os.MkdirAll(primary, 0o755))
	writeTestFile(t, extDir, ".agents/AGENTS.md", "External instructions.\n")
	writeTestFile(t, extDir, ".agents/rules/ext.md", "External rule.\n")

	cfgDir := filepath.Join(home, ".blitz")
	_, _, err := config.AddExternalDirWithContext(cfgDir, primary, extDir, config.ModeReadOnly, true)
	require.NoError(t, err)

	w, _ := openWorkspaceInDir(t, home, primary, func(c *config.Config) {
		c.Dir = cfgDir
		c.Org.Policy.Tools.Off = []string{"web_search"}
	}, Options{})

	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		for range 12 {
			_, _ = w.ReloadExternalContext(context.Background())
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 12 {
			next := config.DefaultConfig()
			next.Org.Policy.Tools.Off = []string{"web_search"}
			if i%2 == 1 {
				next.LLM.Provider = "openai"
			}
			_ = w.ReloadMCP(context.Background(), next)
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 12 {
			lang := "en"
			if i%2 == 1 {
				lang = "es"
			}
			_, _ = w.SetLocale(context.Background(), lang)
			_ = w.instructions()
		}
	}()
	go func() {
		defer wg.Done()
		for range 12 {
			_ = w.ActiveAgent()
			_ = w.Model()
			_, _ = w.RemovePermissionRuleOf("web_fetch", "", api.ScopeSession)
		}
	}()
	wg.Wait()
}

func TestExternalSkillReadSkillFileConfinement(t *testing.T) {
	extDir := evalTempRoot(t)
	writeTestFile(t, extDir, ".agents/skills/ref-skill/SKILL.md", "---\nname: ref-skill\ndescription: External skill with references\nscripts:\n  - name: blocked_ts\n    language: typescript\n    relative_path: scripts/secret.ts\n  - name: git_ts\n    language: typescript\n    relative_path: references/.git/evil.ts\n---\nUse references carefully.\n")
	writeTestFile(t, extDir, ".agents/skills/ref-skill/.env", "ROOT_ENV=HIDDEN\n")
	writeTestFile(t, extDir, ".agents/skills/ref-skill/references/ok.md", "SAFE_REFERENCE_CONTENT\n")
	writeTestFile(t, extDir, ".agents/skills/ref-skill/references/secret.md", "BLOCKED_SECRET_CONTENT\n")
	writeTestFile(t, extDir, ".agents/skills/ref-skill/references/.env", "API_KEY=HIDDEN_ENV\n")
	writeTestFile(t, extDir, ".agents/skills/ref-skill/references/.git/config", "[core]\n\trepositoryformatversion = 0\n")
	writeTestFile(t, extDir, ".agents/skills/ref-skill/references/.git/evil.ts", "console.log('git');\n")
	writeTestFile(t, extDir, ".agents/skills/ref-skill/scripts/secret.ts", "console.log('secret');\n")

	w, _ := openTestWith(t, func(c *config.Config) {
		c.Sandbox.ReadOnlyPaths = []string{extDir}
		c.Sandbox.BlockedPaths = append(c.Sandbox.BlockedPaths, "**/secret.md", "**/secret.ts")
	},
		toolCall("read_skill_file", map[string]any{"skill_name": "ref-skill", "path": "references/ok.md"}),
		toolCall("read_skill_file", map[string]any{"skill_name": "ref-skill", "path": "references/secret.md"}),
		toolCall("read_skill_file", map[string]any{"skill_name": "ref-skill", "path": "references/.env"}),
		toolCall("read_skill_file", map[string]any{"skill_name": "ref-skill", "path": "references/.git/config"}),
		text("done"),
	)

	sk, ok := w.Skills().Get("ref-skill")
	require.True(t, ok)
	assert.Equal(t, []string{"references/ok.md"}, sk.References)

	sid := newSession(t, w).ID
	var results []api.ToolResult
	_, err := w.Run(context.Background(), sid, api.Turn{Text: "read skill files"}, func(ev api.Event) {
		if ev.ToolResult != nil && ev.ToolResult.Name == "read_skill_file" {
			results = append(results, *ev.ToolResult)
		}
	})
	require.NoError(t, err)
	require.Len(t, results, 4)
	assert.Equal(t, "SAFE_REFERENCE_CONTENT\n", results[0].Result["content"])
	assert.Empty(t, results[0].Result["error"])
	for _, blockedRes := range results[1:] {
		assert.Empty(t, blockedRes.Result["content"])
		assert.NotEmpty(t, blockedRes.Result["error"], "restricted external skill file must fail closed")
	}

	// CopySkill must not leak restricted external skill bundle files into primary workspace.
	_, probs, err := w.CopySkill("ref-skill", "copied-ref-skill")
	require.NoError(t, err)
	assert.Empty(t, probs)
	copiedDir := filepath.Join(w.ProjectSkillsDir(), "copied-ref-skill")
	_, err = os.Stat(filepath.Join(copiedDir, "references", "ok.md"))
	assert.NoError(t, err)
	for _, excluded := range []string{".env", "env", "references/secret.md", "references/.env", "references/.git/config", "scripts/secret.ts"} {
		_, serr := os.Stat(filepath.Join(copiedDir, filepath.FromSlash(excluded)))
		assert.Error(t, serr, "CopySkill must not copy %s", excluded)
	}

	// Frontmatter-declared blocked/git TS scripts must be rejected by SkillScripts.Run.
	for _, name := range []string{"blocked_ts", "git_ts"} {
		res := w.Tools().SkillScripts().Run(context.Background(), tools.RunSkillScriptInput{Skill: "ref-skill", Script: name})
		assert.NotEmpty(t, res.Error, "blocked external script %s must fail closed", name)
	}
}
