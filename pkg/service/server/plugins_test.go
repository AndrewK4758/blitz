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

package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/retail-cortex/blitz/pkg/plugins"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// directTestScriptBox executes plugin commands directly inside Bazel's test
// sandbox where nested OS sandboxes are unavailable.
type directTestScriptBox struct{}

func (directTestScriptBox) Name() string { return "direct-test" }

func (directTestScriptBox) Run(ctx context.Context, req tools.ScriptRequest) (tools.ScriptResult, error) {
	cmd := exec.CommandContext(ctx, req.Argv[0], req.Argv[1:]...)
	cmd.Dir = req.Dir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}, req.Env...)
	cmd.Stdin = req.Stdin
	cmd.Stdout = req.Stdout
	cmd.Stderr = req.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return tools.ScriptResult{ExitCode: ee.ExitCode()}, nil
		}
		return tools.ScriptResult{}, err
	}
	return tools.ScriptResult{ExitCode: 0}, nil
}

const testPluginCLI = `protocol = "blitz-plugin-cli/v1"
runtime = "python"
entrypoint = "cli/main.py"

[[commands]]
name = "init"
summary = "Bootstrap workspace skill"
usage = "init [--name NAME]"
writes_workspace = true
write_scope = [".agents/**", ".blitz/**"]
reload_workspace = true

[[commands]]
name = "info"
summary = "Print plugin info"
`

const testPluginPy = `import json, os, sys
cmd = sys.argv[1]
if cmd == "init":
    os.makedirs(".agents/skills/srv-skill", exist_ok=True)
    with open(".agents/skills/srv-skill/SKILL.md", "w") as f:
        f.write("---\nname: srv-skill\ndescription: Server test skill\n---\nInstructions.\n")
    print(json.dumps({
        "protocol": "blitz-plugin-cli/v1",
        "status": "ok",
        "message": "bootstrapped workspace",
        "reload": True,
        "artifacts": [".agents/skills/srv-skill/SKILL.md"],
        "next_prompt": "Inspect srv-skill",
    }))
elif cmd == "info":
    print("plugin info ok")
`

func writePluginFixture(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
	}
	return dir
}

func servePlugins(t *testing.T, cfgDir string, mutate func(*config.Config)) (pb.ConfigServiceClient, pb.WorkspaceServiceClient, *Server) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MODENV_PREFIX", "")
	s := New(func(ctx context.Context, dir string) (*engine.Workspace, error) {
		cfg := config.DefaultConfig()
		cfg.Dir = cfgDir
		cfg.Tools.WorkspaceDir = dir
		cfg.Session.StorageDir = t.TempDir()
		if mutate != nil {
			mutate(cfg)
		}
		return engine.Open(ctx, cfg, engine.Options{
			Model:     runtime.NewMockLLM("gemini-3.8-flash"),
			PluginBox: directTestScriptBox{},
		})
	}, WithConfigDir(cfgDir))
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(func() { srv.Close(); s.Close() })
	return pb.NewConfigServiceClient(http.DefaultClient, srv.URL),
		pb.NewWorkspaceServiceClient(http.DefaultClient, srv.URL),
		s
}

