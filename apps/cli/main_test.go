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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/retail-cortex/blitz/pkg/service/servicetest"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/retail-cortex/blitz/apps/cli/internal/tui"
	"github.com/retail-cortex/blitz/pkg/activity"
	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genai"
)

func TestResolvePrompt(t *testing.T) {
	stdin := func(s string) *strings.Reader { return strings.NewReader(s) }
	cases := []struct {
		name        string
		flag        string
		args        []string
		tty         bool
		interactive bool
		in          string
		want        string
		wantStdin   bool
		wantErr     bool
	}{
		{name: "flag", flag: "fix it", tty: true, want: "fix it"},
		{name: "args", args: []string{"fix", "it"}, tty: true, want: "fix it"},
		{name: "dash reads stdin", flag: "-", tty: true, in: "from stdin\n", want: "from stdin", wantStdin: true},
		{name: "piped stdin", in: "piped", want: "piped", wantStdin: true},
		{name: "args frame piped", args: []string{"review", "this"}, in: "diff text\n", want: "review this\n\ndiff text", wantStdin: true},
		{name: "args with empty pipe", args: []string{"hello"}, in: "", want: "hello", wantStdin: true},
		{name: "empty pipe no args", in: "  \n", wantErr: true, wantStdin: true},
		{name: "tty no prompt = REPL", tty: true, want: ""},
		{name: "interactive ignores pipe", interactive: true, in: "x", want: ""},
		{name: "empty dash", flag: "-", in: "  ", wantErr: true, wantStdin: true},
		{name: "flag and args", flag: "a", args: []string{"b"}, tty: true, wantErr: true},
	}
	for _, c := range cases {
		got, used, err := resolvePrompt(c.flag, c.args, c.tty, c.interactive, stdin(c.in))
		if !assert.Equal(t, c.wantErr, err != nil, "%s: err = %v", c.name, err) {
			continue
		}
		assert.False(t, err == nil && got != c.want, "%s: prompt = %q, want %q", c.name, got, c.want)
		assert.False(t, err == nil && used != c.wantStdin, "%s: stdinUsed = %v, want %v", c.name, used, c.wantStdin)
	}
	// "-" with args: args frame the piped content.
	got, _, _ := resolvePrompt("-", []string{"summarize"}, true, false, stdin("body"))
	assert.Equal(t, "summarize\n\nbody", got, "dash with args = %q", got)
}

func TestExitCodes(t *testing.T) {
	cases := map[int]error{
		exitOK:          nil,
		exitFailure:     errors.New("boom"),
		exitUsage:       withCode(exitUsage, errors.New("bad flag")),
		exitMaxTurns:    api.ErrMaxTurns,
		exitInterrupted: context.Canceled,
		exitBlocked:     withCode(exitBlocked, errors.New("hook")),
	}
	for want, err := range cases {
		got := exitCodeFor(err)
		assert.Equal(t, want, got, "exitCodeFor(%v) = %d, want %d", err, got, want)
	}
	assert.NoError(t, withCode(3, nil), "withCode(nil) must be nil")
}

func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newRootCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	stopPrivate() // as main does
	return out.String(), err
}

// --help names every limit that exits with 3 (N26 cli-2#16).
func TestHelpExitCodes(t *testing.T) {
	long := newRootCommand().Long
	assert.Contains(t, long, "3 a limit stopped the run\n(--max-turns, --max-cost-usd, --timeout)")
}

func TestRootFlagValidation(t *testing.T) {
	isolate(t)
	for name, args := range map[string][]string{
		"unknown flag":   {"--nope"},
		"bad format":     {"--output-format", "xml", "hi"},
		"json no prompt": {"--output-format", "json", "-i"},
		"negative turns": {"--max-turns", "-1", "hi"},
		"bad dir":        {"-d", "/definitely/not/here", "hi"},
		"plan no prompt": {"--plan", "-i"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := runCLI(t, args...)
			assert.Equal(t, exitUsage, exitCodeFor(err), "%s: exit code %d (%v), want %d", name, exitCodeFor(err), err, exitUsage)
		})
	}
	out, err := runCLI(t, "config", "path")
	assert.NoError(t, err, "config path: %q", out)
	assert.True(t, strings.HasSuffix(strings.TrimSpace(out), ".env.toml"), "config path: %q %v", out, err)
}

