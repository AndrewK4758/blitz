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

package agents

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseMarkdownSpec(t *testing.T) {
	sample := `---
name: test-agent
display_name: "Test Agent 🤖"
description: "A test agent for unit testing"
agency_level: "extreme"
tools:
  - read_file
  - run_shell_command
---
You are {puppy_name}, working for {owner_name}.
{agency_instructions}
`

	spec, err := ParseMarkdownSpec([]byte(sample))
	require.NoError(t, err, "ParseMarkdownSpec failed")

	assert.Equal(t, "test-agent", spec.Name, "expected 'test-agent', got '%s'", spec.Name)
	assert.Equal(t, "Test Agent 🤖", spec.DisplayName, "expected 'Test Agent 🤖', got '%s'", spec.DisplayName)
	assert.Len(t, spec.Tools, 2, "unexpected tools: %v", spec.Tools)
	assert.Equal(t, "read_file", spec.Tools[0], "unexpected tools: %v", spec.Tools)

	interpolated := spec.InterpolatePrompt("extreme")
	assert.True(t, contains(interpolated, "EXTREME agency"), "expected extreme agency instructions, got: %s", interpolated)
}

func TestEmbeddedRegistry(t *testing.T) {
	reg, err := NewRegistry()
	require.NoError(t, err, "failed to create registry")

	list := reg.List()
	assert.GreaterOrEqual(t, len(list), 7, "expected at least 7 embedded agents, got %d", len(list))

	puppy, ok := reg.Get("blitz")
	require.True(t, ok, "expected to find 'blitz' agent")
	require.NotNil(t, puppy, "expected to find 'blitz' agent")

	assert.Equal(t, "Blitz", puppy.DisplayName, "expected 'Blitz', got '%s'", puppy.DisplayName)

	helios, ok := reg.Get("helios")
	require.True(t, ok, "expected to find 'helios' agent")
	require.NotNil(t, helios, "expected to find 'helios' agent")

	// /spec's and /skills update's agents: they interview and write, with
	// no shell.
	for _, name := range []string{"project-spec", "harness-update"} {
		t.Run(name, func(t *testing.T) {
			a, ok := reg.Get(name)
			require.True(t, ok)
			assert.True(t, reg.IsBuiltin(name))
			assert.Contains(t, a.Tools, "ask_user_question")
			assert.Contains(t, a.Tools, "create_file")
			assert.NotContains(t, a.Tools, "run_shell_command")
			assert.Contains(t, a.SystemPrompt, ".agents/specs/")
		})
	}

	// /reflect's agent: reads the evidence with its tool, writes the
	// experience only when chosen, with no shell (spec_048_harness_learning
	// HE-03).
	reflect, ok := reg.Get("harness-reflect")
	require.True(t, ok)
	assert.True(t, reg.IsBuiltin("harness-reflect"))
	for _, tool := range []string{"harness_evidence", "ask_user_question", "create_file", "replace_in_file"} {
		assert.Contains(t, reflect.Tools, tool)
	}
	assert.NotContains(t, reflect.Tools, "run_shell_command")
	for _, want := range []string{".agents/EXPERIENCE.md", "`## How to work`", "`## This project`", "`@EXPERIENCE.md`", "multi_select", "at most five", "60 entries", "Write only what was chosen", "then worked", "never guess the fix", "`.agents/scripts/`", "`scratch_script`"} {
		assert.Contains(t, reflect.SystemPrompt, want)
	}

	// Any kind of project, not only software: the spec agent asks the kind
	// and records it; setup and the updates read it.
	spec, _ := reg.Get("project-spec")
	for _, kind := range []string{"Software", "Research or science", "Data analysis", "Writing or documentation", "Something else", "`Kind: software|research|analysis|writing|other`", "Objectives"} {
		assert.Contains(t, spec.SystemPrompt, kind)
	}
	for _, name := range []string{"project-setup", "harness-update"} {
		a, _ := reg.Get(name)
		assert.Contains(t, a.SystemPrompt, "`Kind:`", "%s reads the kind", name)
		assert.Contains(t, a.SystemPrompt, "research", "%s knows research workspaces", name)
	}

	// /setup (and /init) leads with the specification: with none, the
	// setup agent runs the spec agent itself, in the foreground so its
	// questions reach the person, and carries on after it.
	setup, _ := reg.Get("project-setup")
	assert.Contains(t, setup.Tools, "invoke_agent")
	assert.Contains(t, setup.SystemPrompt, "invoke the `project-spec` agent")
	assert.Contains(t, setup.SystemPrompt, "not in the background")
	assert.Contains(t, setup.SystemPrompt, "Unattended, don't invoke it")
	assert.NotContains(t, setup.SystemPrompt, "Set up without a specification", "it no longer asks whether to")
	assert.Contains(t, spec.SystemPrompt, "When /setup invoked you", "the spec agent doesn't send people back to /setup")

	// What the harness learns (spec_048_harness_learning): setup starts
	// the experience file and its import, keeps how to work apart from
	// the project's facts, and offers rules and guardrails; the updates
	// read the evidence and cite it.
	for _, want := range []string{"`@EXPERIENCE.md`", "`## How to work` and `## This project`", `"How to work here"`, "**Rules and guardrails.**", "`builtin: limits`", "`paths:", "skip this step unattended"} {
		assert.Contains(t, setup.SystemPrompt, want)
	}
	// The setup and the spec keep the checklist current (a model that
	// only makes the list leaves it stuck on the first step) and ask with
	// forms, not in prose.
	for _, a := range []*AgentSpec{setup, spec} {
		assert.Contains(t, a.SystemPrompt, "each time a step starts (in_progress) and each time it ends (done)", a.Name)
		assert.Contains(t, a.SystemPrompt, "Send it again when you come back from another agent too.", a.Name)
		assert.Contains(t, a.SystemPrompt, "Ask the user only with ask_user_question, never as a question in your reply's text", a.Name)
	}
	update, _ := reg.Get("harness-update")
	assert.Contains(t, update.Tools, "harness_evidence")
	assert.Contains(t, update.SystemPrompt, "citing both a spec and the evidence first")

	// Blitz is the generalist; the coder is its coding specialist. Both
	// keep the working rules word for word: they're what makes the code
	// good, whoever writes it.
	coder, ok := reg.Get("coder")
	require.True(t, ok)
	assert.True(t, reg.IsBuiltin("coder"))
	assert.NotContains(t, puppy.SystemPrompt, "a coding agent")
	assert.Contains(t, puppy.Tools, "invoke_agent")
	assert.Contains(t, puppy.SystemPrompt, "goes to `coder`")
	assert.Contains(t, puppy.SystemPrompt, "Make a small change yourself")
	assert.Contains(t, puppy.SystemPrompt, "Never answer that you have no access, no history or no context: look.")
	assert.Contains(t, puppy.Tools, "recall_session")
	assert.Contains(t, puppy.SystemPrompt, "read that session's summary with `recall_session`")
	assert.Contains(t, puppy.SystemPrompt, "When the user just talks (a greeting, small talk, a thank-you), answer in a sentence of plain text, with no tools.")
	// Not every task is code: a picture isn't a reason to explore the files.
	assert.Contains(t, puppy.SystemPrompt, "Not every task is code")
	assert.Contains(t, puppy.SystemPrompt, "Don't explore for a task that doesn't need the workspace's files")
	assert.Contains(t, puppy.Tools, "generate_image")
	assert.Contains(t, puppy.SystemPrompt, "draw it with `generate_image`")
	assert.NotContains(t, puppy.SystemPrompt, "Explore directories with `list_files`", "exploring isn't a rule for every task")
	for _, tool := range []string{"activate_skill", "list_or_search_skills", "read_skill_file", "run_skill_script", "run_shell_command", "edit", "lsp", "graph_workspace"} {
		assert.Contains(t, coder.Tools, tool)
	}
	for _, tool := range []string{"read_skill_file", "run_skill_script", "graph_workspace"} {
		assert.Contains(t, puppy.Tools, tool)
	}
	assert.NotContains(t, coder.Tools, "invoke_agent", "a specialist doesn't hand on")
	assert.Contains(t, coder.SystemPrompt, "Load the stack's skills")
	assert.Contains(t, coder.SystemPrompt, "typescript")
	assert.Contains(t, coder.SystemPrompt, "sql")
	assert.Contains(t, coder.SystemPrompt, "outline")
	assert.Contains(t, puppy.SystemPrompt, "outline")
	for _, rule := range []string{
		"Be terse. No greetings, filler, jokes or commentary on yourself",
		"to sound engineering: small, focused changes; DRY, YAGNI and clear names; tests alongside behaviour changes.",
		"Keep files under about 600 lines",
		"Read existing files with `read_file` before modifying them",
		"For large files (>500 lines), use `search_workspace`, `grep`, or `lsp`", // Implements: AG-14c
		"Prefer `edit` or `replace_in_file` over `create_file` for existing files. Keep diffs targeted",
		"never with `find`",
		"cite each ID where it's done", // traced to the specification (spec_057 SDD-30)
	} {
		assert.Contains(t, puppy.SystemPrompt, rule)
		assert.Contains(t, coder.SystemPrompt, rule)
	}
	planner, ok := reg.Get("planning-agent")
	require.True(t, ok)
	assert.Contains(t, planner.Tools, "graph_workspace")
	assert.Contains(t, planner.SystemPrompt, "`search_workspace`")
	assert.Contains(t, planner.SystemPrompt, "`graph_workspace`")
	assert.Contains(t, planner.SystemPrompt, "outline")
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > 0 && len(substr) > 0 && (s[:len(substr)] == substr || (len(s) > len(substr) && (s[len(s)-len(substr):] == substr || checkSubstr(s, substr)))))
}

