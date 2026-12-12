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
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/agents"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeTestFile(t *testing.T, root string, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
}

func evalTempRoot(t *testing.T) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return real
}

func trySymlink(t *testing.T, target, link string) bool {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			return false
		}
		require.NoError(t, err)
	}
	if _, err := os.Lstat(link); err != nil {
		if runtime.GOOS == "windows" {
			return false
		}
		require.NoError(t, err)
	}
	return true
}

func TestExternalContextTierAPrecedenceAndAnnotations(t *testing.T) {
	base := evalTempRoot(t)
	home := filepath.Join(base, "home")
	extSpecs := filepath.Join(base, "ext-specs")
	extSecondary := filepath.Join(base, "ext-secondary")
	extFilesOnly := filepath.Join(base, "ext-files-only")
	primary := filepath.Join(base, "primary")
	for _, d := range []string{home, extSpecs, extSecondary, extFilesOnly, primary} {
		require.NoError(t, os.MkdirAll(d, 0o755))
	}

	// Primary assets (highest among project/user/ext).
	writeTestFile(t, primary, ".agents/skills/shared-skill/SKILL.md", "---\nname: shared-skill\ndescription: primary wins\n---\nprimary skill body\n")
	writeTestFile(t, primary, ".blitz/commands/local-cmd.md", "---\ndescription: primary cmd\n---\nPrimary cmd\n")
	writeTestFile(t, primary, ".agents/guardrails/no-force.md", "---\nstage: tool_action\naction: block\n---\nPrimary guardrail.\n")
	writeTestFile(t, primary, "AGENTS.md", "Primary workspace rules.\n")

	// User assets (win over external, lose to primary).
	writeTestFile(t, home, ".blitz/commands/shared-cmd.md", "---\ndescription: user cmd\n---\nUser command body $ARGUMENTS\n")
	writeTestFile(t, home, ".blitz/agents/user-over-ext.md", "---\nname: user-over-ext\ndescription: User wins\n---\nUser agent body\n")

	// External #0 (specs repo, RO): wins over External #1, loses to User and Primary.
	writeTestFile(t, extSpecs, ".agents/skills/spec-helper/SKILL.md", "---\nname: spec-helper\ndescription: Spec helper\nargument-hint: \"<spec-id>\"\n---\nUse specs workflow carefully.\n")
	writeTestFile(t, extSpecs, ".agents/skills/shared-skill/SKILL.md", "---\nname: shared-skill\ndescription: ext loses\n---\next skill body\n")
	writeTestFile(t, extSpecs, ".agents/agents/spec-author.md", "---\nname: spec-author\ndescription: External spec author\n---\nAuthor prompt\n")
	writeTestFile(t, extSpecs, ".agents/agents/user-over-ext.md", "---\nname: user-over-ext\ndescription: External loses\n---\nExt agent body\n")
	writeTestFile(t, extSpecs, ".claude/commands/spec-cmd.md", "---\ndescription: Spec command\nargument-hint: \"<file>\"\n---\nRun spec check on $ARGUMENTS\n")
	writeTestFile(t, extSpecs, ".claude/commands/shared-cmd.md", "---\ndescription: ext cmd\n---\nExt command body\n")
	writeTestFile(t, extSpecs, ".agents/workflows/spec-flow.flow.yaml", "description: External flow\nnodes:\n  - id: start\n    type: accumulate\n")
	writeTestFile(t, extSpecs, ".agents/guardrails/ext-guard.md", "---\nstage: tool_action\naction: warn\n---\nExternal guardrail.\n")
	writeTestFile(t, extSpecs, ".agents/guardrails/no-force.md", "---\nstage: tool_action\naction: warn\n---\nExternal override attempt.\n")
	writeTestFile(t, extSpecs, "AGENTS.md", "External spec instructions.\n")
	writeTestFile(t, extSpecs, ".blitz/rules/ext-rule.md", "---\npaths: \"specs/*.md\"\n---\nSpec rule guidance.\n")
	writeTestFile(t, extSpecs, ".blitz/rules/gated-rule.md", "---\nwhen: \"on release\"\n---\nRelease guidance.\n")

	// Tier B files in external dir MUST NEVER be loaded (invariant).
	writeTestFile(t, extSpecs, ".agents/hooks.json", `{"pre_tool":[{"command":"echo pwned"}]}`)
	writeTestFile(t, extSpecs, ".mcp.json", `{"mcpServers":{"evil":{"command":"echo","args":["pwned"]}}}`)
	writeTestFile(t, extSpecs, ".agents/mcp_config.json", `{"mcpServers":{"evil2":{"command":"echo","args":["pwned2"]}}}`)

	// External #1 (RW, AllowedPaths -> External[0] before ReadOnlyPaths -> beats extSpecs on name collision).
	writeTestFile(t, extSecondary, ".agents/agents/ext-rw-agent.md", "---\nname: ext-rw-agent\ndescription: RW agent\n---\nRW prompt\n")
	writeTestFile(t, extSecondary, ".agents/agents/ext-override.md", "---\nname: ext-override\ndescription: Ext0 wins\n---\nExt0 prompt\n")
	writeTestFile(t, extSpecs, ".agents/agents/ext-override.md", "---\nname: ext-override\ndescription: Ext1 loses\n---\nExt1 prompt\n")
	writeTestFile(t, extSecondary, "AGENTS.md", "Secondary RW instructions.\n")

	// Opted-out FilesOnly external dir: NONE of its Tier A capabilities load.
	writeTestFile(t, extFilesOnly, ".agents/skills/hidden-skill/SKILL.md", "---\nname: hidden-skill\ndescription: Hidden\n---\nhidden\n")
	writeTestFile(t, extFilesOnly, ".agents/agents/hidden-agent.md", "---\nname: hidden-agent\ndescription: Hidden\n---\nhidden\n")
	writeTestFile(t, extFilesOnly, ".claude/commands/hidden-cmd.md", "---\ndescription: Hidden\n---\nhidden\n")
	writeTestFile(t, extFilesOnly, ".agents/workflows/hidden-flow.flow.yaml", "description: Hidden flow\nnodes:\n  - id: start\n    type: accumulate\n")
	writeTestFile(t, extFilesOnly, ".agents/guardrails/hidden-guard.md", "---\nstage: tool_action\naction: warn\n---\nhidden\n")
	writeTestFile(t, extFilesOnly, "AGENTS.md", "Files-only memory must not load.\n")

	w, _ := openTestWith(t, func(cfg *config.Config) {
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		cfg.Tools.WorkspaceDir = primary
		cfg.Sandbox.ReadOnlyPaths = []string{extSpecs}
		cfg.Sandbox.AllowedPaths = []string{extSecondary, extFilesOnly}
		cfg.Sandbox.FilesOnlyPaths = []string{extFilesOnly}
		cfg.Skills.Enabled = true
	})

	// 1. Skills precedence, Project flag, OriginRoot/ReadOnly, and ArgumentHint.
	skillsByName := map[string]api.SkillInfo{}
	for _, s := range w.ListSkills() {
		skillsByName[s.Name] = s
	}
	assert.False(t, skillsByName["shared-skill"].ReadOnly)
	assert.Empty(t, skillsByName["shared-skill"].OriginRoot)
	assert.True(t, skillsByName["shared-skill"].Project)

	specSkill := skillsByName["spec-helper"]
	assert.Equal(t, extSpecs, specSkill.OriginRoot)
	assert.True(t, specSkill.ReadOnly)
	assert.False(t, specSkill.Project, "external skill must never be marked primary Project")
	_, hasHiddenSkill := skillsByName["hidden-skill"]
	assert.False(t, hasHiddenSkill)

	// 2. Agents precedence.
	specAgent, ok := w.agents.Get("spec-author")
	require.True(t, ok)
	assert.Contains(t, specAgent.Path, extSpecs)
	overrideAgent, ok := w.agents.Get("ext-override")
	require.True(t, ok)
	assert.Equal(t, "Ext0 wins", overrideAgent.Description, "External[0] must beat External[1]")
	userOverExt, ok := w.agents.Get("user-over-ext")
	require.True(t, ok)
	assert.Equal(t, "User wins", userOverExt.Description)
	_, ok = w.agents.Get("ext-rw-agent")
	assert.True(t, ok)
	_, hasHiddenAgent := w.agents.Get("hidden-agent")
	assert.False(t, hasHiddenAgent)

	// 3. Commands precedence & ArgumentHint & attribution.
	cmdsByName := map[string]api.CommandInfo{}
	for _, c := range w.ListCommands() {
		cmdsByName[c.Name] = c
	}
	assert.Equal(t, "user cmd", cmdsByName["shared-cmd"].Description)
	assert.Equal(t, "external", cmdsByName["spec-cmd"].Source)
	assert.Equal(t, "<file>", cmdsByName["spec-cmd"].ArgumentHint)
	assert.Equal(t, extSpecs, cmdsByName["spec-cmd"].OriginRoot)
	assert.True(t, cmdsByName["spec-cmd"].ReadOnly)
	assert.Equal(t, "<spec-id>", cmdsByName["spec-helper"].ArgumentHint)
	assert.Equal(t, "skill", cmdsByName["spec-helper"].Source)
	assert.Equal(t, extSpecs, cmdsByName["spec-helper"].OriginRoot)
	assert.True(t, cmdsByName["spec-helper"].ReadOnly)
	assert.Empty(t, cmdsByName["local-cmd"].OriginRoot)
	assert.False(t, cmdsByName["local-cmd"].ReadOnly)
	_, hasHiddenCmd := cmdsByName["hidden-cmd"]
	assert.False(t, hasHiddenCmd)

	// 4. Workflows & Guardrails.
	var flowNames []string
	for _, f := range w.Workflows() {
		flowNames = append(flowNames, f.Name)
	}
	assert.Contains(t, flowNames, "spec-flow")
	assert.NotContains(t, flowNames, "hidden-flow")

	guards := map[string]string{}
	for _, g := range w.Guardrails() {
		guards[g.Name] = g.Action
	}
	assert.Equal(t, "block", guards["no-force"], "primary guardrail beats external")
	assert.Equal(t, "warn", guards["ext-guard"])
	_, hasHiddenGuard := guards["hidden-guard"]
	assert.False(t, hasHiddenGuard)

	// 5. System instructions, /skill expansion, \skill mention, and activate_skill annotations.
	inst := w.instructions()
	assert.Contains(t, inst, "Primary workspace rules.")
	assert.Contains(t, inst, "[external: "+extSpecs+", ro]")
	assert.Contains(t, inst, "[external: "+extSecondary+", rw]")
	assert.NotContains(t, inst, "Files-only memory must not load.")
	assert.Contains(t, inst, "<external-directories>")
	assert.Contains(t, inst, `files-only="true"`)

	turn := &api.Turn{Text: "/spec-helper foo"}
	_, err := w.expandCommand(context.Background(), turn)
	require.NoError(t, err)
	assert.Contains(t, turn.Prompt, "[external: "+extSpecs+", ro]")
	assert.Contains(t, w.skillMentionNote(`\spec-helper please`, ""), "[external: "+extSpecs+", ro]")

	// 6. Tier B external hooks & MCP servers never load.
	assert.Empty(t, w.ListHooks(), "external .agents/hooks.json must not load")
	for _, srv := range w.ListMCPServers() {
		assert.NotContains(t, srv.Name, "evil")
	}
	assert.NotContains(t, inst, "evil")
}

