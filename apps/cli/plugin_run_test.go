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

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/plugins"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Implements: CLI-07, PLG-52, PLG-53, PLG-54

type fakePluginBackend struct {
	api.ExtensionBackend
	plugins    []api.PluginStatus
	trustErr   error
	trusted    []string
	runFn      func(ctx context.Context, in api.RunPluginCommandInput) (*api.RunPluginCommandResult, error)
	applyFn    func(ctx context.Context, token string, confirm bool) (*api.ApplyPluginChangesResult, error)
	closed     bool
	trustCalls int
}

func (f *fakePluginBackend) Plugins() []api.PluginStatus { return f.plugins }
func (f *fakePluginBackend) TrustPlugin(name, hash string) error {
	f.trustCalls++
	f.trusted = append(f.trusted, name+"@"+hash)
	return f.trustErr
}
func (f *fakePluginBackend) RunPluginCommand(ctx context.Context, in api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
	return f.runFn(ctx, in)
}
func (f *fakePluginBackend) ApplyPluginChanges(ctx context.Context, token string, confirm bool) (*api.ApplyPluginChangesResult, error) {
	if f.applyFn != nil {
		return f.applyFn(ctx, token, confirm)
	}
	return &api.ApplyPluginChangesResult{Applied: confirm}, nil
}
func (f *fakePluginBackend) Close() error { f.closed = true; return nil }

func withFakePluginBackend(t *testing.T, fb *fakePluginBackend) {
	t.Helper()
	prev := openPluginBackend
	openPluginBackend = func(context.Context, *globalFlags, []string, func(string)) (pluginBackend, error) {
		return fb, nil
	}
	t.Cleanup(func() { openPluginBackend = prev })
}

func cliPluginDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "kit")
	for p, c := range map[string]string{
		"plugin.toml": "name = \"kit\"\nversion = \"1.0.0\"\ndescription = \"Bootstrap kit\"\n",
		"cli.toml": `protocol = "blitz-plugin-cli/v1"
runtime = "python"
entrypoint = "cli/main.py"
python = ">=3.11"
dependencies = ["pyyaml>=6.0"]

[[commands]]
name = "init"
summary = "Bootstrap workspace"
usage = "init [--stack go|py]"
writes_workspace = true
write_scope = [".agents/**"]
reload_workspace = true

[[commands]]
name = "status"
summary = "Check status"
`,
		"cli/main.py": "print('ok')\n",
	} {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, p), []byte(c), 0o644))
	}
	return dir
}

func TestPluginTrustConfigListAndShow(t *testing.T) {
	// Implements: CLI-07, PLG-52, PLG-53, PLG-54
	isolate(t)
	src := cliPluginDir(t)

	_, err := runCLI(t, "plugin", "install", "--yes", src)
	require.NoError(t, err)

	// List shows untrusted, default prefs, and declared CLI commands.
	out, err := runCLI(t, "plugin", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "kit\t1.0.0\tenabled\t"+src)
	assert.Contains(t, out, "trust=untrusted review_writes=on allow_agent_tools=off cli=init,status")

	// Show displays trust, preferences, and full CLI metadata.
	out, err = runCLI(t, "plugin", "show", "kit")
	require.NoError(t, err)
	for _, want := range []string{
		"Trust: untrusted",
		"Preferences: review_writes=on, allow_agent_tools=off",
		"Runtime: python",
		"Entrypoint: cli/main.py",
		"Dependencies: pyyaml>=6.0",
		"init [--stack go|py]",
		"writes_workspace",
	} {
		assert.Contains(t, out, want)
	}

	// Non-TTY trust without --yes fails closed.
	_, err = runCLIWithFile(t, "plugin", "trust", "kit")
	assert.Equal(t, exitUsage, exitCodeFor(err))

	// Interactive decline leaves plugin untrusted.
	out, err = runCLIWithInput(t, "n\n", "plugin", "trust", "kit")
	require.NoError(t, err)
	assert.Contains(t, out, "SHA-256: sha256:")
	assert.Contains(t, out, "Plugin kit was not trusted.")

	// Interactive accept records global trust.
	out, err = runCLIWithInput(t, "y\n", "plugin", "trust", "kit")
	require.NoError(t, err)
	assert.Contains(t, out, "Trusted plugin kit (sha256:")

	out, err = runCLI(t, "plugin", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "trust=trusted")

	// Revoke removes global trust.
	out, err = runCLI(t, "plugin", "trust", "kit", "--revoke")
	require.NoError(t, err)
	assert.Contains(t, out, "Revoked trust for plugin kit.")

	out, err = runCLI(t, "plugin", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "trust=untrusted")

	// Config shows current state and updates preferences.
	out, err = runCLI(t, "plugin", "config", "kit")
	require.NoError(t, err)
	assert.Contains(t, out, "kit: review_writes=on, allow_agent_tools=off, trust=untrusted")

	out, err = runCLI(t, "plugin", "config", "kit", "--review-writes=false", "--allow-agent-tools=true")
	require.NoError(t, err)
	assert.Contains(t, out, "kit: review_writes=off, allow_agent_tools=on, trust=untrusted")
	assert.Contains(t, out, "agents can only invoke kit once it is trusted")

	// Trust with --yes works non-interactively.
	out, err = runCLIWithFile(t, "plugin", "trust", "kit", "--yes")
	require.NoError(t, err)
	assert.Contains(t, out, "Trusted plugin kit (sha256:")

	// Mutating an installed file marks plugin changed and blocks trust.
	inst, err := plugins.Default().Get("kit")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(plugins.Default().PluginDir(inst), "cli", "main.py"), []byte("print('tampered')\n"), 0o644))

	out, err = runCLI(t, "plugin", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "trust=changed")

	_, err = runCLI(t, "plugin", "trust", "kit", "--yes")
	assert.ErrorIs(t, err, api.ErrPluginHashMismatch)

	// Reinstall cleanly, then inject a symlink: trust must reject it (PLG-45, PLG-52).
	_, err = runCLI(t, "plugin", "install", "--yes", src)
	require.NoError(t, err)
	inst, err = plugins.Default().Get("kit")
	require.NoError(t, err)
	require.NoError(t, os.Symlink(filepath.Join(plugins.Default().PluginDir(inst), "plugin.toml"), filepath.Join(plugins.Default().PluginDir(inst), "link.toml")))
	_, err = runCLI(t, "plugin", "trust", "kit", "--yes")
	assert.ErrorIs(t, err, api.ErrPluginHashMismatch)

	// Unknown plugins return exitUsage.
	for _, args := range [][]string{
		{"plugin", "trust", "ghost"},
		{"plugin", "config", "ghost"},
		{"plugin", "config", "ghost", "--review-writes=false"},
	} {
		_, err := runCLI(t, args...)
		assert.Equal(t, exitUsage, exitCodeFor(err), "%v", args)
	}
}

