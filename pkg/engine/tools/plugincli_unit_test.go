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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/plugins"
	"github.com/retail-cortex/blitz/pkg/redact"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stubScriptBox is a deterministic ScriptBox for unit testing PluginCLI without
// requiring OS-level sandboxes or SystemPython.
type stubScriptBox struct {
	name string
	run  func(ctx context.Context, req ScriptRequest) (ScriptResult, error)
}

func (s *stubScriptBox) Name() string {
	if s.name != "" {
		return s.name
	}
	return "stub"
}

func (s *stubScriptBox) Run(ctx context.Context, req ScriptRequest) (ScriptResult, error) {
	return s.run(ctx, req)
}

func writeFakeGoScript(t *testing.T, logPath string, fail bool) string {
	t.Helper()
	scriptPath := filepath.Join(evalTempDir(t), "fake-go")
	var body string
	if fail {
		body = "#!/bin/sh\necho 'build failed: SUPER_SECRET_TOKEN_XYZ' >&2\nexit 1\n"
	} else {
		body = fmt.Sprintf(`#!/bin/sh
echo "$@" >> %q
env >> %q
out=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "-o" ]; then
    out="$arg"
    break
  fi
  prev="$arg"
done
if [ -n "$out" ]; then
  printf '#!/bin/sh\necho ok\n' > "$out"
fi
`, logPath, logPath+".env")
	}
	require.NoError(t, os.WriteFile(scriptPath, []byte(body), 0o755))
	return scriptPath
}

func TestPluginCLIGoResolutionAndBuild(t *testing.T) {
	ws, _ := newTestWorkspace(t)

	t.Run("findPrebuiltGoBinary cases", func(t *testing.T) {
		dir := evalTempDir(t)
		binRel := fmt.Sprintf("bin/%s-%s/mytool", runtime.GOOS, runtime.GOARCH)
		binFull := filepath.Join(dir, filepath.FromSlash(binRel))
		require.NoError(t, os.MkdirAll(filepath.Dir(binFull), 0o755))
		require.NoError(t, os.WriteFile(binFull, []byte("bin"), 0o755))

		// Empty binary
		p, ok, err := findPrebuiltGoBinary(dir, &plugins.CLISpec{})
		require.NoError(t, err)
		assert.False(t, ok)
		assert.Empty(t, p)

		// Found regular file
		p, ok, err = findPrebuiltGoBinary(dir, &plugins.CLISpec{Binary: "bin/{os}-{arch}/mytool"})
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, binFull, p)

		// Not found
		p, ok, err = findPrebuiltGoBinary(dir, &plugins.CLISpec{Binary: "bin/{os}-{arch}/missing"})
		require.NoError(t, err)
		assert.False(t, ok)
		assert.Empty(t, p)

		// Directory instead of regular file
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "bin/isdir"), 0o755))
		_, ok, err = findPrebuiltGoBinary(dir, &plugins.CLISpec{Binary: "bin/isdir"})
		require.ErrorContains(t, err, "must be a regular file")
		assert.False(t, ok)
	})

	t.Run("no binary and no source", func(t *testing.T) {
		runner := NewPluginCLI(PluginCLIConfig{Workspace: ws, BinCacheDir: evalTempDir(t)})
		plug := &plugins.Plugin{Name: "empty", CLI: &plugins.CLISpec{Runtime: plugins.RuntimeGo}}
		_, _, err := runner.resolveGoBinary(context.Background(), evalTempDir(t), plug, "", false)
		require.ErrorContains(t, err, "no Go source declared")
	})

	t.Run("ErrPluginGoUnavailable when go missing", func(t *testing.T) {
		origLook := goBuildLookPath
		t.Cleanup(func() { goBuildLookPath = origLook })
		goBuildLookPath = func(string) (string, error) { return "", exec.ErrNotFound }

		runner := NewPluginCLI(PluginCLIConfig{Workspace: ws, BinCacheDir: evalTempDir(t)})
		plug, hash := makePluginDir(t, map[string]string{
			"plugin.toml": "name = \"nogo\"\nversion = \"0.1.0\"\n",
			"cli.toml":    "protocol = \"blitz-plugin-cli/v1\"\nruntime = \"go\"\nsource = \".\"\n\n[[commands]]\nname = \"hi\"\n",
			"main.go":     "package main\nfunc main() {}\n",
		})
		_, _, err := runner.resolveGoBinary(context.Background(), plug.Dir, plug, hash, false)
		require.ErrorIs(t, err, ErrPluginGoUnavailable)
	})

	t.Run("cached source build with vendor, network off/on, and cache hit", func(t *testing.T) {
		logPath := filepath.Join(evalTempDir(t), "go.log")
		fakeGo := writeFakeGoScript(t, logPath, false)
		origLook := goBuildLookPath
		t.Cleanup(func() { goBuildLookPath = origLook })
		goBuildLookPath = func(string) (string, error) { return fakeGo, nil }

		cacheDir := evalTempDir(t)
		runner := NewPluginCLI(PluginCLIConfig{
			Workspace:   ws,
			BinCacheDir: cacheDir,
			Redactor:    redact.New("SUPER_SECRET_TOKEN_XYZ"),
		})

		plug, hash := makePluginDir(t, map[string]string{
			"plugin.toml":        "name = \"gokit\"\nversion = \"0.1.0\"\n",
			"go.mod":             "module example.com/gokit\n\ngo 1.22\n",
			"vendor/modules.txt": "# explicit\n",
			"cmd/gokit/main.go":  "package main\nfunc main() {}\n",
			"cli.toml":           "protocol = \"blitz-plugin-cli/v1\"\nruntime = \"go\"\nsource = \"cmd/gokit\"\n\n[[commands]]\nname = \"ping\"\n",
		})

		binPath, mountDir, err := runner.resolveGoBinary(context.Background(), plug.Dir, plug, hash, false)
		require.NoError(t, err)
		assert.FileExists(t, binPath)
		assert.NotEmpty(t, mountDir)

		argsBytes, err := os.ReadFile(logPath)
		require.NoError(t, err)
		assert.Contains(t, string(argsBytes), "-mod=vendor")
		assert.Contains(t, string(argsBytes), "./cmd/gokit")

		envBytes, err := os.ReadFile(logPath + ".env")
		require.NoError(t, err)
		assert.Contains(t, string(envBytes), "CGO_ENABLED=0")
		assert.Contains(t, string(envBytes), "GOWORK=off")
		assert.Contains(t, string(envBytes), "GOENV=off")
		assert.Contains(t, string(envBytes), "GOPROXY=off")

		// Second call hits cache without invoking go again.
		require.NoError(t, os.Remove(logPath))
		binPath2, _, err := runner.resolveGoBinary(context.Background(), plug.Dir, plug, hash, false)
		require.NoError(t, err)
		assert.Equal(t, binPath, binPath2)
		_, statErr := os.Stat(logPath)
		assert.True(t, os.IsNotExist(statErr), "cache hit must not invoke go build")

		// Symlinked plugin dir fails verifyPluginIntegrity inside resolveGoBinary.
		require.NoError(t, os.Symlink(filepath.Join(plug.Dir, "main.go"), filepath.Join(plug.Dir, "link.go")))
		_, _, err = runner.resolveGoBinary(context.Background(), plug.Dir, plug, "", false)
		require.ErrorContains(t, err, "symbolic link")
	})

	t.Run("go build failure scrubs secrets", func(t *testing.T) {
		fakeGo := writeFakeGoScript(t, "", true)
		origLook := goBuildLookPath
		t.Cleanup(func() { goBuildLookPath = origLook })
		goBuildLookPath = func(string) (string, error) { return fakeGo, nil }

		runner := NewPluginCLI(PluginCLIConfig{
			Workspace:   ws,
			BinCacheDir: evalTempDir(t),
			Redactor:    redact.New("SUPER_SECRET_TOKEN_XYZ"),
		})
		plug, hash := makePluginDir(t, map[string]string{
			"plugin.toml": "name = \"badgo\"\nversion = \"0.1.0\"\n",
			"cli.toml":    "protocol = \"blitz-plugin-cli/v1\"\nruntime = \"go\"\nsource = \".\"\n\n[[commands]]\nname = \"ping\"\n",
			"main.go":     "package main\nfunc main() {}\n",
		})
		_, _, err := runner.resolveGoBinary(context.Background(), plug.Dir, plug, hash, true)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "[REDACTED]")
		assert.NotContains(t, err.Error(), "SUPER_SECRET_TOKEN_XYZ")
	})

	t.Run("goBuildTarget subdir go.mod", func(t *testing.T) {
		dir := evalTempDir(t)
		sub := filepath.Join(dir, "cmd/sub")
		require.NoError(t, os.MkdirAll(sub, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(sub, "go.mod"), []byte("module sub\n"), 0o644))
		bDir, target := goBuildTarget(dir, "cmd/sub")
		assert.Equal(t, sub, bDir)
		assert.Equal(t, ".", target)
	})
}

