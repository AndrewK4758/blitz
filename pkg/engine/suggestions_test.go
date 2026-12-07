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
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
)

// kinds lists the tiles' kinds, in order.
func kinds(s api.Suggestions) []api.SuggestionKind {
	var out []api.SuggestionKind
	for _, t := range s.Tiles {
		out = append(out, t.Kind)
	}
	return out
}

// waitIdeas waits for ideas being written in the background.
func waitIdeas(t *testing.T, w *Workspace) {
	t.Helper()
	require.Eventually(t, func() bool {
		w.ideasMu.Lock()
		defer w.ideasMu.Unlock()
		return !w.ideasRunning
	}, 10*time.Second, 10*time.Millisecond)
}

func TestHarnessMissing(t *testing.T) {
	for _, f := range harnessFiles {
		t.Run(f, func(t *testing.T) {
			w := openTest(t)
			require.True(t, w.HarnessMissing())
			assert.Equal(t, []api.SuggestionKind{api.SuggestSetup}, kinds(w.Suggestions(context.Background())), "setup is offered")
			path := filepath.Join(w.Dir(), filepath.FromSlash(f))
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			require.NoError(t, os.WriteFile(path, []byte("x"), 0o644))
			assert.False(t, w.HarnessMissing())
		})
	}
}

// The skills and agents are stale when a spec changed after all of them;
// then, with instructions in place, the update is suggested first.
func TestHarnessStale(t *testing.T) {
	old, recent := time.Now().Add(-2*time.Hour), time.Now().Add(-time.Minute)
	for _, tc := range []struct {
		name  string
		files map[string]time.Time
		want  bool
	}{
		{"no specs", map[string]time.Time{".agents/skills/a/SKILL.md": old}, false},
		{"specs, no skills or agents", map[string]time.Time{".agents/specs/001-overview.md": recent}, false},
		{"specs older than the skills", map[string]time.Time{".agents/specs/001-overview.md": old, ".agents/skills/a/SKILL.md": recent}, false},
		{"specs newer than the skills", map[string]time.Time{".agents/specs/001-overview.md": recent, ".agents/skills/a/SKILL.md": old}, true},
		{"specs newer than the agents", map[string]time.Time{".agents/specs/002-api.md": recent, ".agents/agents/reviewer.md": old}, true},
		{"one agent newer than the specs", map[string]time.Time{".agents/specs/002-api.md": recent, ".agents/skills/a/SKILL.md": old, ".agents/agents/reviewer.md": time.Now()}, false},
		{"only the index changed", map[string]time.Time{".agents/specs/README.md": recent, ".agents/specs/notes.txt": time.Now(), ".agents/skills/a/SKILL.md": old}, true},
		{"not a spec", map[string]time.Time{".agents/specs/notes.txt": recent, ".agents/skills/a/SKILL.md": old}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := openTest(t)
			for f, at := range tc.files {
				path := filepath.Join(w.Dir(), filepath.FromSlash(f))
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				require.NoError(t, os.WriteFile(path, []byte("x"), 0o644))
				require.NoError(t, os.Chtimes(path, at, at))
			}
			assert.Equal(t, tc.want, w.HarnessStale())
			require.NoError(t, os.WriteFile(filepath.Join(w.Dir(), "AGENTS.md"), []byte("x"), 0o644))
			got := kinds(w.Suggestions(context.Background()))
			if tc.want {
				assert.Equal(t, []api.SuggestionKind{api.SuggestHarnessUpdate}, got, "the update is offered")
			} else {
				assert.NotContains(t, got, api.SuggestHarnessUpdate)
			}
		})
	}
}