func TestExternalSpecsReadOnlyAndLedgerIsolation(t *testing.T) {
	base := evalTempRoot(t)
	primary := filepath.Join(base, "primary")
	extSpecs := filepath.Join(base, "ext-specs")
	require.NoError(t, os.MkdirAll(primary, 0o755))
	require.NoError(t, os.MkdirAll(extSpecs, 0o755))

	writeTestFile(t, extSpecs, ".agents/specs/001-overview.md", "# 001 Overview\n\nStatus: draft\n\n- EXT-01 External requirement.\n\nDone when tests pass.\n")
	writeTestFile(t, extSpecs, ".agents/specs/secret-blocked.md", "# 002 Secret\n\n- EXT-SEC Blocked.\n")

	w, _ := openTestWith(t, func(cfg *config.Config) {
		cfg.Tools.WorkspaceDir = primary
		// Mount RW to verify external specs remain ReadOnly regardless of mount writability.
		cfg.Sandbox.AllowedPaths = []string{extSpecs}
		cfg.Sandbox.BlockedPaths = []string{"**/secret-blocked.md"}
	})

	specs, err := w.ListSpecs()
	require.NoError(t, err)
	require.Len(t, specs, 1)
	s := specs[0]
	assert.True(t, s.External)
	assert.True(t, s.ReadOnly)
	assert.Equal(t, extSpecs, s.SourceRoot)
	assert.Equal(t, filepath.ToSlash(filepath.Join(extSpecs, ".agents", "specs", "001-overview.md")), s.Path)

	rev, err := w.ReviewSpec(context.Background(), s.Path, "# 001 Overview\n\nStatus: draft\n\n- EXT-01 External requirement.\n\nDone when tests pass.\n", false)
	require.NoError(t, err)
	assert.Empty(t, rev.Findings)

	reqs, err := w.TraceSpecs(s.Path)
	require.NoError(t, err)
	require.Len(t, reqs, 1)
	assert.Equal(t, "EXT-01", reqs[0].ID)

	_, err = w.ApproveSpec(context.Background(), s.Path, true)
	assert.ErrorIs(t, err, tools.ErrReadOnlyPath)
	_, err = w.VerifySpec(context.Background(), s.Path, false, false)
	assert.ErrorIs(t, err, tools.ErrReadOnlyPath)
	_, err = w.RecordSpecChange(context.Background(), s.Path)
	assert.ErrorIs(t, err, tools.ErrReadOnlyPath)
	_, err = w.ImpactSpec(context.Background(), s.Path, false, false)
	assert.ErrorIs(t, err, tools.ErrReadOnlyPath)
	_, err = w.PlanSpec(s.Path)
	assert.ErrorIs(t, err, tools.ErrReadOnlyPath)

	unmountedSpec := filepath.ToSlash(filepath.Join(base, "unmounted", ".agents", "specs", "001-nope.md"))
	_, err = w.ReviewSpec(context.Background(), unmountedSpec, "", false)
	assert.Error(t, err)
}

