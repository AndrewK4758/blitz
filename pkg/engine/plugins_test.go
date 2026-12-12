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
	"testing"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/retail-cortex/blitz/pkg/plugins"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// directScriptBox runs commands without nesting OS sandboxes inside Bazel's
// test sandbox (real ScriptBox sandboxing is tested in pkg/engine/tools).
type directScriptBox struct{}

func (directScriptBox) Name() string { return "direct-test" }

func (directScriptBox) Run(ctx context.Context, req tools.ScriptRequest) (tools.ScriptResult, error) {
	cmd := exec.CommandContext(ctx, req.Argv[0], req.Argv[1:]...)
	cmd.Dir = req.Dir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}, req.Env...)
	cmd.Stdin = req.Stdin
	cmd.Stdout = req.Stdout
	cmd.Stderr = req.Stderr
	err := cmd.Run()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return tools.ScriptResult{ExitCode: ee.ExitCode()}, nil
		}
		return tools.ScriptResult{}, err
	}
	return tools.ScriptResult{ExitCode: 0}, nil
}

func useDirectPluginBox(t *testing.T, w *Workspace) {
	t.Helper()
	envs := tools.NewPyEnvs(filepath.Join(t.TempDir(), "envs"), config.PackagePolicy{})
	w.pluginCLI = tools.NewPluginCLI(tools.PluginCLIConfig{
		Workspace:   w.tools.Workspace(),
		Hooks:       w.tools.Hooks(),
		Envs:        envs,
		Box:         directScriptBox{},
		BinCacheDir: filepath.Join(t.TempDir(), "bins"),
		Redactor:    SecretRedactor(w.cfg),
	})
	w.tools.SetPluginCLI(w.pluginCLI, w)
}

func installCLIPlugin(t *testing.T, name string, files map[string]string) plugins.Installed {
	t.Helper()
	src := filepath.Join(t.TempDir(), name)
	for rel, content := range files {
		full := filepath.Join(src, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
	}
	st, err := plugins.Fetch(context.Background(), src)
	require.NoError(t, err)
	inst, err := plugins.Default().Install(st)
	require.NoError(t, err)
	return inst
}

const sampleBootstrapPy = `import json, os, sys
cmd = sys.argv[1]
if cmd == "init":
    os.makedirs(".agents/skills/boot-skill", exist_ok=True)
    with open(".agents/skills/boot-skill/SKILL.md", "w") as f:
        f.write("---\nname: boot-skill\ndescription: Bootstrapped skill\n---\nInstructions.\n")
    os.makedirs(".blitz/commands", exist_ok=True)
    with open(".blitz/commands/bootcmd.md", "w") as f:
        f.write("---\ndescription: Bootstrapped command\n---\nRun bootcmd.\n")
    print(json.dumps({
        "protocol": "blitz-plugin-cli/v1",
        "status": "ok",
        "message": "bootstrapped workspace",
        "reload": True,
        "next_prompt": "Inspect the new skill",
    }))
elif cmd == "info":
    print("info ok")
`

const sampleBootstrapCLI = `protocol = "blitz-plugin-cli/v1"
runtime = "python"
entrypoint = "cli/main.py"

[[commands]]
name = "init"
summary = "Bootstrap skills and commands"
writes_workspace = true
write_scope = [".agents/**", ".blitz/**"]
reload_workspace = true

[[commands]]
name = "info"
summary = "Print info"
`

// An installed plugin's command, agent and hook are there when the
// workspace opens.
func TestPluginsLoad(t *testing.T) {
	w, _ := openTestWith(t, func(c *config.Config) {
		src := filepath.Join(t.TempDir(), "kit")
		for p, content := range map[string]string{
			"plugin.toml":       "name = \"kit\"\n",
			"commands/greet.md": "---\ndescription: Greet\n---\nGreet $ARGUMENTS.\n",
			"agents/greeter.md": "---\nname: greeter\ndescription: Greets people\ntools: [read_file]\n---\nYou greet.\n",
			"hooks.toml":        "[[stop]]\nargs = [\"${BLITZ_PLUGIN_ROOT}/stop.sh\"]\n",
		} {
			require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(src, p)), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(src, p), []byte(content), 0o644))
		}
		st, err := plugins.Fetch(context.Background(), src)
		require.NoError(t, err)
		_, err = plugins.Default().Install(st)
		require.NoError(t, err)
	})

	var sources []string
	for _, c := range w.ListCommands() {
		if c.Name == "greet" {
			sources = append(sources, c.Source)
		}
	}
	assert.Equal(t, []string{"plugin kit"}, sources)
	var agents []string
	for _, a := range w.ListAgents() {
		agents = append(agents, a.Name)
	}
	assert.Contains(t, agents, "greeter")
	hooks := w.ListHooks()
	require.Len(t, hooks, 1)
	assert.Equal(t, "plugin kit", hooks[0].Source)
	assert.Equal(t, filepath.Join(plugins.Default().Dir, "kit", "0.0.0", "stop.sh"), hooks[0].Runs)
}