func checkSubstr(s, substr string) bool {
	for i := 0; i+len(substr) <= len(s); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

func TestAgentRunDefaults(t *testing.T) {
	cases := []struct {
		name    string
		front   string
		want    AgentMetadata
		problem string
	}{
		{name: "none", front: "name: a", want: AgentMetadata{Name: "a"}},
		{name: "all", front: "name: a\npermission_mode: accept-edits\nmax_turns: 12\nbackground: true", want: AgentMetadata{Name: "a", PermissionMode: "accept-edits", MaxTurns: 12, Background: true}},
		{name: "an unknown mode", front: "name: a\npermission_mode: yolo", problem: "permission_mode"},
		{name: "negative turns", front: "name: a\nmax_turns: -1", problem: "max_turns"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			spec, err := ParseMarkdownSpec([]byte("---\n" + c.front + "\n---\nprompt"))
			if c.problem != "" {
				assert.ErrorContains(t, err, c.problem)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, c.want, spec.AgentMetadata)
		})
	}
}

// TestParseMarkdownSpecRejects checks that each malformed spec is refused
// with an error naming the problem.
func TestParseMarkdownSpecRejects(t *testing.T) {
	cases := map[string]struct{ spec, want string }{
		"no closing delimiter": {"---\nname: x\n", "closing"},
		"bad yaml":             {"---\nname: [x\n---\nbody", "YAML"},
		"no name":              {"---\ndescription: x\n---\nbody", "name"},
		"bad permission mode":  {"---\nname: x\npermission_mode: wild\n---\nbody", "permission_mode"},
		"negative max turns":   {"---\nname: x\nmax_turns: -1\n---\nbody", "max_turns"},
		"bad isolation":        {"---\nname: x\nisolation: vm\n---\nbody", "isolation"},
		// N26 engine-sub-1 #1: a key it doesn't know isn't dropped.
		"a misspelt mode":       {"---\nname: x\npermissionMode: plan\n---\nbody", `unknown key "permissionMode"`},
		"a command's model key": {"---\nname: x\nmodel: anthropic/claude-haiku-4-5\n---\nbody", `unknown key "model"`},
		// #3: checked on load, not only on save.
		"an unknown agency":  {"---\nname: x\nagency_level: maximal\n---\nbody", "agency_level"},
		"a name with spaces": {"---\nname: My Reviewer\n---\nbody", "lowercase"},
		// #5: invoke_agent would refuse it on every call.
		"isolation without background": {"---\nname: x\nisolation: worktree\n---\nbody", "needs background"},
		// AG-45: the skills it needs, by version range.
		"a skill's bad range": {"---\nname: x\nskills: [sql-review@^1]\n---\nbody", "version range"},
		"a skill's bad name":  {"---\nname: x\nskills: [SQL Review]\n---\nbody", "skills:"},
		"a skill named twice": {"---\nname: x\nskills: [a, a@1.x]\n---\nbody", "named twice"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseMarkdownSpec([]byte(tc.spec))
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

// TestParseMarkdownSpecDelimiter checks that only a --- line ends the
// front matter, and a byte order mark is skipped (N26 engine-sub-1 #2).
func TestParseMarkdownSpecDelimiter(t *testing.T) {
	cases := []struct {
		name, in, description, prompt string
	}{
		{"--- inside a value", "---\nname: x\ndescription: Reviews code --- strictly\n---\nThe prompt.", "Reviews code --- strictly", "The prompt."},
		{"a byte order mark", "\ufeff---\nname: x\ndescription: d\n---\nP", "d", "P"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			spec, err := ParseMarkdownSpec([]byte(c.in))
			require.NoError(t, err)
			assert.Equal(t, c.description, spec.Description)
			assert.Equal(t, c.prompt, spec.SystemPrompt)
		})
	}
}

// TestInterpolatePromptLevels checks each agency level's instructions,
// with "" meaning high.
func TestInterpolatePromptLevels(t *testing.T) {
	spec := &AgentSpec{SystemPrompt: "{agency_instructions}|{{agency_instructions}}"}
	cases := map[string]string{
		"low":     "LOW agency",
		"Medium":  "MEDIUM agency",
		"extreme": "EXTREME agency",
		"high":    "Complete the requested task autonomously",
		"":        "Complete the requested task autonomously",
		"unknown": "Complete the requested task autonomously",
	}
	for level, want := range cases {
		t.Run(level, func(t *testing.T) {
			got := spec.InterpolatePrompt(level)
			assert.Contains(t, got, want)
			assert.NotContains(t, got, "agency_instructions", "both placeholder forms are filled")
			assert.NotContains(t, got, "{", "double-brace placeholder leaves no stray braces")
		})
	}
}

// AG-45: an agent names the skills it needs, each by a version range.
func TestAgentSkills(t *testing.T) {
	spec, err := ParseMarkdownSpec([]byte("---\nname: reviewer\nskills:\n  - sql-review@1.x\n  - {name: pii-scrub, version: 2.3.0}\n  - tone\n---\nReview it.\n"))
	require.NoError(t, err)
	require.Len(t, spec.Skills, 3)
	assert.Equal(t, "sql-review", spec.Skills[0].Name)
	assert.Equal(t, "1.x", spec.Skills[0].Version)
	assert.Equal(t, "2.3.0", spec.Skills[1].Version)
	assert.Equal(t, "", spec.Skills[2].Version)
	out, err := spec.Marshal()
	require.NoError(t, err)
	assert.Contains(t, string(out), "skills:\n    - sql-review@1.x\n    - pii-scrub@2.3.0\n    - tone\n")
	again, err := ParseMarkdownSpec(out)
	require.NoError(t, err)
	assert.Equal(t, spec.Skills, again.Skills)
}

// TestAgentTierFrontmatter verifies valid, empty, and invalid tier frontmatter
// values and confirms all 12 built-in agents declare their role-aligned tier
// (Implements: TIER-02).
func TestAgentTierFrontmatter(t *testing.T) {
	cases := []struct {
		name    string
		tier    string
		want    string
		wantErr string
	}{
		{name: "empty tier is valid", tier: "", want: ""},
		{name: "lightweight", tier: TierLightweight, want: TierLightweight},
		{name: "mid", tier: TierMid, want: TierMid},
		{name: "frontier", tier: TierFrontier, want: TierFrontier},
		{name: "unknown tier rejected", tier: "fast", wantErr: "tier:"},
		{name: "uppercase tier rejected", tier: "Mid", wantErr: "tier:"},
		{name: "whitespace tier rejected", tier: " mid ", wantErr: "tier:"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			front := "---\nname: test-agent\n"
			if tc.tier != "" {
				front += "tier: \"" + tc.tier + "\"\n"
			}
			front += "---\nprompt\n"
			spec, err := ParseMarkdownSpec([]byte(front))
			if tc.wantErr != "" {
				assert.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, spec.Tier)
		})
	}

	assert.True(t, ValidTier(TierLightweight))
	assert.True(t, ValidTier(TierMid))
	assert.True(t, ValidTier(TierFrontier))
	assert.False(t, ValidTier(""))
	assert.False(t, ValidTier("turbo"))

	reg, err := NewRegistry()
	require.NoError(t, err)
	wantBuiltin := map[string]string{
		"web-retriever":   TierLightweight,
		"agent-creator":   TierLightweight,
		"blitz":           TierMid,
		"coder":           TierMid,
		"qa":              TierMid,
		"helios":          TierMid,
		"project-setup":   TierMid,
		"harness-reflect": TierMid,
		"harness-update":  TierMid,
		"planning-agent":  TierFrontier,
		"project-spec":    TierFrontier,
		"model-judge":     TierFrontier,
	}
	for name, wantTier := range wantBuiltin {
		t.Run("builtin/"+name, func(t *testing.T) {
			a, ok := reg.Get(name)
			require.True(t, ok, "built-in agent %s missing", name)
			assert.Equal(t, wantTier, a.Tier)
		})
	}
}
