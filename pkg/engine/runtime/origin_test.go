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
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

var (
	fromClaude = Origin{API: "anthropic", Provider: "anthropic", Model: "claude-opus-5-5"}
	fromGemini = Origin{API: "gemini", Provider: "gemini", Model: "gemini-3-pro"}
	fromGPT    = Origin{API: "openai", Provider: "openai", Model: "gpt-5"}
)

func TestStateTags(t *testing.T) {
	tagged := tagState(fromClaude, []byte("sig"))
	key, payload, ok := untagState(tagged)
	require.True(t, ok)
	assert.Equal(t, fromClaude.key(), key)
	assert.Equal(t, []byte("sig"), payload)
	assert.Equal(t, tagged, tagState(fromGemini, tagged), "a tagged signature is tagged once")
	_, _, ok = untagState([]byte("sig"))
	assert.False(t, ok, "an untagged signature")
	_, _, ok = untagState([]byte(stateTag + "no separator"))
	assert.False(t, ok, "a tag with no end")
}

// A model's answer records its origin, its reasoning and signatures are
// tagged with it, and its tool calls get Blitz's IDs (CA-02, CA-03).
func TestStampResponse(t *testing.T) {
	resp := &model.LLMResponse{Content: &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{
		{Text: "plan", Thought: true, ThoughtSignature: []byte("s1")},
		{Text: "unsigned reasoning", Thought: true},
		{FunctionCall: &genai.FunctionCall{Name: "read_file"}},
		{FunctionCall: &genai.FunctionCall{ID: "toolu_1", Name: "grep"}},
		{Text: "answer"},
	}}}
	stampResponse(fromClaude, resp)
	o, ok := originOf(resp)
	require.True(t, ok)
	assert.Equal(t, fromClaude, o)
	parts := resp.Content.Parts
	for i := range 2 {
		key, _, ok := untagState(parts[i].ThoughtSignature)
		assert.True(t, ok, "reasoning %d tagged", i)
		assert.Equal(t, fromClaude.key(), key)
	}
	assert.True(t, strings.HasPrefix(parts[2].FunctionCall.ID, bzPrefix), "a call without an ID gets Blitz's")
	assert.Equal(t, "toolu_1", parts[3].FunctionCall.ID, "a provider's ID is kept")
	assert.Nil(t, parts[4].ThoughtSignature, "plain text isn't provider state")

	partial := &model.LLMResponse{Partial: true, Content: &genai.Content{Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "x"}}}}}
	stampResponse(fromClaude, partial)
	assert.Empty(t, partial.Content.Parts[0].FunctionCall.ID, "only the whole answer's calls get IDs")
	stampResponse(fromClaude, nil)
}

// Usage is kept as the model adapters report it, reasoning apart from
// candidates (CA-122; openaimodel already separates them in ADK v2.9.1+).
func TestStampResponseUsage(t *testing.T) {
	for _, tc := range []struct {
		o          Origin
		candidates int32
	}{{fromGPT, 300}, {fromGemini, 300}, {fromClaude, 300}} {
		t.Run(tc.o.API, func(t *testing.T) {
			resp := &model.LLMResponse{UsageMetadata: &genai.GenerateContentResponseUsageMetadata{CandidatesTokenCount: 300, ThoughtsTokenCount: 100}}
			stampResponse(tc.o, resp)
			assert.Equal(t, tc.candidates, resp.UsageMetadata.CandidatesTokenCount)
		})
	}
}

func contentsOf(req *model.LLMRequest) []*genai.Content { return req.Contents }

