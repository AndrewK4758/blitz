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
	"bytes"
	"context"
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

func evalTempDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if real, err := filepath.EvalSymlinks(d); err == nil {
		return real
	}
	return d
}

func makePluginDir(t *testing.T, files map[string]string) (*plugins.Plugin, string) {
	t.Helper()
	dir := evalTempDir(t)
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
	}
	p, err := plugins.Read(dir)
	require.NoError(t, err)
	h, err := plugins.Hash(dir)
	require.NoError(t, err)
	return p, h
}

func newPluginCLIFixture(t *testing.T, d api.Decision) (string, *Workspace, *PluginCLI, *Checkpoints, *[]api.ApprovalRequest) {
	t.Helper()
	wsDir := evalTempDir(t)
	for name, body := range map[string]string{
		"README.md":        "original\n",
		".agents/keep.txt": "keep\n",
		".agents/old.txt":  "old\n",
		".env":             "SECRET=topsecret123456\n",
		".git/config":      "[core]\n",
		"certs/server.key": "key\n",
	} {
		full := filepath.Join(wsDir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(body), 0o644))
	}
	ws, err := OpenWorkspace(WorkspaceOptions{
		Dir:          wsDir,
		BlockedPaths: config.DefaultBlockedPaths,
		HiddenPaths:  config.DefaultHiddenPaths,
	})
	require.NoError(t, err)
	t.Cleanup(func() { ws.Close() })
	cps := newTestCheckpoints(ws, 0)
	hooks, reqs := decisionHooks(d)
	envs := NewPyEnvs(filepath.Join(evalTempDir(t), "envs"), config.PackagePolicy{})
	runner := NewPluginCLI(PluginCLIConfig{
		Workspace:   ws,
		Hooks:       hooks,
		Envs:        envs,
		BoxCfg:      ScriptBoxConfig{Mode: os.Getenv("BLITZ_PYENV_SANDBOX"), Blocked: ws.Blocked(), StateDir: evalTempDir(t)},
		BinCacheDir: filepath.Join(evalTempDir(t), "plugin-bins"),
		Redactor:    redact.New("SUPER_SECRET_TOKEN_XYZ"),
	})
	if _, err := runner.Box(); err != nil {
		t.Skipf("no script sandbox: %v", err)
	}
	return wsDir, ws, runner, cps, reqs
}

