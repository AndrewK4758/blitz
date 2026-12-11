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

package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/skills"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const scriptSkill = `---
name: demo
execution_hints:
  environment_variables: [CP_PASSED, CP_WITHHELD]
scripts:
  - name: work
    language: python
    relative_path: scripts/work.py
    environment_variables: {GREETING: hi}
  - name: entry
    language: python
    relative_path: scripts/work.py
    entry_point: main
  - name: inline
    language: python
    inline_code: "import sys; print('inline', sys.argv[1:])"
  - name: slow
    language: python
    inline_code: "import time; time.sleep(30)"
    timeout_seconds: 1
  - name: ts
    language: typescript
    inline_code: "console.log(1)"
  - name: typed
    language: typescript
    relative_path: scripts/typed.ts
  - name: typed-entry
    language: typescript
    relative_path: scripts/typed.ts
    entry_point: main
  - name: ts-pkgs
    language: typescript
    inline_code: "import isOdd from 'is-odd'; console.log('odd', isOdd(3))"
    dependencies: ["is-odd@3.0.1"]
  - name: needs-pkgs
    language: python
    inline_code: "import six"
    dependencies: ["six==1.16.0"]
---
`

const workPy = `import os, sys
print("args", sys.argv[1:])
print("readme", open("README.md").read().strip())
print("env", os.environ.get("GREETING"), os.environ.get("CP_PASSED"), os.environ.get("CP_WITHHELD"), os.environ.get("CP_SECRET"))
try:
    open("README.md", "w").write("overwritten")
    print("workspace write: ALLOWED")
except OSError as e:
    print("workspace write: refused")
out = os.environ.get("SKILL_OUTPUT")
if out:
    open(os.path.join(out, "result.txt"), "w").write("done")
print("output", bool(out))

def main():
    print("entry point")
    return 3

if __name__ == "__main__":
    pass
`

const typedTS = `import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { twice } from "./helper.ts";

const readme: string = readFileSync("README.md", "utf8").trim();
console.log("args", JSON.stringify(process.argv.slice(2)), "readme", readme, "twice", twice(21));
try {
  writeFileSync("README.md", "overwritten");
  console.log("workspace write: ALLOWED");
} catch {
  console.log("workspace write: refused");
}
const out: string | undefined = process.env.SKILL_OUTPUT;
if (out) writeFileSync(join(out, "result.txt"), "done");

