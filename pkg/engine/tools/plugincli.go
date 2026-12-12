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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/plugins"
	"github.com/retail-cortex/blitz/pkg/redact"
)

const pluginOutputLimit = 64 << 10

// Sentinel errors returned by PluginCLI execution and staged-write application.
// Implements: PLG-50, PLG-51, PLG-53
var (
	// ErrPluginGoUnavailable means a Go plugin declares source without a
	// pre-built binary for the current OS/arch and no go toolchain is on PATH.
	ErrPluginGoUnavailable = api.ErrPluginGoUnavailable
	// ErrPluginApplyExpired means a staged plugin write token is unknown,
	// expired, or already applied/discarded.
	ErrPluginApplyExpired = api.ErrPluginApplyExpired
)

// PluginCLIConfig configures a PluginCLI micro-CLI runner (PLG-50, PLG-51, PLG-53).
// Implements: PLG-50, PLG-51, PLG-53
type PluginCLIConfig struct {
	Workspace   *Workspace
	Hooks       *Hooks
	Envs        *PyEnvs
	BoxCfg      ScriptBoxConfig
	Box         ScriptBox // optional override for tests
	BinCacheDir string    // default: ~/.blitz/plugin-bins
	Redactor    *redact.Redactor
}

// PluginCLI executes trusted plugin micro-CLIs (Python via PyEnvs, Go via
// pre-built binary or cached source build) inside ScriptBox with optional
// wsCopy workspace-write staging (spec_033_plugins PLG-50..PLG-54).
// Implements: PLG-50, PLG-51, PLG-52, PLG-53, PLG-54
type PluginCLI struct {
	ws          *Workspace
	hooks       *Hooks
	envs        *PyEnvs
	boxCfg      ScriptBoxConfig
	binCacheDir string
	redactor    *redact.Redactor

	boxOnce sync.Once
	box     ScriptBox
	boxErr  error

	buildMu    sync.Mutex
	buildLocks map[string]*sync.Mutex
}

// NewPluginCLI creates a PluginCLI runner.
// Implements: PLG-50, PLG-51, PLG-53
func NewPluginCLI(cfg PluginCLIConfig) *PluginCLI {
	envs := cfg.Envs
	if envs == nil {
		envs = NewPyEnvs("", config.PackagePolicy{})
	}
	binCache := cfg.BinCacheDir
	if binCache == "" {
		binCache = config.ExpandHome("~/.blitz/plugin-bins")
	}
	p := &PluginCLI{
		ws:          cfg.Workspace,
		hooks:       cfg.Hooks,
		envs:        envs,
		boxCfg:      cfg.BoxCfg,
		binCacheDir: binCache,
		redactor:    cfg.Redactor,
		buildLocks:  map[string]*sync.Mutex{},
	}
	if cfg.Box != nil {
		p.box = cfg.Box
		p.boxOnce.Do(func() {})
	}
	return p
}

// Box returns the ScriptBox used to execute plugin micro-CLIs, initialized lazily.
// Implements: PLG-53
func (p *PluginCLI) Box() (ScriptBox, error) {
	if p == nil {
		return nil, errors.New("plugin CLI runner is nil")
	}
	p.boxOnce.Do(func() { p.box, _, p.boxErr = NewScriptBox(p.boxCfg) })
	return p.box, p.boxErr
}

// PluginCLIRequest describes one plugin micro-CLI invocation.
// Implements: PLG-50, PLG-53
type PluginCLIRequest struct {
	Plugin       *plugins.Plugin
	Hash         string // live SHA-256 hash verified by caller
	Command      string
	Args         []string
	ReviewWrites bool // true: stage diff (or hooks.Approve for agent); false: apply directly
	FromAgent    bool // true when invoked through run_plugin_command ADK tool
}

// PluginCLIEnvelope is the optional structured blitz-plugin-cli/v1 response
// written to $BLITZ_OUTPUT_DIR/result.json or stdout (PLG-50).
// Implements: PLG-50
type PluginCLIEnvelope struct {
	Protocol   string   `json:"protocol"`
	Status     string   `json:"status,omitempty"`
	Message    string   `json:"message,omitempty"`
	Reload     bool     `json:"reload,omitempty"`
	Artifacts  []string `json:"artifacts,omitempty"`
	NextPrompt string   `json:"next_prompt,omitempty"`
}