func TestPluginTrustOrgDisabled(t *testing.T) {
	// Implements: CLI-07, PLG-52
	isolate(t)
	_, err := config.SetEnterpriseURL("", "https://blitz.acme.com")
	require.NoError(t, err)
	dir := config.EnterpriseDir("", "https://blitz.acme.com")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "policy.json"), []byte(`{"policy":{"plugins":{"own":false}}}`), 0o600))

	_, err = runCLI(t, "plugin", "trust", "kit", "--yes")
	assert.ErrorIs(t, err, api.ErrPluginOrgDisabled)
}

func TestPluginRunHelpAndDirect(t *testing.T) {
	// Implements: CLI-07, PLG-54
	isolate(t)
	var gotInput api.RunPluginCommandInput
	fb := &fakePluginBackend{
		plugins: []api.PluginStatus{{
			Name:    "kit",
			Version: "1.0.0",
			Hash:    "sha256:abc",
			Trusted: true,
			CLI: &api.PluginCLI{
				Runtime:    "python",
				Entrypoint: "cli/main.py",
				Commands:   []api.PluginCLICommand{{Name: "init", Summary: "Bootstrap"}},
			},
		}},
		runFn: func(_ context.Context, in api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
			gotInput = in
			return &api.RunPluginCommandResult{
				Plugin:        in.Plugin,
				Command:       in.Command,
				ExitCode:      0,
				Stdout:        "bootstrapped\n",
				ReloadSummary: "2 skills loaded",
				NextPrompt:    "Inspect .agents/skills",
			}, nil
		},
	}
	withFakePluginBackend(t, fb)

	// Help with no subcommand or --help shows declared CLI commands.
	out, err := runCLI(t, "plugin", "run", "kit")
	require.NoError(t, err)
	assert.Contains(t, out, "Plugin review: kit 1.0.0")
	assert.Contains(t, out, "Bootstrap")

	out, err = runCLI(t, "plugin", "run", "kit", "--help")
	require.NoError(t, err)
	assert.Contains(t, out, "Runtime: python")

	_, err = runCLI(t, "plugin", "run", "ghost")
	assert.Equal(t, exitUsage, exitCodeFor(err))

	// Pass-through flags after <name> reach the plugin without "--".
	out, err = runCLI(t, "plugin", "run", "kit", "init", "--stack", "go")
	require.NoError(t, err)
	assert.True(t, fb.closed)
	assert.Equal(t, api.RunPluginCommandInput{Plugin: "kit", Command: "init", Args: []string{"--stack", "go"}}, gotInput)
	assert.Contains(t, out, "bootstrapped")
	assert.Contains(t, out, "Workspace reloaded: 2 skills loaded")
	assert.Contains(t, out, "Suggested next prompt: Inspect .agents/skills")
}