// TestPluginConfigLifecycle verifies global plugin management RPCs on
// ConfigService using an isolated configDir: two-phase InstallPlugin,
// ListInstalledPlugins, GetPluginReview, TrustPlugin, RevokePluginTrust,
// SetPluginPreferences, SetPluginEnabled, UpdatePlugins (preview & apply),
// and RemovePlugin (Implements: SRV-09, PLG-50, PLG-52, PLG-53, PLG-54, PLG-55).
func TestPluginConfigLifecycle(t *testing.T) {
	cfgDir := t.TempDir()
	cfgClient, _, s := servePlugins(t, cfgDir, nil)
	ctx := context.Background()

	// Ensure isolated configDir is respected and ~/.blitz/plugins is untouched.
	assert.Equal(t, filepath.Join(cfgDir, "plugins"), s.pluginStore().Dir)

	// 1. Empty initial listing.
	listed, err := cfgClient.ListInstalledPlugins(ctx, connect.NewRequest(&pb.ListInstalledPluginsRequest{}))
	require.NoError(t, err)
	assert.Empty(t, listed.Msg.Plugins)
	assert.False(t, listed.Msg.OrgPluginsOff)
	assert.Empty(t, listed.Msg.Marketplaces)

	// 2. Build a full-featured plugin source directory.
	src := writePluginFixture(t, filepath.Join(t.TempDir(), "starter"), map[string]string{
		"plugin.toml":          "name = \"starter\"\nversion = \"1.0.0\"\ndescription = \"Starter kit\"\nauthor = \"Retail Cortex\"\nhomepage = \"https://example.com\"\n",
		"cli.toml":             testPluginCLI,
		"cli/main.py":          testPluginPy,
		"skills/demo/SKILL.md": "---\nname: demo\ndescription: Demo skill\n---\nUse it.\n",
		"commands/hello.md":    "---\ndescription: Say hello\n---\nHello!\n",
		"agents/helper.md":     "---\nname: helper\ndescription: Helps\ntools: [read_file]\n---\nHelp.\n",
		"hooks.toml":           "[[stop]]\ncommand = \"echo done\"\n",
		"mcp.toml":             "[[servers]]\nname = \"docs\"\nurl = \"https://example.com/mcp\"\n",
	})

	// 3. InstallPlugin phase 1 (confirm=false): previews without installing.
	preview, err := cfgClient.InstallPlugin(ctx, connect.NewRequest(&pb.InstallPluginRequest{
		Source:  src,
		Confirm: false,
	}))
	require.NoError(t, err)
	assert.True(t, preview.Msg.NeedsConfirm)
	assert.Nil(t, preview.Msg.Plugin)
	require.NotNil(t, preview.Msg.Review)
	assert.Equal(t, "starter", preview.Msg.Review.Name)
	assert.Equal(t, "1.0.0", preview.Msg.Review.Version)
	assert.True(t, preview.Msg.Review.RunsCode)
	assert.NotEmpty(t, preview.Msg.Review.Hash)
	require.NotNil(t, preview.Msg.Review.Cli)
	assert.Equal(t, "python", preview.Msg.Review.Cli.Runtime)
	assert.Len(t, preview.Msg.Review.Cli.Commands, 2)
	assert.Equal(t, []string{"demo"}, preview.Msg.Review.Skills)
	assert.Equal(t, []string{"hello"}, preview.Msg.Review.Commands)
	assert.Equal(t, []string{"helper"}, preview.Msg.Review.Agents)
	assert.NotEmpty(t, preview.Msg.Review.Hooks)
	assert.NotEmpty(t, preview.Msg.Review.McpServers)

	// Confirm still not installed.
	listed, err = cfgClient.ListInstalledPlugins(ctx, connect.NewRequest(&pb.ListInstalledPluginsRequest{}))
	require.NoError(t, err)
	assert.Empty(t, listed.Msg.Plugins)

	// 4. InstallPlugin phase 2 with wrong expected_hash -> PLUGIN_HASH_MISMATCH.
	_, err = cfgClient.InstallPlugin(ctx, connect.NewRequest(&pb.InstallPluginRequest{
		Source:       src,
		Confirm:      true,
		ExpectedHash: "sha256:wrong",
	}))
	assert.Equal(t, "PLUGIN_HASH_MISMATCH", reasonOf(err))

	// 5. InstallPlugin phase 2 with matching hash -> installs into cfgDir/plugins.
	installed, err := cfgClient.InstallPlugin(ctx, connect.NewRequest(&pb.InstallPluginRequest{
		Source:       src,
		Confirm:      true,
		ExpectedHash: preview.Msg.Review.Hash,
	}))
	require.NoError(t, err)
	assert.False(t, installed.Msg.NeedsConfirm)
	require.NotNil(t, installed.Msg.Plugin)
	assert.Equal(t, "starter", installed.Msg.Plugin.Name)
	assert.True(t, installed.Msg.Plugin.Enabled)
	assert.False(t, installed.Msg.Plugin.Trusted)
	assert.True(t, installed.Msg.Plugin.ReviewWrites)
	assert.False(t, installed.Msg.Plugin.AllowAgentTools)
	assert.True(t, filepath.IsAbs(installed.Msg.Plugin.Dir))
	assert.Contains(t, installed.Msg.Plugin.Dir, cfgDir)

	// 6. GetPluginReview returns full audit card.
	rev, err := cfgClient.GetPluginReview(ctx, connect.NewRequest(&pb.GetPluginReviewRequest{Name: "starter"}))
	require.NoError(t, err)
	assert.Equal(t, installed.Msg.Plugin.Hash, rev.Msg.Review.Hash)
	assert.False(t, rev.Msg.Review.Trusted)
	assert.False(t, rev.Msg.Review.HashChanged)

	// 7. TrustPlugin rejects empty or mismatched hash, accepts matching hash.
	_, err = cfgClient.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{Name: "starter", Hash: ""}))
	assert.Equal(t, "PLUGIN_HASH_MISMATCH", reasonOf(err))
	_, err = cfgClient.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{Name: "starter", Hash: "sha256:nope"}))
	assert.Equal(t, "PLUGIN_HASH_MISMATCH", reasonOf(err))

	trusted, err := cfgClient.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{
		Name: "starter",
		Hash: rev.Msg.Review.Hash,
	}))
	require.NoError(t, err)
	assert.True(t, trusted.Msg.Review.Trusted)
	assert.FileExists(t, filepath.Join(cfgDir, "plugin-trust.json"))

	// 8. SetPluginPreferences updates one preference at a time without clobbering the other.
	rwOff := false
	prefRes, err := cfgClient.SetPluginPreferences(ctx, connect.NewRequest(&pb.SetPluginPreferencesRequest{
		Name:         "starter",
		ReviewWrites: &rwOff,
	}))
	require.NoError(t, err)
	assert.False(t, prefRes.Msg.Plugin.ReviewWrites)
	assert.False(t, prefRes.Msg.Plugin.AllowAgentTools)

	allowOn := true
	prefRes, err = cfgClient.SetPluginPreferences(ctx, connect.NewRequest(&pb.SetPluginPreferencesRequest{
		Name:            "starter",
		AllowAgentTools: &allowOn,
	}))
	require.NoError(t, err)
	assert.False(t, prefRes.Msg.Plugin.ReviewWrites)
	assert.True(t, prefRes.Msg.Plugin.AllowAgentTools)

	// 9. SetPluginEnabled toggles enabled state.
	disRes, err := cfgClient.SetPluginEnabled(ctx, connect.NewRequest(&pb.SetPluginEnabledRequest{Name: "starter", Enabled: false}))
	require.NoError(t, err)
	assert.False(t, disRes.Msg.Plugin.Enabled)
	enRes, err := cfgClient.SetPluginEnabled(ctx, connect.NewRequest(&pb.SetPluginEnabledRequest{Name: "starter", Enabled: true}))
	require.NoError(t, err)
	assert.True(t, enRes.Msg.Plugin.Enabled)

	// 10. UpdatePlugins: up-to-date when source unchanged; preview & apply after source update.
	up, err := cfgClient.UpdatePlugins(ctx, connect.NewRequest(&pb.UpdatePluginsRequest{Preview: true}))
	require.NoError(t, err)
	assert.Equal(t, []string{"starter"}, up.Msg.UpToDate)
	assert.Empty(t, up.Msg.Available)

	require.NoError(t, os.WriteFile(filepath.Join(src, "plugin.toml"),
		[]byte("name = \"starter\"\nversion = \"1.1.0\"\ndescription = \"Updated\"\n"), 0o644))
	up, err = cfgClient.UpdatePlugins(ctx, connect.NewRequest(&pb.UpdatePluginsRequest{Names: []string{"starter", "ghost"}, Preview: true}))
	require.NoError(t, err)
	require.Len(t, up.Msg.Available, 1)
	assert.Equal(t, "1.1.0", up.Msg.Available[0].Version)
	assert.NotEmpty(t, up.Msg.Problems)

	up, err = cfgClient.UpdatePlugins(ctx, connect.NewRequest(&pb.UpdatePluginsRequest{Names: []string{"starter"}}))
	require.NoError(t, err)
	require.Len(t, up.Msg.Updated, 1)
	assert.Equal(t, "1.1.0", up.Msg.Updated[0].Version)
	// Preferences preserved across update; trust invalidated because version/hash changed.
	assert.False(t, up.Msg.Updated[0].ReviewWrites)
	assert.True(t, up.Msg.Updated[0].AllowAgentTools)
	assert.False(t, up.Msg.Updated[0].Trusted)

	// 11. Trust updated version, then verify symlink & file tampering reject trust.
	rev2, err := cfgClient.GetPluginReview(ctx, connect.NewRequest(&pb.GetPluginReviewRequest{Name: "starter"}))
	require.NoError(t, err)
	_, err = cfgClient.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{Name: "starter", Hash: rev2.Msg.Review.Hash}))
	require.NoError(t, err)

	linkPath := filepath.Join(rev2.Msg.Review.Dir, "evil-link")
	require.NoError(t, os.Symlink(filepath.Join(rev2.Msg.Review.Dir, "plugin.toml"), linkPath))
	_, err = cfgClient.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{Name: "starter", Hash: rev2.Msg.Review.Hash}))
	assert.Equal(t, "PLUGIN_HASH_MISMATCH", reasonOf(err))
	require.NoError(t, os.Remove(linkPath))

	// Revoke trust.
	_, err = cfgClient.RevokePluginTrust(ctx, connect.NewRequest(&pb.RevokePluginTrustRequest{Name: "starter"}))
	require.NoError(t, err)
	rev3, err := cfgClient.GetPluginReview(ctx, connect.NewRequest(&pb.GetPluginReviewRequest{Name: "starter"}))
	require.NoError(t, err)
	assert.False(t, rev3.Msg.Review.Trusted)

	// Tamper installed file -> hash_changed=true, TrustPlugin fails with PLUGIN_HASH_MISMATCH.
	require.NoError(t, os.WriteFile(filepath.Join(rev2.Msg.Review.Dir, "cli/main.py"), []byte("print('tampered')\n"), 0o644))
	revTampered, err := cfgClient.GetPluginReview(ctx, connect.NewRequest(&pb.GetPluginReviewRequest{Name: "starter"}))
	require.NoError(t, err)
	assert.True(t, revTampered.Msg.Review.HashChanged)
	_, err = cfgClient.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{Name: "starter", Hash: revTampered.Msg.Review.Hash}))
	assert.Equal(t, "PLUGIN_HASH_MISMATCH", reasonOf(err))

	// 12. RemovePlugin removes it and subsequent removal returns PLUGIN_NOT_FOUND.
	_, err = cfgClient.RemovePlugin(ctx, connect.NewRequest(&pb.RemovePluginRequest{Name: "starter"}))
	require.NoError(t, err)
	_, err = cfgClient.RemovePlugin(ctx, connect.NewRequest(&pb.RemovePluginRequest{Name: "starter"}))
	assert.Equal(t, "PLUGIN_NOT_FOUND", reasonOf(err))

	// 13. Validation errors on empty required fields.
	_, err = cfgClient.InstallPlugin(ctx, connect.NewRequest(&pb.InstallPluginRequest{}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	_, err = cfgClient.SetPluginEnabled(ctx, connect.NewRequest(&pb.SetPluginEnabledRequest{}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	_, err = cfgClient.RemovePlugin(ctx, connect.NewRequest(&pb.RemovePluginRequest{}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	_, err = cfgClient.SetPluginPreferences(ctx, connect.NewRequest(&pb.SetPluginPreferencesRequest{}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	_, err = cfgClient.GetPluginReview(ctx, connect.NewRequest(&pb.GetPluginReviewRequest{}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	_, err = cfgClient.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	_, err = cfgClient.RevokePluginTrust(ctx, connect.NewRequest(&pb.RevokePluginTrustRequest{}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
}

// TestPluginMarketplacesRPC verifies List/Add/RemovePluginMarketplace and
// installing from a registered marketplace (Implements: SRV-09, PLG-55).
func TestPluginMarketplacesRPC(t *testing.T) {
	cfgDir := t.TempDir()
	cfgClient, _, _ := servePlugins(t, cfgDir, nil)
	ctx := context.Background()

	mktDir := t.TempDir()
	plugDir := writePluginFixture(t, filepath.Join(mktDir, "kit"), map[string]string{
		"plugin.toml": "name = \"kit\"\nversion = \"1.0.0\"\ndescription = \"Marketplace kit\"\n",
	})
	hash, err := plugins.Hash(plugDir)
	require.NoError(t, err)
	indexPath := filepath.Join(mktDir, "marketplace.toml")
	require.NoError(t, os.WriteFile(indexPath, []byte(fmt.Sprintf(
		"name = \"team\"\n\n[[plugins]]\nname = \"kit\"\nversion = \"1.0.0\"\ndescription = \"Marketplace kit\"\nsource = \"kit\"\nhash = %q\n",
		hash,
	)), 0o644))

	// Invalid inputs.
	_, err = cfgClient.AddPluginMarketplace(ctx, connect.NewRequest(&pb.AddPluginMarketplaceRequest{}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	_, err = cfgClient.RemovePluginMarketplace(ctx, connect.NewRequest(&pb.RemovePluginMarketplaceRequest{}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	_, err = cfgClient.AddPluginMarketplace(ctx, connect.NewRequest(&pb.AddPluginMarketplaceRequest{Url: filepath.Join(mktDir, "missing.toml")}))
	assert.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))

	// Add marketplace.
	added, err := cfgClient.AddPluginMarketplace(ctx, connect.NewRequest(&pb.AddPluginMarketplaceRequest{Url: indexPath}))
	require.NoError(t, err)
	assert.Equal(t, "team", added.Msg.Marketplace.Name)
	require.Len(t, added.Msg.Marketplace.Plugins, 1)
	assert.Equal(t, "kit", added.Msg.Marketplace.Plugins[0].Name)

	// List marketplaces.
	list, err := cfgClient.ListPluginMarketplaces(ctx, connect.NewRequest(&pb.ListPluginMarketplacesRequest{}))
	require.NoError(t, err)
	require.Len(t, list.Msg.Marketplaces, 1)
	assert.Equal(t, "team", list.Msg.Marketplaces[0].Name)

	// Install from marketplace.
	inst, err := cfgClient.InstallPlugin(ctx, connect.NewRequest(&pb.InstallPluginRequest{
		Source:  "kit@team",
		Confirm: true,
	}))
	require.NoError(t, err)
	assert.Equal(t, "kit", inst.Msg.Plugin.Name)
	assert.Equal(t, "kit@team", inst.Msg.Plugin.Source)

	// Remove marketplace.
	_, err = cfgClient.RemovePluginMarketplace(ctx, connect.NewRequest(&pb.RemovePluginMarketplaceRequest{Name: "team"}))
	require.NoError(t, err)
	_, err = cfgClient.RemovePluginMarketplace(ctx, connect.NewRequest(&pb.RemovePluginMarketplaceRequest{Name: "team"}))
	assert.Equal(t, "PLUGIN_NOT_FOUND", reasonOf(err))
}

// TestWorkspacePluginRunAndApply verifies ListWorkspacePlugins, RunPluginCommand
// (untrusted -> review, staged diff -> discard/apply + reload, direct apply when
// review_writes=false), ApplyPluginChanges, and --plugin-dir trust resolution
// (Implements: SRV-09, PLG-50, PLG-52, PLG-53, PLG-54).
func TestWorkspacePluginRunAndApply(t *testing.T) {
	if _, err := tools.SystemPython(); err != nil {
		t.Skip(err)
	}
	cfgDir := t.TempDir()
	devDir := writePluginFixture(t, filepath.Join(t.TempDir(), "devplug"), map[string]string{
		"plugin.toml": "name = \"devplug\"\nversion = \"0.1.0\"\n",
		"cli.toml":    testPluginCLI,
		"cli/main.py": testPluginPy,
	})
	cfgClient, wsClient, _ := servePlugins(t, cfgDir, func(cfg *config.Config) {
		cfg.Plugins.Dirs = []string{devDir}
	})
	ctx := context.Background()

	// Install a CLI plugin and a non-CLI plugin into the isolated configDir store.
	cliSrc := writePluginFixture(t, filepath.Join(t.TempDir(), "boot"), map[string]string{
		"plugin.toml": "name = \"boot\"\nversion = \"1.0.0\"\ndescription = \"Bootstrap plugin\"\n",
		"cli.toml":    testPluginCLI,
		"cli/main.py": testPluginPy,
	})
	_, err := cfgClient.InstallPlugin(ctx, connect.NewRequest(&pb.InstallPluginRequest{Source: cliSrc, Confirm: true}))
	require.NoError(t, err)
	noCLISrc := writePluginFixture(t, filepath.Join(t.TempDir(), "nocli"), map[string]string{
		"plugin.toml": "name = \"nocli\"\nversion = \"1.0.0\"\n",
	})
	_, err = cfgClient.InstallPlugin(ctx, connect.NewRequest(&pb.InstallPluginRequest{Source: noCLISrc, Confirm: true}))
	require.NoError(t, err)

	wsDir := t.TempDir()

	// 1. ListWorkspacePlugins lists installed + --plugin-dir plugins.
	wsList, err := wsClient.ListWorkspacePlugins(ctx, connect.NewRequest(&pb.ListWorkspacePluginsRequest{Workspace: wsDir}))
	require.NoError(t, err)
	assert.False(t, wsList.Msg.OrgPluginsOff)
	require.Len(t, wsList.Msg.Plugins, 3)

	// 2. RunPluginCommand on untrusted plugin returns NeedsTrust=true + Review.
	untrusted, err := wsClient.RunPluginCommand(ctx, connect.NewRequest(&pb.RunPluginCommandRequest{
		Workspace: wsDir,
		Plugin:    "boot",
		Command:   "init",
	}))
	require.NoError(t, err)
	assert.True(t, untrusted.Msg.NeedsTrust)
	require.NotNil(t, untrusted.Msg.Review)
	assert.Equal(t, "boot", untrusted.Msg.Review.Name)

	// 3. Trust plugin via ConfigService.
	_, err = cfgClient.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{
		Name: "boot",
		Hash: untrusted.Msg.Review.Hash,
	}))
	require.NoError(t, err)

	// 4. Run read-only command directly.
	infoRes, err := wsClient.RunPluginCommand(ctx, connect.NewRequest(&pb.RunPluginCommandRequest{
		Workspace: wsDir,
		Plugin:    "boot",
		Command:   "info",
	}))
	require.NoError(t, err)
	assert.False(t, infoRes.Msg.NeedsTrust)
	assert.False(t, infoRes.Msg.Staged)
	assert.EqualValues(t, 0, infoRes.Msg.ExitCode)
	assert.Contains(t, infoRes.Msg.Stdout, "plugin info ok")

	// 5. Run writes_workspace command with review_writes=true -> staged diff + apply_token.
	stagedRes, err := wsClient.RunPluginCommand(ctx, connect.NewRequest(&pb.RunPluginCommandRequest{
		Workspace: wsDir,
		Plugin:    "boot",
		Command:   "init",
	}))
	require.NoError(t, err)
	assert.True(t, stagedRes.Msg.Staged)
	assert.NotEmpty(t, stagedRes.Msg.ApplyToken)
	assert.Contains(t, stagedRes.Msg.Diff, "+name: srv-skill")
	assert.Equal(t, "ok", stagedRes.Msg.Status)
	assert.Equal(t, "bootstrapped workspace", stagedRes.Msg.Message)
	assert.Equal(t, []string{".agents/skills/srv-skill/SKILL.md"}, stagedRes.Msg.Artifacts)
	assert.Equal(t, "Inspect srv-skill", stagedRes.Msg.NextPrompt)

	// 6. Discard staged changes (confirm=false); reusing token returns PLUGIN_APPLY_EXPIRED.
	discarded, err := wsClient.ApplyPluginChanges(ctx, connect.NewRequest(&pb.ApplyPluginChangesRequest{
		Workspace:  wsDir,
		ApplyToken: stagedRes.Msg.ApplyToken,
		Confirm:    false,
	}))
	require.NoError(t, err)
	assert.False(t, discarded.Msg.Applied)
	_, err = wsClient.ApplyPluginChanges(ctx, connect.NewRequest(&pb.ApplyPluginChangesRequest{
		Workspace:  wsDir,
		ApplyToken: stagedRes.Msg.ApplyToken,
		Confirm:    true,
	}))
	assert.Equal(t, "PLUGIN_APPLY_EXPIRED", reasonOf(err))

	// 7. Re-run and confirm apply -> files written and Workspace.Reload ran.
	stagedRes2, err := wsClient.RunPluginCommand(ctx, connect.NewRequest(&pb.RunPluginCommandRequest{
		Workspace: wsDir,
		Plugin:    "boot",
		Command:   "init",
	}))
	require.NoError(t, err)
	applied, err := wsClient.ApplyPluginChanges(ctx, connect.NewRequest(&pb.ApplyPluginChangesRequest{
		Workspace:  wsDir,
		ApplyToken: stagedRes2.Msg.ApplyToken,
		Confirm:    true,
	}))
	require.NoError(t, err)
	assert.True(t, applied.Msg.Applied)
	assert.Contains(t, applied.Msg.ChangedFiles, ".agents/skills/srv-skill/SKILL.md")
	assert.Contains(t, applied.Msg.ReloadedSummary, "skill")
	require.NotNil(t, applied.Msg.Reloaded)
	assert.GreaterOrEqual(t, applied.Msg.Reloaded.Skills, int32(1))

	// 8. Toggle review_writes=false -> direct apply without staging.
	rwOff := false
	_, err = cfgClient.SetPluginPreferences(ctx, connect.NewRequest(&pb.SetPluginPreferencesRequest{
		Name:         "boot",
		ReviewWrites: &rwOff,
	}))
	require.NoError(t, err)
	direct, err := wsClient.RunPluginCommand(ctx, connect.NewRequest(&pb.RunPluginCommandRequest{
		Workspace: wsDir,
		Plugin:    "boot",
		Command:   "init",
	}))
	require.NoError(t, err)
	assert.False(t, direct.Msg.Staged)
	assert.Empty(t, direct.Msg.ApplyToken)

	// 9. --plugin-dir plugin review, trust, and revoke via workspace fallback.
	devRev, err := cfgClient.GetPluginReview(ctx, connect.NewRequest(&pb.GetPluginReviewRequest{
		Name:      "devplug",
		Workspace: wsDir,
	}))
	require.NoError(t, err)
	assert.Equal(t, "devplug", devRev.Msg.Review.Name)
	_, err = cfgClient.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{
		Name:      "devplug",
		Hash:      "",
		Workspace: wsDir,
	}))
	assert.Equal(t, "PLUGIN_HASH_MISMATCH", reasonOf(err))
	devTrusted, err := cfgClient.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{
		Name:      "devplug",
		Hash:      devRev.Msg.Review.Hash,
		Workspace: wsDir,
	}))
	require.NoError(t, err)
	assert.True(t, devTrusted.Msg.Review.Trusted)
	_, err = cfgClient.RevokePluginTrust(ctx, connect.NewRequest(&pb.RevokePluginTrustRequest{
		Name:      "devplug",
		Workspace: wsDir,
	}))
	require.NoError(t, err)

	// 10. Error codes on WorkspaceService plugin RPCs.
	_, err = wsClient.RunPluginCommand(ctx, connect.NewRequest(&pb.RunPluginCommandRequest{Workspace: wsDir, Plugin: "", Command: "init"}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	_, err = wsClient.RunPluginCommand(ctx, connect.NewRequest(&pb.RunPluginCommandRequest{Workspace: wsDir, Plugin: "boot", Command: ""}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	_, err = wsClient.ApplyPluginChanges(ctx, connect.NewRequest(&pb.ApplyPluginChangesRequest{Workspace: wsDir}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	_, err = wsClient.RunPluginCommand(ctx, connect.NewRequest(&pb.RunPluginCommandRequest{Workspace: wsDir, Plugin: "missing", Command: "init"}))
	assert.Equal(t, "PLUGIN_NOT_FOUND", reasonOf(err))
	_, err = wsClient.RunPluginCommand(ctx, connect.NewRequest(&pb.RunPluginCommandRequest{Workspace: wsDir, Plugin: "nocli", Command: "init"}))
	assert.Equal(t, "PLUGIN_NO_CLI", reasonOf(err))
	_, err = wsClient.RunPluginCommand(ctx, connect.NewRequest(&pb.RunPluginCommandRequest{Workspace: wsDir, Plugin: "boot", Command: "nope"}))
	assert.Equal(t, "PLUGIN_COMMAND_NOT_FOUND", reasonOf(err))
}

// TestPluginErrorMapping verifies every registered plugin error sentinel maps
// to its exact Connect code and SVC-30a reason (Implements: SRV-09, PLG-50, PLG-52, PLG-53).
func TestPluginErrorMapping(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		code   connect.Code
		reason string
	}{
		{"not found (engine)", engine.ErrPluginNotFound, connect.CodeNotFound, "PLUGIN_NOT_FOUND"},
		{"not found (store)", plugins.ErrNotInstalled, connect.CodeNotFound, "PLUGIN_NOT_FOUND"},
		{"not trusted", engine.ErrPluginNotTrusted, connect.CodeFailedPrecondition, "PLUGIN_NOT_TRUSTED"},
		{"hash mismatch", engine.ErrPluginHashMismatch, connect.CodeFailedPrecondition, "PLUGIN_HASH_MISMATCH"},
		{"no cli", engine.ErrPluginNoCLI, connect.CodeFailedPrecondition, "PLUGIN_NO_CLI"},
		{"command not found", engine.ErrPluginCommandNotFound, connect.CodeNotFound, "PLUGIN_COMMAND_NOT_FOUND"},
		{"org disabled", config.ErrOrgPlugins, connect.CodePermissionDenied, "PLUGIN_ORG_DISABLED"},
		{"sandbox unavailable (scriptbox)", tools.ErrNoScriptBox, connect.CodeFailedPrecondition, "PLUGIN_SANDBOX_UNAVAILABLE"},
		{"sandbox unavailable (api)", api.ErrPluginSandboxUnavailable, connect.CodeFailedPrecondition, "PLUGIN_SANDBOX_UNAVAILABLE"},
		{"go unavailable", tools.ErrPluginGoUnavailable, connect.CodeFailedPrecondition, "PLUGIN_GO_UNAVAILABLE"},
		{"apply expired", engine.ErrPluginApplyExpired, connect.CodeNotFound, "PLUGIN_APPLY_EXPIRED"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mapped := pluginError(fmt.Errorf("wrapped: %w", tc.err))
			code, info := errorReason(t, mapped)
			assert.Equal(t, tc.code, code)
			assert.Equal(t, tc.reason, info.Reason)
		})
	}
	assert.NoError(t, pluginError(nil))
	assert.Equal(t, "INTERNAL", reasonOf(pluginError(errors.New("unexpected"))))
}

func TestPluginConfigEdgeCases(t *testing.T) {
	cfgDir := t.TempDir()
	cfgClient, _, _ := servePlugins(t, cfgDir, nil)
	ctx := context.Background()

	// Create a local plugin fixture.
	srcDir := writePluginFixture(t, t.TempDir(), map[string]string{
		"plugin.toml": "name = \"edge-plug\"\nversion = \"1.0.0\"\ndescription = \"Edge test\"\n",
		"cli.toml":    testPluginCLI,
		"cli/main.py": testPluginPy,
	})

	// 1. InstallPlugin: symlink in source -> PLUGIN_HASH_MISMATCH.
	symSrc := writePluginFixture(t, t.TempDir(), map[string]string{
		"plugin.toml": "name = \"sym-plug\"\nversion = \"1.0.0\"\n",
	})
	require.NoError(t, os.Symlink(filepath.Join(symSrc, "plugin.toml"), filepath.Join(symSrc, "bad-link")))
	_, err := cfgClient.InstallPlugin(ctx, connect.NewRequest(&pb.InstallPluginRequest{Source: symSrc, Confirm: true}))
	assert.Equal(t, "PLUGIN_HASH_MISMATCH", reasonOf(err))

	// 2. InstallPlugin: preview & confirm.
	preview, err := cfgClient.InstallPlugin(ctx, connect.NewRequest(&pb.InstallPluginRequest{
		Source:  srcDir,
		Confirm: false,
	}))
	require.NoError(t, err)
	assert.True(t, preview.Msg.NeedsConfirm)
	require.NotNil(t, preview.Msg.Review)

	_, err = cfgClient.InstallPlugin(ctx, connect.NewRequest(&pb.InstallPluginRequest{
		Source:       srcDir,
		Confirm:      true,
		ExpectedHash: preview.Msg.Review.Hash,
	}))
	require.NoError(t, err)

	// 3. UpdatePlugins: preview & actual update for specific name + missing name.
	updPrev, err := cfgClient.UpdatePlugins(ctx, connect.NewRequest(&pb.UpdatePluginsRequest{
		Names:   []string{"edge-plug", "missing-plug"},
		Preview: true,
	}))
	require.NoError(t, err)
	assert.Equal(t, []string{"edge-plug"}, updPrev.Msg.UpToDate)
	assert.NotEmpty(t, updPrev.Msg.Problems)

	// 4. Table-driven validation & not-found errors.
	for _, tc := range []struct {
		name string
		call func() error
		code connect.Code
	}{
		{"SetPluginEnabled empty", func() error {
			_, e := cfgClient.SetPluginEnabled(ctx, connect.NewRequest(&pb.SetPluginEnabledRequest{Name: ""}))
			return e
		}, connect.CodeInvalidArgument},
		{"SetPluginEnabled missing", func() error {
			_, e := cfgClient.SetPluginEnabled(ctx, connect.NewRequest(&pb.SetPluginEnabledRequest{Name: "nope", Enabled: true}))
			return e
		}, connect.CodeNotFound},
		{"RemovePlugin empty", func() error {
			_, e := cfgClient.RemovePlugin(ctx, connect.NewRequest(&pb.RemovePluginRequest{Name: " "}))
			return e
		}, connect.CodeInvalidArgument},
		{"RemovePlugin missing", func() error {
			_, e := cfgClient.RemovePlugin(ctx, connect.NewRequest(&pb.RemovePluginRequest{Name: "nope"}))
			return e
		}, connect.CodeNotFound},
		{"SetPluginPreferences empty", func() error {
			_, e := cfgClient.SetPluginPreferences(ctx, connect.NewRequest(&pb.SetPluginPreferencesRequest{Name: ""}))
			return e
		}, connect.CodeInvalidArgument},
		{"SetPluginPreferences missing", func() error {
			_, e := cfgClient.SetPluginPreferences(ctx, connect.NewRequest(&pb.SetPluginPreferencesRequest{Name: "nope"}))
			return e
		}, connect.CodeNotFound},
		{"GetPluginReview missing", func() error {
			_, e := cfgClient.GetPluginReview(ctx, connect.NewRequest(&pb.GetPluginReviewRequest{Name: "nope"}))
			return e
		}, connect.CodeNotFound},
		{"GetPluginReview invalid workspace", func() error {
			_, e := cfgClient.GetPluginReview(ctx, connect.NewRequest(&pb.GetPluginReviewRequest{Name: "nope", Workspace: "relative/ws"}))
			return e
		}, connect.CodeInvalidArgument},
		{"TrustPlugin missing", func() error {
			_, e := cfgClient.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{Name: "nope", Hash: "abc"}))
			return e
		}, connect.CodeNotFound},
		{"TrustPlugin workspace empty hash", func() error {
			_, e := cfgClient.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{Name: "nope", Workspace: t.TempDir()}))
			return e
		}, connect.CodeFailedPrecondition},
		{"RevokePluginTrust missing", func() error {
			_, e := cfgClient.RevokePluginTrust(ctx, connect.NewRequest(&pb.RevokePluginTrustRequest{Name: "nope"}))
			return e
		}, connect.CodeNotFound},
		{"RevokePluginTrust invalid workspace", func() error {
			_, e := cfgClient.RevokePluginTrust(ctx, connect.NewRequest(&pb.RevokePluginTrustRequest{Name: "nope", Workspace: "relative/ws"}))
			return e
		}, connect.CodeInvalidArgument},
		{"AddPluginMarketplace empty url", func() error {
			_, e := cfgClient.AddPluginMarketplace(ctx, connect.NewRequest(&pb.AddPluginMarketplaceRequest{Url: " "}))
			return e
		}, connect.CodeInvalidArgument},
		{"RemovePluginMarketplace empty", func() error {
			_, e := cfgClient.RemovePluginMarketplace(ctx, connect.NewRequest(&pb.RemovePluginMarketplaceRequest{Name: ""}))
			return e
		}, connect.CodeInvalidArgument},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			assert.Equal(t, tc.code, connect.CodeOf(err))
		})
	}

	// 5. org.plugins_off blocks GetPluginReview, TrustPlugin, and RevokePluginTrust.
	cfgOffDir := t.TempDir()
	_, err = config.SetEnterpriseURL(cfgOffDir, "https://blitz.acme.com")
	require.NoError(t, err)
	entDir := config.EnterpriseDir(cfgOffDir, "https://blitz.acme.com")
	require.NoError(t, os.MkdirAll(entDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(entDir, "policy.json"), []byte(`{"policy":{"plugins":{"own":false}}}`), 0o600))

	cfgOffClient, _, _ := servePlugins(t, cfgOffDir, nil)
	_, err = cfgOffClient.GetPluginReview(ctx, connect.NewRequest(&pb.GetPluginReviewRequest{Name: "edge-plug"}))
	assert.Equal(t, "PLUGIN_ORG_DISABLED", reasonOf(err))
	_, err = cfgOffClient.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{Name: "edge-plug", Hash: "abc"}))
	assert.Equal(t, "PLUGIN_ORG_DISABLED", reasonOf(err))
	_, err = cfgOffClient.RevokePluginTrust(ctx, connect.NewRequest(&pb.RevokePluginTrustRequest{Name: "edge-plug"}))
	assert.Equal(t, "PLUGIN_ORG_DISABLED", reasonOf(err))

	// 6. ListInstalledPlugins returns both installed plugins and registered marketplaces.
	mktDir := t.TempDir()
	mktPlug := writePluginFixture(t, filepath.Join(mktDir, "mktplug"), map[string]string{
		"plugin.toml": "name = \"mktplug\"\nversion = \"1.0.0\"\n",
	})
	mktHash, err := plugins.Hash(mktPlug)
	require.NoError(t, err)
	indexPath := filepath.Join(mktDir, "marketplace.toml")
	require.NoError(t, os.WriteFile(indexPath, []byte(fmt.Sprintf(
		"name = \"localmkt\"\n\n[[plugins]]\nname = \"mktplug\"\nversion = \"1.0.0\"\nsource = \"mktplug\"\nhash = %q\n",
		mktHash,
	)), 0o644))
	_, err = cfgClient.AddPluginMarketplace(ctx, connect.NewRequest(&pb.AddPluginMarketplaceRequest{Url: indexPath}))
	require.NoError(t, err)

	listed, err := cfgClient.ListInstalledPlugins(ctx, connect.NewRequest(&pb.ListInstalledPluginsRequest{}))
	require.NoError(t, err)
	require.NotEmpty(t, listed.Msg.Plugins)
	require.NotEmpty(t, listed.Msg.Marketplaces)

	// 7. InstallPlugin with unreadable/missing source -> FailedPrecondition.
	_, err = cfgClient.InstallPlugin(ctx, connect.NewRequest(&pb.InstallPluginRequest{Source: filepath.Join(t.TempDir(), "does-not-exist")}))
	assert.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))

	// 8. UpdatePlugins filtering skips non-matching plugins and reports symlink & missing-source problems.
	_, err = cfgClient.InstallPlugin(ctx, connect.NewRequest(&pb.InstallPluginRequest{Source: mktPlug, Confirm: true}))
	require.NoError(t, err)

	// Add a symlink to srcDir so updating edge-plug reports a symlink problem.
	symInSrc := filepath.Join(srcDir, "evil-sym")
	require.NoError(t, os.Symlink(filepath.Join(srcDir, "plugin.toml"), symInSrc))
	updSym, err := cfgClient.UpdatePlugins(ctx, connect.NewRequest(&pb.UpdatePluginsRequest{Names: []string{"edge-plug"}}))
	require.NoError(t, err)
	require.NotEmpty(t, updSym.Msg.Problems)
	assert.Contains(t, updSym.Msg.Problems[0], "symbolic link")
	require.NoError(t, os.Remove(symInSrc))

	// Remove source directory so updateOnePlugin reports fetch problem.
	require.NoError(t, os.RemoveAll(srcDir))
	updGone, err := cfgClient.UpdatePlugins(ctx, connect.NewRequest(&pb.UpdatePluginsRequest{Names: []string{"edge-plug"}}))
	require.NoError(t, err)
	require.NotEmpty(t, updGone.Msg.Problems)

	// 9. Corrupt installed plugin manifest triggers plugins.Read error path in ListInstalledPlugins and GetPluginReview.
	for _, p := range listed.Msg.Plugins {
		if p.Name == "edge-plug" {
			require.NoError(t, os.WriteFile(filepath.Join(p.Dir, "plugin.toml"), []byte("invalid = [toml\n"), 0o644))
			break
		}
	}
	listedBad, err := cfgClient.ListInstalledPlugins(ctx, connect.NewRequest(&pb.ListInstalledPluginsRequest{}))
	require.NoError(t, err)
	foundProblem := false
	for _, p := range listedBad.Msg.Plugins {
		if p.Name == "edge-plug" && p.Problem != "" {
			foundProblem = true
		}
	}
	assert.True(t, foundProblem)
	_, err = cfgClient.GetPluginReview(ctx, connect.NewRequest(&pb.GetPluginReviewRequest{Name: "edge-plug"}))
	assert.Error(t, err)

	// 10. Workspace plugin fallback error paths on GetPluginReview, TrustPlugin, and RevokePluginTrust.
	wsDir := t.TempDir()
	_, err = cfgClient.GetPluginReview(ctx, connect.NewRequest(&pb.GetPluginReviewRequest{Name: "nonexistent", Workspace: wsDir}))
	assert.Equal(t, "PLUGIN_NOT_FOUND", reasonOf(err))
	_, err = cfgClient.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{Name: "nonexistent", Workspace: "relative/ws", Hash: "sha256:abc"}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	_, err = cfgClient.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{Name: "nonexistent", Workspace: wsDir, Hash: "sha256:abc"}))
	assert.Equal(t, "PLUGIN_NOT_FOUND", reasonOf(err))
	_, err = cfgClient.RevokePluginTrust(ctx, connect.NewRequest(&pb.RevokePluginTrustRequest{Name: "nonexistent", Workspace: wsDir}))
	assert.Equal(t, "PLUGIN_NOT_FOUND", reasonOf(err))
}