// PluginCLIResult is the outcome of executing a plugin micro-CLI command.
// Implements: PLG-50, PLG-53
type PluginCLIResult struct {
	ExitCode    int                  `json:"exit_code"`
	Stdout      string               `json:"stdout,omitempty"`
	Stderr      string               `json:"stderr,omitempty"`
	TimedOut    bool                 `json:"timed_out,omitempty"`
	Sandbox     string               `json:"sandbox,omitempty"`
	Envelope    *PluginCLIEnvelope   `json:"envelope,omitempty"`
	Changed     []string             `json:"changed_files,omitempty"`
	Deleted     []string             `json:"deleted_files,omitempty"`
	Diff        string               `json:"diff,omitempty"`
	NeedsReload bool                 `json:"needs_reload,omitempty"`
	Staged      *StagedPluginChanges `json:"-"`
}

type pluginCLIStdin struct {
	Protocol   string   `json:"protocol"`
	Command    string   `json:"command"`
	Args       []string `json:"args"`
	Workspace  string   `json:"workspace"`
	PluginRoot string   `json:"plugin_root"`
}

// Run executes req inside ScriptBox according to the blitz-plugin-cli/v1
// runtime contract (PLG-50, PLG-51, PLG-52, PLG-53).
// Implements: PLG-50, PLG-51, PLG-52, PLG-53
func (p *PluginCLI) Run(ctx context.Context, req PluginCLIRequest) (*PluginCLIResult, error) {
	if p == nil {
		return nil, errors.New("plugin CLI runner is nil")
	}
	prep, err := p.prepareRun(ctx, req)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(prep.outDir)
	keepCopy := false
	defer func() {
		if prep.cp != nil && !keepCopy {
			prep.cp.remove()
		}
	}()

	out, err := p.executeBox(ctx, prep, req)
	if err != nil || prep.cp == nil || out.ExitCode != 0 || out.TimedOut {
		return out, err
	}
	staged, err := p.finishWorkspaceWrites(ctx, prep.cp, prep.scope, req, out)
	if err != nil {
		return out, err
	}
	if staged != nil {
		keepCopy = true
		out.Staged = staged
	}
	return out, nil
}

type preparedPluginRun struct {
	box        ScriptBox
	cmd        plugins.CLICommand
	pluginRoot string
	outDir     string
	runDir     string
	cp         *wsCopy
	scope      *writeScopeMatcher
	argv       []string
	readOnly   []string
	writable   []string
	extraEnv   []string
}

func (p *PluginCLI) prepareRun(ctx context.Context, req PluginCLIRequest) (*preparedPluginRun, error) {
	cmd, pluginRoot, liveHash, err := validatePluginRunRequest(req)
	if err != nil {
		return nil, err
	}
	box, err := p.Box()
	if err != nil {
		return nil, err
	}
	argv, readOnly, extraEnv, err := p.prepareRuntime(ctx, box, pluginRoot, req.Plugin, liveHash, cmd)
	if err != nil {
		return nil, err
	}
	outDir, err := makeCanonicalTempDir("blitz-plugin-out-*")
	if err != nil {
		return nil, err
	}
	runDir, cp, scope, roExtra, writable, err := p.prepareRunDirs(cmd, outDir)
	if err != nil {
		os.RemoveAll(outDir)
		return nil, err
	}
	return &preparedPluginRun{
		box: box, cmd: cmd, pluginRoot: pluginRoot, outDir: outDir, runDir: runDir,
		cp: cp, scope: scope, argv: argv, readOnly: append(readOnly, roExtra...),
		writable: writable, extraEnv: extraEnv,
	}, nil
}

func (p *PluginCLI) executeBox(ctx context.Context, prep *preparedPluginRun, req PluginCLIRequest) (*PluginCLIResult, error) {
	stdinBytes, err := encodePluginStdin(prep.cmd.Name, req.Args, prep.runDir, prep.pluginRoot)
	if err != nil {
		return nil, err
	}
	stdoutBuf, stderrBuf := newCappedBuffer(pluginOutputLimit), newCappedBuffer(pluginOutputLimit)
	runRes, err := prep.box.Run(ctx, ScriptRequest{
		Argv:     append(prep.argv, req.Args...),
		Dir:      prep.runDir,
		Env:      pluginRunEnv(req.Plugin, prep.pluginRoot, prep.runDir, prep.outDir, prep.extraEnv),
		Network:  prep.cmd.Network,
		ReadOnly: prep.readOnly,
		Writable: prep.writable,
		Stdin:    bytes.NewReader(stdinBytes),
		Stdout:   stdoutBuf,
		Stderr:   stderrBuf,
		Timeout:  req.Plugin.CLI.TimeoutDuration(),
	})
	if err != nil {
		return nil, err
	}
	return p.buildCLIResult(prep.box.Name(), prep.cmd, prep.outDir, runRes, stdoutBuf, stderrBuf), nil
}

