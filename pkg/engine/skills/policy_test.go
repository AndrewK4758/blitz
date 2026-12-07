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

package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func defaultPolicy() config.SkillPolicy { return config.DefaultConfig().Skills.Policy }

// skillFrom loads a skill from a SKILL.md in its own directory, so it has
// files to hash.
func skillFrom(t *testing.T, doc string) *Skill {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(doc), 0o644))
	p, _ := NewProvider()
	require.NoError(t, p.DiscoverExternal([]string{dir}))
	for _, s := range p.List() {
		if s.Path == filepath.Join(dir, "SKILL.md") {
			return s
		}
	}
	t.Fatal("skill not loaded")
	return nil
}

func withScript(extra string) string {
	return "---\nname: s\n" + extra + "\nscripts:\n  - name: run\n    language: python\n    inline_code: \"print(1)\"\n---\n"
}

func TestTierIsTheStricterOfSkillAndPolicy(t *testing.T) {
	cases := []struct {
		hints       string
		minTier     int
		allowBypass bool
		want        HITLTier
		wantBypass  bool
	}{
		{"", 2, false, Tier2AuditedWrite, false}, // unspecified -> the policy's minimum
		{"execution_hints: {hitl_tier: TIER_1_AUTO_READ}", 2, false, Tier2AuditedWrite, false},
		{"execution_hints: {hitl_tier: TIER_3_MANDATORY_APPROVAL}", 2, false, Tier3MandatoryApproval, false},
		{"execution_hints: {hitl_tier: TIER_1_AUTO_READ}", 0, false, Tier1AutoRead, false}, // min 0 never means bypass
		{"execution_hints: {requires_human_approval: true, hitl_tier: TIER_1_AUTO_READ}", 1, false, Tier3MandatoryApproval, false},
		// Tier 0 needs both the skill's and the policy's consent.
		{"execution_hints: {hitl_tier: TIER_0_BYPASS_ALL}", 2, true, Tier3MandatoryApproval, false},
		{"execution_hints: {hitl_tier: TIER_0_BYPASS_ALL, allow_hitl_bypass: true}", 2, false, Tier3MandatoryApproval, false},
		{"execution_hints: {hitl_tier: TIER_0_BYPASS_ALL, allow_hitl_bypass: true}", 2, true, Tier0BypassAll, true},
		// The compiled reference's tier applies when the hints give none.
		{"compiled_reference: {hitl_tier: TIER_3_MANDATORY_APPROVAL}", 1, false, Tier3MandatoryApproval, false},
	}
	for _, c := range cases {
		p := defaultPolicy()
		p.MinHITLTier, p.AllowHITLBypass = c.minTier, c.allowBypass
		ev := Evaluate(skillFrom(t, withScript(c.hints)), p)
		assert.Equal(t, c.want, ev.Tier, "%q (min %d, bypass %v): got %v/%v, want %v/%v", c.hints, c.minTier, c.allowBypass, ev.Tier, ev.Bypass, c.want, c.wantBypass)
		assert.Equal(t, c.wantBypass, ev.Bypass, "%q (min %d, bypass %v): got %v/%v, want %v/%v", c.hints, c.minTier, c.allowBypass, ev.Tier, ev.Bypass, c.want, c.wantBypass)
	}
}