// TestPluginLifecycleTrustReviewAndRun verifies Plugins(), PluginReview(),
// TrustPlugin(), RevokePluginTrust(), RunPluginCommand() staged writes,
// ApplyPluginChanges() with Workspace.Reload() and /undo
// (Implements: PLG-50, PLG-51, PLG-52, PLG-53).
func TestPluginLifecycleTrustReviewAndRun(t *testing.T) {
	if _, err := tools.SystemPython(); err != nil {
		t.Skip(err)
	}
	w, _ := openTestWith(t, func(c *config.Config) {
		installCLIPlugin(t, "starter", map[string]string{
			"plugin.toml": "name = \"starter\"\nversion = \"1.0.0\"\ndescription = \"Workspace starter\"\n",
			"cli.toml":    sampleBootstrapCLI,
			"cli/main.py": sampleBootstrapPy,
		})
	})
	useDirectPluginBox(t, w)

	// 1. Listed plugin starts untrusted, review_writes=true, allow_agent_tools=false.
	list := w.Plugins()
	require.Len(t, list, 1)
	assert.Equal(t, "starter", list[0].Name)
	assert.False(t, list[0].Trusted)
	assert.True(t, list[0].ReviewWrites)
	assert.False(t, list[0].AllowAgentTools)
	require.NotNil(t, list[0].CLI)

	// 2. Running before trust returns NeedsTrust + Review + ErrPluginNotTrusted.
	untrustedRes, err := w.RunPluginCommand(context.Background(), RunPluginCommandInput{Plugin: "starter", Command: "init"})
	require.ErrorIs(t, err, ErrPluginNotTrusted)
	require.NotNil(t, untrustedRes)
	assert.True(t, untrustedRes.NeedsTrust)
	require.NotNil(t, untrustedRes.Review)
	assert.Equal(t, list[0].Hash, untrustedRes.Review.Hash)

	// 3. TrustPlugin rejects mismatched hash, accepts matching hash.
	rev, err := w.PluginReview("starter")
	require.NoError(t, err)
	assert.ErrorIs(t, w.TrustPlugin("starter", "sha256:bad"), ErrPluginHashMismatch)
	require.NoError(t, w.TrustPlugin("starter", rev.Hash))
	assert.True(t, w.Plugins()[0].Trusted)

	// 4. RunPluginCommand stages diff when review_writes=true.
	runRes, err := w.RunPluginCommand(context.Background(), RunPluginCommandInput{Plugin: "starter", Command: "init"})
	require.NoError(t, err)
	assert.True(t, runRes.Staged)
	assert.NotEmpty(t, runRes.ApplyToken)
	assert.Contains(t, runRes.Diff, "+name: boot-skill")
	assert.Equal(t, "Inspect the new skill", runRes.NextPrompt)
	_, ok := w.Skills().Get("boot-skill")
	assert.False(t, ok, "skill must not exist before staged changes are applied")

	// 5. ApplyPluginChanges(confirm=true) applies writes, reloads workspace, and checkpoints /undo.
	applied, err := w.ApplyPluginChanges(context.Background(), runRes.ApplyToken, true)
	require.NoError(t, err)
	assert.True(t, applied.Applied)
	assert.Contains(t, applied.Changed, ".agents/skills/boot-skill/SKILL.md")
	assert.Contains(t, applied.Changed, ".blitz/commands/bootcmd.md")
	require.NotNil(t, applied.Reloaded)
	assert.Contains(t, applied.ReloadSummary, "skill")
	_, ok = w.Skills().Get("boot-skill")
	assert.True(t, ok, "Workspace.Reload should load newly bootstrapped skill")

	// Re-applying expired token fails.
	_, err = w.ApplyPluginChanges(context.Background(), runRes.ApplyToken, true)
	assert.ErrorIs(t, err, ErrPluginApplyExpired)

	// /undo reverts the applied files.
	_, err = w.Tools().Checkpoints().Undo("", false)
	require.NoError(t, err)
	_, statErr := os.Stat(filepath.Join(w.Dir(), ".agents/skills/boot-skill/SKILL.md"))
	assert.True(t, os.IsNotExist(statErr))

	// 6. RevokePluginTrust invalidates trust immediately.
	require.NoError(t, w.RevokePluginTrust("starter"))
	assert.False(t, w.Plugins()[0].Trusted)
	_, err = w.RunPluginCommand(context.Background(), RunPluginCommandInput{Plugin: "starter", Command: "info"})
	assert.ErrorIs(t, err, ErrPluginNotTrusted)
}