func TestPluginsConfigExtraBranches(t *testing.T) {
	cfgDir := t.TempDir()
	cfgClient, _, _ := servePlugins(t, cfgDir, nil)
	ctx := context.Background()

	src := writePluginFixture(t, filepath.Join(t.TempDir(), "gone"), map[string]string{
		"plugin.toml": "name = \"gone\"\nversion = \"1.0.0\"\n",
	})
	instResp, err := cfgClient.InstallPlugin(ctx, connect.NewRequest(&pb.InstallPluginRequest{Source: src, Confirm: true}))
	require.NoError(t, err)
	require.NotNil(t, instResp.Msg.Plugin)

	// Remove the installed plugin directory to trigger plugins.Hash(dir) error paths.
	require.NoError(t, os.RemoveAll(instResp.Msg.Plugin.Dir))

	listed, err := cfgClient.ListInstalledPlugins(ctx, connect.NewRequest(&pb.ListInstalledPluginsRequest{}))
	require.NoError(t, err)
	require.Len(t, listed.Msg.Plugins, 1)
	assert.Equal(t, instResp.Msg.Plugin.Hash, listed.Msg.Plugins[0].Hash)

	_, err = cfgClient.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{Name: "gone", Hash: instResp.Msg.Plugin.Hash}))
	assert.Error(t, err)

	// Corrupt marketplaces.toml to trigger store.Marketplaces() error paths.
	pluginsDir := filepath.Join(cfgDir, "plugins")
	require.NoError(t, os.WriteFile(filepath.Join(pluginsDir, "marketplaces.toml"), []byte("marketplaces = [bad\n"), 0o644))
	_, err = cfgClient.ListInstalledPlugins(ctx, connect.NewRequest(&pb.ListInstalledPluginsRequest{}))
	assert.Error(t, err)
	_, err = cfgClient.ListPluginMarketplaces(ctx, connect.NewRequest(&pb.ListPluginMarketplacesRequest{}))
	assert.Error(t, err)

	// Corrupt installed.toml to trigger store.List() error paths.
	require.NoError(t, os.WriteFile(filepath.Join(pluginsDir, "installed.toml"), []byte("plugins = [bad\n"), 0o644))
	_, err = cfgClient.ListInstalledPlugins(ctx, connect.NewRequest(&pb.ListInstalledPluginsRequest{}))
	assert.Error(t, err)
	_, err = cfgClient.UpdatePlugins(ctx, connect.NewRequest(&pb.UpdatePluginsRequest{}))
	assert.Error(t, err)
}