// Each model reads only the provider state it wrote, restored to its own
// form; another's reasoning is dropped and its signatures stripped (CA-20).
func TestAdaptRequestState(t *testing.T) {
	history := func() *model.LLMRequest {
		return &model.LLMRequest{Contents: []*genai.Content{
			genai.NewContentFromText("hi", genai.RoleUser),
			{Role: genai.RoleModel, Parts: []*genai.Part{
				{Text: "claude thinks", Thought: true, ThoughtSignature: tagState(fromClaude, []byte("c-sig"))},
				{Text: "old reasoning", Thought: true, ThoughtSignature: []byte("untagged")},
				{Text: "said", ThoughtSignature: tagState(fromGemini, []byte("g-sig"))},
				{ThoughtSignature: tagState(fromGemini, []byte("lone"))},
			}},
		}}
	}
	tests := []struct {
		o    Origin
		want []*genai.Part
	}{
		{fromClaude, []*genai.Part{{Text: "claude thinks", Thought: true, ThoughtSignature: []byte("c-sig")}, {Text: "said"}}},
		{fromGemini, []*genai.Part{{Text: "said", ThoughtSignature: []byte("g-sig")}, {ThoughtSignature: []byte("lone")}}},
		{fromGPT, []*genai.Part{{Text: "said"}}},
		{Origin{API: "anthropic", Provider: "bedrock", Model: "claude-opus-5-5"}, []*genai.Part{{Text: "said"}}},
	}
	for _, tt := range tests {
		t.Run(tt.o.key(), func(t *testing.T) {
			req := history()
			got := adaptRequest(tt.o, req)
			require.Len(t, contentsOf(got), 2)
			assert.Equal(t, tt.want, got.Contents[1].Parts)
			assert.Len(t, req.Contents[1].Parts, 4, "the shared request was changed")
		})
	}
	assert.Nil(t, adaptRequest(fromClaude, nil))
}

// Tool calls and their results pair by IDs each API takes (CA-23): Gemini
// gets none of Blitz's, the others get one for a call ADK left without.
func TestAdaptRequestIDs(t *testing.T) {
	history := func() *model.LLMRequest {
		return &model.LLMRequest{Contents: []*genai.Content{
			genai.NewContentFromText("hi", genai.RoleUser),
			{Role: genai.RoleModel, Parts: []*genai.Part{
				{FunctionCall: &genai.FunctionCall{ID: "bz-1", Name: "a"}},
				{FunctionCall: &genai.FunctionCall{Name: "b"}},
				{FunctionCall: &genai.FunctionCall{Name: "c"}},
			}},
			{Role: genai.RoleUser, Parts: []*genai.Part{
				{FunctionResponse: &genai.FunctionResponse{ID: "bz-1", Name: "a"}},
				{FunctionResponse: &genai.FunctionResponse{Name: "c"}},
				{FunctionResponse: &genai.FunctionResponse{Name: "b"}},
			}},
			genai.NewContentFromText("done", genai.RoleModel),
			genai.NewContentFromText("next", genai.RoleUser), // the calls are an earlier turn's
		}}
	}
	got := adaptRequest(fromGemini, history())
	for _, p := range got.Contents[1].Parts {
		assert.Empty(t, p.FunctionCall.ID, "Gemini gets no IDs of Blitz's")
	}
	assert.Empty(t, got.Contents[2].Parts[0].FunctionResponse.ID)

	got = adaptRequest(fromClaude, history())
	calls, results := got.Contents[1].Parts, got.Contents[2].Parts
	assert.Equal(t, "bz-1", calls[0].FunctionCall.ID)
	assert.Equal(t, "bz-legacy-1", calls[1].FunctionCall.ID)
	assert.Equal(t, "bz-legacy-2", calls[2].FunctionCall.ID)
	assert.Equal(t, "bz-1", results[0].FunctionResponse.ID)
	assert.Equal(t, "bz-legacy-2", results[1].FunctionResponse.ID, "paired by name")
	assert.Equal(t, "bz-legacy-1", results[2].FunctionResponse.ID, "paired by name")
}

// A conversation that opens with the model (a compaction summary) opens
// with the user for Anthropic (CA-04, CA-21); the others take it as it is.
func TestAdaptRequestOpensWithTheUser(t *testing.T) {
	history := func() *model.LLMRequest {
		return &model.LLMRequest{Contents: []*genai.Content{
			{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "summary"}, {Text: "hidden", Thought: true, ThoughtSignature: tagState(fromClaude, nil)}}},
			genai.NewContentFromText("next", genai.RoleUser),
		}}
	}
	got := adaptRequest(fromClaude, history())
	assert.Equal(t, genai.RoleUser, got.Contents[0].Role)
	require.Len(t, got.Contents[0].Parts, 1)
	assert.Equal(t, "[Earlier in this conversation]\nsummary", got.Contents[0].Parts[0].Text)
	assert.Equal(t, genai.RoleModel, adaptRequest(fromGemini, history()).Contents[0].Role)

	empty := &model.LLMRequest{Contents: []*genai.Content{{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "bz-1", Name: "a"}}}}}}
	assert.Equal(t, "[Earlier in this conversation]", adaptRequest(fromClaude, empty).Contents[0].Parts[0].Text)
}