func validatePluginRunRequest(req PluginCLIRequest) (plugins.CLICommand, string, string, error) {
	if req.Plugin == nil || req.Plugin.CLI == nil {
		return plugins.CLICommand{}, "", "", errors.New("plugin does not declare a micro-CLI")
	}
	cmd, ok := req.Plugin.CLI.Command(req.Command)
	if !ok {
		return plugins.CLICommand{}, "", "", fmt.Errorf("plugin %q has no CLI command %q", req.Plugin.Name, req.Command)
	}
	pluginRoot, err := canonicalDir(req.Plugin.Dir)
	if err != nil {
		return plugins.CLICommand{}, "", "", fmt.Errorf("plugin directory: %w", err)
	}
	liveHash, err := verifyPluginIntegrity(pluginRoot, req.Hash)
	if err != nil {
		return plugins.CLICommand{}, "", "", err
	}
	return cmd, pluginRoot, liveHash, nil
}

func makeCanonicalTempDir(pattern string) (string, error) {
	dir, err := os.MkdirTemp("", pattern)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return real, nil
	}
	return dir, nil
}

func (p *PluginCLI) prepareRunDirs(cmd plugins.CLICommand, outDir string) (runDir string, cp *wsCopy, scope *writeScopeMatcher, readOnly, writable []string, err error) {
	if p.ws == nil {
		return "", nil, nil, nil, nil, errors.New("plugin workspace is nil")
	}
	writable = []string{outDir}
	if !cmd.WritesWorkspace {
		return p.ws.Dir(), nil, nil, []string{p.ws.Dir()}, writable, nil
	}
	scope, err = newWriteScopeMatcher(cmd.WriteScope)
	if err != nil {
		return "", nil, nil, nil, nil, err
	}
	cp, err = copyWorkspaceScoped(p.ws, cmd.WriteScope)
	if err != nil {
		return "", nil, nil, nil, nil, err
	}
	return cp.dir, cp, scope, nil, append(writable, cp.dir), nil
}

func pluginRunEnv(plug *plugins.Plugin, pluginRoot, runDir, outDir string, extra []string) []string {
	return append([]string{
		"BLITZ_PLUGIN_PROTOCOL=" + plugins.CLIProtocol,
		"BLITZ_PLUGIN_NAME=" + plug.Name,
		"BLITZ_PLUGIN_VERSION=" + plug.Version,
		"BLITZ_PLUGIN_ROOT=" + pluginRoot,
		"BLITZ_WORKSPACE_DIR=" + runDir,
		"BLITZ_OUTPUT_DIR=" + outDir,
	}, extra...)
}

func encodePluginStdin(command string, args []string, runDir, pluginRoot string) ([]byte, error) {
	if args == nil {
		args = []string{}
	}
	return json.Marshal(pluginCLIStdin{
		Protocol:   plugins.CLIProtocol,
		Command:    command,
		Args:       args,
		Workspace:  runDir,
		PluginRoot: pluginRoot,
	})
}

func (p *PluginCLI) buildCLIResult(sandbox string, cmd plugins.CLICommand, outDir string, runRes ScriptResult, stdoutBuf, stderrBuf *cappedBuffer) *PluginCLIResult {
	rawStdout := stdoutBuf.String()
	envelope := parsePluginEnvelope(outDir, rawStdout, stdoutBuf.Truncated())
	if envelope != nil {
		p.scrubEnvelope(envelope)
	}
	return &PluginCLIResult{
		ExitCode:    runRes.ExitCode,
		Stdout:      p.scrub(rawStdout),
		Stderr:      p.scrub(stderrBuf.String()),
		TimedOut:    runRes.TimedOut,
		Sandbox:     sandbox,
		Envelope:    envelope,
		NeedsReload: cmd.ReloadWorkspace || (envelope != nil && envelope.Reload),
	}
}

