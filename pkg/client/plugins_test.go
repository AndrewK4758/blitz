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

package client

import (
	"context"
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
	"github.com/retail-cortex/blitz/pkg/service/servicetest"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type directClientScriptBox struct{}

func (directClientScriptBox) Name() string { return "direct-test" }

func (directClientScriptBox) Run(ctx context.Context, req tools.ScriptRequest) (tools.ScriptResult, error) {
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

const clientPluginCLI = `protocol = "blitz-plugin-cli/v1"
runtime = "python"
entrypoint = "cli/main.py"

[[commands]]
name = "init"
summary = "Bootstrap skill"
writes_workspace = true
write_scope = [".agents/**"]
reload_workspace = true

[[commands]]
name = "ping"
summary = "Read-only ping"
`

const clientPluginPy = `import json, os, sys
if sys.argv[1] == "init":
    os.makedirs(".agents/skills/cli-skill", exist_ok=True)
    with open(".agents/skills/cli-skill/SKILL.md", "w") as f:
        f.write("---\nname: cli-skill\ndescription: From client test\n---\nBody.\n")
    print(json.dumps({
        "protocol": "blitz-plugin-cli/v1",
        "status": "ok",
        "message": "done",
        "reload": True,
        "artifacts": [".agents/skills/cli-skill/SKILL.md"],
        "next_prompt": "Check cli-skill",
    }))
else:
    print("pong")
`

func writeClientPluginDir(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	for rel, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(body), 0o644))
	}
	return dir
}