export function main(): number {
  console.log("entry point");
  return 3;
}
`

type scriptFixture struct {
	ws     string
	runner *SkillScripts
	reqs   *[]api.ApprovalRequest
}

func newScriptFixture(t *testing.T, tier string, approve bool, edit func(*config.SkillPolicy)) scriptFixture {
	t.Helper()
	skillsDir := t.TempDir()
	dir := filepath.Join(skillsDir, "demo")
	os.MkdirAll(filepath.Join(dir, "scripts"), 0o755)
	doc := scriptSkill
	if tier != "" {
		doc = strings.Replace(doc, "execution_hints:\n", "execution_hints:\n  hitl_tier: "+tier+"\n", 1)
	}
	os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(doc), 0o644)
	os.WriteFile(filepath.Join(dir, "scripts", "work.py"), []byte(workPy), 0o644)
	os.WriteFile(filepath.Join(dir, "scripts", "typed.ts"), []byte(typedTS), 0o644)
	os.WriteFile(filepath.Join(dir, "scripts", "helper.ts"), []byte("export const twice = (n: number): number => n * 2;\n"), 0o644)
	prov, _ := skills.NewProvider()
	require.NoError(t, prov.DiscoverExternal([]string{skillsDir}))

	wsDir, _ := filepath.EvalSymlinks(t.TempDir())
	os.WriteFile(filepath.Join(wsDir, "README.md"), []byte("original"), 0o644)
	ws, err := OpenWorkspace(WorkspaceOptions{Dir: wsDir})
	require.NoError(t, err)
	t.Cleanup(func() { ws.Close() })
	policy := config.DefaultConfig().Skills.Policy
	policy.EnvPassthrough = []string{"CP_PASSED"}
	if edit != nil {
		edit(&policy)
	}
	hooks, reqs := approverHooks(approve)
	r := NewSkillScripts(prov, policy, ws, hooks, NewPyEnvs(filepath.Join(t.TempDir(), "envs"), policy.Packages),
		ScriptBoxConfig{Mode: os.Getenv("BLITZ_PYENV_SANDBOX"), Blocked: ws.Blocked(), StateDir: t.TempDir()})
	if _, err := r.Box(); err != nil {
		t.Skipf("no script sandbox: %v", err)
	}
	if _, err := SystemPython(); err != nil {
		t.Skip(err)
	}
	return scriptFixture{ws: wsDir, runner: r, reqs: reqs}
}

func TestRunSkillScriptTier2(t *testing.T) {
	f := newScriptFixture(t, "", true, nil)
	t.Setenv("CP_PASSED", "passed")
	t.Setenv("CP_WITHHELD", "withheld")
	t.Setenv("CP_SECRET", "secret")
	out := f.runner.Run(context.Background(), RunSkillScriptInput{Skill: "demo", Script: "work", Args: []string{"a b", "c"}})
	require.Equal(t, "", out.Error, "%+v", out)
	require.Equal(t, 0, out.ExitCode, "%+v", out)
	for _, want := range []string{"args ['a b', 'c']", "readme original", "env hi passed None None", "workspace write: refused", "output True"} {
		t.Run(want, func(t *testing.T) {
			assert.Contains(t, out.Stdout, want, "stdout lacks %q:\n%s\n%s", want, out.Stdout, out.Stderr)
		})
	}
	b, _ := os.ReadFile(filepath.Join(f.ws, "README.md"))
	require.Equal(t, "original", string(b), "the script changed the workspace: %q", b)
	assert.Equal(t, "TIER_2_AUDITED_WRITE", out.Tier, "tier 2 should run without asking: %s, %d prompts", out.Tier, len(*f.reqs))
	assert.Len(t, *f.reqs, 0, "tier 2 should run without asking: %s, %d prompts", out.Tier, len(*f.reqs))
	require.True(t, strings.HasPrefix(out.OutputDir, SkillOutputDir+"/demo/work-"), "output: %q %v", out.OutputDir, out.Files)
	require.Len(t, out.Files, 1, "output: %q %v", out.OutputDir, out.Files)
	require.True(t, strings.HasSuffix(out.Files[0], "result.txt"), "output: %q %v", out.OutputDir, out.Files)
	b, _ = os.ReadFile(filepath.Join(f.ws, out.Files[0]))
	require.Equal(t, "done", string(b), "result file: %q", b)
}

func TestRunSkillScriptEntryInlineAndTier1(t *testing.T) {
	f := newScriptFixture(t, "TIER_1_AUTO_READ", true, func(p *config.SkillPolicy) { p.MinHITLTier = 1 })
	out := f.runner.Run(context.Background(), RunSkillScriptInput{Skill: "demo", Script: "entry"})
	require.Equal(t, 3, out.ExitCode, "entry point: %+v", out)
	require.Contains(t, out.Stdout, "entry point", "entry point: %+v", out)
	require.False(t, strings.Contains(out.Stdout, "args") && strings.Contains(out.Stdout, "__main__"), "entry point: %+v", out)
	assert.Equal(t, "", out.OutputDir, "tier 1 got an output directory: %+v", out)
	assert.Contains(t, out.Stdout, "output False", "tier 1 got an output directory: %+v", out)
	out = f.runner.Run(context.Background(), RunSkillScriptInput{Skill: "demo", Script: "inline", Args: []string{"x"}})
	require.Equal(t, 0, out.ExitCode, "inline: %+v", out)
	require.Contains(t, out.Stdout, "inline ['x']", "inline: %+v", out)
}

func TestRunSkillScriptTier3AsksEveryTime(t *testing.T) {
	f := newScriptFixture(t, "TIER_3_MANDATORY_APPROVAL", false, nil)
	out := f.runner.Run(context.Background(), RunSkillScriptInput{Skill: "demo", Script: "inline"})
	require.Contains(t, out.Error, "not approved", "tier 3 denied: %+v %+v", out, *f.reqs)
	require.Len(t, *f.reqs, 1, "tier 3 denied: %+v %+v", out, *f.reqs)
	require.Equal(t, "", (*f.reqs)[0].Key, "tier 3 denied: %+v %+v", out, *f.reqs)
}

func TestRunSkillScriptRefusals(t *testing.T) {
	f := newScriptFixture(t, "", false, func(p *config.SkillPolicy) { p.Languages = []string{"python"} })
	for script, want := range map[string]string{
		"ts":      `language "typescript" isn't in skills.policy.languages`,
		"missing": `has no script "missing"`,
	} {
		t.Run(script, func(t *testing.T) {
			out := f.runner.Run(context.Background(), RunSkillScriptInput{Skill: "demo", Script: script})
			assert.Contains(t, out.Error, want, "%s: %+v", script, out)
		})
	}
	out := f.runner.Run(context.Background(), RunSkillScriptInput{Skill: "nope", Script: "x"})
	assert.Contains(t, out.Error, "no skill", "unknown skill: %+v", out)
	// Installing packages needs its own approval, rememberable per package list.
	out = f.runner.Run(context.Background(), RunSkillScriptInput{Skill: "demo", Script: "needs-pkgs"})
	require.Contains(t, out.Error, "not approved", "install: %+v %+v", out, *f.reqs)
	require.Len(t, *f.reqs, 1, "install: %+v %+v", out, *f.reqs)
	r := (*f.reqs)[0]
	assert.Equal(t, api.ActionNetwork, r.Kind, "install approval: %+v", r)
	assert.True(t, strings.HasPrefix(r.Key, "pyenv:"), "install approval: %+v", r)
	assert.Contains(t, r.Detail, "six==1.16.0", "install approval: %+v", r)
	assert.Contains(t, r.Detail, "--only-binary :all:", "install approval: %+v", r)
}