// TestPluginDirectApplyWhenReviewWritesFalse verifies review_writes=false
// applies changes directly and triggers Workspace.Reload (Implements: PLG-52, PLG-53).
func TestPluginDirectApplyWhenReviewWritesFalse(t *testing.T) {
	if _, err := tools.SystemPython(); err != nil {
		t.Skip(err)
	}
	w, _ := openTestWith(t, func(c *config.Config) {
		installCLIPlugin(t, "fastboot", map[string]string{
			"plugin.toml": "name = \"fastboot\"\nversion = \"1.0.0\"\n",
			"cli.toml":    sampleBootstrapCLI,
			"cli/main.py": sampleBootstrapPy,
		})
		reviewOff := false
		_, err := plugins.Default().SetPreferences("fastboot", &reviewOff, nil)
		require.NoError(t, err)
	})
	useDirectPluginBox(t, w)

	rev, err := w.PluginReview("fastboot")
	require.NoError(t, err)
	require.NoError(t, w.TrustPlugin("fastboot", rev.Hash))

	res, err := w.RunPluginCommand(context.Background(), RunPluginCommandInput{Plugin: "fastboot", Command: "init"})
	require.NoError(t, err)
	assert.False(t, res.Staged)
	assert.Empty(t, res.ApplyToken)
	assert.Contains(t, res.Changed, ".agents/skills/boot-skill/SKILL.md")
	assert.NotEmpty(t, res.ReloadSummary)
	_, ok := w.Skills().Get("boot-skill")
	assert.True(t, ok)
}