// State tiles come at once; ideas are written in the background from the
// recent conversations, kept, and written again only after they change.
func TestSuggestions(t *testing.T) {
	w, _ := openTestWith(t, nil, text("first answer"), text("second answer"))
	ctx := context.Background()
	require.NoError(t, os.WriteFile(filepath.Join(w.Dir(), "AGENTS.md"), []byte("x"), 0o644))
	var asked []string
	var reply = `Sure:
` + "```json" + `
[{"title": "Finish the coupon rounding fix", "prompt": "Finish fixing coupon rounding in cart."},
 {"title": "", "prompt": "dropped: no title"},
 {"title": "Add tests for discounts", "prompt": "Write tests for discount.go."}]
` + "```"
	var ideas *runtime.MockLLM
	w.newModel = func(_ context.Context, _ *config.Config, ref string) (model.LLM, error) {
		asked = append(asked, ref)
		ideas = runtime.NewMockLLM("ideas", text(reply), text(reply))
		return ideas, nil
	}

	s := w.Suggestions(ctx)
	assert.Empty(t, s.Tiles, "nothing to go on yet")
	assert.False(t, s.Pending)
	assert.Empty(t, asked, "no conversations, no model call")

	sess, err := w.NewSession()
	require.NoError(t, err)
	_, err = w.Run(ctx, sess.ID, api.Turn{Text: "fix the coupon rounding"}, func(api.Event) {})
	require.NoError(t, err)

	s = w.Suggestions(ctx)
	require.Equal(t, []api.SuggestionKind{api.SuggestContinue}, kinds(s))
	assert.Equal(t, sess.ID, s.Tiles[0].SessionID)
	assert.True(t, s.Pending, "ideas are on their way")
	waitIdeas(t, w)
	s = w.Suggestions(ctx)
	assert.False(t, s.Pending)
	require.Equal(t, []api.SuggestionKind{api.SuggestContinue, api.SuggestIdea, api.SuggestIdea}, kinds(s))
	assert.Equal(t, "Finish the coupon rounding fix", s.Tiles[1].Title)
	assert.Equal(t, "Write tests for discount.go.", s.Tiles[2].Prompt)
	assert.Equal(t, []string{""}, asked, "once: the main model, no reviewer set")

	w.Suggestions(ctx)
	assert.Len(t, asked, 1, "kept until the conversations change")

	const secret = "sk-abcdefghijklmnopqrstuvwxyz0123456789"
	_, err = w.Run(ctx, sess.ID, api.Turn{Text: "and the tests, token=" + secret}, func(api.Event) {})
	require.NoError(t, err)
	assert.True(t, w.Suggestions(ctx).Pending, "a new message: written again")
	waitIdeas(t, w)
	assert.Len(t, asked, 2)
	require.Len(t, ideas.Requests, 1)
	assert.Contains(t, requestText(ideas.Requests[0]), "and the tests")
	assert.NotContains(t, requestText(ideas.Requests[0]), secret, "a key pasted into a chat isn't sent (N26 engine-top-2#12)")

	w.setSettings(func(c *config.Config) { c.Suggestions.Ideas = false })
	assert.Equal(t, []api.SuggestionKind{api.SuggestContinue}, kinds(w.Suggestions(ctx)), "ideas off")
}

// Reading the recent conversations for ideas leaves the open session alone.
func TestSuggestionsKeepActiveSession(t *testing.T) {
	w, _ := openTestWith(t, nil, text("answer"))
	ctx := context.Background()
	w.newModel = func(context.Context, *config.Config, string) (model.LLM, error) {
		return runtime.NewMockLLM("ideas", text("[]")), nil
	}
	old, err := w.NewSession()
	require.NoError(t, err)
	_, err = w.Run(ctx, old.ID, api.Turn{Text: "fix the coupon rounding"}, func(api.Event) {})
	require.NoError(t, err)
	open, err := w.NewSession()
	require.NoError(t, err)

	require.True(t, w.Suggestions(ctx).Pending)
	waitIdeas(t, w)
	active, ok := w.ActiveSession()
	require.True(t, ok)
	assert.Equal(t, open.ID, active.ID)
}

// A failed attempt isn't repeated for the same conversations until an hour
// has passed; the model is [suggestions] model, else the reviewer's.
func TestSuggestionsFailure(t *testing.T) {
	w, _ := openTestWith(t, func(c *config.Config) { c.Permissions.Auto.Model = "reviewer" }, text("answer"))
	ctx := context.Background()
	var asked []string
	w.newModel = func(_ context.Context, _ *config.Config, ref string) (model.LLM, error) {
		asked = append(asked, ref)
		return nil, errors.New("no key")
	}
	sess, err := w.NewSession()
	require.NoError(t, err)
	_, err = w.Run(ctx, sess.ID, api.Turn{Text: "hello"}, func(api.Event) {})
	require.NoError(t, err)

	assert.True(t, w.Suggestions(ctx).Pending)
	waitIdeas(t, w)
	assert.False(t, w.Suggestions(ctx).Pending, "not retried at once")
	assert.Equal(t, []string{"reviewer"}, asked)

	c := w.readIdeas()
	c.Failed = time.Now().Add(-2 * ideaRetry)
	w.saveIdeas(c)
	w.setSettings(func(c *config.Config) { c.Suggestions.Model = "cheap" })
	assert.True(t, w.Suggestions(ctx).Pending, "retried after a while")
	waitIdeas(t, w)
	assert.Equal(t, []string{"reviewer", "cheap"}, asked)
}