// --dir names the workspace; the process's working directory stays put.
func TestDirFlagDoesNotChangeTheWorkingDirectory(t *testing.T) {
	isolate(t)
	before, _ := os.Getwd()
	ws := t.TempDir()
	cfg, err := loadConfig(&globalFlags{dir: ws})
	require.NoError(t, err)
	after, _ := os.Getwd()
	assert.Equal(t, before, after, "working directory changed to %s", after)
	assert.Equal(t, ws, cfg.Tools.WorkspaceDir, "workspace %q, want %q", cfg.Tools.WorkspaceDir, ws)
	file := filepath.Join(ws, "f")
	os.WriteFile(file, nil, 0o600)
	_, err = loadConfig(&globalFlags{dir: file})
	assert.Equal(t, exitUsage, exitCodeFor(err), "a file as --dir: %v", err)
}

// isolate points HOME and config at temp dirs, and hides API keys.
func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MODENV_PREFIX", "")
	// No real model: a key in the developer's environment would make tests
	// call the provider (slowly, and billed). Tests that need a key set one.
	for _, k := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "LLM_PROVIDER"} {
		t.Setenv(k, "")
	}
	t.Chdir(t.TempDir())
	useTestServices(t)
	return home
}

// useTestServices gives the test a socket of its own, with no service on
// it, and starts the services the CLI asks for (the shared one, a run's
// own) in this process, stopping them when the test ends.
func useTestServices(t *testing.T) {
	t.Helper()
	short := func() string { // socket paths must be short
		d, err := os.MkdirTemp("/tmp", "bt")
		require.NoError(t, err)
		t.Cleanup(func() { os.RemoveAll(d) })
		return filepath.Join(d, "s.sock")
	}
	t.Setenv("BLITZ_SOCKET", short())
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	run := func(sock string, serve func(context.Context, string) error) error {
		done := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(done)
			serve(ctx, sock)
		}()
		return waitService(context.Background(), sock, done)
	}
	oldShared, oldPrivate, oldDirs := startShared, startPrivate, serviceDirs
	serviceDirs = func() []string { return nil } // PATH only: not the runfiles' real blitzd
	startShared = func(_ context.Context, sock string) error { return run(sock, servicetest.Run) }
	startPrivate = func(_ context.Context, o serviceOptions) (string, error) {
		sock := short()
		ro := servicetest.RunOverrides{Model: o.Model, Agent: o.Agent, Agency: o.Agency, PluginDirs: o.PluginDirs, AddDirs: o.AddDirs, SessionDir: o.SessionDir, TrustProject: o.TrustProject, AppendSystemPrompt: o.AppendSystemPrompt}
		pctx, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(done)
			servicetest.RunWith(pctx, sock, o.Config, ro)
		}()
		keepPrivate(sock, func() { stop(); <-done })
		return sock, waitService(context.Background(), sock, done)
	}
	t.Cleanup(func() {
		cancel()
		stopped := make(chan struct{})
		go func() { wg.Wait(); close(stopped) }()
		servicetest.Stopped(t, stopped, 20*time.Second)
		startShared, startPrivate, serviceDirs = oldShared, oldPrivate, oldDirs
	})
}