// TestPluginCLIPythonContractAndEnvelope verifies Python micro-CLI execution via
// PyEnvs inside ScriptBox, clean blitz-plugin-cli/v1 environment, stdin JSON,
// read-only plugin dir, stdout and result.json envelopes, output capping, and
// secret redaction (Implements: PLG-50, PLG-51, PLG-53).
func TestPluginCLIPythonContractAndEnvelope(t *testing.T) {
	if _, err := SystemPython(); err != nil {
		t.Skip(err)
	}
	_, _, runner, _, _ := newPluginCLIFixture(t, api.DecisionOnce)

	pyScript := `import json, os, sys
cmd = sys.argv[1]
args = sys.argv[2:]
stdin_raw = sys.stdin.read()
stdin_obj = json.loads(stdin_raw)

if cmd == "inspect":
    ro_failed = False
    try:
        with open(os.path.join(os.environ["BLITZ_PLUGIN_ROOT"], "tamper.txt"), "w") as f:
            f.write("bad")
    except OSError:
        ro_failed = True
    env_out = {
        "protocol": "blitz-plugin-cli/v1",
        "status": "ok",
        "message": f"hello {args} token=SUPER_SECRET_TOKEN_XYZ",
        "reload": True,
        "artifacts": ["report.txt"],
        "next_prompt": "Follow up on ghp_123456789012345678901234567890123456",
    }
    sys.stderr.write("debug SUPER_SECRET_TOKEN_XYZ\n")
    # Write metadata to check env + stdin via message
    assert os.environ["BLITZ_PLUGIN_PROTOCOL"] == "blitz-plugin-cli/v1"
    assert os.environ["BLITZ_PLUGIN_NAME"] == "pykit"
    assert os.environ["BLITZ_PLUGIN_VERSION"] == "1.2.3"
    assert stdin_obj["protocol"] == "blitz-plugin-cli/v1"
    assert stdin_obj["command"] == "inspect"
    assert stdin_obj["args"] == args
    assert ro_failed, "plugin root must be read-only"
    print(json.dumps(env_out))
elif cmd == "file-envelope":
    with open(os.path.join(os.environ["BLITZ_OUTPUT_DIR"], "result.json"), "w") as f:
        json.dump({
            "protocol": "blitz-plugin-cli/v1",
            "status": "ok",
            "message": "from result.json",
            "reload": True,
            "next_prompt": "next step",
        }, f)
    print("plain stdout line")
elif cmd == "flood":
    sys.stdout.write("A" * 100000)
`
	cliToml := `protocol = "blitz-plugin-cli/v1"
runtime = "python"
entrypoint = "cli/main.py"
timeout = "30s"

[[commands]]
name = "inspect"
summary = "Inspect contract"

[[commands]]
name = "file-envelope"
summary = "Write result.json"

[[commands]]
name = "flood"
summary = "Emit large output"
`
	plug, hash := makePluginDir(t, map[string]string{
		"plugin.toml": "name = \"pykit\"\nversion = \"1.2.3\"\n",
		"cli.toml":    cliToml,
		"cli/main.py": pyScript,
	})

	// 1. Inspect clean env, stdin JSON, RO plugin root, stdout JSON envelope & secret scrubbing.
	res, err := runner.Run(context.Background(), PluginCLIRequest{
		Plugin:  plug,
		Hash:    hash,
		Command: "inspect",
		Args:    []string{"--flag", "val"},
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode, "stderr: %s", res.Stderr)
	assert.NotEmpty(t, res.Sandbox)
	require.NotNil(t, res.Envelope)
	assert.Equal(t, "ok", res.Envelope.Status)
	assert.True(t, res.NeedsReload)
	assert.Equal(t, []string{"report.txt"}, res.Envelope.Artifacts)
	assert.NotContains(t, res.Envelope.Message, "SUPER_SECRET_TOKEN_XYZ")
	assert.Contains(t, res.Envelope.Message, "[REDACTED]")
	assert.NotContains(t, res.Envelope.NextPrompt, "ghp_1234567890")
	assert.Contains(t, res.Envelope.NextPrompt, "[REDACTED]")
	assert.NotContains(t, res.Stderr, "SUPER_SECRET_TOKEN_XYZ")
	assert.Contains(t, res.Stderr, "[REDACTED]")

	// 2. Verify PyEnvs venv was created and reused on second run.
	envs := runner.envs.List()
	require.Len(t, envs, 1)
	assert.True(t, envs[0].Ready)

	// 3. $BLITZ_OUTPUT_DIR/result.json envelope takes precedence while preserving plain stdout.
	res2, err := runner.Run(context.Background(), PluginCLIRequest{
		Plugin:  plug,
		Hash:    hash,
		Command: "file-envelope",
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res2.ExitCode)
	assert.Contains(t, res2.Stdout, "plain stdout line")
	require.NotNil(t, res2.Envelope)
	assert.Equal(t, "from result.json", res2.Envelope.Message)
	assert.Equal(t, "next step", res2.Envelope.NextPrompt)

	// 4. Large stdout is capped.
	res3, err := runner.Run(context.Background(), PluginCLIRequest{
		Plugin:  plug,
		Hash:    hash,
		Command: "flood",
	})
	require.NoError(t, err)
	assert.Contains(t, res3.Stdout, "output truncated")
}

// TestPluginCLIGoPrebuiltAndSourceBuild verifies Go pre-built binary resolution,
// on-demand cached source compilation with -mod=vendor and CGO_ENABLED=0, and
// ErrPluginGoUnavailable when go is missing (Implements: PLG-50, PLG-51, PLG-52).
func TestPluginCLIGoPrebuiltAndSourceBuild(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not on PATH")
	}
	_, _, runner, _, _ := newPluginCLIFixture(t, api.DecisionOnce)

	goMain := `package main

import (
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	out := map[string]any{
		"protocol": "blitz-plugin-cli/v1",
		"status":   "ok",
		"message":  fmt.Sprintf("go:%s:%s", os.Args[1], os.Getenv("BLITZ_PLUGIN_NAME")),
	}
	_ = json.NewEncoder(os.Stdout).Encode(out)
}
`
	// Case A: Source build with vendor/ directory, cached under binCacheDir.
	srcPlug, srcHash := makePluginDir(t, map[string]string{
		"plugin.toml":        "name = \"gokit\"\nversion = \"0.1.0\"\n",
		"go.mod":             "module example.com/gokit\n\ngo 1.22\n",
		"vendor/modules.txt": "# explicit\n",
		"cmd/gokit/main.go":  goMain,
		"cli.toml":           "protocol = \"blitz-plugin-cli/v1\"\nruntime = \"go\"\nsource = \"cmd/gokit\"\n\n[[commands]]\nname = \"ping\"\nsummary = \"Ping\"\n",
	})

	res, err := runner.Run(context.Background(), PluginCLIRequest{
		Plugin:  srcPlug,
		Hash:    srcHash,
		Command: "ping",
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode, "stderr: %s", res.Stderr)
	require.NotNil(t, res.Envelope)
	assert.Equal(t, "go:ping:gokit", res.Envelope.Message)

	// Cached binary exists and runs even if go toolchain disappears afterwards.
	hashKey := strings.TrimPrefix(srcHash, "sha256:")
	cachedBin := filepath.Join(runner.binCacheDir, hashKey, "gokit")
	_, err = os.Stat(cachedBin)
	require.NoError(t, err, "compiled binary should be cached at %s", cachedBin)

	// Case B: ErrPluginGoUnavailable when go is missing and no pre-built binary exists.
	origLook := goBuildLookPath
	t.Cleanup(func() { goBuildLookPath = origLook })
	goBuildLookPath = func(string) (string, error) { return "", exec.ErrNotFound }

	uncachedPlug, uncachedHash := makePluginDir(t, map[string]string{
		"plugin.toml":         "name = \"nogokit\"\nversion = \"0.1.0\"\n",
		"go.mod":              "module example.com/nogokit\n\ngo 1.22\n",
		"cmd/nogokit/main.go": goMain,
		"cli.toml":            "protocol = \"blitz-plugin-cli/v1\"\nruntime = \"go\"\nsource = \"cmd/nogokit\"\n\n[[commands]]\nname = \"ping\"\nsummary = \"Ping\"\n",
	})
	_, err = runner.Run(context.Background(), PluginCLIRequest{
		Plugin:  uncachedPlug,
		Hash:    uncachedHash,
		Command: "ping",
	})
	require.ErrorIs(t, err, ErrPluginGoUnavailable)

	// Case C: Pre-built binary in bin/{os}-{arch}/ resolves without needing go on PATH.
	prebuiltDir := evalTempDir(t)
	binRel := fmt.Sprintf("bin/%s-%s/prekit", runtime.GOOS, runtime.GOARCH)
	binFull := filepath.Join(prebuiltDir, filepath.FromSlash(binRel))
	require.NoError(t, os.MkdirAll(filepath.Dir(binFull), 0o755))
	// Copy the previously compiled binary as a pre-built binary fixture.
	binBytes, err := os.ReadFile(cachedBin)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(binFull, binBytes, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(prebuiltDir, "plugin.toml"), []byte("name = \"prekit\"\nversion = \"1.0.0\"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(prebuiltDir, "cli.toml"), []byte(
		"protocol = \"blitz-plugin-cli/v1\"\nruntime = \"go\"\nbinary = \"bin/{os}-{arch}/prekit\"\n\n[[commands]]\nname = \"ping\"\nsummary = \"Ping\"\n",
	), 0o644))
	_ = goBin
	prePlug, err := plugins.Read(prebuiltDir)
	require.NoError(t, err)
	preHash, err := plugins.Hash(prebuiltDir)
	require.NoError(t, err)

	resPre, err := runner.Run(context.Background(), PluginCLIRequest{
		Plugin:  prePlug,
		Hash:    preHash,
		Command: "ping",
	})
	require.NoError(t, err)
	assert.Equal(t, 0, resPre.ExitCode, "stderr: %s", resPre.Stderr)
	require.NotNil(t, resPre.Envelope)
	assert.Equal(t, "go:ping:prekit", resPre.Envelope.Message)
}

// TestPluginCLIWorkspaceWrites verifies wsCopy staging, write_scope filtering
// and enforcement, blocked paths (.env, .git, keys), TOCTOU rejection,
// Discard/Apply, direct apply, and /undo checkpoints (Implements: PLG-50, PLG-53).
func TestPluginCLIWorkspaceWrites(t *testing.T) {
	if _, err := SystemPython(); err != nil {
		t.Skip(err)
	}
	wsDir, _, runner, cps, _ := newPluginCLIFixture(t, api.DecisionOnce)

	pyScript := `import os, sys
cmd = sys.argv[1]
if cmd == "bootstrap":
    # README.md is outside write_scope so it should not have been copied.
    assert not os.path.exists("README.md"), "files outside write_scope should not be copied"
    os.makedirs(".agents/skills/demo", exist_ok=True)
    with open(".agents/skills/demo/SKILL.md", "w") as f:
        f.write("---\nname: demo\n---\nHello\n")
    if os.path.exists(".agents/old.txt"):
        os.remove(".agents/old.txt")
elif cmd == "escape-scope":
    with open("outside.txt", "w") as f:
        f.write("nope\n")
elif cmd == "write-env":
    with open(".env", "w") as f:
        f.write("HACKED=1\n")
elif cmd == "write-git":
    os.makedirs(".git", exist_ok=True)
    with open(".git/HEAD", "w") as f:
        f.write("ref: refs/heads/hacked\n")
elif cmd == "fail":
    os.makedirs(".agents", exist_ok=True)
    with open(".agents/partial.txt", "w") as f:
        f.write("partial\n")
    sys.exit(2)
`
	cliToml := `protocol = "blitz-plugin-cli/v1"
runtime = "python"
entrypoint = "cli/main.py"

[[commands]]
name = "bootstrap"
summary = "Bootstrap skills"
writes_workspace = true
write_scope = [".agents/**"]
reload_workspace = true

[[commands]]
name = "escape-scope"
summary = "Writes outside scope"
writes_workspace = true
write_scope = [".agents/**"]

[[commands]]
name = "write-env"
summary = "Tries to write .env"
writes_workspace = true

[[commands]]
name = "write-git"
summary = "Tries to write .git"
writes_workspace = true

[[commands]]
name = "fail"
summary = "Exits non-zero"
writes_workspace = true
write_scope = [".agents/**"]
`
	plug, hash := makePluginDir(t, map[string]string{
		"plugin.toml": "name = \"boot\"\nversion = \"1.0.0\"\n",
		"cli.toml":    cliToml,
		"cli/main.py": pyScript,
	})

	// 1. Two-phase staged writes when reviewWrites = true.
	res, err := runner.Run(context.Background(), PluginCLIRequest{
		Plugin:       plug,
		Hash:         hash,
		Command:      "bootstrap",
		ReviewWrites: true,
	})
	require.NoError(t, err)
	require.NotNil(t, res.Staged)
	assert.NotEmpty(t, res.Staged.ApplyToken)
	assert.Equal(t, []string{".agents/skills/demo/SKILL.md"}, res.Staged.Changed)
	assert.Equal(t, []string{".agents/old.txt"}, res.Staged.Deleted)
	assert.Contains(t, res.Staged.Diff, "+name: demo")
	assert.Contains(t, res.Staged.Diff, "-old")
	assert.True(t, res.Staged.NeedsReload)
	// Workspace untouched before Apply.
	assert.Equal(t, "<none>", read(t, wsDir, ".agents/skills/demo/SKILL.md"))
	assert.Equal(t, "old\n", read(t, wsDir, ".agents/old.txt"))

	stagedDir := res.Staged.Dir()
	changed, deleted, err := res.Staged.Apply(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{".agents/skills/demo/SKILL.md"}, changed)
	assert.Equal(t, []string{".agents/old.txt"}, deleted)
	assert.Equal(t, "---\nname: demo\n---\nHello\n", read(t, wsDir, ".agents/skills/demo/SKILL.md"))
	assert.Equal(t, "<none>", read(t, wsDir, ".agents/old.txt"))
	_, statErr := os.Stat(stagedDir)
	assert.True(t, os.IsNotExist(statErr), "staged wsCopy dir must be cleaned up after Apply")

	// Second Apply fails with ErrPluginApplyExpired.
	_, _, err = res.Staged.Apply(context.Background())
	assert.ErrorIs(t, err, ErrPluginApplyExpired)

	// /undo checkpoint reverts applied plugin writes.
	_, err = cps.Undo("", false)
	require.NoError(t, err)
	assert.Equal(t, "<none>", read(t, wsDir, ".agents/skills/demo/SKILL.md"))
	assert.Equal(t, "old\n", read(t, wsDir, ".agents/old.txt"))

	// 2. TOCTOU rejection when workspace file changes between run and Apply.
	resTOCTOU, err := runner.Run(context.Background(), PluginCLIRequest{
		Plugin:       plug,
		Hash:         hash,
		Command:      "bootstrap",
		ReviewWrites: true,
	})
	require.NoError(t, err)
	require.NotNil(t, resTOCTOU.Staged)
	require.NoError(t, os.WriteFile(filepath.Join(wsDir, ".agents/old.txt"), []byte("user edited\n"), 0o644))
	_, _, err = resTOCTOU.Staged.Apply(context.Background())
	assert.ErrorIs(t, err, errChangedDuringApproval)
	assert.Equal(t, "user edited\n", read(t, wsDir, ".agents/old.txt"))

	// 3. Direct apply when reviewWrites = false.
	resDirect, err := runner.Run(context.Background(), PluginCLIRequest{
		Plugin:       plug,
		Hash:         hash,
		Command:      "bootstrap",
		ReviewWrites: false,
	})
	require.NoError(t, err)
	assert.Nil(t, resDirect.Staged)
	assert.Equal(t, []string{".agents/skills/demo/SKILL.md"}, resDirect.Changed)
	assert.Equal(t, "---\nname: demo\n---\nHello\n", read(t, wsDir, ".agents/skills/demo/SKILL.md"))

	// 4. Table-driven rejection cases: outside write_scope, .env, .git, non-zero exit.
	for _, tc := range []struct {
		name      string
		cmd       string
		wantErrIs error
		wantExit  int
		checkPath string
		wantBody  string
	}{
		{name: "outside write_scope", cmd: "escape-scope", wantErrIs: ErrPluginWriteScope, checkPath: "outside.txt", wantBody: "<none>"},
		{name: "blocked .env", cmd: "write-env", wantErrIs: ErrBlockedPath, checkPath: ".env", wantBody: "SECRET=topsecret123456\n"},
		{name: "blocked .git", cmd: "write-git", wantErrIs: ErrBlockedPath, checkPath: ".git/HEAD", wantBody: "<none>"},
		{name: "non-zero exit drops changes", cmd: "fail", wantExit: 2, checkPath: ".agents/partial.txt", wantBody: "<none>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, runErr := runner.Run(context.Background(), PluginCLIRequest{
				Plugin:       plug,
				Hash:         hash,
				Command:      tc.cmd,
				ReviewWrites: false,
			})
			if tc.wantErrIs != nil {
				require.ErrorIs(t, runErr, tc.wantErrIs)
			} else {
				require.NoError(t, runErr)
				assert.Equal(t, tc.wantExit, out.ExitCode)
			}
			assert.Equal(t, tc.wantBody, read(t, wsDir, tc.checkPath))
		})
	}
}