func TestPluginCLIUnitExecutionAndEnvelopes(t *testing.T) {
	ws, _ := newTestWorkspace(t)

	plug, hash := makePluginDir(t, map[string]string{
		"plugin.toml": "name = \"unitkit\"\nversion = \"1.0.0\"\n",
		"cli.toml": `protocol = "blitz-plugin-cli/v1"
runtime = "go"
binary = "bin/unitkit"

[[commands]]
name = "ok"
summary = "OK"

[[commands]]
name = "reload"
summary = "Reload"
reload_workspace = true
`,
		"bin/unitkit": "binary",
	})

	t.Run("validation and runtime errors", func(t *testing.T) {
		runner := NewPluginCLI(PluginCLIConfig{
			Workspace: ws,
			Box: &stubScriptBox{run: func(context.Context, ScriptRequest) (ScriptResult, error) {
				return ScriptResult{}, errors.New("box boom")
			}},
		})

		_, err := runner.Run(context.Background(), PluginCLIRequest{})
		require.ErrorContains(t, err, "does not declare a micro-CLI")

		_, err = runner.Run(context.Background(), PluginCLIRequest{Plugin: plug, Hash: hash, Command: "missing"})
		require.ErrorContains(t, err, "has no CLI command")

		badPlug := &plugins.Plugin{Name: "bad", Dir: filepath.Join(evalTempDir(t), "nonexistent"), CLI: plug.CLI}
		_, err = runner.Run(context.Background(), PluginCLIRequest{Plugin: badPlug, Command: "ok"})
		require.ErrorContains(t, err, "plugin directory")

		unsupportedPlug, uHash := makePluginDir(t, map[string]string{
			"plugin.toml": "name = \"u\"\nversion = \"1.0.0\"\n",
			"cli.toml":    "protocol = \"blitz-plugin-cli/v1\"\nruntime = \"python\"\nentrypoint = \"main.py\"\n\n[[commands]]\nname = \"ok\"\n",
			"main.py":     "print(1)\n",
		})
		unsupportedPlug.CLI.Runtime = "ruby"
		_, err = runner.Run(context.Background(), PluginCLIRequest{Plugin: unsupportedPlug, Hash: uHash, Command: "ok"})
		require.ErrorContains(t, err, "unsupported plugin CLI runtime")

		_, err = runner.Run(context.Background(), PluginCLIRequest{Plugin: plug, Hash: hash, Command: "ok"})
		require.ErrorContains(t, err, "box boom")
	})

	t.Run("stdout envelope, result.json envelope, redaction, timeout", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			cmd         string
			writeResult bool
			stdout      string
			stderr      string
			exitCode    int
			timedOut    bool
			wantMsg     string
			wantReload  bool
			wantNilEnv  bool
		}{
			{
				name:       "stdout envelope with secrets",
				cmd:        "ok",
				stdout:     `{"protocol":"blitz-plugin-cli/v1","status":"ok","message":"hi SUPER_SECRET_TOKEN_XYZ","reload":true,"artifacts":["a/SUPER_SECRET_TOKEN_XYZ"],"next_prompt":"next SUPER_SECRET_TOKEN_XYZ"}` + "\n",
				stderr:     "err SUPER_SECRET_TOKEN_XYZ",
				wantMsg:    "hi [REDACTED]",
				wantReload: true,
			},
			{
				name:        "result.json overrides stdout",
				cmd:         "ok",
				writeResult: true,
				stdout:      "plain stdout\n",
				wantMsg:     "from file",
				wantReload:  true,
			},
			{
				name:       "plain stdout no envelope",
				cmd:        "reload",
				stdout:     "just text",
				wantReload: true,
				wantNilEnv: true,
			},
			{
				name:       "timeout preserves timedOut",
				cmd:        "ok",
				timedOut:   true,
				exitCode:   124,
				wantNilEnv: true,
			},
			{
				name:       "invalid json envelope",
				cmd:        "ok",
				stdout:     "{not-json}\n",
				wantNilEnv: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				// Use a prebuilt binary path matching current OS/arch.
				prePlug, preHash := makePluginDir(t, map[string]string{
					"plugin.toml": "name = \"unitkit\"\nversion = \"1.0.0\"\n",
					"cli.toml":    unitkitCLIToml(),
					"bin/unitkit": "binary",
				})
				runner := NewPluginCLI(PluginCLIConfig{
					Workspace: ws,
					Redactor:  redact.New("SUPER_SECRET_TOKEN_XYZ"),
					Box: &stubScriptBox{
						name: "stubbox",
						run: func(_ context.Context, req ScriptRequest) (ScriptResult, error) {
							if tc.writeResult {
								for _, kv := range req.Env {
									if strings.HasPrefix(kv, "BLITZ_OUTPUT_DIR=") {
										outDir := strings.TrimPrefix(kv, "BLITZ_OUTPUT_DIR=")
										_ = os.WriteFile(filepath.Join(outDir, "result.json"), []byte(`{"protocol":"blitz-plugin-cli/v1","status":"ok","message":"from file","reload":true}`), 0o644)
									}
								}
							}
							_, _ = req.Stdout.Write([]byte(tc.stdout))
							_, _ = req.Stderr.Write([]byte(tc.stderr))
							return ScriptResult{ExitCode: tc.exitCode, TimedOut: tc.timedOut}, nil
						},
					},
				})
				res, err := runner.Run(context.Background(), PluginCLIRequest{
					Plugin:  prePlug,
					Hash:    preHash,
					Command: tc.cmd,
				})
				require.NoError(t, err)
				assert.Equal(t, tc.exitCode, res.ExitCode)
				assert.Equal(t, tc.timedOut, res.TimedOut)
				assert.Equal(t, tc.wantReload, res.NeedsReload)
				assert.NotContains(t, res.Stdout, "SUPER_SECRET_TOKEN_XYZ")
				assert.NotContains(t, res.Stderr, "SUPER_SECRET_TOKEN_XYZ")
				if tc.wantNilEnv {
					assert.Nil(t, res.Envelope)
				} else {
					require.NotNil(t, res.Envelope)
					assert.Equal(t, tc.wantMsg, res.Envelope.Message)
				}
			})
		}
	})
}