func TestConfigInitAndShow(t *testing.T) {
	home := isolate(t)
	t.Setenv("GEMINI_API_KEY", "AIzaSyTESTKEY-1234567890abcdefghijklmnop")
	_, err := runCLI(t, "config", "init")
	require.NoError(t, err)
	path := filepath.Join(home, ".blitz", ".env.toml")
	info, err := os.Stat(path)
	require.NoError(t, err, "template not written owner-only: %v", info)
	require.Equal(t, fs.FileMode(0o600), info.Mode().Perm(), "template not written owner-only: %v %v", info, err)
	// Negative: refuses to overwrite without --force.
	_, overwriteErr := runCLI(t, "config", "init")
	assert.Equal(t, exitUsage, exitCodeFor(overwriteErr), "overwriting without --force is a usage error: %v", overwriteErr)
	_, forceErr := runCLI(t, "config", "init", "--force")
	assert.NoError(t, forceErr, "--force")
	// The template is valid config.
	cfg, err := config.Load("")
	require.NoError(t, err, "template does not load")
	assert.Equal(t, "auto", cfg.Sandbox.Shell, "template values not applied: %+v", cfg.Sandbox)
	assert.True(t, cfg.Memory.Enabled, "template values not applied: %+v", cfg.Sandbox)
	out, err := runCLI(t, "config", "show")
	require.NoError(t, err)
	assert.NotContains(t, out, "TESTKEY-1234567890", "config show leaked or failed to mask the key:\n%s", out)
	assert.Contains(t, out, "AIz…mnop", "config show leaked or failed to mask the key:\n%s", out)
}

// testEnv opens a workspace around a mock model.
func testEnv(t *testing.T, responses ...*genai.Content) *engine.Workspace {
	return testEnvWith(t, nil, responses...)
}

func testEnvWith(t *testing.T, mutate func(*config.Config), responses ...*genai.Content) *engine.Workspace {
	t.Helper()
	isolate(t)
	cfg := config.DefaultConfig()
	cfg.Tools.WorkspaceDir = t.TempDir()
	cfg.Session.StorageDir = t.TempDir()
	cfg.Tools.ApprovalsFile = filepath.Join(t.TempDir(), "a.json")
	cfg.Blitz.AutoApprove = true
	if mutate != nil {
		mutate(cfg)
	}
	llm := runtime.NewMockLLM("gemini-3.8-flash", responses...)
	llm.Usage = &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 100, CandidatesTokenCount: 10}
	e, err := engine.Open(context.Background(), cfg, engine.Options{Model: llm})
	require.NoError(t, err)
	t.Cleanup(func() { e.Close() })
	return e
}

func toolCall(name string, args map[string]any) *genai.Content {
	return &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: name, Args: args}}}}
}

func TestOneShotJSON(t *testing.T) {
	e := testEnv(t, toolCall("list_files", map[string]any{}), genai.NewContentFromText("all done", genai.RoleModel))
	sess, _ := e.Storage().CreateSession("", "t", "blitz")
	var out bytes.Buffer
	err := runOneShot(context.Background(), e, oneShotOptions{prompt: "list", sessionID: sess.ID, format: formatJSON, stdout: &out})
	require.NoError(t, err)
	var res runResult
	require.NoError(t, json.Unmarshal(out.Bytes(), &res), "stdout is not a single JSON object: %v\n%s", err, out.String())
	assert.Equal(t, "result", res.Type, "result %+v", res)
	assert.Equal(t, "all done", res.Result, "result %+v", res)
	assert.False(t, res.IsError, "result %+v", res)
	assert.Equal(t, 0, res.ExitCode, "result %+v", res)
	assert.Equal(t, sess.ID, res.SessionID, "result %+v", res)
	assert.Len(t, res.ToolCalls, 1, "tool calls %+v", res.ToolCalls)
	assert.Equal(t, "list_files", res.ToolCalls[0].Name, "tool calls %+v", res.ToolCalls)
	assert.NotNil(t, res.ToolCalls[0].Result, "tool calls %+v", res.ToolCalls)
	assert.Equal(t, 2, res.Usage.ModelCalls, "usage %+v cost %v", res.Usage, res.CostUSD)
	assert.Equal(t, int64(200), res.Usage.InputTokens, "usage %+v cost %v", res.Usage, res.CostUSD)
	assert.NotNil(t, res.CostUSD, "usage %+v cost %v", res.Usage, res.CostUSD)
}