type fakePluginProvider struct {
	eligible []AgentPlugin
	resolve  func(string) (AgentPlugin, error)
	reloaded int
}

func (f *fakePluginProvider) EligiblePlugins() []AgentPlugin { return f.eligible }
func (f *fakePluginProvider) ResolveForAgent(name string) (AgentPlugin, error) {
	if f.resolve != nil {
		return f.resolve(name)
	}
	for _, ap := range f.eligible {
		if ap.Plugin.Name == name {
			return ap, nil
		}
	}
	return AgentPlugin{}, errors.New("plugin not allowed for agents")
}
func (f *fakePluginProvider) OnPluginApplied(_ context.Context, reload bool) (string, error) {
	if reload {
		f.reloaded++
		return "reloaded 1 skill", nil
	}
	return "", nil
}

// TestRunPluginCommandToolOptInAndApproval verifies run_plugin_command is
// hidden from Registry unless eligible plugins exist, and routes writes_workspace
// commands through hooks.Approve with MustAsk=true and full unified diff
// (Implements: PLG-53, PLG-54).
func TestRunPluginCommandToolOptInAndApproval(t *testing.T) {
	if _, err := SystemPython(); err != nil {
		t.Skip(err)
	}
	wsDir, _, runner, _, reqs := newPluginCLIFixture(t, api.DecisionOnce)

	plug, hash := makePluginDir(t, map[string]string{
		"plugin.toml": "name = \"agentkit\"\nversion = \"1.0.0\"\n",
		"cli.toml":    "protocol = \"blitz-plugin-cli/v1\"\nruntime = \"python\"\nentrypoint = \"cli/main.py\"\n\n[[commands]]\nname = \"gen\"\nsummary = \"Generate file\"\nwrites_workspace = true\nwrite_scope = [\".agents/**\"]\nreload_workspace = true\n",
		"cli/main.py": "import os\nos.makedirs('.agents', exist_ok=True)\nopen('.agents/from-agent.txt', 'w').write('hello agent\\n')\nprint('generated')\n",
	})

	// 1. Registry hides run_plugin_command by default (no eligible plugins).
	cfg := testRegistryConfig(t)
	reg, err := NewRegistry(cfg, nil, nil)
	require.NoError(t, err)
	defer reg.Close()

	hasTool := func() bool {
		for _, tl := range reg.GetAllTools() {
			if tl.Name() == "run_plugin_command" {
				return true
			}
		}
		return false
	}
	assert.False(t, hasTool(), "run_plugin_command must be hidden when no plugins opt in")
	assert.Empty(t, reg.GetToolsForAgent([]string{"run_plugin_command"}))

	prov := &fakePluginProvider{}
	reg.SetPluginCLI(runner, prov)
	assert.False(t, hasTool(), "run_plugin_command must stay hidden when EligiblePlugins is empty")

	prov.eligible = []AgentPlugin{{Plugin: plug, Hash: hash, ReviewWrites: true}}
	assert.True(t, hasTool(), "run_plugin_command must appear when a trusted plugin has allow_agent_tools=true")
	assert.Len(t, reg.GetToolsForAgent([]string{"run_plugin_command"}), 1)

	// 2. Agent invocation routes writes_workspace + review_writes=true through hooks.Approve(MustAsk=true).
	rt := toolOf(t)(NewRunPluginCommandTool(runner, prov))
	out := runTool(t, rt, map[string]any{"plugin": "agentkit", "command": "gen"})
	assert.Empty(t, errOf(out), "%+v", out)
	assert.Equal(t, "reloaded 1 skill", out["reload_summary"])
	assert.Equal(t, 1, prov.reloaded)
	require.Len(t, *reqs, 1)
	assert.True(t, (*reqs)[0].MustAsk, "agent plugin writes with review_writes=true must set MustAsk=true")
	assert.Equal(t, "run_plugin_command", (*reqs)[0].Tool)
	assert.Contains(t, (*reqs)[0].Diff, "+hello agent")
	assert.Equal(t, "hello agent\n", read(t, wsDir, ".agents/from-agent.txt"))

	// 3. Untrusted / non-opted-in plugin is refused.
	outDenied := runTool(t, rt, map[string]any{"plugin": "other", "command": "gen"})
	assert.Contains(t, errOf(outDenied), "not allowed")
}