// A fallback mid-turn goes on from another model's calls (CA-91): Gemini's
// placeholder signs the turn's first call of each step; Claude reads the
// calls as text, unless they're its own, with its thinking.
func TestAdaptRequestMidLoop(t *testing.T) {
	loop := func(own *genai.Part) *model.LLMRequest {
		calls := []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "bz-1", Name: "read_file", Args: map[string]any{"path": "a"}}}}
		if own != nil {
			calls = append([]*genai.Part{own}, calls...)
		}
		return &model.LLMRequest{Contents: []*genai.Content{
			genai.NewContentFromText("hi", genai.RoleUser),
			{Role: genai.RoleModel, Parts: calls},
			{Role: genai.RoleUser, Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "bz-1", Name: "read_file", Response: map[string]any{"content": "x"}}}}},
		}}
	}
	got := adaptRequest(fromGemini, loop(nil))
	assert.Equal(t, []byte(geminiSkipSignature), got.Contents[1].Parts[0].ThoughtSignature)

	got = adaptRequest(fromClaude, loop(nil))
	require.Len(t, got.Contents, 3)
	assert.Equal(t, `[Called read_file with {"path":"a"}]`, got.Contents[1].Parts[0].Text)
	assert.Equal(t, `[read_file returned {"content":"x"}]`, got.Contents[2].Parts[0].Text)

	thought := &genai.Part{Text: "plan", Thought: true, ThoughtSignature: tagState(fromClaude, []byte("c"))}
	got = adaptRequest(fromClaude, loop(thought))
	assert.NotNil(t, got.Contents[1].Parts[1].FunctionCall, "Claude's own calls stay calls")
}

func TestSignedState(t *testing.T) {
	assert.True(t, signedState(tagState(fromClaude, []byte("sig"))))
	assert.False(t, signedState(tagState(fromGPT, nil)), "unsigned reasoning")
	assert.True(t, signedState([]byte("untagged")))
	assert.False(t, signedState(nil))
}

// A tool's name every API takes stays as it is; another is made one, never
// two to one, and the model's calls get the tool's own name back (CA-26).
func TestWireNames(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"read_file", "read_file"},
		{"github__search-issues", "github__search-issues"},
		{"", ""},
	} {
		assert.Equal(t, tc.want, wireName(tc.name))
	}
	long := strings.Repeat("x", 80)
	for _, name := range []string{"github.search.issues", "github_search.issues", "1password-lookup", long, "-dash", "café"} {
		got := wireName(name)
		assert.Regexp(t, `^[a-zA-Z_][a-zA-Z0-9_-]{0,63}$`, got, name)
		assert.NotEqual(t, name, got)
	}
	assert.NotEqual(t, wireName("a.b"), wireName("a_b.c"))
	assert.NotEqual(t, wireName("a.b"), wireName("a:b"), "different names, different hashes")

	inner := NewMockLLM("m", &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: wireName("github.search"), ID: "x"}}}})
	m := &settingsModel{inner: inner, provider: "anthropic"}
	cfg := &genai.GenerateContentConfig{Tools: []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{{Name: "github.search"}, {Name: "read_file"}}}}}
	req := &model.LLMRequest{Config: cfg, Contents: []*genai.Content{
		genai.NewContentFromText("hi", genai.RoleUser),
		{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "a", Name: "github.search"}}}},
		{Role: genai.RoleUser, Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "a", Name: "github.search"}}}},
		genai.NewContentFromText("again", genai.RoleUser),
	}}
	var got []*model.LLMResponse
	for resp, err := range m.GenerateContent(t.Context(), req, false) {
		require.NoError(t, err)
		got = append(got, resp)
	}
	sent := inner.Requests[0]
	assert.Equal(t, wireName("github.search"), sent.Config.Tools[0].FunctionDeclarations[0].Name)
	assert.Equal(t, "read_file", sent.Config.Tools[0].FunctionDeclarations[1].Name)
	assert.Equal(t, wireName("github.search"), sent.Contents[1].Parts[0].FunctionCall.Name)
	assert.Equal(t, wireName("github.search"), sent.Contents[2].Parts[0].FunctionResponse.Name)
	assert.Equal(t, "github.search", cfg.Tools[0].FunctionDeclarations[0].Name, "the shared config was changed")
	require.NotEmpty(t, got)
	assert.Equal(t, "github.search", got[len(got)-1].Content.Parts[0].FunctionCall.Name)
}