func TestOneShotStreamJSONAndMaxTurns(t *testing.T) {
	loop := []*genai.Content{}
	for i := 0; i < 5; i++ {
		loop = append(loop, toolCall("list_files", map[string]any{}))
	}
	e := testEnv(t, loop...)
	sess, _ := e.Storage().CreateSession("", "t", "blitz")
	var out bytes.Buffer
	err := runOneShot(context.Background(), e, oneShotOptions{prompt: "loop", sessionID: sess.ID, format: formatStreamJSON, maxTurns: 2, stdout: &out})
	require.Equal(t, exitMaxTurns, exitCodeFor(err), "expected max-turns exit, got %v", err)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var types []string
	for _, l := range lines {
		t.Run(l, func(t *testing.T) {
			var m map[string]any
			require.NoError(t, json.Unmarshal([]byte(l), &m), "line is not JSON: %q", l)
			types = append(types, m["type"].(string))
		})
	}
	assert.Equal(t, "session", types[0], "event types %v", types)
	assert.Equal(t, "result", types[len(types)-1], "event types %v", types)
	assert.Contains(t, strings.Join(types, ","), "tool_call,tool_result", "event types %v", types)
	var res runResult
	json.Unmarshal([]byte(lines[len(lines)-1]), &res)
	assert.True(t, res.IsError, "final result %+v", res)
	assert.Equal(t, exitMaxTurns, res.ExitCode, "final result %+v", res)
}

func TestOneShotPromptHookBlocks(t *testing.T) {
	e := testEnvWith(t, func(c *config.Config) {
		c.Hooks.PromptSubmit = []config.HookConfig{{Command: `echo "no secrets in prompts" >&2; exit 2`}}
	}, genai.NewContentFromText("should not run", genai.RoleModel))
	sess, _ := e.Storage().CreateSession("", "t", "blitz")
	var out bytes.Buffer
	err := runOneShot(context.Background(), e, oneShotOptions{prompt: "my password is x", sessionID: sess.ID, format: formatJSON, stdout: &out})
	assert.Equal(t, exitBlocked, exitCodeFor(err), "expected blocked exit, got %v", err)
	assert.Contains(t, err.Error(), "no secrets in prompts", "expected blocked exit, got %v", err)
	assert.Contains(t, out.String(), `"is_error":true`, "result should report the block: %s", out.String())
}

func TestMaskSecret(t *testing.T) {
	for in, want := range map[string]string{"": "", "short": "*****", "sk-abcdefghijklmnop": "sk-…mnop"} {
		t.Run(in, func(t *testing.T) {
			got := maskSecret(in)
			assert.Equal(t, want, got, "maskSecret(%q) = %q, want %q", in, got, want)
		})
	}
}

func TestOneShotFailsWithoutModel(t *testing.T) {
	home := isolate(t)
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	os.MkdirAll(filepath.Join(home, ".blitz"), 0o700)
	os.WriteFile(filepath.Join(home, ".blitz", ".env.toml"), []byte("[llm]\nprovider = \"nonexistent\"\n"), 0o600)
	_, err := runCLI(t, "--output-format", "json", "hello")
	assert.Equal(t, exitFailure, exitCodeFor(err), "expected model failure, got %v", err)
	assert.Contains(t, err.Error(), "model initialization failed", "expected model failure, got %v", err)
}