// TestPluginSecurityGuards verifies org policy (PLG-48), symlink rejection
// (PLG-45), tampered file hash invalidation (PLG-52), and lookup errors.
func TestPluginSecurityGuards(t *testing.T) {
	var installedDir string
	w, _ := openTestWith(t, func(c *config.Config) {
		inst := installCLIPlugin(t, "guarded", map[string]string{
			"plugin.toml": "name = \"guarded\"\nversion = \"1.0.0\"\n",
			"cli.toml":    sampleBootstrapCLI,
			"cli/main.py": sampleBootstrapPy,
		})
		installedDir = plugins.Default().PluginDir(inst)
		installCLIPlugin(t, "nocli", map[string]string{
			"plugin.toml": "name = \"nocli\"\nversion = \"1.0.0\"\n",
		})
	})

	// Missing plugin, plugin without CLI, missing command.
	_, err := w.PluginReview("missing")
	assert.ErrorIs(t, err, ErrPluginNotFound)
	_, err = w.RunPluginCommand(context.Background(), RunPluginCommandInput{Plugin: "nocli", Command: "init"})
	assert.ErrorIs(t, err, ErrPluginNoCLI)
	_, err = w.RunPluginCommand(context.Background(), RunPluginCommandInput{Plugin: "guarded", Command: "nope"})
	assert.ErrorIs(t, err, ErrPluginCommandNotFound)

	// Trust initially, then inject a symlink (PLG-45) -> rejected.
	rev, err := w.PluginReview("guarded")
	require.NoError(t, err)
	require.NoError(t, w.TrustPlugin("guarded", rev.Hash))
	linkPath := filepath.Join(installedDir, "evil-link")
	require.NoError(t, os.Symlink(filepath.Join(installedDir, "plugin.toml"), linkPath))
	_, err = w.RunPluginCommand(context.Background(), RunPluginCommandInput{Plugin: "guarded", Command: "info"})
	assert.ErrorIs(t, err, ErrPluginHashMismatch)
	assert.ErrorIs(t, w.TrustPlugin("guarded", rev.Hash), ErrPluginHashMismatch)
	require.NoError(t, os.Remove(linkPath))

	// Mutate a file after install -> hash mismatch invalidates trust (PLG-52).
	require.NoError(t, os.WriteFile(filepath.Join(installedDir, "cli/main.py"), []byte("print('tampered')\n"), 0o644))
	_, err = w.RunPluginCommand(context.Background(), RunPluginCommandInput{Plugin: "guarded", Command: "info"})
	assert.ErrorIs(t, err, ErrPluginHashMismatch)

	// Org policy PluginsOff (PLG-48) blocks all plugin operations.
	off := false
	w.cfg.Org = config.OrgLayer{Defaults: "/org", Locked: "/org-locked"}
	w.cfg.Org.Policy.Plugins.Own = &off
	assert.Nil(t, w.Plugins())
	_, err = w.PluginReview("guarded")
	assert.ErrorIs(t, err, ErrPluginOrgDisabled)
	assert.ErrorIs(t, w.TrustPlugin("guarded", ""), ErrPluginOrgDisabled)
	assert.ErrorIs(t, w.RevokePluginTrust("guarded"), ErrPluginOrgDisabled)
	_, err = w.RunPluginCommand(context.Background(), RunPluginCommandInput{Plugin: "guarded", Command: "info"})
	assert.ErrorIs(t, err, ErrPluginOrgDisabled)
	_, err = w.ApplyPluginChanges(context.Background(), "tok", true)
	assert.ErrorIs(t, err, ErrPluginOrgDisabled)
}

// TestPluginAgentToolOptIn verifies run_plugin_command is exposed only when a
// loaded plugin is BOTH globally trusted AND has allow_agent_tools=true (PLG-54).
func TestPluginAgentToolOptIn(t *testing.T) {
	w, _ := openTestWith(t, func(c *config.Config) {
		installCLIPlugin(t, "optin", map[string]string{
			"plugin.toml": "name = \"optin\"\nversion = \"1.0.0\"\n",
			"cli.toml":    sampleBootstrapCLI,
			"cli/main.py": sampleBootstrapPy,
		})
	})

	hasAgentTool := func() bool {
		return len(w.Tools().GetToolsForAgent([]string{"run_plugin_command"})) == 1
	}

	// Default: untrusted + allow_agent_tools=false -> absent.
	assert.False(t, hasAgentTool())

	// Enable allow_agent_tools=true while still untrusted -> still absent.
	allowOn := true
	_, err := plugins.Default().SetPreferences("optin", nil, &allowOn)
	require.NoError(t, err)
	assert.False(t, hasAgentTool())

	// Trust the plugin -> now exposed!
	rev, err := w.PluginReview("optin")
	require.NoError(t, err)
	require.NoError(t, w.TrustPlugin("optin", rev.Hash))
	assert.True(t, hasAgentTool())
	assert.Len(t, w.EligiblePlugins(), 1)

	// Revoke trust -> immediately hidden again.
	require.NoError(t, w.RevokePluginTrust("optin"))
	assert.False(t, hasAgentTool())
	assert.Empty(t, w.EligiblePlugins())
}