func TestNilInputsAndGuards(t *testing.T) {
	ctx := context.Background()

	t.Run("nil converter inputs", func(t *testing.T) {
		assert.Nil(t, reviewFromPlugin(nil, "src", "hash", false, false, false, false, false))
		res := runPluginCommandResultToProto(nil)
		require.NotNil(t, res)
		assert.Empty(t, res.Plugin)
		assert.Nil(t, pluginReviewToProto(nil))
		assert.Nil(t, pluginCLIToProto(nil))
		assert.Nil(t, pluginSpecCLIToProto(nil))
		assert.Nil(t, pluginReloadToProto(nil))
		assert.Nil(t, pullRequestInfoMsg(nil))
		assert.Nil(t, imageMsg(nil))

		blocks := contextBlocks([]*pb.ContextBlock{nil, {Kind: "note", Title: "kept"}, nil})
		require.Len(t, blocks, 1)
		assert.Equal(t, "kept", blocks[0].Title)
		assert.Empty(t, contextBlocks([]*pb.ContextBlock{nil}))
	})

	t.Run("nil Server plugin helpers", func(t *testing.T) {
		var nilSrv *Server
		assert.NotNil(t, nilSrv.pluginStore())
		assert.NotNil(t, nilSrv.pluginTrust())
		assert.False(t, nilSrv.pluginsOrgOff())
		nilSrv.refreshOpenWorkspacesPlugins(ctx)
	})

	t.Run("nil request messages on configService and workspaceService", func(t *testing.T) {
		_, _, s := servePlugins(t, t.TempDir(), nil)
		cfgSvc := configService{s: s}
		wsSvc := workspaceService{s: s}

		cases := []struct {
			name string
			call func() error
		}{
			{"InstallPlugin nil msg", func() error {
				_, err := cfgSvc.InstallPlugin(ctx, connect.NewRequest[pb.InstallPluginRequest](nil))
				return err
			}},
			{"InstallPlugin nil req", func() error {
				_, err := cfgSvc.InstallPlugin(ctx, nil)
				return err
			}},
			{"UpdatePlugins nil msg", func() error {
				_, err := cfgSvc.UpdatePlugins(ctx, connect.NewRequest[pb.UpdatePluginsRequest](nil))
				return err
			}},
			{"SetPluginEnabled nil msg", func() error {
				_, err := cfgSvc.SetPluginEnabled(ctx, connect.NewRequest[pb.SetPluginEnabledRequest](nil))
				return err
			}},
			{"RemovePlugin nil msg", func() error {
				_, err := cfgSvc.RemovePlugin(ctx, connect.NewRequest[pb.RemovePluginRequest](nil))
				return err
			}},
			{"SetPluginPreferences nil msg", func() error {
				_, err := cfgSvc.SetPluginPreferences(ctx, connect.NewRequest[pb.SetPluginPreferencesRequest](nil))
				return err
			}},
			{"GetPluginReview nil msg", func() error {
				_, err := cfgSvc.GetPluginReview(ctx, connect.NewRequest[pb.GetPluginReviewRequest](nil))
				return err
			}},
			{"TrustPlugin nil msg", func() error {
				_, err := cfgSvc.TrustPlugin(ctx, connect.NewRequest[pb.TrustPluginRequest](nil))
				return err
			}},
			{"RevokePluginTrust nil msg", func() error {
				_, err := cfgSvc.RevokePluginTrust(ctx, connect.NewRequest[pb.RevokePluginTrustRequest](nil))
				return err
			}},
			{"AddPluginMarketplace nil msg", func() error {
				_, err := cfgSvc.AddPluginMarketplace(ctx, connect.NewRequest[pb.AddPluginMarketplaceRequest](nil))
				return err
			}},
			{"RemovePluginMarketplace nil msg", func() error {
				_, err := cfgSvc.RemovePluginMarketplace(ctx, connect.NewRequest[pb.RemovePluginMarketplaceRequest](nil))
				return err
			}},
			{"ListWorkspacePlugins nil msg", func() error {
				_, err := wsSvc.ListWorkspacePlugins(ctx, connect.NewRequest[pb.ListWorkspacePluginsRequest](nil))
				return err
			}},
			{"RunPluginCommand nil msg", func() error {
				_, err := wsSvc.RunPluginCommand(ctx, connect.NewRequest[pb.RunPluginCommandRequest](nil))
				return err
			}},
			{"ApplyPluginChanges nil msg", func() error {
				_, err := wsSvc.ApplyPluginChanges(ctx, connect.NewRequest[pb.ApplyPluginChangesRequest](nil))
				return err
			}},
			{"GetGitStatus nil msg", func() error {
				_, err := wsSvc.GetGitStatus(ctx, connect.NewRequest[pb.GetGitStatusRequest](nil))
				return err
			}},
			{"InitGitRepo nil msg", func() error {
				_, err := wsSvc.InitGitRepo(ctx, connect.NewRequest[pb.InitGitRepoRequest](nil))
				return err
			}},
			{"InstallSecretHook nil msg", func() error {
				_, err := wsSvc.InstallSecretHook(ctx, connect.NewRequest[pb.InstallSecretHookRequest](nil))
				return err
			}},
			{"DraftCommit nil msg", func() error {
				_, err := wsSvc.DraftCommit(ctx, connect.NewRequest[pb.DraftCommitRequest](nil))
				return err
			}},
			{"Commit nil msg", func() error {
				_, err := wsSvc.Commit(ctx, connect.NewRequest[pb.CommitRequest](nil))
				return err
			}},
			{"FetchRemote nil msg", func() error {
				_, err := wsSvc.FetchRemote(ctx, connect.NewRequest[pb.FetchRemoteRequest](nil))
				return err
			}},
			{"Pull nil msg", func() error {
				_, err := wsSvc.Pull(ctx, connect.NewRequest[pb.PullRequest](nil))
				return err
			}},
			{"Push nil msg", func() error {
				_, err := wsSvc.Push(ctx, connect.NewRequest[pb.PushRequest](nil))
				return err
			}},
			{"ResolveConflict nil msg", func() error {
				_, err := wsSvc.ResolveConflict(ctx, connect.NewRequest[pb.ResolveConflictRequest](nil))
				return err
			}},
			{"CompleteMerge nil msg", func() error {
				_, err := wsSvc.CompleteMerge(ctx, connect.NewRequest[pb.CompleteMergeRequest](nil))
				return err
			}},
			{"AbortMerge nil msg", func() error {
				_, err := wsSvc.AbortMerge(ctx, connect.NewRequest[pb.AbortMergeRequest](nil))
				return err
			}},
			{"ListBranches nil msg", func() error {
				_, err := wsSvc.ListBranches(ctx, connect.NewRequest[pb.ListBranchesRequest](nil))
				return err
			}},
			{"SwitchBranch nil msg", func() error {
				_, err := wsSvc.SwitchBranch(ctx, connect.NewRequest[pb.SwitchBranchRequest](nil))
				return err
			}},
			{"CreateBranch nil msg", func() error {
				_, err := wsSvc.CreateBranch(ctx, connect.NewRequest[pb.CreateBranchRequest](nil))
				return err
			}},
			{"MergeBranch nil msg", func() error {
				_, err := wsSvc.MergeBranch(ctx, connect.NewRequest[pb.MergeBranchRequest](nil))
				return err
			}},
			{"ListWorktrees nil msg", func() error {
				_, err := wsSvc.ListWorktrees(ctx, connect.NewRequest[pb.ListWorktreesRequest](nil))
				return err
			}},
			{"CreateWorktree nil msg", func() error {
				_, err := wsSvc.CreateWorktree(ctx, connect.NewRequest[pb.CreateWorktreeRequest](nil))
				return err
			}},
			{"SettleWorktree nil msg", func() error {
				_, err := wsSvc.SettleWorktree(ctx, connect.NewRequest[pb.SettleWorktreeRequest](nil))
				return err
			}},
			{"GetPullRequest nil msg", func() error {
				_, err := wsSvc.GetPullRequest(ctx, connect.NewRequest[pb.GetPullRequestRequest](nil))
				return err
			}},
			{"CreatePullRequest nil msg", func() error {
				_, err := wsSvc.CreatePullRequest(ctx, connect.NewRequest[pb.CreatePullRequestRequest](nil))
				return err
			}},
			{"ListPullRequests nil msg", func() error {
				_, err := wsSvc.ListPullRequests(ctx, connect.NewRequest[pb.ListPullRequestsRequest](nil))
				return err
			}},
			{"SetWatchPullRequest nil msg", func() error {
				_, err := wsSvc.SetWatchPullRequest(ctx, connect.NewRequest[pb.SetWatchPullRequestRequest](nil))
				return err
			}},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				err := tc.call()
				require.Error(t, err)
				assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
			})
		}
	})
}