func TestOneShotPlanRefusesEdits(t *testing.T) {
	e := testEnv(t,
		toolCall("create_file", map[string]any{"path": "x.txt", "content": "x"}),
		genai.NewContentFromText("1. make x.txt", genai.RoleModel))
	sess, _ := e.Storage().CreateSession("", "t", "blitz")
	var out bytes.Buffer
	require.NoError(t, runOneShot(context.Background(), e, oneShotOptions{prompt: "add x.txt", sessionID: sess.ID, format: formatJSON, plan: true, stdout: &out}))
	_, err := os.Stat(filepath.Join(e.Tools().Workspace().Dir(), "x.txt"))
	require.Error(t, err, "--plan created a file")
	var res runResult
	err = json.Unmarshal(out.Bytes(), &res)
	require.NoError(t, err, "result %+v", res)
	require.Equal(t, "1. make x.txt", res.Result, "result %+v %v", res, err)
	toolErr, _ := res.ToolCalls[0].Result["error"].(string)
	require.Contains(t, toolErr, "plan mode", "create_file result %+v", res.ToolCalls[0])
}

// exec runs one prompt, like `blitz <prompt>`, and never the REPL.
func TestExecCommand(t *testing.T) {
	isolate(t) // no API key: the model can't be built
	ws := t.TempDir()
	_, err := runCLIWithInput(t, "", "-d", ws, "exec")
	assert.Equal(t, exitUsage, exitCodeFor(err), "exec without a prompt: %v", err)
	assert.Contains(t, err.Error(), "no prompt", "exec without a prompt: %v", err)
	// With a prompt it's a one-shot run in the -d workspace: here it fails
	// on the missing model, which only a one-shot run reports as an error.
	_, err = runCLI(t, "-d", ws, "exec", "--output-format", "json", "hello")
	assert.Equal(t, exitFailure, exitCodeFor(err), "exec with a prompt: %v", err)
	assert.Contains(t, err.Error(), "model initialization failed", "exec with a prompt: %v", err)
	_, err = runCLI(t, "exec", "--interactive", "hi")
	assert.Equal(t, exitUsage, exitCodeFor(err), "exec has no --interactive: %v", err)
}

func TestLicenseCommand(t *testing.T) {
	isolate(t)
	for args, want := range map[string]string{
		"license":             "The full license:    blitz license full",
		"license full":        "Apache License",
		"license third-party": "THIRD-PARTY NOTICES",
	} {
		t.Run(args, func(t *testing.T) {
			out, err := runCLI(t, strings.Fields(args)...)
			assert.NoError(t, err, "%s: %v, no %q in %.200s", args, err, want, out)
			assert.Contains(t, out, want, "%s: %v, no %q in %.200s", args, err, want, out)
		})
	}
	_, err := runCLI(t, "license", "bogus")
	assert.Equal(t, exitUsage, exitCodeFor(err), "bogus: %v", err)
}

// config show masks an MCP server's environment and header values.
func TestMaskConfigMCPSecrets(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.MCP.Servers = []config.MCPServerConfig{{Name: "docs", URL: "https://x", Env: map[string]string{"TOKEN": "env-secret-1234567"}, Headers: map[string]string{"Authorization": "Bearer hdr-secret-1234567"}}}
	m := maskConfig(cfg)
	assert.NotContains(t, m.MCP.Servers[0].Env["TOKEN"], "secret")
	assert.NotContains(t, m.MCP.Servers[0].Headers["Authorization"], "secret-1234")
	assert.Equal(t, "Bearer hdr-secret-1234567", cfg.MCP.Servers[0].Headers["Authorization"], "the config itself is unchanged")
}