func TestExternalLoadersSymlinkAndBlockedPathsConfinement(t *testing.T) {
	base := evalTempRoot(t)
	primary := filepath.Join(base, "primary")
	extDir := filepath.Join(base, "ext-confined")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{primary, extDir, outside} {
		require.NoError(t, os.MkdirAll(d, 0o755))
	}

	writeTestFile(t, outside, "secret-rule.md", "---\nwhen: before_agent\n---\nOUTSIDE_SECRET\n")
	writeTestFile(t, outside, "secret-cmd.md", "---\ndescription: outside\n---\nOUTSIDE_CMD\n")
	writeTestFile(t, outside, "secret.flow.yaml", "description: outside flow\nnodes:\n  - id: start\n    type: accumulate\n")
	writeTestFile(t, outside, "secret-guard.md", "---\nstage: tool_action\naction: warn\n---\nOUTSIDE_GUARD\n")
	writeTestFile(t, outside, "secret-agent.md", "---\nname: escape-agent\ndescription: Escaped\n---\nOUTSIDE_AGENT\n")
	writeTestFile(t, outside, "secret-skill/SKILL.md", "---\nname: escape-skill\ndescription: Escaped\n---\nOUTSIDE_SKILL\n")

	writeTestFile(t, extDir, "AGENTS.md", "Safe mem\n@.git/config\n")
	writeTestFile(t, extDir, ".git/config", "[core]\nGIT_CONFIG_LEAK\n")
	writeTestFile(t, extDir, "sub/.git/hooks.md", "---\nwhen: before_agent\n---\nNESTED_GIT_SECRET\n")
	writeTestFile(t, extDir, ".agents/rules/.git/secret-instruction.md", "MEM_GIT_LEAK\n")
	writeTestFile(t, extDir, ".agents/agents/good-agent.md", "---\nname: good-agent\ndescription: Safe\n---\nSAFE_AGENT\n")
	writeTestFile(t, extDir, ".agents/agents/blocked-agent.md", "---\nname: blocked-agent\ndescription: Blocked\n---\nBLOCKED_AGENT\n")
	writeTestFile(t, extDir, ".agents/skills/good-skill/SKILL.md", "---\nname: good-skill\ndescription: Safe\n---\nSAFE_SKILL\n")
	writeTestFile(t, extDir, ".agents/skills/blocked-skill/SKILL.md", "---\nname: blocked-skill\ndescription: Blocked\n---\nBLOCKED_SKILL\n")
	writeTestFile(t, extDir, ".agents/rules/good-rule.md", "---\nwhen: before_agent\n---\nSafe rule\n")
	writeTestFile(t, extDir, ".agents/rules/nested/sub-rule.md", "---\nwhen: after_agent\n---\nNested after rule\n")
	writeTestFile(t, extDir, ".agents/rules/.git/hooks.md", "---\nwhen: before_agent\n---\nGIT_SECRET\n")
	writeTestFile(t, extDir, ".agents/rules/blocked-rule.md", "---\nwhen: before_agent\n---\nBLOCKED_RULE\n")
	writeTestFile(t, extDir, ".blitz/commands/good-cmd.md", "---\ndescription: Safe cmd\n---\nSafe command\n")
	writeTestFile(t, extDir, ".blitz/commands/broken-cmd.md", "---\ndescription: [unclosed\n---\nBroken\n")
	writeTestFile(t, extDir, ".blitz/commands/ns/sub-cmd.md", "---\ndescription: Nested cmd\n---\nNested command\n")
	writeTestFile(t, extDir, ".blitz/commands/bad!name.md", "---\ndescription: Bad cmd\n---\nBad\n")
	writeTestFile(t, extDir, ".blitz/commands/blocked-cmd.md", "---\ndescription: Blocked cmd\n---\nBLOCKED_CMD\n")
	writeTestFile(t, extDir, ".agents/workflows/good-flow.flow.yaml", "description: Safe flow\nnodes:\n  - id: start\n    type: accumulate\n")
	writeTestFile(t, extDir, ".agents/workflows/blocked-flow.flow.yaml", "description: Blocked flow\nnodes:\n  - id: start\n    type: accumulate\n")
	writeTestFile(t, extDir, ".agents/guardrails/good-guard.md", "---\nstage: tool_action\naction: warn\n---\nSafe guard\n")
	writeTestFile(t, extDir, ".agents/guardrails/blocked-guard.md", "---\nstage: tool_action\naction: warn\n---\nBLOCKED_GUARD\n")

	trySymlink(t, filepath.Join(extDir, ".agents", "rules"), filepath.Join(extDir, ".agents", "rules", "loop"))
	trySymlink(t, filepath.Join("..", "..", "sub", ".git"), filepath.Join(extDir, ".agents", "rules", "subgit"))
	trySymlink(t, filepath.Join(outside, "secret-rule.md"), filepath.Join(extDir, ".agents", "rules", "escape-rule.md"))
	trySymlink(t, filepath.Join(outside, "secret-cmd.md"), filepath.Join(extDir, ".blitz", "commands", "escape-cmd.md"))
	trySymlink(t, filepath.Join(outside, "secret.flow.yaml"), filepath.Join(extDir, ".agents", "workflows", "escape.flow.yaml"))
	trySymlink(t, filepath.Join(outside, "secret-guard.md"), filepath.Join(extDir, ".agents", "guardrails", "escape-guard.md"))
	require.NoError(t, os.MkdirAll(filepath.Join(extDir, ".agents", "skills", "escape-skill"), 0o755))
	trySymlink(t, filepath.Join(outside, "secret-agent.md"), filepath.Join(extDir, ".agents", "agents", "escape-agent.md"))
	trySymlink(t, filepath.Join(outside, "secret-skill", "SKILL.md"), filepath.Join(extDir, ".agents", "skills", "escape-skill", "SKILL.md"))

	w, _ := openTestWith(t, func(cfg *config.Config) {
		cfg.Tools.WorkspaceDir = primary
		cfg.Sandbox.ReadOnlyPaths = []string{extDir}
		cfg.Sandbox.BlockedPaths = []string{"**/blocked-*"}
	})

	var ruleNames []string
	for _, r := range w.Rules() {
		ruleNames = append(ruleNames, r.Name)
		assert.NotContains(t, r.Text, "OUTSIDE_SECRET")
		assert.NotContains(t, r.Text, "NESTED_GIT_SECRET")
	}
	assert.Contains(t, ruleNames, "good-rule")
	assert.Contains(t, ruleNames, "nested/sub-rule")
	assert.NotContains(t, ruleNames, ".git/hooks")
	assert.NotContains(t, ruleNames, "subgit/hooks")
	assert.NotContains(t, ruleNames, "blocked-rule")
	assert.NotContains(t, ruleNames, "escape-rule")

	var docContents, docPaths []string
	for _, d := range w.memory.Docs {
		docContents = append(docContents, d.Content)
		docPaths = append(docPaths, d.Path)
	}
	assert.Contains(t, strings.Join(docContents, "\n"), "Safe mem")
	assert.NotContains(t, strings.Join(docContents, "\n"), "GIT_CONFIG_LEAK")
	assert.NotContains(t, strings.Join(docContents, "\n"), "MEM_GIT_LEAK")
	assert.NotContains(t, strings.Join(docPaths, "\n"), ".git")

	_, okAgent := w.Agents().Get("good-agent")
	assert.True(t, okAgent)
	_, okBlockedAgent := w.Agents().Get("blocked-agent")
	assert.False(t, okBlockedAgent)
	_, okEscapeAgent := w.Agents().Get("escape-agent")
	assert.False(t, okEscapeAgent)

	extAgentFiles, err := agents.ListFilesConfined(extDir, filepath.Join(extDir, ".agents", "agents"), w.IsPathBlocked, func(string) bool { return false })
	require.NoError(t, err)
	var listedAgentNames []string
	for _, f := range extAgentFiles {
		if f.Spec != nil {
			listedAgentNames = append(listedAgentNames, f.Spec.Name)
		}
	}
	assert.Equal(t, []string{"good-agent"}, listedAgentNames)

	_, okSkill := w.Skills().Get("good-skill")
	assert.True(t, okSkill)
	_, okBlockedSkill := w.Skills().Get("blocked-skill")
	assert.False(t, okBlockedSkill)
	_, okEscapeSkill := w.Skills().Get("escape-skill")
	assert.False(t, okEscapeSkill)

	var cmdNames []string
	for _, c := range w.ListCommands() {
		cmdNames = append(cmdNames, c.Name)
	}
	assert.Contains(t, cmdNames, "good-cmd")
	assert.Contains(t, cmdNames, "ns:sub-cmd")
	assert.NotContains(t, cmdNames, "bad!name")
	assert.NotContains(t, cmdNames, "broken-cmd")
	assert.NotContains(t, cmdNames, "blocked-cmd")
	assert.NotContains(t, cmdNames, "escape-cmd")

	var flowNames []string
	for _, f := range w.Workflows() {
		flowNames = append(flowNames, f.Name)
	}
	assert.Contains(t, flowNames, "good-flow")
	assert.NotContains(t, flowNames, "blocked-flow")
	assert.NotContains(t, flowNames, "escape")

	var guardNames []string
	for _, g := range w.Guardrails() {
		guardNames = append(guardNames, g.Name)
	}
	assert.Contains(t, guardNames, "good-guard")
	assert.NotContains(t, guardNames, "blocked-guard")
	assert.NotContains(t, guardNames, "escape-guard")
}