// Implements: CA-28a, WEB-36a.
func TestPruneRequestContents(t *testing.T) {
	bigShell := strings.Repeat("S", 2000) + strings.Repeat("M", 2000) + strings.Repeat("E", 2000)
	bigFetch := strings.Repeat("W", 2000) + strings.Repeat("B", 2000) + strings.Repeat("F", 2000)
	history := []*genai.Content{
		// Turn 1 (4 user turns behind the latest)
		genai.NewContentFromText("turn 1", genai.RoleUser),
		{Role: genai.RoleModel, Parts: []*genai.Part{
			{FunctionCall: &genai.FunctionCall{ID: "c1", Name: "read_file", Args: map[string]any{"path": "a.go"}}},
			{FunctionCall: &genai.FunctionCall{ID: "c2", Name: "run_shell_command"}},
			{FunctionCall: &genai.FunctionCall{ID: "c3", Name: "browser"}},
			{FunctionCall: &genai.FunctionCall{ID: "c6", Name: "web_fetch"}},
		}},
		{Role: genai.RoleUser, Parts: []*genai.Part{
			{FunctionResponse: &genai.FunctionResponse{ID: "c1", Name: "read_file", Response: map[string]any{
				"path": "a.go", "content": "old file content", "total_lines": 10, "digest": "d1", "lines": "1-10",
			}}},
			{FunctionResponse: &genai.FunctionResponse{ID: "c2", Name: "run_shell_command", Response: map[string]any{
				"exit_code": 0, "output": bigShell,
			}}},
			{FunctionResponse: &genai.FunctionResponse{ID: "c3", Name: "browser", Response: map[string]any{
				"url": "https://example.com", "image_uri": "blitz-image:abc123", "note": "The screenshot follows this result.",
			}}},
			{FunctionResponse: &genai.FunctionResponse{ID: "c6", Name: "web_fetch", Response: map[string]any{
				"url": "https://example.com/doc", "content": bigFetch,
			}}},
		}},
		// Turn 2: edits a.go and patches b.go (3 user turns behind the latest)
		genai.NewContentFromText("turn 2", genai.RoleUser),
		{Role: genai.RoleModel, Parts: []*genai.Part{
			{FunctionCall: &genai.FunctionCall{ID: "c4", Name: "replace_in_file"}},
			{FunctionCall: &genai.FunctionCall{ID: "c5", Name: "apply_patch"}},
		}},
		{Role: genai.RoleUser, Parts: []*genai.Part{
			{FunctionResponse: &genai.FunctionResponse{ID: "c4", Name: "replace_in_file", Response: map[string]any{
				"path": "./a.go", "success": true,
			}}},
			{FunctionResponse: &genai.FunctionResponse{ID: "c5", Name: "apply_patch", Response: map[string]any{
				"success": true, "files": []any{map[string]any{"path": "b.go", "moved_to": "c.go"}},
			}}},
		}},
		// Turns 3, 4, 5 (to push Turn 1 past 3 user turns for screenshots and >2 user turns for shell/fetch)
		genai.NewContentFromText("turn 3", genai.RoleUser),
		genai.NewContentFromText("turn 4", genai.RoleUser),
		genai.NewContentFromText("turn 5", genai.RoleUser),
	}

	pruned := pruneRequestContents(history)
	require.Len(t, pruned, len(history))

	// Original history must be untouched (CA-01).
	origResps := history[2].Parts
	assert.Equal(t, "old file content", origResps[0].FunctionResponse.Response["content"])
	assert.Equal(t, bigShell, origResps[1].FunctionResponse.Response["output"])
	assert.Equal(t, "blitz-image:abc123", origResps[2].FunctionResponse.Response["image_uri"])
	assert.Equal(t, bigFetch, origResps[3].FunctionResponse.Response["content"])

	// Pruned copy has stubbed read_file, pruned shell output, omitted browser screenshot, and pruned web_fetch content.
	pResps := pruned[2].Parts
	readResp := pResps[0].FunctionResponse.Response
	assert.Nil(t, readResp["content"], "stale read_file content must be omitted")
	assert.Nil(t, readResp["digest"], "stale read_file digest must be omitted so ReadLog allows re-reading")
	assert.Contains(t, readResp["status"], "superseded by a later edit")

	shellResp := pResps[1].FunctionResponse.Response
	assert.Contains(t, shellResp["status"], "output pruned from earlier turn")
	shellOut, _ := shellResp["output"].(string)
	assert.Contains(t, shellOut, "… [pruned] …")
	assert.Less(t, len(shellOut), len(bigShell))

	browserResp := pResps[2].FunctionResponse.Response
	assert.Nil(t, browserResp["image_uri"], "aged browser screenshot must drop image_uri")
	assert.Contains(t, browserResp["note"], "[earlier browser screenshot omitted]")

	fetchResp := pResps[3].FunctionResponse.Response
	assert.Contains(t, fetchResp["status"], "content pruned from earlier turn")
	fetchOut, _ := fetchResp["content"].(string)
	assert.Contains(t, fetchOut, "… [pruned] …")
	assert.Less(t, len(fetchOut), len(bigFetch))
}