// Uncommitted changes and a failed worker run are tiles too.
func TestSuggestionsFromState(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	w := openTest(t)
	require.NoError(t, os.WriteFile(filepath.Join(w.Dir(), "BLITZ.md"), []byte("x"), 0o644))
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = w.Dir()
	require.NoError(t, cmd.Run())
	addWorker(t, w, "digest", "---\nschedule: \"@daily\"\n---\nSummarise.\n")
	require.NoError(t, w.runLog.Append(api.Run{ID: "r1", Workspace: w.Dir(), Worker: "digest", Status: api.RunFailed, Started: time.Now(), Error: "model unavailable"}))

	s := w.Suggestions(context.Background())
	require.Equal(t, []api.SuggestionKind{api.SuggestChanges, api.SuggestWorkerFailed}, kinds(s))
	assert.Equal(t, 2, s.Tiles[0].Count, "BLITZ.md and the worker")
	assert.Equal(t, "digest", s.Tiles[1].Worker)
	assert.Equal(t, "model unavailable", s.Tiles[1].Detail)
}

func TestParseIdeas(t *testing.T) {
	long := strings.Repeat("x", 1000)
	cases := []struct {
		name, reply string
		want        int
		err         bool
	}{
		{"bare", `[{"title":"a","prompt":"b"}]`, 1, false},
		{"at most three", `[{"title":"a","prompt":"b"},{"title":"c","prompt":"d"},{"title":"e","prompt":"f"},{"title":"g","prompt":"h"}]`, 3, false},
		{"long ones are cut", `[{"title":"` + long + `","prompt":"` + long + `"}]`, 1, false},
		{"empty", `[]`, 0, false},
		{"no array", `I can't.`, 0, true},
		{"bad JSON", `[{"title": }]`, 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseIdeas(c.reply)
			if c.err {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Len(t, got, c.want)
			for _, i := range got {
				assert.LessOrEqual(t, len(i.Title), 95)
				assert.LessOrEqual(t, len(i.Prompt), 605)
			}
		})
	}
}

// /setup runs the setup agent, and what it wrote applies from the next
// prompt without reloading by hand.
func TestSetupCommandReloadsInstructions(t *testing.T) {
	agentMD := toolCall("create_file", map[string]any{"path": ".agents/AGENTS.md", "content": "Run tests with `make check`."})
	claude := toolCall("create_file", map[string]any{"path": "CLAUDE.md", "content": "@.agents/AGENTS.md\n"})
	w, llm := openTestWith(t, func(c *config.Config) { c.Blitz.PermissionMode = "accept-edits" }, agentMD, claude, text("set up"), text("hi"))
	ctx := context.Background()
	assert.Contains(t, w.ListCommands(), api.CommandInfo{Name: "setup", Description: "Set up this workspace's agent harness: a git repository and .gitignore, .agents/AGENTS.md, the instruction files that import it, skills and agents", ArgumentHint: "[what to focus on]", Source: "bundled"})
	sess, err := w.NewSession()
	require.NoError(t, err)
	_, err = w.Run(ctx, sess.ID, api.Turn{Text: "/setup", Command: true}, func(api.Event) {})
	require.NoError(t, err)
	var first strings.Builder
	for _, c := range llm.Requests[0].Contents {
		for _, p := range c.Parts {
			first.WriteString(p.Text)
		}
	}
	assert.Contains(t, first.String(), "Set up this workspace's agent harness")
	assert.False(t, w.HarnessMissing())

	_, err = w.Run(ctx, sess.ID, api.Turn{Text: "hello"}, func(api.Event) {})
	require.NoError(t, err)
	last := llm.Requests[len(llm.Requests)-1]
	require.NotNil(t, last.Config.SystemInstruction)
	var system strings.Builder
	for _, p := range last.Config.SystemInstruction.Parts {
		system.WriteString(p.Text)
	}
	assert.Contains(t, system.String(), "Run tests with `make check`.", "the imported .agents/AGENTS.md is in the next prompt's instructions")
	assert.Equal(t, 1, strings.Count(system.String(), "Run tests with"), "imported once")
	assert.True(t, isSetup("/setup focus on tests"))
	assert.False(t, isSetup("/setups"))
}