func TestRunSkillScriptTimeout(t *testing.T) {
	f := newScriptFixture(t, "", true, nil)
	out := f.runner.Run(context.Background(), RunSkillScriptInput{Skill: "demo", Script: "slow"})
	require.True(t, out.TimedOut, "%+v", out)
	require.Contains(t, out.Error, "timeout", "%+v", out)
}

func TestActivateSkillListsScripts(t *testing.T) {
	f := newScriptFixture(t, "", true, nil)
	skill, _ := f.runner.provider.Get("demo")
	count := func(p config.SkillPolicy) (allowed, blocked int) {
		for _, v := range skills.Evaluate(skill, p).Scripts {
			if v.Allowed {
				allowed++
			} else {
				blocked++
			}
		}
		return allowed, blocked
	}
	allowed, blocked := count(config.DefaultConfig().Skills.Policy)
	assert.Equal(t, [2]int{9, 0}, [2]int{allowed, blocked}, "default policy")
	pyOnly := config.DefaultConfig().Skills.Policy
	pyOnly.Languages = []string{"python"}
	allowed, blocked = count(pyOnly)
	assert.Equal(t, [2]int{5, 4}, [2]int{allowed, blocked}, "python only: the TypeScript scripts are blocked")
}

// The whole path with packages: approval, build, and a run that imports
// them. Needs the network: BLITZ_PYENV_TESTS=1.
func TestRunSkillScriptInstallsPackages(t *testing.T) {
	if os.Getenv("BLITZ_PYENV_TESTS") != "1" {
		t.Skip("set BLITZ_PYENV_TESTS=1 (needs the network)")
	}
	f := newScriptFixture(t, "", true, nil)
	out := f.runner.Run(context.Background(), RunSkillScriptInput{Skill: "demo", Script: "needs-pkgs"})
	require.Equal(t, "", out.Error, "%+v (%d approvals)", out, len(*f.reqs))
	require.Equal(t, 0, out.ExitCode, "%+v (%d approvals)", out, len(*f.reqs))
	require.Len(t, *f.reqs, 1, "%+v (%d approvals)", out, len(*f.reqs))
	// Built once: the next run doesn't ask or install again.
	second := f.runner.Run(context.Background(), RunSkillScriptInput{Skill: "demo", Script: "needs-pkgs"})
	require.Equal(t, 0, second.ExitCode, "second run: %+v", second)
	require.Len(t, *f.reqs, 1, "the second run asks nothing more")
	envs := f.runner.Envs().List()
	require.Len(t, envs, 1, "envs: %+v", envs)
	require.Equal(t, "demo", envs[0].Skills[0], "envs: %+v", envs)
	t.Logf("sandbox %s", out.Sandbox)
}