func TestPruneRequestContentsBefore(t *testing.T) {
	bigShell := strings.Repeat("S", 5000)
	history := []*genai.Content{
		genai.NewContentFromText("turn 1", genai.RoleUser),
		{Role: genai.RoleModel, Parts: []*genai.Part{
			{FunctionCall: &genai.FunctionCall{ID: "c1", Name: "read_file", Args: map[string]any{"path": "a.go"}}},
			{FunctionCall: &genai.FunctionCall{ID: "c2", Name: "run_shell_command"}},
		}},
		{Role: genai.RoleUser, Parts: []*genai.Part{
			{FunctionResponse: &genai.FunctionResponse{ID: "c1", Name: "read_file", Response: map[string]any{
				"path": "a.go", "content": "v1 content", "total_lines": 1,
			}}},
			{FunctionResponse: &genai.FunctionResponse{ID: "c2", Name: "run_shell_command", Response: map[string]any{
				"exit_code": 0, "output": bigShell,
			}}},
		}},
		genai.NewContentFromText("turn 2", genai.RoleUser),
		{Role: genai.RoleUser, Parts: []*genai.Part{
			{FunctionResponse: &genai.FunctionResponse{ID: "c3", Name: "replace_in_file", Response: map[string]any{
				"path": "a.go", "success": true,
			}}},
		}},
		genai.NewContentFromText("turn 3", genai.RoleUser),
		genai.NewContentFromText("turn 4", genai.RoleUser),
		genai.NewContentFromText("turn 5", genai.RoleUser),
	}

	// cut <= 0 returns contents untouched.
	assert.Equal(t, history, pruneRequestContentsBefore(history, 0))
	assert.Equal(t, history, pruneRequestContentsBefore(history, -5))

	// cut > len clamps to len.
	assert.Equal(t, pruneRequestContents(history), pruneRequestContentsBefore(history, len(history)+10))

	// cut = 4: the edit at index 4 is at or after cut, and turns 3..5 are after cut,
	// so neither read_file nor run_shell_command before cut is pruned.
	at4 := pruneRequestContentsBefore(history, 4)
	assert.Equal(t, "v1 content", at4[2].Parts[0].FunctionResponse.Response["content"])
	assert.Equal(t, bigShell, at4[2].Parts[1].FunctionResponse.Response["output"])

	// cut = 5: edit at index 4 IS within [:5], so read_file at index 2 is pruned,
	// while turnsAfter within [:5] is only 1, so bigShell is untouched.
	at5 := pruneRequestContentsBefore(history, 5)
	assert.Nil(t, at5[2].Parts[0].FunctionResponse.Response["content"])
	assert.Equal(t, bigShell, at5[2].Parts[1].FunctionResponse.Response["output"])
	// Appending more turns after index 5 with cut frozen at 5 produces byte-for-byte
	// identical output for the [:5] prefix!
	extended := append(append([]*genai.Content(nil), history...),
		genai.NewContentFromText("turn 6", genai.RoleUser),
		genai.NewContentFromText("turn 7", genai.RoleUser),
	)
	at5Ext := pruneRequestContentsBefore(extended, 5)
	b1, err := json.Marshal(at5[:5])
	require.NoError(t, err)
	b2, err := json.Marshal(at5Ext[:5])
	require.NoError(t, err)
	assert.Equal(t, string(b1), string(b2), "frozen cut must keep prefix byte-for-byte identical as new turns append")
	// Entries at >= cut are strictly untouched.
	assert.Same(t, extended[5], at5Ext[5])
	assert.Same(t, extended[len(extended)-1], at5Ext[len(at5Ext)-1])
}