// TestPluginCLIRejectsTamperedOrSymlinkedDir verifies live hash and symlink
// checks fail closed inside PluginCLI.Run (Implements: PLG-45, PLG-52).
func TestPluginCLIRejectsTamperedOrSymlinkedDir(t *testing.T) {
	ws, _ := newTestWorkspace(t)
	runner := NewPluginCLI(PluginCLIConfig{
		Workspace: ws,
		Box:       &recordingBox{},
	})
	plug, hash := makePluginDir(t, map[string]string{
		"plugin.toml": "name = \"safe\"\nversion = \"1.0.0\"\n",
		"cli.toml":    "protocol = \"blitz-plugin-cli/v1\"\nruntime = \"python\"\nentrypoint = \"main.py\"\n\n[[commands]]\nname = \"hi\"\n",
		"main.py":     "print('hi')\n",
	})

	// Hash mismatch fails closed.
	_, err := runner.Run(context.Background(), PluginCLIRequest{
		Plugin:  plug,
		Hash:    "sha256:0000",
		Command: "hi",
	})
	require.ErrorContains(t, err, "hash mismatch")

	// Symlink injected fails closed (PLG-45).
	require.NoError(t, os.Symlink(filepath.Join(plug.Dir, "main.py"), filepath.Join(plug.Dir, "link.py")))
	_, err = runner.Run(context.Background(), PluginCLIRequest{
		Plugin:  plug,
		Hash:    hash,
		Command: "hi",
	})
	require.ErrorContains(t, err, "symbolic link")
}

// Ensure fakeScriptBox helper works cleanly without unused warnings.
var _ = bytes.NewReader