// TypeScript scripts run on node, types stripped, sandboxed like Python's
// (BL-SK-01).
func TestRunTypeScriptScript(t *testing.T) {
	if _, err := SystemNode(); err != nil {
		t.Skip(err)
	}
	f := newScriptFixture(t, "TIER_2_AUDITED_WRITE", true, nil)
	out := f.runner.Run(context.Background(), RunSkillScriptInput{Skill: "demo", Script: "typed", Args: []string{"a b"}})
	require.Equal(t, "", out.Error, "%+v", out)
	require.Equal(t, 0, out.ExitCode, "%+v", out)
	assert.Contains(t, out.Stdout, `args ["a b"] readme original twice 42`)
	assert.Contains(t, out.Stdout, "workspace write: refused")
	require.Len(t, out.Files, 1, "%+v", out)
	b, _ := os.ReadFile(filepath.Join(f.ws, out.Files[0]))
	assert.Equal(t, "done", string(b))

	entry := f.runner.Run(context.Background(), RunSkillScriptInput{Skill: "demo", Script: "typed-entry"})
	require.Equal(t, "", entry.Error, "%+v", entry)
	assert.Equal(t, 3, entry.ExitCode, "the entry point's return is the exit code: %+v", entry)
	assert.Contains(t, entry.Stdout, "entry point")

	inline := f.runner.Run(context.Background(), RunSkillScriptInput{Skill: "demo", Script: "ts"})
	require.Equal(t, 0, inline.ExitCode, "%+v", inline)
	assert.Equal(t, "1\n", inline.Stdout)
}

func TestTypeScriptPackages(t *testing.T) {
	if _, err := SystemNode(); err != nil {
		t.Skip(err)
	}
	f := newScriptFixture(t, "", false, nil)
	out := f.runner.Run(context.Background(), RunSkillScriptInput{Skill: "demo", Script: "ts-pkgs"})
	require.Contains(t, out.Error, "not approved", "%+v", out)
	require.Len(t, *f.reqs, 1)
	r := (*f.reqs)[0]
	assert.True(t, strings.HasPrefix(r.Key, "nodeenv:"), "%+v", r)
	assert.Contains(t, r.Detail, "npm install --ignore-scripts")
	assert.Contains(t, r.Detail, "is-odd@3.0.1")
	if os.Getenv("BLITZ_PYENV_TESTS") != "1" {
		t.Skip("set BLITZ_PYENV_TESTS=1 to install for real (needs the network)")
	}
	g := newScriptFixture(t, "", true, nil)
	out = g.runner.Run(context.Background(), RunSkillScriptInput{Skill: "demo", Script: "ts-pkgs"})
	require.Equal(t, "", out.Error, "%+v", out)
	assert.Equal(t, "odd true\n", out.Stdout)
}

func TestNodeVersion(t *testing.T) {
	for in, want := range map[string][3]int{"v22.16.0\n": {22, 16, 0}, "v24.1.3": {24, 1, 3}} {
		got, ok := nodeVersion(in)
		assert.True(t, ok, in)
		assert.Equal(t, want, got)
	}
	_, ok := nodeVersion("node 22")
	assert.False(t, ok)
}