func (p *PluginCLI) prepareRuntime(ctx context.Context, box ScriptBox, pluginRoot string, plug *plugins.Plugin, liveHash string, cmd plugins.CLICommand) (argv, readOnly, extraEnv []string, err error) {
	cli := plug.CLI
	switch cli.Runtime {
	case plugins.RuntimePython:
		basePython, err := p.resolvePython(ctx, box, cli.Python)
		if err != nil {
			return nil, nil, nil, err
		}
		env, err := p.envs.Ensure(ctx, box, basePython, "plugin:"+plug.Name, cli.Dependencies)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("preparing python environment for plugin %q: %w", plug.Name, err)
		}
		entry := filepath.Join(pluginRoot, filepath.FromSlash(cli.Entrypoint))
		readOnly = append([]string{pluginRoot, env.Dir}, MountsFor(basePython)...)
		return []string{env.Interpreter(), entry, cmd.Name}, readOnly, []string{"PYTHONDONTWRITEBYTECODE=1", "PYTHONNOUSERSITE=1"}, nil

	case plugins.RuntimeGo:
		binPath, binDir, err := p.resolveGoBinary(ctx, pluginRoot, plug, liveHash, cmd.Network)
		if err != nil {
			return nil, nil, nil, err
		}
		readOnly = []string{pluginRoot}
		if binDir != "" && binDir != pluginRoot {
			readOnly = append(readOnly, binDir)
		}
		return []string{binPath, cmd.Name}, readOnly, nil, nil

	default:
		return nil, nil, nil, fmt.Errorf("unsupported plugin CLI runtime %q", cli.Runtime)
	}
}

func (p *PluginCLI) resolvePython(ctx context.Context, box ScriptBox, spec string) (string, error) {
	system, err := SystemPython()
	if err != nil {
		return "", err
	}
	if spec == "" {
		return system, nil
	}
	v, err := pythonVersion(system)
	if err != nil {
		return "", err
	}
	ok, err := satisfies(v, spec)
	if err != nil || ok {
		return system, err
	}
	uv, err := findUV()
	if err != nil {
		return "", fmt.Errorf("plugin needs Python %s and system Python is %s: install uv to use a managed interpreter", spec, versionString(v))
	}
	if managed := uvFind(ctx, uv, spec); managed != "" {
		return managed, nil
	}
	if err := uvInstall(ctx, box, uv, spec); err != nil {
		return "", err
	}
	if managed := uvFind(ctx, uv, spec); managed != "" {
		return managed, nil
	}
	return "", fmt.Errorf("uv installed Python %s but could not locate it", spec)
}

func verifyPluginIntegrity(pluginRoot, expectedHash string) (string, error) {
	if plugins.HasSymlink(pluginRoot) {
		return "", errors.New("plugin directory contains a symbolic link (PLG-45)")
	}
	liveHash, err := plugins.Hash(pluginRoot)
	if err != nil {
		return "", fmt.Errorf("hashing plugin directory: %w", err)
	}
	if expectedHash != "" && liveHash != expectedHash {
		return "", fmt.Errorf("plugin hash mismatch: expected %s, got %s", expectedHash, liveHash)
	}
	return liveHash, nil
}

func parsePluginEnvelope(outDir, rawStdout string, truncated bool) *PluginCLIEnvelope {
	resultPath := filepath.Join(outDir, "result.json")
	if f, err := os.Open(resultPath); err == nil {
		data, rerr := io.ReadAll(io.LimitReader(f, pluginOutputLimit))
		_ = f.Close()
		if rerr == nil {
			if env := decodePluginEnvelope(data); env != nil {
				return env
			}
		}
	}
	if truncated {
		return nil
	}
	trimmed := strings.TrimSpace(rawStdout)
	if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
		return decodePluginEnvelope([]byte(trimmed))
	}
	return nil
}

func decodePluginEnvelope(data []byte) *PluginCLIEnvelope {
	var env PluginCLIEnvelope
	if err := json.Unmarshal(data, &env); err != nil || env.Protocol != plugins.CLIProtocol {
		return nil
	}
	return &env
}

func (p *PluginCLI) scrub(s string) string {
	if p == nil {
		return s
	}
	return p.redactor.String(s)
}

func (p *PluginCLI) scrubEnvelope(env *PluginCLIEnvelope) {
	if p == nil || env == nil {
		return
	}
	env.Status = p.scrub(env.Status)
	env.Message = p.scrub(env.Message)
	env.NextPrompt = p.scrub(env.NextPrompt)
	for i, a := range env.Artifacts {
		env.Artifacts[i] = p.scrub(a)
	}
}