func TestPluginRunTrustAndDiffFlows(t *testing.T) {
	// Implements: CLI-07, PLG-52, PLG-53, PLG-54
	review := &api.PluginReview{
		Name:         "kit",
		Version:      "1.0.0",
		Source:       "https://example.com/kit.zip",
		Hash:         "sha256:feedface",
		ReviewWrites: true,
		CLI: &api.PluginCLI{
			Runtime:    "python",
			Entrypoint: "cli/main.py",
			Commands:   []api.PluginCLICommand{{Name: "init", WritesWorkspace: true}},
		},
	}

	t.Run("needs_trust fails closed in non-TTY even with --yes", func(t *testing.T) {
		isolate(t)
		fb := &fakePluginBackend{
			runFn: func(_ context.Context, _ api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
				return &api.RunPluginCommandResult{Plugin: "kit", Command: "init", NeedsTrust: true, Review: review}, api.ErrPluginNotTrusted
			},
		}
		withFakePluginBackend(t, fb)

		out, err := runCLIWithFile(t, "plugin", "run", "--yes", "kit", "init")
		assert.Equal(t, exitUsage, exitCodeFor(err))
		assert.ErrorIs(t, err, api.ErrPluginNotTrusted)
		assert.Equal(t, 0, fb.trustCalls)
		assert.Contains(t, out, "SHA-256: sha256:feedface")
	})

	t.Run("needs_trust interactive confirm then staged diff prompts even with --yes", func(t *testing.T) {
		isolate(t)
		calls := 0
		var applyConfirmed bool
		fb := &fakePluginBackend{
			runFn: func(_ context.Context, _ api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
				calls++
				if calls == 1 {
					return &api.RunPluginCommandResult{Plugin: "kit", Command: "init", NeedsTrust: true, Review: review}, api.ErrPluginNotTrusted
				}
				return &api.RunPluginCommandResult{
					Plugin:     "kit",
					Command:    "init",
					Staged:     true,
					ApplyToken: "tok-1",
					Changed:    []string{".agents/skills/a/SKILL.md"},
					Diff:       "--- a/x\n+++ b/x\n@@ -1 +1 @@\n+hi\n",
					Stdout:     "done\n",
				}, nil
			},
			applyFn: func(_ context.Context, token string, confirm bool) (*api.ApplyPluginChangesResult, error) {
				assert.Equal(t, "tok-1", token)
				applyConfirmed = confirm
				return &api.ApplyPluginChangesResult{
					Applied:       confirm,
					Changed:       []string{".agents/skills/a/SKILL.md"},
					ReloadSummary: "1 skill loaded",
				}, nil
			},
		}
		withFakePluginBackend(t, fb)

		// First "y" trusts; second "n" discards diff (proving --yes did NOT auto-apply
		// because the plugin was not already trusted before this run).
		out, err := runCLIWithInput(t, "y\nn\n", "plugin", "run", "--yes", "kit", "init")
		require.NoError(t, err)
		assert.Equal(t, 2, calls)
		assert.Equal(t, []string{"kit@sha256:feedface"}, fb.trusted)
		assert.False(t, applyConfirmed)
		assert.Contains(t, out, "Trusted plugin kit.")
		assert.Contains(t, out, "Apply these workspace changes? [y/N]")
		assert.Contains(t, out, "Discarded staged workspace changes.")
	})

	t.Run("already trusted plugin auto-applies staged diff with --yes in non-TTY", func(t *testing.T) {
		isolate(t)
		var applyConfirmed bool
		fb := &fakePluginBackend{
			runFn: func(_ context.Context, _ api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
				return &api.RunPluginCommandResult{
					Plugin:     "kit",
					Command:    "init",
					Staged:     true,
					ApplyToken: "tok-2",
					Changed:    []string{"a.txt"},
					Deleted:    []string{"b.txt"},
					Diff:       "+hello\n",
					Message:    "Completed",
				}, nil
			},
			applyFn: func(_ context.Context, token string, confirm bool) (*api.ApplyPluginChangesResult, error) {
				assert.Equal(t, "tok-2", token)
				applyConfirmed = confirm
				return &api.ApplyPluginChangesResult{
					Applied:       confirm,
					Changed:       []string{"a.txt"},
					Deleted:       []string{"b.txt"},
					ReloadSummary: "reloaded",
				}, nil
			},
		}
		withFakePluginBackend(t, fb)

		out, err := runCLIWithFile(t, "plugin", "run", "--yes", "kit", "init")
		require.NoError(t, err)
		assert.True(t, applyConfirmed)
		assert.Contains(t, out, "Applied workspace changes (1 changed, 1 deleted).")
		assert.Contains(t, out, "Completed")
		assert.Contains(t, out, "Workspace reloaded: reloaded")
	})

	t.Run("staged diff without --yes fails closed in non-TTY and discards token", func(t *testing.T) {
		isolate(t)
		discarded := false
		fb := &fakePluginBackend{
			runFn: func(_ context.Context, _ api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
				return &api.RunPluginCommandResult{
					Plugin:     "kit",
					Command:    "init",
					Staged:     true,
					ApplyToken: "tok-3",
					Diff:       "+hello\n",
				}, nil
			},
			applyFn: func(_ context.Context, _ string, confirm bool) (*api.ApplyPluginChangesResult, error) {
				discarded = !confirm
				return &api.ApplyPluginChangesResult{Applied: false}, nil
			},
		}
		withFakePluginBackend(t, fb)

		_, err := runCLIWithFile(t, "plugin", "run", "kit", "init")
		assert.Equal(t, exitUsage, exitCodeFor(err))
		assert.True(t, discarded)
	})

	t.Run("non-zero exit code and timeout propagation", func(t *testing.T) {
		tests := []struct {
			name     string
			res      *api.RunPluginCommandResult
			err      error
			wantCode int
		}{
			{
				name:     "exit code 7",
				res:      &api.RunPluginCommandResult{Plugin: "kit", Command: "check", ExitCode: 7, Stderr: "bad config"},
				wantCode: 7,
			},
			{
				name:     "timed out",
				res:      &api.RunPluginCommandResult{Plugin: "kit", Command: "check", TimedOut: true},
				wantCode: exitFailure,
			},
			{
				name:     "no cli",
				err:      api.ErrPluginNoCLI,
				wantCode: exitUsage,
			},
			{
				name:     "unknown subcommand",
				err:      api.ErrPluginCommandNotFound,
				wantCode: exitUsage,
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				isolate(t)
				fb := &fakePluginBackend{
					runFn: func(_ context.Context, _ api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
						return tc.res, tc.err
					},
				}
				withFakePluginBackend(t, fb)

				_, err := runCLI(t, "plugin", "run", "kit", "check")
				assert.Equal(t, tc.wantCode, exitCodeFor(err))
			})
		}
	})

	t.Run("trust decline, trust error, apply error, and partial stdout on error", func(t *testing.T) {
		isolate(t)
		fb := &fakePluginBackend{
			runFn: func(_ context.Context, _ api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
				return &api.RunPluginCommandResult{Plugin: "kit", Command: "init", NeedsTrust: true, Review: review}, api.ErrPluginNotTrusted
			},
		}
		withFakePluginBackend(t, fb)

		out, err := runCLIWithInput(t, "n\n", "plugin", "run", "kit", "init")
		assert.Equal(t, exitFailure, exitCodeFor(err))
		assert.Contains(t, out, "Plugin kit was not trusted.")

		fb.trustErr = api.ErrPluginHashMismatch
		_, err = runCLIWithInput(t, "y\n", "plugin", "run", "kit", "init")
		assert.ErrorIs(t, err, api.ErrPluginHashMismatch)

		fb.trustErr = nil
		fb.runFn = func(_ context.Context, _ api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
			return &api.RunPluginCommandResult{Plugin: "kit", Command: "init", Stdout: "partial", Stderr: "errline"}, api.ErrPluginSandboxUnavailable
		}
		out, err = runCLI(t, "plugin", "run", "kit", "init")
		assert.ErrorIs(t, err, api.ErrPluginSandboxUnavailable)
		assert.Contains(t, out, "partial")
		assert.Contains(t, out, "errline")

		fb.runFn = func(_ context.Context, _ api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
			return &api.RunPluginCommandResult{Plugin: "kit", Command: "init", Staged: true, ApplyToken: "tok-err", Diff: "+x\n"}, nil
		}
		fb.applyFn = func(_ context.Context, _ string, _ bool) (*api.ApplyPluginChangesResult, error) {
			return nil, api.ErrPluginApplyExpired
		}
		_, err = runCLIWithInput(t, "y\n", "plugin", "run", "kit", "init")
		assert.ErrorIs(t, err, api.ErrPluginApplyExpired)
	})

	t.Run("default backend opener reports invalid --dir and loads --plugin-dir", func(t *testing.T) {
		isolate(t)
		_, err := runCLI(t, "-d", filepath.Join(t.TempDir(), "does-not-exist"), "plugin", "run", "kit")
		assert.Equal(t, exitUsage, exitCodeFor(err))

		ws := t.TempDir()
		pdir := cliPluginDir(t)
		out, err := runCLI(t, "-d", ws, "plugin", "run", "--plugin-dir", pdir, "kit", "--help")
		require.NoError(t, err, out)
		assert.Contains(t, out, "Plugin review: kit 1.0.0")
		assert.Contains(t, out, "init [--stack go|py]")
	})
}