// A shell script found in scripts/ runs with /bin/sh in the sandbox, its
// arguments and SKILL_DIR passed; a cmd script is refused off Windows
// (SK-105).
func TestRunShellScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts run on macOS and Linux")
	}
	skillsDir := t.TempDir()
	dir := filepath.Join(skillsDir, "shelly")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "scripts"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: shelly\ndescription: d\n---\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "scripts", "hello.sh"), []byte("echo \"hello $1|$2\"\ntest -n \"$SKILL_DIR\" && echo dir\nexit 3\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "scripts", "win.cmd"), []byte("@echo off\necho hi\n"), 0o644))
	prov, _ := skills.NewProvider()
	require.NoError(t, prov.DiscoverExternal([]string{skillsDir}))
	wsDir, _ := filepath.EvalSymlinks(t.TempDir())
	ws, err := OpenWorkspace(WorkspaceOptions{Dir: wsDir})
	require.NoError(t, err)
	t.Cleanup(func() { ws.Close() })
	policy := config.DefaultConfig().Skills.Policy
	hooks, _ := approverHooks(true)
	r := NewSkillScripts(prov, policy, ws, hooks, NewPyEnvs(filepath.Join(t.TempDir(), "envs"), policy.Packages),
		ScriptBoxConfig{Mode: os.Getenv("BLITZ_PYENV_SANDBOX"), Blocked: ws.Blocked(), StateDir: t.TempDir()})
	if _, err := r.Box(); err != nil {
		t.Skipf("no script sandbox: %v", err)
	}

	out := r.Run(context.Background(), RunSkillScriptInput{Skill: "shelly", Script: "hello", Args: []string{"a b", "c"}})
	require.Empty(t, out.Error, "%+v", out)
	assert.Equal(t, 3, out.ExitCode, "%+v", out)
	assert.Equal(t, "hello a b|c\ndir\n", out.Stdout, "%+v", out)

	out = r.Run(context.Background(), RunSkillScriptInput{Skill: "shelly", Script: "win"})
	assert.Contains(t, out.Error, "cmd scripts run on Windows only")
}

// A JavaScript script runs with node; a PowerShell one with pwsh, when
// it's installed (SK-106).
func TestRunJavaScriptAndPowerShell(t *testing.T) {
	skillsDir := t.TempDir()
	dir := filepath.Join(skillsDir, "multi")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "scripts"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: multi\ndescription: d\n---\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "scripts", "hi.mjs"), []byte("console.log('js', process.argv.slice(2).join('|'))\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "scripts", "hi.ps1"), []byte("Write-Output \"ps $($args -join '|')\"\n"), 0o644))
	prov, _ := skills.NewProvider()
	require.NoError(t, prov.DiscoverExternal([]string{skillsDir}))
	wsDir, _ := filepath.EvalSymlinks(t.TempDir())
	ws, err := OpenWorkspace(WorkspaceOptions{Dir: wsDir})
	require.NoError(t, err)
	t.Cleanup(func() { ws.Close() })
	policy := config.DefaultConfig().Skills.Policy
	hooks, _ := approverHooks(true)
	r := NewSkillScripts(prov, policy, ws, hooks, NewPyEnvs(filepath.Join(t.TempDir(), "envs"), policy.Packages),
		ScriptBoxConfig{Mode: os.Getenv("BLITZ_PYENV_SANDBOX"), Blocked: ws.Blocked(), StateDir: t.TempDir()})
	if _, err := r.Box(); err != nil {
		t.Skipf("no script sandbox: %v", err)
	}
	t.Run("javascript", func(t *testing.T) {
		if _, err := SystemNode(); err != nil {
			t.Skip(err)
		}
		out := r.Run(context.Background(), RunSkillScriptInput{Skill: "multi", Script: "hi.mjs", Args: []string{"a", "b"}})
		require.Empty(t, out.Error, "%+v", out)
		assert.Equal(t, "js a|b\n", out.Stdout)
	})
	t.Run("powershell", func(t *testing.T) {
		out := r.Run(context.Background(), RunSkillScriptInput{Skill: "multi", Script: "hi.ps1", Args: []string{"a"}})
		if strings.Contains(out.Error, "need pwsh") {
			t.Skip(out.Error)
		}
		require.Empty(t, out.Error, "%+v", out)
		assert.Equal(t, "ps a\n", out.Stdout)
	})
}