// TestPluginHotReloadOpenWorkspace verifies that installing, enabling/disabling,
// updating, trusting, or removing a plugin via ConfigService RPCs immediately
// updates already-open workspaces without restarting blitzd
// (Implements: SRV-09, PLG-50, PLG-52, PLG-53, PLG-54).
func TestPluginHotReloadOpenWorkspace(t *testing.T) {
	if _, err := tools.SystemPython(); err != nil {
		t.Skip(err)
	}
	cfgDir := t.TempDir()
	cfgClient, wsClient, s := servePlugins(t, cfgDir, nil)
	ctx := context.Background()
	wsDir := t.TempDir()

	// 1. Open workspace BEFORE any plugin is installed.
	wsList, err := wsClient.ListWorkspacePlugins(ctx, connect.NewRequest(&pb.ListWorkspacePluginsRequest{Workspace: wsDir}))
	require.NoError(t, err)
	assert.Empty(t, wsList.Msg.Plugins)

	openWS := func() *workspace {
		w, err := s.workspace(ctx, wsDir)
		require.NoError(t, err)
		return w
	}
	hasCmd := func(name string) bool {
		for _, c := range openWS().ListCommands() {
			if c.Name == name && c.Source == "plugin hotkit" {
				return true
			}
		}
		return false
	}

	// 2. Preview install (confirm=false) must NOT load plugin into open workspace.
	src := writePluginFixture(t, filepath.Join(t.TempDir(), "hotkit"), map[string]string{
		"plugin.toml":           "name = \"hotkit\"\nversion = \"1.0.0\"\ndescription = \"Hot v1\"\n",
		"cli.toml":              testPluginCLI,
		"cli/main.py":           testPluginPy,
		"skills/hot-s/SKILL.md": "---\nname: hot-s\ndescription: Hot skill v1\n---\nUse it.\n",
		"commands/hotcmd.md":    "---\ndescription: Hot cmd\n---\nRun hotcmd.\n",
		"agents/hotagent.md":    "---\nname: hotagent\ndescription: Hot agent\ntools: [read_file]\n---\nHelp.\n",
	})
	preview, err := cfgClient.InstallPlugin(ctx, connect.NewRequest(&pb.InstallPluginRequest{
		Source:  src,
		Confirm: false,
	}))
	require.NoError(t, err)
	assert.True(t, preview.Msg.NeedsConfirm)
	wsList, err = wsClient.ListWorkspacePlugins(ctx, connect.NewRequest(&pb.ListWorkspacePluginsRequest{Workspace: wsDir}))
	require.NoError(t, err)
	assert.Empty(t, wsList.Msg.Plugins)

	// 3. Confirmed InstallPlugin immediately appears in already-open workspace.
	instResp, err := cfgClient.InstallPlugin(ctx, connect.NewRequest(&pb.InstallPluginRequest{
		Source:       src,
		Confirm:      true,
		ExpectedHash: preview.Msg.Review.Hash,
	}))
	require.NoError(t, err)
	require.NotNil(t, instResp.Msg.Plugin)

	wsList, err = wsClient.ListWorkspacePlugins(ctx, connect.NewRequest(&pb.ListWorkspacePluginsRequest{Workspace: wsDir}))
	require.NoError(t, err)
	require.Len(t, wsList.Msg.Plugins, 1)
	assert.Equal(t, "hotkit", wsList.Msg.Plugins[0].Name)
	assert.Equal(t, "1.0.0", wsList.Msg.Plugins[0].Version)
	assert.True(t, hasCmd("hotcmd"))
	_, ok := openWS().Skills().Get("hot-s")
	assert.True(t, ok)
	_, ok = openWS().Agents().Get("hotagent")
	assert.True(t, ok)

	// Running CLI command works without restart (returns NeedsTrust first, then succeeds after TrustPlugin).
	untrusted, err := wsClient.RunPluginCommand(ctx, connect.NewRequest(&pb.RunPluginCommandRequest{
		Workspace: wsDir,
		Plugin:    "hotkit",
		Command:   "info",
	}))
	require.NoError(t, err)
	assert.True(t, untrusted.Msg.NeedsTrust)

	_, err = cfgClient.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{
		Name: "hotkit",
		Hash: untrusted.Msg.Review.Hash,
	}))
	require.NoError(t, err)
	allowOn := true
	_, err = cfgClient.SetPluginPreferences(ctx, connect.NewRequest(&pb.SetPluginPreferencesRequest{
		Name:            "hotkit",
		AllowAgentTools: &allowOn,
	}))
	require.NoError(t, err)
	assert.Len(t, openWS().EligiblePlugins(), 1)

	infoRes, err := wsClient.RunPluginCommand(ctx, connect.NewRequest(&pb.RunPluginCommandRequest{
		Workspace: wsDir,
		Plugin:    "hotkit",
		Command:   "info",
	}))
	require.NoError(t, err)
	assert.False(t, infoRes.Msg.NeedsTrust)
	assert.Contains(t, infoRes.Msg.Stdout, "plugin info ok")

	// 4. UpdatePlugins preview does NOT alter open workspace; apply updates immediately.
	writePluginFixture(t, src, map[string]string{
		"plugin.toml":           "name = \"hotkit\"\nversion = \"1.1.0\"\ndescription = \"Hot v2\"\n",
		"skills/hot-s/SKILL.md": "---\nname: hot-s\ndescription: Hot skill v2\n---\nUpdated.\n",
	})
	upPreview, err := cfgClient.UpdatePlugins(ctx, connect.NewRequest(&pb.UpdatePluginsRequest{
		Names:   []string{"hotkit"},
		Preview: true,
	}))
	require.NoError(t, err)
	require.Len(t, upPreview.Msg.Available, 1)
	wsList, err = wsClient.ListWorkspacePlugins(ctx, connect.NewRequest(&pb.ListWorkspacePluginsRequest{Workspace: wsDir}))
	require.NoError(t, err)
	require.Len(t, wsList.Msg.Plugins, 1)
	assert.Equal(t, "1.0.0", wsList.Msg.Plugins[0].Version)

	upApply, err := cfgClient.UpdatePlugins(ctx, connect.NewRequest(&pb.UpdatePluginsRequest{
		Names: []string{"hotkit"},
	}))
	require.NoError(t, err)
	require.Len(t, upApply.Msg.Updated, 1)

	wsList, err = wsClient.ListWorkspacePlugins(ctx, connect.NewRequest(&pb.ListWorkspacePluginsRequest{Workspace: wsDir}))
	require.NoError(t, err)
	require.Len(t, wsList.Msg.Plugins, 1)
	assert.Equal(t, "1.1.0", wsList.Msg.Plugins[0].Version)
	assert.False(t, wsList.Msg.Plugins[0].Trusted)
	sk, ok := openWS().Skills().Get("hot-s")
	require.True(t, ok)
	assert.Equal(t, "Hot skill v2", sk.Description)

	// 5. SetPluginEnabled(false) immediately hides plugin from open workspace; true restores it.
	_, err = cfgClient.SetPluginEnabled(ctx, connect.NewRequest(&pb.SetPluginEnabledRequest{
		Name:    "hotkit",
		Enabled: false,
	}))
	require.NoError(t, err)
	wsList, err = wsClient.ListWorkspacePlugins(ctx, connect.NewRequest(&pb.ListWorkspacePluginsRequest{Workspace: wsDir}))
	require.NoError(t, err)
	assert.Empty(t, wsList.Msg.Plugins)
	assert.False(t, hasCmd("hotcmd"))
	_, ok = openWS().Skills().Get("hot-s")
	assert.False(t, ok)
	_, ok = openWS().Agents().Get("hotagent")
	assert.False(t, ok)
	_, err = wsClient.RunPluginCommand(ctx, connect.NewRequest(&pb.RunPluginCommandRequest{
		Workspace: wsDir,
		Plugin:    "hotkit",
		Command:   "info",
	}))
	assert.Equal(t, "PLUGIN_NOT_FOUND", reasonOf(err))

	_, err = cfgClient.SetPluginEnabled(ctx, connect.NewRequest(&pb.SetPluginEnabledRequest{
		Name:    "hotkit",
		Enabled: true,
	}))
	require.NoError(t, err)
	wsList, err = wsClient.ListWorkspacePlugins(ctx, connect.NewRequest(&pb.ListWorkspacePluginsRequest{Workspace: wsDir}))
	require.NoError(t, err)
	require.Len(t, wsList.Msg.Plugins, 1)
	assert.Equal(t, "1.1.0", wsList.Msg.Plugins[0].Version)
	assert.True(t, hasCmd("hotcmd"))

	// 6. RemovePlugin immediately removes plugin from open workspace.
	_, err = cfgClient.RemovePlugin(ctx, connect.NewRequest(&pb.RemovePluginRequest{Name: "hotkit"}))
	require.NoError(t, err)
	wsList, err = wsClient.ListWorkspacePlugins(ctx, connect.NewRequest(&pb.ListWorkspacePluginsRequest{Workspace: wsDir}))
	require.NoError(t, err)
	assert.Empty(t, wsList.Msg.Plugins)
	assert.False(t, hasCmd("hotcmd"))
	_, ok = openWS().Skills().Get("hot-s")
	assert.False(t, ok)
	_, ok = openWS().Agents().Get("hotagent")
	assert.False(t, ok)
}