func TestNetworkEnvAndTimeout(t *testing.T) {
	s := skillFrom(t, withScript("execution_hints:\n  custom_hints: {network: required}\n  environment_variables: [GITHUB_TOKEN, AWS_SECRET_ACCESS_KEY]\n  timeout_seconds: 900"))
	p := defaultPolicy()
	ev := Evaluate(s, p)
	require.False(t, ev.Network, "network denied by default: %+v", ev)
	require.False(t, ev.Runnable(), "network denied by default: %+v", ev)
	require.Contains(t, strings.Join(ev.Blocked, " "), "needs the network", "network denied by default: %+v", ev)
	p.Network, p.NetworkAllow = "allowlist", []string{"s"}
	p.EnvPassthrough = []string{"GITHUB_*"}
	ev = Evaluate(s, p)
	require.True(t, ev.Network, "allowlisted: %+v", ev)
	require.True(t, ev.Runnable(), "allowlisted: %+v", ev)
	require.Equal(t, []string{"GITHUB_TOKEN"}, ev.Env, "env %v withheld %v", ev.Env, ev.Withheld)
	require.Equal(t, []string{"AWS_SECRET_ACCESS_KEY"}, ev.Withheld, "env %v withheld %v", ev.Env, ev.Withheld)
	require.Equal(t, 300, ev.Scripts[0].TimeoutSeconds, "timeout %d, want the policy's 300", ev.Scripts[0].TimeoutSeconds)
	p.MaxTimeoutSeconds = 0
	got := Evaluate(s, p).Scripts[0].TimeoutSeconds
	require.Equal(t, 900, got, "uncapped timeout %d", got)
}

func TestLanguagesToolsAndHashes(t *testing.T) {
	ts := skillFrom(t, "---\nname: t\nscripts:\n  - name: run\n    language: typescript\n    inline_code: x\n---\n")
	v := Evaluate(ts, defaultPolicy()).Scripts[0]
	require.True(t, v.Allowed, "typescript runs by default: %+v", v)
	pyOnly := defaultPolicy()
	pyOnly.Languages = []string{"python"}
	v = Evaluate(ts, pyOnly).Scripts[0]
	require.False(t, v.Allowed, "typescript: %+v", v)
	require.Contains(t, v.Reasons[0], `language "typescript"`, "typescript: %+v", v)

	tools := skillFrom(t, withScript("tool_requirements:\n  - name: Bash\n    scopes: [\"sudo:*\", \"git:*\"]"))
	p := defaultPolicy()
	p.DenyTools = []string{"bash:sudo*"}
	ev := Evaluate(tools, p)
	require.False(t, ev.Runnable(), "deny_tools: %+v", ev.Blocked)
	require.Contains(t, strings.Join(ev.Blocked, " "), "Bash:sudo:*", "deny_tools: %+v", ev.Blocked)

	s := skillFrom(t, withScript(""))
	p = defaultPolicy()
	p.TrustedHashes = []string{"sha256:other"}
	ev = Evaluate(s, p)
	require.False(t, ev.Runnable(), "untrusted: %+v", ev.Blocked)
	require.Contains(t, ev.Blocked[0], "trusted_hashes", "untrusted: %+v", ev.Blocked)
	p.TrustedHashes = []string{Evaluate(s, defaultPolicy()).Hash}
	require.True(t, Evaluate(s, p).Runnable(), "trusted hash refused")

	bad := skillFrom(t, "---\nname: b\nscripts:\n  - name: run\n    language: python\n    relative_path: ../x.py\n---\n")
	ev = Evaluate(bad, defaultPolicy())
	require.False(t, ev.Runnable(), "definition problems: %+v", ev.Blocked)
	require.Contains(t, ev.Blocked[0], "definition:", "definition problems: %+v", ev.Blocked)
}

func TestDependencies(t *testing.T) {
	p := defaultPolicy().Packages
	for dep, want := range map[string]string{
		"requests":                         "",
		"requests>=2.31.0":                 "",
		"Rich[jupyter] ==13.7.1":           "",
		"numpy>=1.26,<3":                   "",
		"pywin32; sys_platform == 'win32'": "",
		"git+https://example.com/x.git":    "isn't a plain package requirement",
		"-e .":                             "isn't a plain package requirement",
		"--index-url=https://evil.example": "isn't a plain package requirement",
		"./local.whl":                      "isn't a plain package requirement",
		"pkg @ https://example.com/p.whl":  "isn't a plain package requirement",
	} {
		t.Run(dep, func(t *testing.T) {
			got := checkDependency(dep, p)
			assert.Equal(t, (got == ""), (want == ""), "%q: %q", dep, got)
			assert.Contains(t, got, want, "%q: %q", dep, got)
		})
	}
	p.Deny = []string{"*-Nightly", "evil_pkg"}
	r := checkDependency("torch-nightly==2.0", p)
	assert.Contains(t, r, "denied", "deny glob: %q", r)
	r = checkDependency("Evil.Pkg", p)
	assert.Contains(t, r, "denied", "deny by normalized name: %q", r)
	p.Allow = []string{"requests", "rich"}
	r = checkDependency("numpy", p)
	assert.Contains(t, r, "isn't in skills.policy.packages.allow", "allow list: %q", r)
	p.RequireHashes = true
	for dep, ok := range map[string]bool{"requests==2.32.3": true, "requests>=2": false, "requests==2.*": false, "rich": false} {
		t.Run(dep, func(t *testing.T) {
			assert.Equal(t, ok, (checkDependency(dep, p) == ""), "require_hashes %q: %q", dep, checkDependency(dep, p))
		})
	}
}