// TestPluginCloseCleansStagedDirs verifies Workspace.Close cleans up any
// unapplied staged wsCopy temporary directories (Implements: PLG-53).
func TestPluginCloseCleansStagedDirs(t *testing.T) {
	if _, err := tools.SystemPython(); err != nil {
		t.Skip(err)
	}
	w, _ := openTestWith(t, func(c *config.Config) {
		installCLIPlugin(t, "cleanupkit", map[string]string{
			"plugin.toml": "name = \"cleanupkit\"\nversion = \"1.0.0\"\n",
			"cli.toml":    sampleBootstrapCLI,
			"cli/main.py": sampleBootstrapPy,
		})
	})
	useDirectPluginBox(t, w)

	rev, err := w.PluginReview("cleanupkit")
	require.NoError(t, err)
	require.NoError(t, w.TrustPlugin("cleanupkit", rev.Hash))

	res, err := w.RunPluginCommand(context.Background(), RunPluginCommandInput{Plugin: "cleanupkit", Command: "init"})
	require.NoError(t, err)
	require.True(t, res.Staged)

	w.stagedMu.Lock()
	staged := w.stagedPlugins[res.ApplyToken]
	w.stagedMu.Unlock()
	require.NotNil(t, staged)
	stagedDir := staged.Dir()
	require.DirExists(t, stagedDir)

	require.NoError(t, w.Close())
	_, err = os.Stat(stagedDir)
	assert.True(t, os.IsNotExist(err), "Workspace.Close must remove unapplied staged wsCopy dir %s", stagedDir)
}