// config show masks every credential the settings hold: Azure's and the
// web search key, the gateway's and hooks' headers too (N26 cli-1#3).
func TestMaskConfigEverySecret(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.LLM.Azure.APIKey = "azure-secret-1234567"
	cfg.Web.SearchAPIKey = "tvly-secret-1234567"
	cfg.LLM.API.Headers = map[string]string{"Authorization": "Bearer gw-secret-1234567"}
	cfg.Hooks.PreTool = []config.HookConfig{{Type: "http", URL: "https://h", Headers: map[string]string{"X-Token": "hook-secret-1234567"}}}
	var out bytes.Buffer
	require.NoError(t, toml.NewEncoder(&out).Encode(maskConfig(cfg)))
	for _, secret := range []string{"azure-secret", "tvly-secret", "gw-secret", "hook-secret"} {
		t.Run(secret, func(t *testing.T) {
			assert.NotContains(t, out.String(), secret)
		})
	}
	assert.Equal(t, "hook-secret-1234567", cfg.Hooks.PreTool[0].Headers["X-Token"], "the config itself is unchanged")
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestResolvePromptReadErrorAndRootErrors(t *testing.T) {
	_, _, err := resolvePrompt("-", nil, false, false, errReader{errors.New("broken pipe")})
	assert.ErrorContains(t, err, "broken pipe")

	// Service unavailable error paths across spec, eval, do, hook subcommands.
	isolate(t)
	inner := startShared
	startShared = func(context.Context, string) error { return errors.New("service down") }
	t.Cleanup(func() { startShared = inner })
	ws := t.TempDir()
	for _, args := range [][]string{
		{"-d", ws, "spec", "list"},
		{"-d", ws, "spec", "review"},
		{"-d", ws, "spec", "approve", "001.md"},
		{"-d", ws, "spec", "verify"},
		{"-d", ws, "spec", "impact", "001.md"},
		{"-d", ws, "spec", "implement", "001.md"},
		{"-d", ws, "eval", "basic"},
		{"-d", ws, "do", "list"},
		{"-d", ws, "hook", "run", "pre-commit"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			_, err := runCLI(t, args...)
			assert.Error(t, err)
		})
	}

	// With a running service, invalid --effort and --permission-mode return exitUsage.
	startShared = inner
	for _, args := range [][]string{
		{"-d", ws, "--effort", "bogus", "hello"},
		{"-d", ws, "--permission-mode", "bogus", "hello"},
	} {
		t.Run("flag_"+args[2], func(t *testing.T) {
			_, err := runCLI(t, args...)
			assert.Equal(t, exitUsage, exitCodeFor(err), "%v", err)
		})
	}
	// A blitz the agent's command started never takes unsafe mode: only
	// the person chooses it (spec_005 APR-14e).
	t.Run("unsafe from the agent's command", func(t *testing.T) {
		t.Setenv(activity.AgentEnv, "1")
		_, err := runCLI(t, "-d", ws, "--permission-mode", "unsafe", "hello")
		assert.Equal(t, exitUsage, exitCodeFor(err), "%v", err)
		assert.ErrorIs(t, err, api.ErrUnsafeNotHere)
	})
}