// A TypeScript script's dependencies are npm packages, under
// [skills.policy.packages.npm] (BL-SK-01).
func TestNPMDependencies(t *testing.T) {
	base := config.DefaultConfig().Skills.Policy.Packages
	exact := base
	exact.NPM.RequireExact = true
	allow := base
	allow.NPM.Allow = []string{"@acme/*", "zod"}
	allow.NPM.Deny = []string{"@acme/secret"}
	tests := []struct {
		dep    string
		policy config.PackagePolicy
		want   string // "" allowed, else part of the reason
	}{
		{"zod", base, ""},
		{"zod@3.23.8", base, ""},
		{"@types/node@^22", base, ""},
		{"lodash@>=4 <5", base, ""},
		{"https://evil.test/x.tgz", base, "isn't a plain npm package"},
		{"git+ssh://git@github.com/x/y", base, "isn't a plain npm package"},
		{"file:../x", base, "isn't a plain npm package"},
		{"alias@npm:zod", base, "isn't a plain npm package"},
		{"zod@^3", exact, "exact version"},
		{"zod@3.23.8", exact, ""},
		{"@acme/tools", allow, ""},
		{"@acme/secret", allow, "denied"},
		{"left-pad", allow, "isn't in skills.policy.packages.npm.allow"},
	}
	for _, tt := range tests {
		t.Run(tt.dep, func(t *testing.T) {
			got := checkNPMDependency(tt.dep, tt.policy)
			if tt.want == "" {
				assert.Empty(t, got)
			} else {
				assert.Contains(t, got, tt.want)
			}
		})
	}
}

func TestStorageURIDefinitions(t *testing.T) {
	pin := strings.Repeat("a", 64)
	tests := []struct {
		name, script, want string
	}{
		{"pinned https", "storage_uri: https://example.com/s.py\n    storage_sha256: " + pin, ""},
		{"pinned gs", "storage_uri: gs://bucket/dir/s.py\n    storage_sha256: " + pin, ""},
		{"not pinned", "storage_uri: https://example.com/s.py", "needs storage_sha256"},
		{"bad pin", "storage_uri: https://example.com/s.py\n    storage_sha256: abc", "needs storage_sha256"},
		{"http", "storage_uri: http://example.com/s.py\n    storage_sha256: " + pin, "must be https:// or gs://"},
		{"gs without object", "storage_uri: gs://bucket\n    storage_sha256: " + pin, "must be https:// or gs://"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := skillFrom(t, "---\nname: r\nscripts:\n  - name: s\n    language: python\n    "+tt.script+"\n---\n")
			probs := strings.Join(s.Problems, "; ")
			if tt.want == "" {
				assert.Empty(t, probs)
			} else {
				assert.Contains(t, probs, tt.want)
			}
		})
	}
	u, err := StorageURL("gs://bucket/dir/s.py")
	require.NoError(t, err)
	assert.Equal(t, "https://storage.googleapis.com/bucket/dir/s.py", u)
}