func TestPluginAgentResolutionAndHelpers(t *testing.T) {
	if _, err := tools.SystemPython(); err != nil {
		t.Skip(err)
	}
	var installedDir string
	w, _ := openTestWith(t, func(c *config.Config) {
		inst := installCLIPlugin(t, "agentkit", map[string]string{
			"plugin.toml": "name = \"agentkit\"\nversion = \"1.0.0\"\n",
			"cli.toml":    sampleBootstrapCLI,
			"cli/main.py": sampleBootstrapPy,
		})
		installedDir = plugins.Default().PluginDir(inst)
		installCLIPlugin(t, "plain", map[string]string{
			"plugin.toml": "name = \"plain\"\nversion = \"1.0.0\"\n",
		})
	})
	useDirectPluginBox(t, w)

	assert.False(t, w.PluginsOrgOff())
	w.RefreshPluginTools()

	// ResolveForAgent error cases (table-driven).
	cases := []struct {
		name      string
		plugin    string
		setup     func(t *testing.T)
		cleanup   func(t *testing.T)
		wantErrIs error
		wantMsg   string
	}{
		{name: "missing plugin", plugin: "nope", wantErrIs: ErrPluginNotFound},
		{name: "no cli", plugin: "plain", wantErrIs: ErrPluginNoCLI},
		{name: "agent tools disabled", plugin: "agentkit", wantMsg: "allow_agent_tools"},
		{
			name:   "untrusted",
			plugin: "agentkit",
			setup: func(t *testing.T) {
				allowOn := true
				_, err := plugins.Default().SetPreferences("agentkit", nil, &allowOn)
				require.NoError(t, err)
			},
			wantErrIs: ErrPluginNotTrusted,
		},
		{
			name:   "symlink rejected",
			plugin: "agentkit",
			setup: func(t *testing.T) {
				require.NoError(t, os.Symlink(filepath.Join(installedDir, "plugin.toml"), filepath.Join(installedDir, "sym")))
			},
			cleanup: func(t *testing.T) {
				_ = os.Remove(filepath.Join(installedDir, "sym"))
			},
			wantErrIs: ErrPluginHashMismatch,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.setup != nil {
				tc.setup(t)
			}
			if tc.cleanup != nil {
				t.Cleanup(func() { tc.cleanup(t) })
			}
			_, err := w.ResolveForAgent(tc.plugin)
			require.Error(t, err)
			if tc.wantErrIs != nil {
				assert.ErrorIs(t, err, tc.wantErrIs)
			}
			if tc.wantMsg != "" {
				assert.Contains(t, err.Error(), tc.wantMsg)
			}
		})
	}

	// Trust agentkit -> ResolveForAgent succeeds, pluginInstructions lists commands.
	rev, err := w.PluginReview("agentkit")
	require.NoError(t, err)
	require.NoError(t, w.TrustPlugin("agentkit", rev.Hash))
	ap, err := w.ResolveForAgent("agentkit")
	require.NoError(t, err)
	assert.Equal(t, "agentkit", ap.Plugin.Name)
	assert.Contains(t, w.pluginInstructions(), "agentkit init")

	// RunPluginCommand with NeedsReload=false ("info" command).
	infoRes, err := w.RunPluginCommand(context.Background(), RunPluginCommandInput{Plugin: "agentkit", Command: "info"})
	require.NoError(t, err)
	assert.Equal(t, 0, infoRes.ExitCode)
	assert.False(t, infoRes.Staged)
	assert.False(t, infoRes.Reloaded != nil)

	// Stage changes and discard via ApplyPluginChanges(confirm=false).
	stagedRes, err := w.RunPluginCommand(context.Background(), RunPluginCommandInput{Plugin: "agentkit", Command: "init"})
	require.NoError(t, err)
	require.True(t, stagedRes.Staged)
	discarded, err := w.ApplyPluginChanges(context.Background(), stagedRes.ApplyToken, false)
	require.NoError(t, err)
	assert.False(t, discarded.Applied)

	// Empty token & expired staged entry.
	_, err = w.ApplyPluginChanges(context.Background(), "", true)
	assert.ErrorIs(t, err, ErrPluginApplyExpired)

	// OnPluginApplied with reload=false and reload=true.
	sum, err := w.OnPluginApplied(context.Background(), false)
	require.NoError(t, err)
	assert.Empty(t, sum)
	sum, err = w.OnPluginApplied(context.Background(), true)
	require.NoError(t, err)
	assert.NotEmpty(t, sum)

	// Missing plugin errors for TrustPlugin, RevokePluginTrust, RunPluginCommand.
	assert.ErrorIs(t, w.TrustPlugin("missing", ""), ErrPluginNotFound)
	assert.ErrorIs(t, w.RevokePluginTrust("missing"), ErrPluginNotFound)
	_, err = w.RunPluginCommand(context.Background(), RunPluginCommandInput{Plugin: "missing", Command: "info"})
	assert.ErrorIs(t, err, ErrPluginNotFound)

	// formatReloadSummary, pluginPrefs(nil Installed), pluginCLIToAPI(nil).
	assert.Equal(t, "workspace reloaded", formatReloadSummary(api.ReloadResult{}, 0))
	assert.Equal(t, "reloaded 2 agents, 2 instruction files", formatReloadSummary(api.ReloadResult{Agents: 2, Files: []string{"a", "b"}}, 0))
	rw, aa := w.pluginPrefs(plugins.Loaded{})
	assert.True(t, rw)
	assert.False(t, aa)
	assert.Nil(t, pluginCLIToAPI(nil))

	// finalizePluginCommand nil and non-nil error paths.
	rNil, errNil := w.finalizePluginCommand(context.Background(), "agentkit", "info", nil, errors.New("boom"))
	assert.Nil(t, rNil)
	assert.EqualError(t, errNil, "boom")
	rErr, errRes := w.finalizePluginCommand(context.Background(), "agentkit", "info", &tools.PluginCLIResult{ExitCode: 2}, errors.New("exit 2"))
	require.NotNil(t, rErr)
	assert.Equal(t, 2, rErr.ExitCode)
	assert.EqualError(t, errRes, "exit 2")

	// storeStagedPlugin / takeStagedPlugin TTL expiry using real staged objects.
	st1, err := w.RunPluginCommand(context.Background(), RunPluginCommandInput{Plugin: "agentkit", Command: "init"})
	require.NoError(t, err)
	require.True(t, st1.Staged)
	w.stagedMu.Lock()
	w.stagedPlugins[st1.ApplyToken].CreatedAt = time.Now().UTC().Add(-stagedPluginTTL - time.Minute)
	w.stagedMu.Unlock()
	assert.Nil(t, w.takeStagedPlugin(st1.ApplyToken))

	st2, err := w.RunPluginCommand(context.Background(), RunPluginCommandInput{Plugin: "agentkit", Command: "init"})
	require.NoError(t, err)
	require.True(t, st2.Staged)
	w.stagedMu.Lock()
	w.stagedPlugins[st2.ApplyToken].CreatedAt = time.Now().UTC().Add(-stagedPluginTTL - time.Minute)
	w.stagedMu.Unlock()
	// Next RunPluginCommand calls storeStagedPlugin which purges expired st2.
	st3, err := w.RunPluginCommand(context.Background(), RunPluginCommandInput{Plugin: "agentkit", Command: "init"})
	require.NoError(t, err)
	require.True(t, st3.Staged)
	assert.Nil(t, w.takeStagedPlugin(st2.ApplyToken))
	_, err = w.ApplyPluginChanges(context.Background(), st3.ApplyToken, false)
	require.NoError(t, err)

	// Org policy PluginsOff blocks ResolveForAgent and EligiblePlugins.
	off := false
	w.cfg.Org = config.OrgLayer{Defaults: "/org", Locked: "/org-locked"}
	w.cfg.Org.Policy.Plugins.Own = &off
	assert.True(t, w.PluginsOrgOff())
	assert.Nil(t, w.EligiblePlugins())
	_, err = w.ResolveForAgent("agentkit")
	assert.ErrorIs(t, err, ErrPluginOrgDisabled)
}