func TestMainHelpersAndCompleter(t *testing.T) {
	// startLog fallback when log dir cannot be created.
	cfg := config.DefaultConfig()
	cfg.Log.Level = "info"
	parentFile := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(parentFile, []byte("x"), 0o644))
	cfg.Log.Dir = filepath.Join(parentFile, "logs")
	var warned []string
	stop := startLog(cfg, func(msg string) { warned = append(warned, msg) })
	stop()
	assert.NotEmpty(t, warned)

	// themeFor when ColorOn() is true.
	prevColor := tui.ColorOn()
	tui.SetColor(true, nil)
	t.Cleanup(func() { tui.SetColor(prevColor, nil) })
	assert.Equal(t, "dracula", themeFor("dracula"))

	// askPrompt with non-empty question.
	assert.NotEmpty(t, askPrompt("how do I use blitz?"))

	// newHelpCommand ValidArgsFunction returns available subcommands.
	root := newRootCommand()
	helpCmd := newHelpCommand(root, &rootOptions{})
	got, dir := helpCmd.ValidArgsFunction(helpCmd, nil, "")
	assert.NotEmpty(t, got)
	assert.NotZero(t, dir)

	// newCompleter with a real workspace (model settings + plugin + 21 sessions).
	wsDir := t.TempDir()
	plugDir := filepath.Join(wsDir, ".agents", "plugins", "demo")
	require.NoError(t, os.MkdirAll(plugDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(plugDir, "plugin.toml"), []byte("name = \"demo\"\nversion = \"1.0.0\"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(plugDir, "cli.toml"), []byte("protocol = \"blitz-plugin-cli/v1\"\nruntime = \"python\"\nentrypoint = \"main.py\"\n\n[[commands]]\nname = \"ping\"\nsummary = \"ping\"\n"), 0o644))

	wcfg := config.DefaultConfig()
	wcfg.Tools.WorkspaceDir = wsDir
	wcfg.Session.StorageDir = t.TempDir()
	wcfg.ModelSettings = map[string]config.ModelSettings{
		"gemini-3.8-flash": {Temperature: new(0.2)},
	}
	w, err := engine.Open(context.Background(), wcfg, engine.Options{
		Model: runtime.NewMockLLM("gemini-3.8-flash"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = w.Close() })

	for i := 0; i < 21; i++ {
		_, err := w.Storage().CreateSession("", "sess", "blitz")
		require.NoError(t, err)
		require.NoError(t, w.Storage().AddMessage("user", "hi"))
	}

	c := newCompleter(w)
	require.NotNil(t, c)
	for _, prefix := range []string{"/model ", "/model_settings ", "/plugin ", "/plugin demo ", "/tasks show ", "/ps stop ", "/resume "} {
		c.Do([]rune(prefix), len(prefix))
	}

	// Cover remaining newCompleter branches (ListModels error + providers, Plugins with CLI, Tasks, Processes).
	stub := &completerStubBackend{
		Workspace: w,
		modelList: api.ModelList{
			DefaultProvider: "openai",
			Providers: []api.ProviderModels{
				{Provider: "openai", Models: []api.ListedModel{{ID: "gpt-4o"}}},
				{Provider: "anthropic", Models: []api.ListedModel{{ID: "claude-sonnet"}}},
			},
		},
		plugins: []api.PluginStatus{{
			Name: "demo",
			CLI:  &api.PluginCLI{Commands: []api.PluginCLICommand{{Name: "ping"}}},
		}},
		tasks: []api.TaskInfo{{ID: "task-1"}},
		procs: stubProcesses{running: []api.ProcessInfo{{ID: 42}}},
	}
	sc := newCompleter(stub)
	for _, prefix := range []string{"/model ", "/plugin ", "/plugin demo ", "/tasks show ", "/processes stop "} {
		sc.Do([]rune(prefix), len(prefix))
	}
	stub.listModelsErr = errors.New("catalog unavailable")
	scErr := newCompleter(stub)
	scErr.Do([]rune("/model "), len("/model "))
}

type stubProcesses struct {
	running []api.ProcessInfo
}

func (p stubProcesses) Running() []api.ProcessInfo    { return p.running }
func (p stubProcesses) WaitAll(context.Context) error { return nil }
func (p stubProcesses) Shutdown()                     {}

type completerStubBackend struct {
	*engine.Workspace
	listModelsErr error
	modelList     api.ModelList
	plugins       []api.PluginStatus
	tasks         []api.TaskInfo
	procs         api.Processes
}

func (s *completerStubBackend) ListModels(context.Context, bool) (api.ModelList, error) {
	if s.listModelsErr != nil {
		return api.ModelList{}, s.listModelsErr
	}
	return s.modelList, nil
}
func (s *completerStubBackend) Plugins() []api.PluginStatus { return s.plugins }
func (s *completerStubBackend) ListTasks() []api.TaskInfo   { return s.tasks }
func (s *completerStubBackend) Processes() api.Processes    { return s.procs }