// test.py and test.ts side by side, each edited after a first run: each
// runs itself, with its edits, and never the other (the two shared the
// name "test", so running the TypeScript one ran the Python one).
func TestSameNamedScriptsRunThemselves(t *testing.T) {
	skillsDir := t.TempDir()
	dir := filepath.Join(skillsDir, "pair")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "scripts"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: pair\ndescription: d\n---\n"), 0o644))
	write := func(name, body string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "scripts", name), []byte(body), 0o644))
	}
	write("test.py", "print('py one')\n")
	write("test.ts", "console.log('ts one');\n")
	prov, _ := skills.NewProvider()
	require.NoError(t, prov.DiscoverExternal([]string{skillsDir}))
	wsDir, _ := filepath.EvalSymlinks(t.TempDir())
	ws, err := OpenWorkspace(WorkspaceOptions{Dir: wsDir})
	require.NoError(t, err)
	t.Cleanup(func() { ws.Close() })
	policy := config.DefaultConfig().Skills.Policy
	hooks, _ := approverHooks(true)
	r := NewSkillScripts(prov, policy, ws, hooks, NewPyEnvs(filepath.Join(t.TempDir(), "envs"), policy.Packages),
		ScriptBoxConfig{Mode: os.Getenv("BLITZ_PYENV_SANDBOX"), Blocked: ws.Blocked(), StateDir: t.TempDir()})
	if _, err := r.Box(); err != nil {
		t.Skipf("no script sandbox: %v", err)
	}
	_, pyErr := SystemPython()
	_, nodeErr := SystemNode()
	run := func(script, want string, skip error) {
		t.Helper()
		if skip != nil {
			t.Log(skip)
			return
		}
		out := r.Run(context.Background(), RunSkillScriptInput{Skill: "pair", Script: script})
		require.Empty(t, out.Error, "%+v", out)
		assert.Equal(t, want, out.Stdout, "%s", script)
	}
	run("test.py", "py one\n", pyErr)
	run("test.ts", "ts one\n", nodeErr)
	write("test.ts", "console.log('ts one');\nconsole.log('ts two');\n")
	write("test.py", "print('py one')\nprint('py two')\n")
	require.NoError(t, prov.Reload())
	run("test.ts", "ts one\nts two\n", nodeErr)
	run("test.py", "py one\npy two\n", pyErr)
}

// Scripts not reviewed with this content are asked about before each
// run, whatever the tier; refused, they don't run (SK-108).
func TestUnreviewedScriptsAsk(t *testing.T) {
	for _, approve := range []bool{false, true} {
		t.Run(map[bool]string{false: "refused", true: "approved"}[approve], func(t *testing.T) {
			f := newScriptFixture(t, "", approve, func(p *config.SkillPolicy) {
				p.Reviewed = func(string, string) bool { return false }
			})
			out := f.runner.Run(context.Background(), RunSkillScriptInput{Skill: "demo", Script: "work", Args: []string{"x"}})
			var asked bool
			for _, r := range *f.reqs {
				if strings.Contains(r.Detail, "new or changed since they were reviewed") && r.MustAsk {
					asked = true
				}
			}
			assert.True(t, asked, "%+v", *f.reqs)
			if approve {
				assert.Empty(t, out.Error, "%+v", out)
			} else {
				assert.NotEmpty(t, out.Error, "%+v", out)
				assert.Empty(t, out.Stdout)
			}
		})
	}
}