// TestReloadPluginsLifecycle verifies Workspace.ReloadPlugins picks up newly
// installed, updated, disabled, re-enabled, and removed plugins (including
// commands, skills, agents, hooks, MCP servers, and CLI tools) without
// reopening the workspace (Implements: SRV-09, PLG-50, PLG-52, PLG-54).
func TestReloadPluginsLifecycle(t *testing.T) {
	ctx := context.Background()
	w, _ := openTestWith(t, func(c *config.Config) {
		c.MCP.Servers = []config.MCPServerConfig{{Name: "user-mcp", URL: "http://127.0.0.1:1/user"}}
	})

	// Initially no plugins loaded.
	assert.Empty(t, w.Plugins())

	// Nil workspace guard.
	var nilWS *Workspace
	nilWS.ReloadPlugins(ctx)

	// Install a full-featured plugin v1.0.0 into the workspace's plugin store.
	src := filepath.Join(t.TempDir(), "dynkit")
	writeFiles := func(files map[string]string) {
		t.Helper()
		for rel, content := range files {
			full := filepath.Join(src, filepath.FromSlash(rel))
			require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
			require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
		}
	}
	writeFiles(map[string]string{
		"plugin.toml":           "name = \"dynkit\"\nversion = \"1.0.0\"\ndescription = \"Dynamic v1\"\n",
		"cli.toml":              sampleBootstrapCLI,
		"cli/main.py":           sampleBootstrapPy,
		"skills/dyn-s/SKILL.md": "---\nname: dyn-s\ndescription: Dyn skill v1\n---\nInstructions.\n",
		"commands/dyncmd.md":    "---\ndescription: Dyn cmd v1\n---\nRun $ARGUMENTS.\n",
		"agents/dynagent.md":    "---\nname: dynagent\ndescription: Dyn agent v1\ntools: [read_file]\n---\nHelp.\n",
		"hooks.toml":            "[[stop]]\ncommand = \"echo v1\"\n",
		"mcp.toml":              "[[servers]]\nname = \"plug-mcp\"\nurl = \"http://127.0.0.1:1/plug\"\n",
	})
	st, err := plugins.Fetch(ctx, src)
	require.NoError(t, err)
	_, err = w.pluginStore.Install(st)
	require.NoError(t, err)

	// ReloadPlugins brings every plugin component into the already-open workspace.
	w.ReloadPlugins(ctx)

	list := w.Plugins()
	require.Len(t, list, 1)
	assert.Equal(t, "dynkit", list[0].Name)
	assert.Equal(t, "1.0.0", list[0].Version)

	hasCmd := func(name string) bool {
		for _, c := range w.ListCommands() {
			if c.Name == name && c.Source == "plugin dynkit" {
				return true
			}
		}
		return false
	}
	hasAgent := func(name string) bool {
		_, ok := w.Agents().Get(name)
		return ok
	}
	hasMCP := func(name string) bool {
		for _, m := range w.ListMCPServers() {
			if m.Name == name {
				return true
			}
		}
		return false
	}
	assert.True(t, hasCmd("dyncmd"))
	assert.True(t, hasAgent("dynagent"))
	sk, ok := w.Skills().Get("dyn-s")
	require.True(t, ok)
	assert.Equal(t, "Dyn skill v1", sk.Description)
	require.Len(t, w.ListHooks(), 1)
	assert.Equal(t, "plugin dynkit", w.ListHooks()[0].Source)
	assert.True(t, hasMCP("plug-mcp"))
	assert.True(t, hasMCP("user-mcp"))

	// Trust + opt in allow_agent_tools -> ReloadPlugins exposes run_plugin_command.
	allowOn := true
	_, err = w.pluginStore.SetPreferences("dynkit", nil, &allowOn)
	require.NoError(t, err)
	rev, err := w.PluginReview("dynkit")
	require.NoError(t, err)
	require.NoError(t, w.TrustPlugin("dynkit", rev.Hash))
	assert.Len(t, w.EligiblePlugins(), 1)
	assert.Contains(t, w.pluginInstructions(), "dynkit init")

	// Update plugin to v1.1.0 -> ReloadPlugins updates version, skill, and drops trust.
	writeFiles(map[string]string{
		"plugin.toml":           "name = \"dynkit\"\nversion = \"1.1.0\"\ndescription = \"Dynamic v2\"\n",
		"skills/dyn-s/SKILL.md": "---\nname: dyn-s\ndescription: Dyn skill v2\n---\nUpdated.\n",
	})
	st2, err := plugins.Fetch(ctx, src)
	require.NoError(t, err)
	_, err = w.pluginStore.Install(st2)
	require.NoError(t, err)
	w.ReloadPlugins(ctx)

	list = w.Plugins()
	require.Len(t, list, 1)
	assert.Equal(t, "1.1.0", list[0].Version)
	assert.False(t, list[0].Trusted)
	sk, ok = w.Skills().Get("dyn-s")
	require.True(t, ok)
	assert.Equal(t, "Dyn skill v2", sk.Description)

	// Disable plugin -> ReloadPlugins removes plugin components but keeps user MCP.
	require.NoError(t, w.pluginStore.SetEnabled("dynkit", false))
	w.ReloadPlugins(ctx)
	assert.Empty(t, w.Plugins())
	assert.False(t, hasCmd("dyncmd"))
	assert.False(t, hasAgent("dynagent"))
	_, ok = w.Skills().Get("dyn-s")
	assert.False(t, ok)
	assert.Empty(t, w.ListHooks())
	assert.False(t, hasMCP("plug-mcp"))
	assert.True(t, hasMCP("user-mcp"))

	// Re-enable plugin -> ReloadPlugins brings it back.
	require.NoError(t, w.pluginStore.SetEnabled("dynkit", true))
	w.ReloadPlugins(ctx)
	require.Len(t, w.Plugins(), 1)
	assert.True(t, hasCmd("dyncmd"))
	assert.True(t, hasAgent("dynagent"))
	_, ok = w.Skills().Get("dyn-s")
	assert.True(t, ok)

	// Remove plugin -> ReloadPlugins clears it cleanly.
	require.NoError(t, w.pluginStore.Remove("dynkit"))
	w.ReloadPlugins(ctx)
	assert.Empty(t, w.Plugins())
	assert.False(t, hasCmd("dyncmd"))
	assert.False(t, hasAgent("dynagent"))
	_, ok = w.Skills().Get("dyn-s")
	assert.False(t, ok)
}