// TestPluginsClientSettingsAndRemote verifies Settings and Remote plugin
// client methods end-to-end against server.Server with isolated configDir
// (Implements: SRV-09, PLG-50, PLG-52, PLG-53, PLG-54, PLG-55).
func TestPluginsClientSettingsAndRemote(t *testing.T) {
	if _, err := tools.SystemPython(); err != nil {
		t.Skip(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MODENV_PREFIX", "")

	s := servicetest.New(func(ctx context.Context, dir string) (*engine.Workspace, error) {
		cfg := config.DefaultConfig()
		cfg.Tools.WorkspaceDir = dir
		cfg.Session.StorageDir = t.TempDir()
		return engine.Open(ctx, cfg, engine.Options{
			Model:     runtime.NewMockLLM("gemini-3.8-flash"),
			PluginBox: directClientScriptBox{},
		})
	})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(func() { srv.Close(); s.Close() })

	ctx := context.Background()
	settings := AttachSettingsHTTP(http.DefaultClient, srv.URL)

	// Marketplace add/list/remove through Settings.
	mktDir := t.TempDir()
	plugDir := writeClientPluginDir(t, filepath.Join(mktDir, "starter"), map[string]string{
		"plugin.toml": "name = \"starter\"\nversion = \"1.0.0\"\ndescription = \"Client starter\"\n",
		"cli.toml":    clientPluginCLI,
		"cli/main.py": clientPluginPy,
	})
	hash, err := plugins.Hash(plugDir)
	require.NoError(t, err)
	indexPath := filepath.Join(mktDir, "marketplace.toml")
	require.NoError(t, os.WriteFile(indexPath, []byte(fmt.Sprintf(
		"name = \"local\"\n\n[[plugins]]\nname = \"starter\"\nversion = \"1.0.0\"\ndescription = \"Client starter\"\nsource = \"starter\"\nhash = %q\n",
		hash,
	)), 0o644))

	addedMkt, err := settings.AddPluginMarketplace(ctx, indexPath)
	require.NoError(t, err)
	assert.Equal(t, "local", addedMkt.Name)
	mkts, err := settings.ListPluginMarketplaces(ctx)
	require.NoError(t, err)
	require.Len(t, mkts, 1)

	// Preview & install plugin through Settings.
	preview, err := settings.InstallPlugin(ctx, "starter@local", false, "")
	require.NoError(t, err)
	assert.True(t, preview.NeedsConfirm)
	require.NotNil(t, preview.Review)

	inst, err := settings.InstallPlugin(ctx, "starter@local", true, preview.Review.Hash)
	require.NoError(t, err)
	assert.False(t, inst.NeedsConfirm)
	require.NotNil(t, inst.Plugin)
	assert.Equal(t, "starter", inst.Plugin.Name)

	listed, err := settings.ListInstalledPlugins(ctx)
	require.NoError(t, err)
	require.Len(t, listed.Plugins, 1)
	assert.Len(t, listed.Marketplaces, 1)

	// Enable/disable, preferences, update preview, review/trust/revoke via Settings.
	dis, err := settings.SetPluginEnabled(ctx, "starter", false)
	require.NoError(t, err)
	assert.False(t, dis.Enabled)
	en, err := settings.SetPluginEnabled(ctx, "starter", true)
	require.NoError(t, err)
	assert.True(t, en.Enabled)

	allowOn := true
	prefs, err := settings.SetPluginPreferences(ctx, "starter", nil, &allowOn)
	require.NoError(t, err)
	assert.True(t, prefs.ReviewWrites)
	assert.True(t, prefs.AllowAgentTools)

	upd, err := settings.UpdatePlugins(ctx, nil, true)
	require.NoError(t, err)
	assert.Equal(t, []string{"starter"}, upd.UpToDate)

	// Bump marketplace plugin version to test UpdatePlugins preview (Available) and apply (Updated).
	require.NoError(t, os.WriteFile(filepath.Join(plugDir, "plugin.toml"), []byte("name = \"starter\"\nversion = \"1.0.1\"\ndescription = \"Client starter\"\n"), 0o644))
	newHash, err := plugins.Hash(plugDir)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(indexPath, []byte(fmt.Sprintf(
		"name = \"local\"\n\n[[plugins]]\nname = \"starter\"\nversion = \"1.0.1\"\ndescription = \"Client starter\"\nsource = \"starter\"\nhash = %q\n",
		newHash,
	)), 0o644))
	updAvail, err := settings.UpdatePlugins(ctx, []string{"starter"}, true)
	require.NoError(t, err)
	assert.Len(t, updAvail.Available, 1)
	updApplied, err := settings.UpdatePlugins(ctx, []string{"starter"}, false)
	require.NoError(t, err)
	assert.Len(t, updApplied.Updated, 1)

	rev, err := settings.GetPluginReview(ctx, "starter", "")
	require.NoError(t, err)
	assert.False(t, rev.Trusted)

	trusted, err := settings.TrustPlugin(ctx, "starter", rev.Hash, "")
	require.NoError(t, err)
	assert.True(t, trusted.Trusted)
	require.NoError(t, settings.RevokePluginTrust(ctx, "starter", ""))

	// Attach Remote workspace (api.ExtensionBackend) and run the full /plugin flow.
	wsDir := t.TempDir()
	remote, err := AttachHTTP(ctx, http.DefaultClient, srv.URL, wsDir, nil)
	require.NoError(t, err)

	wsPlugins := remote.Plugins()
	require.Len(t, wsPlugins, 1)
	assert.Equal(t, "starter", wsPlugins[0].Name)
	assert.False(t, wsPlugins[0].Trusted)

	// Untrusted RunPluginCommand returns NeedsTrust + Review + api.ErrPluginNotTrusted.
	untrustedRes, err := remote.RunPluginCommand(ctx, api.RunPluginCommandInput{Plugin: "starter", Command: "init"})
	require.ErrorIs(t, err, api.ErrPluginNotTrusted)
	require.NotNil(t, untrustedRes)
	assert.True(t, untrustedRes.NeedsTrust)
	require.NotNil(t, untrustedRes.Review)

	// Trust via Remote (api.ExtensionBackend), run staged write, apply, and revoke.
	remoteRev, err := remote.PluginReview("starter")
	require.NoError(t, err)
	require.NoError(t, remote.TrustPlugin("starter", remoteRev.Hash))

	pingRes, err := remote.RunPluginCommand(ctx, api.RunPluginCommandInput{Plugin: "starter", Command: "ping"})
	require.NoError(t, err)
	assert.Contains(t, pingRes.Stdout, "pong")

	stagedRes, err := remote.RunPluginCommand(ctx, api.RunPluginCommandInput{Plugin: "starter", Command: "init"})
	require.NoError(t, err)
	assert.True(t, stagedRes.Staged)
	assert.NotEmpty(t, stagedRes.ApplyToken)
	assert.Equal(t, "Check cli-skill", stagedRes.NextPrompt)

	applied, err := remote.ApplyPluginChanges(ctx, stagedRes.ApplyToken, true)
	require.NoError(t, err)
	assert.True(t, applied.Applied)
	assert.Contains(t, applied.Changed, ".agents/skills/cli-skill/SKILL.md")
	assert.Contains(t, applied.ReloadSummary, "skill")

	_, err = remote.ApplyPluginChanges(ctx, stagedRes.ApplyToken, true)
	assert.ErrorIs(t, err, api.ErrPluginApplyExpired)

	require.NoError(t, remote.RevokePluginTrust("starter"))
	require.NoError(t, settings.RemovePlugin(ctx, "starter"))
	require.NoError(t, settings.RemovePluginMarketplace(ctx, "local"))
}

// TestPluginErrorSentinelsRoundTrip verifies fromAPI maps every plugin ErrorInfo
// reason back to its pkg/api sentinel (Implements: SRV-09, PLG-50, PLG-52, PLG-53).
func TestPluginErrorSentinelsRoundTrip(t *testing.T) {
	cases := []struct {
		reason   string
		sentinel error
	}{
		{"PLUGIN_NOT_FOUND", api.ErrPluginNotFound},
		{"PLUGIN_NOT_TRUSTED", api.ErrPluginNotTrusted},
		{"PLUGIN_HASH_MISMATCH", api.ErrPluginHashMismatch},
		{"PLUGIN_NO_CLI", api.ErrPluginNoCLI},
		{"PLUGIN_COMMAND_NOT_FOUND", api.ErrPluginCommandNotFound},
		{"PLUGIN_ORG_DISABLED", api.ErrPluginOrgDisabled},
		{"PLUGIN_SANDBOX_UNAVAILABLE", api.ErrPluginSandboxUnavailable},
		{"PLUGIN_GO_UNAVAILABLE", api.ErrPluginGoUnavailable},
		{"PLUGIN_APPLY_EXPIRED", api.ErrPluginApplyExpired},
	}
	for _, tc := range cases {
		t.Run(tc.reason, func(t *testing.T) {
			ce := connect.NewError(connect.CodeFailedPrecondition, tc.sentinel)
			d, err := connect.NewErrorDetail(&pb.ErrorInfo{Reason: tc.reason, Message: tc.sentinel.Error()})
			require.NoError(t, err)
			ce.AddDetail(d)
			assert.ErrorIs(t, fromAPI(ce), tc.sentinel)
		})
	}
}

func TestPluginsSettingsErrors(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()

	settings := AttachSettingsHTTP(http.DefaultClient, url)
	ctx := context.Background()

	cases := []struct {
		name string
		call func() error
	}{
		{"ListInstalledPlugins", func() error { _, err := settings.ListInstalledPlugins(ctx); return err }},
		{"InstallPlugin", func() error { _, err := settings.InstallPlugin(ctx, "x", false, ""); return err }},
		{"UpdatePlugins", func() error { _, err := settings.UpdatePlugins(ctx, nil, true); return err }},
		{"SetPluginEnabled", func() error { _, err := settings.SetPluginEnabled(ctx, "x", true); return err }},
		{"RemovePlugin", func() error { return settings.RemovePlugin(ctx, "x") }},
		{"SetPluginPreferences", func() error { _, err := settings.SetPluginPreferences(ctx, "x", nil, nil); return err }},
		{"GetPluginReview", func() error { _, err := settings.GetPluginReview(ctx, "x", ""); return err }},
		{"TrustPlugin", func() error { _, err := settings.TrustPlugin(ctx, "x", "h", ""); return err }},
		{"RevokePluginTrust", func() error { return settings.RevokePluginTrust(ctx, "x", "") }},
		{"ListPluginMarketplaces", func() error { _, err := settings.ListPluginMarketplaces(ctx); return err }},
		{"AddPluginMarketplace", func() error { _, err := settings.AddPluginMarketplace(ctx, "http://invalid"); return err }},
		{"RemovePluginMarketplace", func() error { return settings.RemovePluginMarketplace(ctx, "x") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Error(t, tc.call())
		})
	}

	assert.Equal(t, InstalledPlugin{}, installedPluginFromProto(nil))
	assert.Equal(t, PluginMarketplace{}, marketplaceFromProto(nil))
	assert.Nil(t, pluginCLIFromProto(nil))
	assert.Equal(t, api.PluginStatus{}, pluginStatusFromProto(nil))
	assert.Equal(t, &api.RunPluginCommandResult{}, runPluginCommandFromProto(nil))

	remote, warnings := gone(t)
	assert.Nil(t, remote.Plugins())
	assert.NotEmpty(t, *warnings)
	_, err := remote.PluginReview("x")
	require.Error(t, err)
	_, err = remote.RunPluginCommand(ctx, api.RunPluginCommandInput{Plugin: "x", Command: "y"})
	require.Error(t, err)
}