func TestRunExtraBranches(t *testing.T) {
	t.Run("no-persist MkdirTemp error", func(t *testing.T) {
		ws := runEnv(t)
		badTmp := filepath.Join(t.TempDir(), "not-a-dir")
		require.NoError(t, os.WriteFile(badTmp, []byte("x"), 0o644))
		t.Setenv("TMPDIR", badTmp)
		stdio(t, "")
		_, err := runCLI(t, "-d", ws, "--no-session-persistence", "hello")
		require.Error(t, err)
	})

	t.Run("quiet REPL, invalid notify warning, and snapshot resume", func(t *testing.T) {
		home := isolate(t)
		fakeModel(t, home)
		envPath := filepath.Join(home, ".blitz", ".env.toml")
		existing, err := os.ReadFile(envPath)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(envPath, append(existing, []byte("\n[ui]\nnotify = \"bogus\"\n")...), 0o600))
		ws := t.TempDir()

		oldTTY := stdoutIsTerminal
		stdoutIsTerminal = func() bool { return true }
		t.Cleanup(func() { stdoutIsTerminal = oldTTY })

		out := stdio(t, "hello\n")
		_, err = runCLI(t, "-d", ws, "-i", "--quiet")
		require.NoError(t, err, out())
		assert.Contains(t, out(), "bogus")

		_, err = attached(t, ws).SaveSnapshot("snap1", false)
		require.NoError(t, err)

		out = stdio(t, "")
		_, err = runCLI(t, "-d", ws, "-i", "--resume=snap1")
		require.NoError(t, err, out())
		assert.Contains(t, out(), "snap1")
	})

	t.Run("cd errors in REPL", func(t *testing.T) {
		home := isolate(t)
		fakeModel(t, home)
		ws := t.TempDir()
		other := t.TempDir()

		oldPrivate := startPrivate
		calls := 0
		startPrivate = func(ctx context.Context, o serviceOptions) (string, error) {
			calls++
			if calls == 2 {
				return "", errors.New("private start failed")
			}
			return oldPrivate(ctx, o)
		}
		t.Cleanup(func() { startPrivate = oldPrivate })

		out := stdio(t, "/cd "+other+"\n")
		_, err := runCLI(t, "-d", ws, "--local", "-i")
		require.NoError(t, err, out())
		assert.Contains(t, out(), "private start failed")
	})

	t.Run("cd loadConfig error in REPL", func(t *testing.T) {
		isolate(t)
		cfgDir := t.TempDir()
		envFile := filepath.Join(cfgDir, ".env.toml")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			_ = os.WriteFile(envFile, []byte("[invalid-toml"), 0o600)
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"resp_1","model":"fake","output":[{"type":"message","content":[{"type":"output_text","text":"done"}]}],"usage":{"input_tokens":1,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":2}}`)
		}))
		t.Cleanup(srv.Close)
		settings := "[llm]\nprovider = \"ollama\"\n\n[llm.openai]\nbase_url = \"" + srv.URL + "/v1\"\nmodel = \"fake\"\n"
		require.NoError(t, os.WriteFile(envFile, []byte(settings), 0o600))

		ws := t.TempDir()
		other := t.TempDir()
		out := stdio(t, "hello\n/cd "+other+"\n")
		_, err := runCLI(t, "-d", ws, "--config", cfgDir, "-i")
		require.NoError(t, err, out())
		assert.Contains(t, out(), "failed to load configuration")
	})

	t.Run("help offline fallback when model call fails", func(t *testing.T) {
		home := isolate(t)
		settings := "[llm]\nprovider = \"ollama\"\n[llm.openai]\nbase_url = \"" + failingModel(t) + "\"\nmodel = \"fake\"\n"
		require.NoError(t, os.MkdirAll(filepath.Join(home, ".blitz"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(home, ".blitz", ".env.toml"), []byte(settings), 0o600))
		ws := t.TempDir()
		out := stdio(t, "")
		cmdOut, err := runCLI(t, "-d", ws, "help", "how do I test")
		require.NoError(t, err, out())
		assert.NotEmpty(t, cmdOut+out())
	})
}