func TestRunSkillScriptBuiltin(t *testing.T) {
	skillDoc := `---
name: builtin-audit
description: Builtin audit skill
execution_hints:
  hitl_tier: TIER_1_AUTO_READ
scripts:
  - name: go-audit
    language: builtin
    entry_point: go.audit
  - name: bad-entry
    language: builtin
    entry_point: nope.audit
---
`
	prov, err := skills.NewProviderFromFS(fstest.MapFS{
		"builtin-audit/SKILL.md": &fstest.MapFile{Data: []byte(skillDoc)},
	})
	require.NoError(t, err)

	wsDir, _ := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, os.WriteFile(filepath.Join(wsDir, "main.go"), []byte("package main\n"+strings.Repeat("// line\n", 505)), 0o644))
	ws, err := OpenWorkspace(WorkspaceOptions{Dir: wsDir})
	require.NoError(t, err)
	t.Cleanup(func() { ws.Close() })

	policy := config.DefaultConfig().Skills.Policy
	hooks, _ := approverHooks(true)
	runner := NewSkillScripts(prov, policy, ws, hooks, nil, ScriptBoxConfig{})

	t.Run("success", func(t *testing.T) {
		out := runner.Run(context.Background(), RunSkillScriptInput{Skill: "builtin-audit", Script: "go-audit"})
		require.Empty(t, out.Error)
		assert.Equal(t, 0, out.ExitCode)
		assert.Equal(t, "builtin", out.Sandbox)
		assert.Contains(t, out.Stdout, `"analyzer":"go.audit"`)
		assert.Contains(t, out.Stdout, `"monolithic-file"`)
	})

	t.Run("bad entry_point", func(t *testing.T) {
		out := runner.Run(context.Background(), RunSkillScriptInput{Skill: "builtin-audit", Script: "bad-entry"})
		assert.Equal(t, 1, out.ExitCode)
		assert.Equal(t, "builtin", out.Sandbox)
		assert.Contains(t, out.Error, "unknown builtin entry_point")
	})

	t.Run("timeout", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		out := runner.Run(ctx, RunSkillScriptInput{Skill: "builtin-audit", Script: "go-audit"})
		assert.Equal(t, 1, out.ExitCode)
		assert.True(t, out.TimedOut)
		assert.NotEmpty(t, out.Error)
	})
}