func TestEngineCacheSafePruning(t *testing.T) {
	f := newEngineWith(t, fixtureOpts{cfg: func(c *config.Config) { c.Blitz.PermissionMode = "accept-edits" }},
		// Turn 1: read a.go
		toolCall("read_file", map[string]any{"path": "a.go"}),
		textContent("read done"),
		// Turn 2 (warm): edit a.go
		toolCall("replace_in_file", map[string]any{"path": "a.go", "target_content": "alpha", "replacement_content": "beta"}),
		textContent("edit done"),
		// Turn 3 (warm): ask follow-up — read_file from turn 1 must NOT be mutated while warm
		textContent("warm follow-up"),
		// Turn 4 (cold, +6m): pruneCut advances once and stubs superseded read_file
		textContent("cold turn"),
		// Turn 5 (warm, +30s): read b.go + edit b.go, then follow-up — prefix [:cut] stays identical, new turns stay unpruned
		toolCall("read_file", map[string]any{"path": "b.go"}),
		toolCall("replace_in_file", map[string]any{"path": "b.go", "target_content": "one", "replacement_content": "two"}),
		textContent("warm after cold"),
	)
	require.NoError(t, os.WriteFile(filepath.Join(f.cfg.Tools.WorkspaceDir, "a.go"), []byte("alpha\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(f.cfg.Tools.WorkspaceDir, "b.go"), []byte("one\n"), 0o644))

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	f.eng.now = func() time.Time { return now }

	findReadContent := func(contents []*genai.Content, path string) (content any, status any, found bool) {
		for _, c := range contents {
			if c == nil {
				continue
			}
			for _, p := range c.Parts {
				if p != nil && p.FunctionResponse != nil && p.FunctionResponse.Name == "read_file" {
					if p.FunctionResponse.Response["path"] == path {
						return p.FunctionResponse.Response["content"], p.FunctionResponse.Response["status"], true
					}
				}
			}
		}
		return nil, nil, false
	}

	_, err := collect(t, f.eng, "s1", "read a.go")
	require.NoError(t, err)

	now = now.Add(30 * time.Second)
	editEvs, err := collect(t, f.eng, "s1", "edit a.go")
	require.NoError(t, err)
	for _, ev := range editEvs {
		if ev.Content == nil {
			continue
		}
		for _, p := range ev.Content.Parts {
			if p.FunctionResponse != nil && p.FunctionResponse.Name == "replace_in_file" {
				require.Empty(t, p.FunctionResponse.Response["error"], "replace_in_file failed: %#v", p.FunctionResponse.Response)
				require.Equal(t, true, p.FunctionResponse.Response["success"], "replace_in_file response: %#v", p.FunctionResponse.Response)
			}
		}
	}

	now = now.Add(30 * time.Second)
	_, err = collect(t, f.eng, "s1", "still warm")
	require.NoError(t, err)

	// On the warm follow-up (request index 4), a.go's original read_file must NOT be mutated.
	warmReq := f.llm.Requests[len(f.llm.Requests)-1]
	content, status, found := findReadContent(warmReq.Contents, "a.go")
	require.True(t, found)
	assert.Contains(t, content, "alpha", "warm turn must not retroactively prune earlier read_file")
	assert.Nil(t, status)

	// Go idle past warmCacheWindow (6 minutes) -> cache is cold, pruneCut advances once.
	now = now.Add(6 * time.Minute)
	_, err = collect(t, f.eng, "s1", "after idle")
	require.NoError(t, err)
	coldReq := f.llm.Requests[len(f.llm.Requests)-1]
	content, status, found = findReadContent(coldReq.Contents, "a.go")
	require.True(t, found)
	assert.Nil(t, content, "cold turn must prune superseded read_file")
	assert.Contains(t, status, "superseded")
	coldCut := len(coldReq.Contents)
	coldPrefix, err := json.Marshal(coldReq.Contents[:coldCut])
	require.NoError(t, err)

	// Next turn is warm again (+30s): prefix [:coldCut] stays byte-for-byte identical
	// and newly read+edited b.go at >= coldCut stays unpruned.
	now = now.Add(30 * time.Second)
	_, err = collect(t, f.eng, "s1", "read and edit b.go")
	require.NoError(t, err)
	afterWarmReq := f.llm.Requests[len(f.llm.Requests)-1]
	require.Greater(t, len(afterWarmReq.Contents), coldCut)
	warmPrefix, err := json.Marshal(afterWarmReq.Contents[:coldCut])
	require.NoError(t, err)
	assert.Equal(t, string(coldPrefix), string(warmPrefix), "prefix before frozen pruneCut must remain byte-for-byte identical")
	bContent, bStatus, bFound := findReadContent(afterWarmReq.Contents, "b.go")
	require.True(t, bFound)
	assert.Contains(t, bContent, "one", "entries after frozen pruneCut must stay unpruned on warm turns")
	assert.Nil(t, bStatus)

	// History shrink (n < pruneCut) resets pruneCut cleanly.
	assert.Equal(t, 0, f.eng.pruneCutFor("s1", 2))

	// TruncateSession and ForgetSession clear cache state.
	f.eng.cacheStateMu.Lock()
	f.eng.cacheState["s1"] = sessionCacheState{lastCall: now, pruneCut: 5}
	f.eng.cacheStateMu.Unlock()
	require.NoError(t, f.eng.TruncateSession(context.Background(), "s1", 1))
	f.eng.cacheStateMu.Lock()
	_, hasAfterTruncate := f.eng.cacheState["s1"]
	f.eng.cacheStateMu.Unlock()
	assert.False(t, hasAfterTruncate, "TruncateSession must clear cache state")

	f.eng.cacheStateMu.Lock()
	f.eng.cacheState["s1"] = sessionCacheState{lastCall: now, pruneCut: 5}
	f.eng.cacheStateMu.Unlock()
	f.eng.ForgetSession(context.Background(), "s1")
	f.eng.cacheStateMu.Lock()
	_, hasAfterForget := f.eng.cacheState["s1"]
	f.eng.cacheStateMu.Unlock()
	assert.False(t, hasAfterForget, "ForgetSession must clear cache state")
}

func TestWithPrunedRequestSkipsRedundantPruning(t *testing.T) {
	mkReq := func() *model.LLMRequest {
		return &model.LLMRequest{Contents: []*genai.Content{
			genai.NewContentFromText("turn 1", genai.RoleUser),
			{Role: genai.RoleModel, Parts: []*genai.Part{
				{FunctionCall: &genai.FunctionCall{ID: "c1", Name: "read_file", Args: map[string]any{"path": "a.go"}}},
			}},
			{Role: genai.RoleUser, Parts: []*genai.Part{
				{FunctionResponse: &genai.FunctionResponse{ID: "c1", Name: "read_file", Response: map[string]any{
					"path": "a.go", "content": "old", "total_lines": 1,
				}}},
			}},
			{Role: genai.RoleModel, Parts: []*genai.Part{
				{FunctionCall: &genai.FunctionCall{ID: "c2", Name: "replace_in_file", Args: map[string]any{"path": "a.go"}}},
			}},
			{Role: genai.RoleUser, Parts: []*genai.Part{
				{FunctionResponse: &genai.FunctionResponse{ID: "c2", Name: "replace_in_file", Response: map[string]any{
					"path": "a.go", "success": true,
				}}},
			}},
		}}
	}

	// Standalone settingsModel without withPrunedRequest prunes.
	inner1 := NewMockLLM("m", textContent("ok"))
	sm1 := &settingsModel{inner: inner1, provider: "openai"}
	for _, err := range sm1.GenerateContent(context.Background(), mkReq(), false) {
		require.NoError(t, err)
	}
	assert.Nil(t, inner1.Requests[0].Contents[2].Parts[0].FunctionResponse.Response["content"])

	// With withPrunedRequest, imageModel + settingsModel skip redundant pruning.
	inner2 := NewMockLLM("m", textContent("ok"))
	im := withImages(&settingsModel{inner: inner2, provider: "openai"}, &mediaSource{})
	for _, err := range im.GenerateContent(withPrunedRequest(context.Background()), mkReq(), false) {
		require.NoError(t, err)
	}
	assert.Equal(t, "old", inner2.Requests[0].Contents[2].Parts[0].FunctionResponse.Response["content"])
}