func TestPluginCLIWritesAndStagedUnit(t *testing.T) {
	wsDir := evalTempDir(t)
	require.NoError(t, os.MkdirAll(filepath.Join(wsDir, ".agents"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wsDir, ".agents/keep.txt"), []byte("keep\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(wsDir, ".env"), []byte("SECRET=1\n"), 0o644))
	ws, err := OpenWorkspace(WorkspaceOptions{
		Dir:          wsDir,
		BlockedPaths: config.DefaultBlockedPaths,
		HiddenPaths:  config.DefaultHiddenPaths,
	})
	require.NoError(t, err)
	t.Cleanup(func() { ws.Close() })

	plug, hash := makePluginDir(t, map[string]string{
		"plugin.toml": "name = \"wkit\"\nversion = \"1.0.0\"\n",
		"cli.toml": `protocol = "blitz-plugin-cli/v1"
runtime = "go"
binary = "bin/wkit"

[[commands]]
name = "write"
writes_workspace = true
write_scope = [".agents/**"]
reload_workspace = true

[[commands]]
name = "noop"
writes_workspace = true
write_scope = [".agents/**"]

[[commands]]
name = "escape"
writes_workspace = true
write_scope = [".agents/**"]
`,
		"bin/wkit": "binary",
	})

	t.Run("nil staged changes", func(t *testing.T) {
		var s *StagedPluginChanges
		assert.Empty(t, s.Dir())
		s.Discard()
		_, _, err := s.Apply(context.Background())
		assert.ErrorIs(t, err, ErrPluginApplyExpired)
	})

	t.Run("staged Discard and Apply with delete", func(t *testing.T) {
		runner := NewPluginCLI(PluginCLIConfig{
			Workspace: ws,
			Box: &stubScriptBox{run: func(_ context.Context, req ScriptRequest) (ScriptResult, error) {
				_ = os.WriteFile(filepath.Join(req.Dir, ".agents/new.txt"), []byte("new\n"), 0o644)
				_ = os.Remove(filepath.Join(req.Dir, ".agents/keep.txt"))
				return ScriptResult{ExitCode: 0}, nil
			}},
		})

		res, err := runner.Run(context.Background(), PluginCLIRequest{
			Plugin:       plug,
			Hash:         hash,
			Command:      "write",
			ReviewWrites: true,
		})
		require.NoError(t, err)
		require.NotNil(t, res.Staged)
		stagedDir := res.Staged.Dir()
		assert.DirExists(t, stagedDir)

		res.Staged.Discard()
		_, statErr := os.Stat(stagedDir)
		assert.True(t, os.IsNotExist(statErr))
		// Second Discard is a no-op; Apply returns ErrPluginApplyExpired.
		res.Staged.Discard()
		_, _, err = res.Staged.Apply(context.Background())
		assert.ErrorIs(t, err, ErrPluginApplyExpired)

		// Now run again and Apply.
		res2, err := runner.Run(context.Background(), PluginCLIRequest{
			Plugin:       plug,
			Hash:         hash,
			Command:      "write",
			ReviewWrites: true,
		})
		require.NoError(t, err)
		require.NotNil(t, res2.Staged)
		changed, deleted, err := res2.Staged.Apply(context.Background())
		require.NoError(t, err)
		assert.Equal(t, []string{".agents/new.txt"}, changed)
		assert.Equal(t, []string{".agents/keep.txt"}, deleted)
		assert.Equal(t, "new\n", read(t, wsDir, ".agents/new.txt"))
		assert.Equal(t, "<none>", read(t, wsDir, ".agents/keep.txt"))

		// Direct apply (ReviewWrites: false, FromAgent: false).
		res3, err := runner.Run(context.Background(), PluginCLIRequest{
			Plugin:       plug,
			Hash:         hash,
			Command:      "write",
			ReviewWrites: false,
		})
		require.NoError(t, err)
		assert.Nil(t, res3.Staged)
	})

	t.Run("no changes returns nil staged", func(t *testing.T) {
		runner := NewPluginCLI(PluginCLIConfig{
			Workspace: ws,
			Box: &stubScriptBox{run: func(_ context.Context, _ ScriptRequest) (ScriptResult, error) {
				return ScriptResult{ExitCode: 0}, nil
			}},
		})
		res, err := runner.Run(context.Background(), PluginCLIRequest{
			Plugin:       plug,
			Hash:         hash,
			Command:      "noop",
			ReviewWrites: true,
		})
		require.NoError(t, err)
		assert.Nil(t, res.Staged)
	})

	t.Run("agent review_writes approval, denial, and missing hooks", func(t *testing.T) {
		makeRunner := func(hooks *Hooks) *PluginCLI {
			return NewPluginCLI(PluginCLIConfig{
				Workspace: ws,
				Hooks:     hooks,
				Box: &stubScriptBox{run: func(_ context.Context, req ScriptRequest) (ScriptResult, error) {
					_ = os.WriteFile(filepath.Join(req.Dir, ".agents/agent.txt"), []byte("agent\n"), 0o644)
					return ScriptResult{ExitCode: 0}, nil
				}},
			})
		}

		// Missing hooks
		_, err := makeRunner(nil).Run(context.Background(), PluginCLIRequest{
			Plugin: plug, Hash: hash, Command: "write", ReviewWrites: true, FromAgent: true,
		})
		require.ErrorContains(t, err, "approval hooks unavailable")

		// Denied
		denyHooks, _ := decisionHooks(api.DecisionDeny)
		_, err = makeRunner(denyHooks).Run(context.Background(), PluginCLIRequest{
			Plugin: plug, Hash: hash, Command: "write", ReviewWrites: true, FromAgent: true,
		})
		require.Error(t, err)
		assert.Equal(t, "<none>", read(t, wsDir, ".agents/agent.txt"))

		// Approved
		allowHooks, reqs := decisionHooks(api.DecisionOnce)
		res, err := makeRunner(allowHooks).Run(context.Background(), PluginCLIRequest{
			Plugin: plug, Hash: hash, Command: "write", ReviewWrites: true, FromAgent: true,
		})
		require.NoError(t, err)
		assert.Equal(t, []string{".agents/agent.txt"}, res.Changed)
		assert.Equal(t, "agent\n", read(t, wsDir, ".agents/agent.txt"))
		require.Len(t, *reqs, 1)
		assert.True(t, (*reqs)[0].MustAsk)
	})

	t.Run("write_scope violation clears Changed/Deleted", func(t *testing.T) {
		runner := NewPluginCLI(PluginCLIConfig{
			Workspace: ws,
			Box: &stubScriptBox{run: func(_ context.Context, req ScriptRequest) (ScriptResult, error) {
				_ = os.WriteFile(filepath.Join(req.Dir, "outside.txt"), []byte("nope\n"), 0o644)
				return ScriptResult{ExitCode: 0}, nil
			}},
		})
		_, err := runner.Run(context.Background(), PluginCLIRequest{
			Plugin: plug, Hash: hash, Command: "escape", ReviewWrites: false,
		})
		require.ErrorIs(t, err, ErrPluginWriteScope)
	})
}

func TestRunPluginCommandToolUnit(t *testing.T) {
	ws, _ := newTestWorkspace(t)
	plug, hash := makePluginDir(t, map[string]string{
		"plugin.toml": "name = \"tkit\"\nversion = \"1.0.0\"\n",
		"cli.toml": `protocol = "blitz-plugin-cli/v1"
runtime = "go"
binary = "bin/tkit"

[[commands]]
name = "ok"
reload_workspace = true
`,
		"bin/tkit": "binary",
	})

	t.Run("nil runner or provider", func(t *testing.T) {
		tl := toolOf(t)(NewRunPluginCommandTool(nil, nil))
		out := runTool(t, tl, map[string]any{"plugin": "tkit", "command": "ok"})
		assert.Contains(t, errOf(out), "not available")
	})

	t.Run("provider resolve error and reload error", func(t *testing.T) {
		runner := NewPluginCLI(PluginCLIConfig{
			Workspace: ws,
			Box: &stubScriptBox{run: func(_ context.Context, req ScriptRequest) (ScriptResult, error) {
				out, _ := json.Marshal(PluginCLIEnvelope{Protocol: plugins.CLIProtocol, Status: "ok", Reload: true})
				_, _ = req.Stdout.Write(out)
				return ScriptResult{ExitCode: 0}, nil
			}},
		})
		prov := &errReloadProvider{
			eligible: []AgentPlugin{{Plugin: plug, Hash: hash}},
		}
		tl := toolOf(t)(NewRunPluginCommandTool(runner, prov))

		// Unknown plugin
		out := runTool(t, tl, map[string]any{"plugin": "unknown", "command": "ok"})
		assert.Contains(t, errOf(out), "not allowed")

		// Reload error
		out2 := runTool(t, tl, map[string]any{"plugin": "tkit", "command": "ok"})
		assert.Contains(t, errOf(out2), "reloading workspace")
	})

	t.Run("Registry WithPluginCLI and pluginTool nil", func(t *testing.T) {
		var nilPT *pluginTool
		r, p := nilPT.get()
		assert.Nil(t, r)
		assert.Nil(t, p)

		runner := NewPluginCLI(PluginCLIConfig{Workspace: ws})
		prov := &fakePluginProvider{eligible: []AgentPlugin{{Plugin: plug, Hash: hash}}}
		cfg := testRegistryConfig(t)
		reg, err := NewRegistryWithOptions(cfg, nil, nil, WithPluginCLI(runner, prov))
		require.NoError(t, err)
		defer reg.Close()
		assert.Equal(t, runner, reg.PluginCLI())
		assert.True(t, reg.hasEligiblePluginCommands())
	})
}

type errReloadProvider struct {
	eligible []AgentPlugin
}

func (e *errReloadProvider) EligiblePlugins() []AgentPlugin { return e.eligible }
func (e *errReloadProvider) ResolveForAgent(name string) (AgentPlugin, error) {
	for _, ap := range e.eligible {
		if ap.Plugin.Name == name {
			return ap, nil
		}
	}
	return AgentPlugin{}, errors.New("not allowed")
}
func (e *errReloadProvider) OnPluginApplied(context.Context, bool) (string, error) {
	return "", errors.New("reload boom")
}

func unitkitCLIToml() string {
	return `protocol = "blitz-plugin-cli/v1"
runtime = "go"
binary = "bin/unitkit"

[[commands]]
name = "ok"
summary = "OK"

[[commands]]
name = "reload"
summary = "Reload"
reload_workspace = true
`
}

func TestPluginCLICoverageGaps(t *testing.T) {
	ws, _ := newTestWorkspace(t)
	ctx := context.Background()

	t.Run("Box error in prepareRun", func(t *testing.T) {
		plugDir := evalTempDir(t)
		require.NoError(t, os.WriteFile(filepath.Join(plugDir, "plugin.toml"), []byte("name = \"b\"\nversion = \"1\"\n"), 0o644))
		hash, err := plugins.Hash(plugDir)
		require.NoError(t, err)
		runner := NewPluginCLI(PluginCLIConfig{
			Workspace: ws,
			BoxCfg:    ScriptBoxConfig{Mode: "invalid-sandbox-mode"},
		})
		plug := &plugins.Plugin{
			Name: "b",
			Dir:  plugDir,
			CLI: &plugins.CLISpec{
				Protocol: plugins.CLIProtocol,
				Runtime:  plugins.RuntimeGo,
				Binary:   "bin/b",
				Commands: []plugins.CLICommand{{Name: "ok"}},
			},
		}
		_, err = runner.Run(ctx, PluginCLIRequest{Plugin: plug, Hash: hash, Command: "ok"})
		require.Error(t, err)
	})

	t.Run("copyWorkspaceScoped error in prepareRunDirs", func(t *testing.T) {
		ws2, ws2Dir := newTestWorkspace(t)
		require.NoError(t, os.RemoveAll(ws2Dir))
		plugDir := evalTempDir(t)
		binPath := filepath.Join(plugDir, "bin", "b")
		require.NoError(t, os.MkdirAll(filepath.Dir(binPath), 0o755))
		require.NoError(t, os.WriteFile(binPath, []byte("#!/bin/sh\necho ok\n"), 0o755))
		hash, err := plugins.Hash(plugDir)
		require.NoError(t, err)
		runner := NewPluginCLI(PluginCLIConfig{
			Workspace: ws2,
			Box:       &stubScriptBox{run: func(context.Context, ScriptRequest) (ScriptResult, error) { return ScriptResult{}, nil }},
		})
		plug := &plugins.Plugin{
			Name: "b",
			Dir:  plugDir,
			CLI: &plugins.CLISpec{
				Protocol: plugins.CLIProtocol,
				Runtime:  plugins.RuntimeGo,
				Binary:   "bin/b",
				Commands: []plugins.CLICommand{{Name: "ok", WritesWorkspace: true}},
			},
		}
		_, err = runner.Run(ctx, PluginCLIRequest{Plugin: plug, Hash: hash, Command: "ok"})
		require.Error(t, err)
	})

	t.Run("prepareRuntime Go error and cached binDir", func(t *testing.T) {
		plugDir := evalTempDir(t)
		require.NoError(t, os.WriteFile(filepath.Join(plugDir, "main.go"), []byte("package main\n"), 0o644))
		hash, err := plugins.Hash(plugDir)
		require.NoError(t, err)

		origLook := goBuildLookPath
		t.Cleanup(func() { goBuildLookPath = origLook })
		goBuildLookPath = func(string) (string, error) { return "", exec.ErrNotFound }

		runner := NewPluginCLI(PluginCLIConfig{
			Workspace: ws,
			Box:       &stubScriptBox{run: func(context.Context, ScriptRequest) (ScriptResult, error) { return ScriptResult{}, nil }},
		})
		plugSrc := &plugins.Plugin{
			Name: "g",
			Dir:  plugDir,
			CLI: &plugins.CLISpec{
				Protocol: plugins.CLIProtocol,
				Runtime:  plugins.RuntimeGo,
				Source:   ".",
				Commands: []plugins.CLICommand{{Name: "ok"}},
			},
		}
		_, err = runner.Run(ctx, PluginCLIRequest{Plugin: plugSrc, Hash: hash, Command: "ok"})
		require.ErrorIs(t, err, ErrPluginGoUnavailable)

		// Source with fake-go -> binDir != pluginRoot
		logPath := filepath.Join(evalTempDir(t), "go.log")
		fakeGo := writeFakeGoScript(t, logPath, false)
		goBuildLookPath = func(string) (string, error) { return fakeGo, nil }
		binCache := evalTempDir(t)
		var capturedRO []string
		runner2 := NewPluginCLI(PluginCLIConfig{
			Workspace:   ws,
			BinCacheDir: binCache,
			Box: &stubScriptBox{run: func(_ context.Context, req ScriptRequest) (ScriptResult, error) {
				capturedRO = req.ReadOnly
				return ScriptResult{ExitCode: 0}, nil
			}},
		})
		_, err = runner2.Run(ctx, PluginCLIRequest{Plugin: plugSrc, Hash: hash, Command: "ok"})
		require.NoError(t, err)
		assert.GreaterOrEqual(t, len(capturedRO), 2)
	})

	t.Run("prepareRuntime Python errors and resolvePython", func(t *testing.T) {
		plugDir := evalTempDir(t)
		require.NoError(t, os.WriteFile(filepath.Join(plugDir, "cli.py"), []byte("print('ok')\n"), 0o644))
		hash, err := plugins.Hash(plugDir)
		require.NoError(t, err)
		plugPy := &plugins.Plugin{
			Name: "py",
			Dir:  plugDir,
			CLI: &plugins.CLISpec{
				Protocol:     plugins.CLIProtocol,
				Runtime:      plugins.RuntimePython,
				Entrypoint:   "cli.py",
				Dependencies: []string{"six"},
				Commands:     []plugins.CLICommand{{Name: "ok"}},
			},
		}

		// 1. No python on PATH -> resolvePython fails in prepareRuntime
		t.Setenv("PATH", t.TempDir())
		runnerNoPy := NewPluginCLI(PluginCLIConfig{
			Workspace: ws,
			Envs:      NewPyEnvs(evalTempDir(t), config.PackagePolicy{}),
			Box:       &stubScriptBox{run: func(context.Context, ScriptRequest) (ScriptResult, error) { return ScriptResult{}, nil }},
		})
		_, err = runnerNoPy.Run(ctx, PluginCLIRequest{Plugin: plugPy, Hash: hash, Command: "ok"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "python3")

		// 2. Fake python3 on PATH, Ensure fails in prepareRuntime
		fakeBin := evalTempDir(t)
		fakePy := filepath.Join(fakeBin, "python3")
		require.NoError(t, os.WriteFile(fakePy, []byte("#!/bin/sh\necho 'Python 3.10.0'\n"), 0o755))
		t.Setenv("PATH", fakeBin)
		oldFindUV := findUV
		findUV = func() (string, error) { return "", errors.New("no uv") }
		t.Cleanup(func() { findUV = oldFindUV })

		runnerEnsureErr := NewPluginCLI(PluginCLIConfig{
			Workspace: ws,
			Envs:      NewPyEnvs(evalTempDir(t), config.PackagePolicy{}),
			Box: &stubScriptBox{run: func(context.Context, ScriptRequest) (ScriptResult, error) {
				return ScriptResult{}, errors.New("venv failed")
			}},
		})
		_, err = runnerEnsureErr.Run(ctx, PluginCLIRequest{Plugin: plugPy, Hash: hash, Command: "ok"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "preparing python environment")

		// 2b. prepareRuntime Python success path
		runnerPyOK := NewPluginCLI(PluginCLIConfig{
			Workspace: ws,
			Envs:      NewPyEnvs(evalTempDir(t), config.PackagePolicy{}),
			Box:       &stubScriptBox{run: func(context.Context, ScriptRequest) (ScriptResult, error) { return ScriptResult{ExitCode: 0}, nil }},
		})
		resPy, err := runnerPyOK.Run(ctx, PluginCLIRequest{Plugin: plugPy, Hash: hash, Command: "ok"})
		require.NoError(t, err)
		assert.Equal(t, 0, resPy.ExitCode)

		// 2c. pythonVersion error when python3 exits non-zero
		badBin := evalTempDir(t)
		require.NoError(t, os.WriteFile(filepath.Join(badBin, "python3"), []byte("#!/bin/sh\nexit 1\n"), 0o755))
		t.Setenv("PATH", badBin)
		_, err = runnerPyOK.resolvePython(ctx, runnerPyOK.box, ">=3.0")
		require.Error(t, err)
		t.Setenv("PATH", fakeBin)

		// 3. resolvePython branches: satisfied, missing uv, uvFind hit, uvInstall fail, uvInstall+find, uvInstall+notfound
		box, err := runnerEnsureErr.Box()
		require.NoError(t, err)

		got, err := runnerEnsureErr.resolvePython(ctx, box, ">=3.0")
		require.NoError(t, err)
		assert.Equal(t, fakePy, got)

		_, err = runnerEnsureErr.resolvePython(ctx, box, ">=3.12")
		require.ErrorContains(t, err, "install uv")

		uvState := evalTempDir(t)
		fakeUV := filepath.Join(fakeBin, "uv")
		uvDir := filepath.Join(uvState, "pydir")
		uvCache := filepath.Join(uvState, "cache")
		uvScript := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "python" ] && [ "$2" = "dir" ]; then
  echo %q
  exit 0
fi
if [ "$1" = "cache" ] && [ "$2" = "dir" ]; then
  echo %q
  exit 0
fi
if [ "$1" = "python" ] && [ "$2" = "find" ]; then
  if [ -f %q ]; then
    echo %q
    exit 0
  fi
  exit 1
fi
exit 1
`, uvDir, uvCache, filepath.Join(uvState, "found"), fakePy)
		require.NoError(t, os.WriteFile(fakeUV, []byte(uvScript), 0o755))
		findUV = func() (string, error) { return fakeUV, nil }

		// uvInstall fails because box returns error
		_, err = runnerEnsureErr.resolvePython(ctx, box, ">=3.12")
		require.ErrorContains(t, err, "venv failed")

		// uvInstall succeeds, but uvFind still returns empty
		okRunner := NewPluginCLI(PluginCLIConfig{
			Workspace: ws,
			Box:       &stubScriptBox{run: func(context.Context, ScriptRequest) (ScriptResult, error) { return ScriptResult{ExitCode: 0}, nil }},
		})
		okBox, _ := okRunner.Box()
		_, err = okRunner.resolvePython(ctx, okBox, ">=3.12")
		require.ErrorContains(t, err, "could not locate it")

		// uvInstall succeeds and writes marker so second uvFind succeeds
		installRunner := NewPluginCLI(PluginCLIConfig{
			Workspace: ws,
			Box: &stubScriptBox{run: func(context.Context, ScriptRequest) (ScriptResult, error) {
				_ = os.WriteFile(filepath.Join(uvState, "found"), []byte("1"), 0o644)
				return ScriptResult{ExitCode: 0}, nil
			}},
		})
		installBox, _ := installRunner.Box()
		got, err = installRunner.resolvePython(ctx, installBox, ">=3.12")
		require.NoError(t, err)
		assert.NotEmpty(t, got)

		// First uvFind hits immediately
		got, err = okRunner.resolvePython(ctx, okBox, ">=3.12")
		require.NoError(t, err)
		assert.NotEmpty(t, got)
	})

	t.Run("parsePluginEnvelope truncated", func(t *testing.T) {
		env := parsePluginEnvelope(t.TempDir(), `{"protocol":"blitz-plugin-cli/v1"}`, true)
		assert.Nil(t, env)
	})

	t.Run("StagedPluginChanges Apply canceled and TOCTOU", func(t *testing.T) {
		wsDir := ws.Dir()
		require.NoError(t, os.WriteFile(filepath.Join(wsDir, "a.txt"), []byte("v1\n"), 0o644))
		cp, err := copyWorkspaceScoped(ws, nil)
		require.NoError(t, err)
		defer cp.remove()
		require.NoError(t, os.WriteFile(filepath.Join(cp.dir, "a.txt"), []byte("v2\n"), 0o644))
		changes, err := cp.changes()
		require.NoError(t, err)

		// Canceled context while lock is held during Apply
		unlock, err := ws.lockPaths(ctx, "a.txt")
		require.NoError(t, err)
		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()
		staged := &StagedPluginChanges{
			PluginName: "p", Command: "c", Changed: []string{"a.txt"},
			ws: ws, cp: cp, changes: changes,
		}
		_, _, err = staged.Apply(canceledCtx)
		unlock()
		require.ErrorIs(t, err, context.Canceled)

		// TOCTOU failure during Apply
		cp2, err := copyWorkspaceScoped(ws, nil)
		require.NoError(t, err)
		defer cp2.remove()
		require.NoError(t, os.WriteFile(filepath.Join(cp2.dir, "a.txt"), []byte("v2\n"), 0o644))
		changes2, err := cp2.changes()
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(wsDir, "a.txt"), []byte("concurrent\n"), 0o644))
		staged2 := &StagedPluginChanges{
			PluginName: "p", Command: "c", Changed: []string{"a.txt"},
			ws: ws, cp: cp2, changes: changes2,
		}
		_, _, err = staged2.Apply(ctx)
		require.Error(t, err)
	})

	t.Run("finishWorkspaceWrites direct apply and canceled lock", func(t *testing.T) {
		ws2, ws2Dir := newTestWorkspace(t)
		cps := newTestCheckpoints(ws2, 0)
		require.NoError(t, os.WriteFile(filepath.Join(ws2Dir, "w.txt"), []byte("v1\n"), 0o644))
		cp, err := copyWorkspaceScoped(ws2, nil)
		require.NoError(t, err)
		defer cp.remove()
		require.NoError(t, os.WriteFile(filepath.Join(cp.dir, "w.txt"), []byte("v2\n"), 0o644))

		runner := NewPluginCLI(PluginCLIConfig{Workspace: ws2})
		req := PluginCLIRequest{
			Plugin:  &plugins.Plugin{Name: "p"},
			Command: "c",
		}
		out := &PluginCLIResult{}
		staged, err := runner.finishWorkspaceWrites(ctx, cp, nil, req, out)
		require.NoError(t, err)
		assert.Nil(t, staged)
		b, err := os.ReadFile(filepath.Join(ws2Dir, "w.txt"))
		require.NoError(t, err)
		assert.Equal(t, "v2\n", string(b))
		assert.NotNil(t, cps)

		// Canceled lock in applyPluginWrites
		unlock, err := ws2.lockPaths(ctx, "w.txt")
		require.NoError(t, err)
		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()
		err = runner.applyPluginWrites(canceledCtx, cp, nil, []wsChange{{path: "w.txt", after: []byte("v3\n")}}, []string{"w.txt"}, req, &PluginCLIResult{})
		unlock()
		require.ErrorIs(t, err, context.Canceled)
	})
}

func TestNilInputsAndGuards(t *testing.T) {
	ctx := context.Background()

	t.Run("nil PluginCLI receiver", func(t *testing.T) {
		var nilRunner *PluginCLI

		_, err := nilRunner.Run(ctx, PluginCLIRequest{})
		require.ErrorContains(t, err, "plugin CLI runner is nil")

		_, err = nilRunner.Box()
		require.ErrorContains(t, err, "plugin CLI runner is nil")

		_, _, err = nilRunner.resolveGoBinary(ctx, t.TempDir(), nil, "", false)
		require.ErrorContains(t, err, "plugin CLI runner is nil")

		assert.Equal(t, "plain text", nilRunner.scrub("plain text"))
		nilRunner.scrubEnvelope(nil)
		env := &PluginCLIEnvelope{Status: "ok", Message: "keep", NextPrompt: "next", Artifacts: []string{"a"}}
		nilRunner.scrubEnvelope(env)
		assert.Equal(t, "keep", env.Message)

		p, found, err := findPrebuiltGoBinary(t.TempDir(), nil)
		require.NoError(t, err)
		assert.False(t, found)
		assert.Empty(t, p)
	})

	t.Run("PluginCLI with nil workspace fails cleanly for read-only and write commands", func(t *testing.T) {
		plug, hash := makePluginDir(t, map[string]string{
			"plugin.toml": "name = \"nilws\"\nversion = \"1.0.0\"\n",
			"cli.toml": `protocol = "blitz-plugin-cli/v1"
runtime = "go"
binary = "bin/nilws"

[[commands]]
name = "ro"
writes_workspace = false

[[commands]]
name = "rw"
writes_workspace = true
write_scope = [".agents/**"]
`,
			"bin/nilws": "binary",
		})
		runner := NewPluginCLI(PluginCLIConfig{
			Workspace: nil,
			Box: &stubScriptBox{run: func(context.Context, ScriptRequest) (ScriptResult, error) {
				t.Fatal("box must not be invoked when workspace is nil")
				return ScriptResult{}, nil
			}},
		})

		for _, cmd := range []string{"ro", "rw"} {
			t.Run("writes_workspace_"+cmd, func(t *testing.T) {
				_, err := runner.Run(ctx, PluginCLIRequest{
					Plugin:  plug,
					Hash:    hash,
					Command: cmd,
				})
				require.ErrorContains(t, err, "plugin workspace is nil")
			})
		}
	})

	t.Run("StagedPluginChanges nil and incomplete fields", func(t *testing.T) {
		var nilStaged *StagedPluginChanges
		assert.Empty(t, nilStaged.Dir())
		assert.False(t, nilStaged.claim())
		nilStaged.Discard()
		_, _, err := nilStaged.Apply(ctx)
		assert.ErrorIs(t, err, ErrPluginApplyExpired)

		noWS := &StagedPluginChanges{ws: nil, cp: &wsCopy{dir: t.TempDir()}}
		_, _, err = noWS.Apply(ctx)
		assert.ErrorIs(t, err, ErrPluginApplyExpired)

		ws, _ := newTestWorkspace(t)
		noCP := &StagedPluginChanges{ws: ws, cp: nil}
		assert.Empty(t, noCP.Dir())
		_, _, err = noCP.Apply(ctx)
		assert.ErrorIs(t, err, ErrPluginApplyExpired)
		noCP.Discard()
	})

	t.Run("nil pluginTool receiver", func(t *testing.T) {
		var pt *pluginTool
		runner, provider := pt.get()
		assert.Nil(t, runner)
		assert.Nil(t, provider)
	})
}