// Shell scripts need macOS or Linux, cmd scripts Windows (SK-105).
func TestScriptPlatforms(t *testing.T) {
	tests := []struct {
		lang ScriptLanguage
		os   string
		ok   bool
	}{
		{LanguageShell, "darwin", true},
		{LanguageShell, "linux", true},
		{LanguageShell, "windows", false},
		{LanguageCmd, "windows", true},
		{LanguageCmd, "linux", false},
		{LanguagePython, "windows", true},
	}
	for _, tt := range tests {
		t.Run(string(tt.lang)+"/"+tt.os, func(t *testing.T) {
			assert.Equal(t, tt.ok, platformReason(tt.lang, tt.os) == "")
		})
	}
	for ext, want := range map[string]ScriptLanguage{"a.sh": LanguageShell, "a.cmd": LanguageCmd, "a.bat": LanguageCmd, "a.ps1": LanguagePowerShell, "a.js": LanguageJavaScript, "a.rb": LanguageUnspecified} {
		assert.Equal(t, want, ScriptLanguageOf(ext), ext)
	}
	s, err := ParseSkillMD([]byte("---\nname: x\ndescription: d\nscripts:\n  - name: a\n    language: bash\n    inline_code: echo\n  - name: b\n    language: bat\n    inline_code: echo\n---\n"), "x")
	require.NoError(t, err)
	assert.Equal(t, LanguageShell, s.Scripts[0].Language)
	assert.Equal(t, LanguageCmd, s.Scripts[1].Language)
}

// A skill on disk with scripts needs review until its content is
// trusted; a built-in never does, nor a skill without scripts (SK-108).
func TestNeedsReview(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "s", "scripts"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "s", "SKILL.md"), []byte("---\nname: s\ndescription: d\n---\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "s", "scripts", "a.py"), []byte("print(1)"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "plain"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plain", "SKILL.md"), []byte("---\nname: plain\ndescription: d\n---\n"), 0o644))
	s, err := LoadFolder(filepath.Join(dir, "s"))
	require.NoError(t, err)
	plain, err := LoadFolder(filepath.Join(dir, "plain"))
	require.NoError(t, err)
	_, err = LoadFolder(filepath.Join(dir, "missing"))
	assert.Error(t, err)

	trusted := map[string]string{}
	p := config.DefaultConfig().Skills.Policy
	p.Reviewed = func(d, h string) bool { return trusted[d] == h }
	ev := Evaluate(s, p)
	assert.True(t, ev.NeedsReview)
	assert.True(t, ev.Scripts[0].Allowed, "asked about, not blocked")
	trusted[s.HostDir()] = ev.Hash
	assert.False(t, Evaluate(s, p).NeedsReview)
	assert.False(t, Evaluate(plain, p).NeedsReview, "no scripts")
	p.Reviewed = nil
	assert.False(t, Evaluate(s, p).NeedsReview, "no store: as before")
}

func TestBuiltinScriptPolicy(t *testing.T) {
	doc := `---
name: builtin-audit
scripts:
  - name: audit
    language: builtin
    entry_point: go.audit
---
`
	// Built-in skill (hostDir == "") is allowed without "builtin" in policy.Languages.
	builtinSkill, err := ParseSkillMD([]byte(doc), "builtin:builtin-audit/SKILL.md")
	require.NoError(t, err)
	require.Empty(t, builtinSkill.Problems)
	builtinSkill.fsys = fstest.MapFS{
		"builtin-audit/SKILL.md": &fstest.MapFile{Data: []byte(doc)},
	}
	builtinSkill.root = "builtin-audit"
	p := defaultPolicy()
	p.Languages = []string{"python"} // "builtin" not listed
	ev := Evaluate(builtinSkill, p)
	require.Len(t, ev.Scripts, 1)
	assert.True(t, ev.Scripts[0].Allowed, "builtin skill should be allowed: %v", ev.Scripts[0].Reasons)

	// Disk/external skill (hostDir != "") is rejected.
	diskSkill := skillFrom(t, doc)
	evDisk := Evaluate(diskSkill, p)
	require.Len(t, evDisk.Scripts, 1)
	assert.False(t, evDisk.Scripts[0].Allowed)
	assert.Contains(t, strings.Join(evDisk.Scripts[0].Reasons, "; "), "builtin scripts are only available to built-in skills")
}