func TestBuiltinLanguageSkillsAuditEndToEnd(t *testing.T) {
	prov, err := skills.NewProvider()
	require.NoError(t, err)

	wsDir, _ := filepath.EvalSymlinks(t.TempDir())
	for name, body := range map[string]string{
		"main.go":          "package main\nfunc main() {}\n",
		"app.py":           "def hello() -> str:\n    return 'hi'\n",
		"index.ts":         "export function greet(name: string): string { return name; }\n",
		"Button.tsx":       "export function Button() { return <button type='button'>Save</button>; }\n",
		"queries/list.sql": "SELECT id FROM users ORDER BY id LIMIT 10;\n",
	} {
		p := filepath.Join(wsDir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	}
	ws, err := OpenWorkspace(WorkspaceOptions{Dir: wsDir})
	require.NoError(t, err)
	t.Cleanup(func() { ws.Close() })

	hooks, _ := approverHooks(true)
	runner := NewSkillScripts(prov, config.DefaultConfig().Skills.Policy, ws, hooks, nil, ScriptBoxConfig{})

	for skillName, wantAnalyzer := range map[string]string{
		"go":         "go.audit",
		"python":     "python.audit",
		"typescript": "typescript.audit",
		"react":      "react.audit",
		"sql":        "sql.audit",
	} {
		t.Run(skillName, func(t *testing.T) {
			out := runner.Run(context.Background(), RunSkillScriptInput{Skill: skillName, Script: "audit"})
			require.Empty(t, out.Error, "%+v", out)
			assert.Equal(t, 0, out.ExitCode)
			assert.Equal(t, "builtin", out.Sandbox)
			assert.Contains(t, out.Stdout, `"`+wantAnalyzer+`"`)
		})
	}
}

func TestExternalTypeScriptSkillConfinement(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	wsDir := filepath.Join(base, "ws")
	extDir := filepath.Join(base, "ext")
	skillDir := filepath.Join(extDir, ".agents", "skills", "ts-ext")
	require.NoError(t, os.MkdirAll(wsDir, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(skillDir, "scripts"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(skillDir, "references", ".git"), 0o755))

	write := func(p, body string) {
		t.Helper()
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	}
	write(filepath.Join(skillDir, "SKILL.md"), `---
name: ts-ext
description: External TS skill
scripts:
  - name: check
    language: typescript
    relative_path: scripts/check.ts
  - name: blocked_ts
    language: typescript
    relative_path: scripts/secret.ts
  - name: hidden_env
    language: typescript
    relative_path: references/.env
  - name: git_ts
    language: typescript
    relative_path: references/.git/evil.ts
---
Check SKILL_DIR.
`)
	write(filepath.Join(skillDir, ".env"), "ROOT_SECRET=1\n")
	write(filepath.Join(skillDir, "references", "ok.md"), "SAFE_OK\n")
	write(filepath.Join(skillDir, "references", "secret.md"), "SECRET_FILE\n")
	write(filepath.Join(skillDir, "references", ".env"), "console.log('LEAKED_ENV');\n")
	write(filepath.Join(skillDir, "references", ".git", "config"), "GIT_CONFIG\n")
	write(filepath.Join(skillDir, "references", ".git", "evil.ts"), "console.log('LEAKED_GIT');\n")
	write(filepath.Join(skillDir, "scripts", "secret.ts"), "console.log('LEAKED_SECRET');\n")
	write(filepath.Join(skillDir, "scripts", "check.ts"), `import fs from 'node:fs';
import path from 'node:path';
const root = process.env.SKILL_DIR || '';
const checks = ['references/ok.md', '.env', 'env', 'references/secret.md', 'references/.env', 'references/.git/config', 'scripts/secret.ts'];
console.log(JSON.stringify(Object.fromEntries(checks.map((p) => [p, fs.existsSync(path.join(root, p))]))));
`)

	// Unconfined local skill with a missing relative_path exercises copyScript's ScriptPath error branch.
	localSkillDir := filepath.Join(wsDir, ".agents", "skills", "local-missing")
	require.NoError(t, os.MkdirAll(localSkillDir, 0o755))
	write(filepath.Join(localSkillDir, "SKILL.md"), "---\nname: local-missing\ndescription: Missing TS\nscripts:\n  - name: ghost\n    language: typescript\n    relative_path: scripts/missing.ts\n---\nBody\n")

	ws, err := OpenWorkspace(WorkspaceOptions{
		Dir:           wsDir,
		ReadOnlyPaths: []string{extDir},
		BlockedPaths:  []string{"**/secret.md", "**/secret.ts"},
		HiddenPaths:   []string{"**/.env"},
	})
	require.NoError(t, err)
	t.Cleanup(func() { ws.Close() })

	prov, err := skills.NewProvider()
	require.NoError(t, err)
	prov.SetExternalOrigins([]skills.ExternalOrigin{{Dir: extDir, Mode: "ro"}})
	prov.SetBlocked(func(p string) bool {
		_, blocked := ws.KeptFromModel(p)
		return blocked
	})
	require.NoError(t, prov.DiscoverExternal([]string{
		filepath.Join(extDir, ".agents", "skills"),
		filepath.Join(wsDir, ".agents", "skills"),
	}))

	hooks, _ := approverHooks(true)
	pol := config.DefaultConfig().Skills.Policy
	runner := NewSkillScripts(prov, pol, ws, hooks, nil,
		ScriptBoxConfig{Mode: os.Getenv("BLITZ_PYENV_SANDBOX"), Blocked: ws.Blocked(), StateDir: t.TempDir()})

	for _, name := range []string{"blocked_ts", "hidden_env", "git_ts"} {
		out := runner.Run(context.Background(), RunSkillScriptInput{Skill: "ts-ext", Script: name})
		assert.NotEmpty(t, out.Error, "blocked script %s must fail closed", name)
	}

	if _, err := SystemNode(); err != nil {
		t.Skipf("node not available: %v", err)
	}
	missOut := runner.Run(context.Background(), RunSkillScriptInput{Skill: "local-missing", Script: "ghost"})
	assert.NotEmpty(t, missOut.Error, "missing TS script must fail in copyScript")

	okOut := runner.Run(context.Background(), RunSkillScriptInput{Skill: "ts-ext", Script: "check"})
	if okOut.Error != "" && strings.Contains(okOut.Error, "sandbox") {
		t.Skipf("script sandbox unavailable in test environment: %s", okOut.Error)
	}
	require.Empty(t, okOut.Error, "%+v", okOut)
	assert.Equal(t, 0, okOut.ExitCode)
	assert.Contains(t, okOut.Stdout, `"references/ok.md":true`)
	for _, excluded := range []string{".env", "env", "references/secret.md", "references/.env", "references/.git/config", "scripts/secret.ts"} {
		assert.Contains(t, okOut.Stdout, `"`+excluded+`":false`, "SKILL_DIR must exclude %s (stdout=%s)", excluded, okOut.Stdout)
	}
}
