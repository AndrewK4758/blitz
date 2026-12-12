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
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
)

func openWorkspaceInDir(t *testing.T, home, wsDir string, mutate func(*config.Config), opts Options) (*Workspace, *[]string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MODENV_PREFIX", "")
	cfgDir := filepath.Join(home, ".blitz")
	require.NoError(t, os.MkdirAll(cfgDir, 0o755))
	if mutate != nil {
		pre := config.DefaultConfig()
		pre.Dir = cfgDir
		pre.Tools.WorkspaceDir = wsDir
		mutate(pre)
	}
	cfg, err := config.LoadWorkspace(cfgDir, wsDir)
	require.NoError(t, err)
	cfg.Dir = cfgDir
	cfg.Tools.WorkspaceDir = wsDir
	cfg.Session.StorageDir = filepath.Join(home, "sessions")
	cfg.Tools.ApprovalsFile = filepath.Join(home, "approvals.json")
	cfg.Blitz.PermissionMode = "default"
	var mu sync.Mutex
	var warnings []string
	origWarn := opts.Warn
	opts.Warn = func(msg string) {
		mu.Lock()
		warnings = append(warnings, msg)
		mu.Unlock()
		if origWarn != nil {
			origWarn(msg)
		}
	}
	if opts.Model == nil {
		opts.Model = runtime.NewMockLLM("gemini-3.8-flash")
	}
	if opts.NewModel == nil {
		opts.NewModel = mockModels
	}
	w, err := Open(context.Background(), cfg, opts)
	require.NoError(t, err)
	t.Cleanup(func() { w.Close() })
	return w, &warnings
}

func skillByName(t *testing.T, w *Workspace, name string) api.SkillInfo {
	t.Helper()
	for _, s := range w.ListSkills() {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("skill %q not found", name)
	return api.SkillInfo{}
}

func TestExternalSkillScriptBlockedWithoutProjectConfigAndTrustsLive(t *testing.T) {
	base := evalTempRoot(t)
	home := filepath.Join(base, "home")
	primary := filepath.Join(base, "primary")
	extDir := filepath.Join(base, "ext-scripts")
	require.NoError(t, os.MkdirAll(primary, 0o755))
	require.NoError(t, os.MkdirAll(extDir, 0o755))

	writeTestFile(t, extDir, ".agents/skills/ext-script/SKILL.md", "---\nname: ext-script\ndescription: has script\nscripts:\n  - name: check\n    language: python\n    relative_path: scripts/check.py\n---\nRun check.\n")
	writeTestFile(t, extDir, ".agents/skills/ext-script/scripts/check.py", "print(\"ok\")\n")

	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MODENV_PREFIX", "")
	cfg := config.DefaultConfig()
	cfg.Dir = filepath.Join(home, ".blitz")
	require.NoError(t, os.MkdirAll(cfg.Dir, 0o700))
	cfg.Tools.WorkspaceDir = primary
	cfg.Session.StorageDir = filepath.Join(home, "sessions")
	cfg.Tools.ApprovalsFile = filepath.Join(home, "approvals.json")
	cfg.Blitz.PermissionMode = "default"
	cfg.Sandbox.ReadOnlyPaths = []string{extDir}
	require.Nil(t, cfg.Project, "precondition: no Project loaded on cfg")

	w, err := Open(context.Background(), cfg, Options{Model: runtime.NewMockLLM("gemini-3.8-flash"), NewModel: mockModels})
	require.NoError(t, err)
	t.Cleanup(func() { w.Close() })
	assert.Equal(t, api.TrustNone, w.ProjectSettings().State, "ReviewProject state stays TrustNone when cfg.Project == nil")

	sk := skillByName(t, w, "ext-script")
	assert.NotEmpty(t, sk.Hash)
	assert.NotEmpty(t, sk.Blocked)
	assert.Contains(t, strings.Join(sk.Blocked, "\n"), "blitz trust")

	// Trust via HashTrust and refresh policy live without reopening workspace.
	require.NoError(t, skillTrust(w.settings()).Trust(sk.Dir, sk.Hash))
	w.RefreshSkillPolicy()

	skAfter := skillByName(t, w, "ext-script")
	assert.Empty(t, skAfter.Blocked, "reviewed external skill script must unblock live")
	assert.False(t, skAfter.NeedsReview)
}

func TestReviewAndTrustProjectCoversExternalSkillScripts(t *testing.T) {
	base := evalTempRoot(t)
	home := filepath.Join(base, "home")
	primary := filepath.Join(base, "primary")
	extDir := filepath.Join(base, "ext-tools")
	require.NoError(t, os.MkdirAll(primary, 0o755))
	require.NoError(t, os.MkdirAll(extDir, 0o755))

	writeTestFile(t, primary, ".blitz/settings.toml", "[hooks]\nStop = [{command = \"echo ok\"}]\n")
	writeTestFile(t, extDir, ".agents/skills/ext-runner/SKILL.md", "---\nname: ext-runner\ndescription: ext script skill\nscripts:\n  - name: run\n    language: python\n    relative_path: scripts/run.py\n---\nBody.\n")
	writeTestFile(t, extDir, ".agents/skills/ext-runner/scripts/run.py", "print(\"hi\")\n")

	cfgDir := filepath.Join(home, ".blitz")
	extFO := filepath.Join(base, "ext-fo")
	require.NoError(t, os.MkdirAll(extFO, 0o755))
	_, _, err := config.AddExternalDirWithContext(cfgDir, primary, extDir, config.ModeReadOnly, true)
	require.NoError(t, err)
	_, _, err = config.AddExternalDirWithContext(cfgDir, primary, extFO, config.ModeReadOnly, false)
	require.NoError(t, err)

	cfg, err := config.LoadWorkspace(cfgDir, primary)
	require.NoError(t, err)
	cfg.Dir = cfgDir
	cfg.Tools.WorkspaceDir = primary
	rev, err := ReviewProject(cfg)
	require.NoError(t, err)
	assert.NotEmpty(t, rev.Hash)
	assert.ErrorIs(t, TrustProject(cfg, "stale-hash", true), api.ErrProjectChanged)
	var sawExt bool
	for _, it := range rev.Pending {
		if it.Kind == "skill_scripts" && it.Key == "ext-runner" {
			sawExt = true
		}
	}
	assert.True(t, sawExt, "ReviewProject should include external context skill scripts")

	w, _ := openWorkspaceInDir(t, home, primary, nil, Options{})
	assert.False(t, w.engine.ProjectTrusted())
	sk := skillByName(t, w, "ext-runner")
	assert.NotEmpty(t, sk.Blocked)

	require.NoError(t, w.TrustProject(rev.Hash, true))
	assert.Equal(t, api.TrustTrusted, w.ProjectSettings().State)
	assert.True(t, w.engine.ProjectTrusted())
	skTrusted := skillByName(t, w, "ext-runner")
	assert.Empty(t, skTrusted.Blocked)
	require.NoError(t, TrustProject(cfg, rev.Hash, true))
}

func TestReloadExternalContextLiveAndBusy(t *testing.T) {
	base := evalTempRoot(t)
	home := filepath.Join(base, "home")
	primary := filepath.Join(base, "primary")
	extDir := filepath.Join(base, "ext-specs")
	require.NoError(t, os.MkdirAll(primary, 0o755))
	require.NoError(t, os.MkdirAll(extDir, 0o755))

	writeTestFile(t, extDir, ".agents/skills/spec-skill/SKILL.md", "---\nname: spec-skill\ndescription: from specs\n---\nSpec instructions\n")
	writeTestFile(t, extDir, ".agents/agents/spec-agent.md", "---\nname: spec-agent\ndescription: spec reviewer\n---\nReview specs.\n")
	writeTestFile(t, extDir, ".agents/commands/spec-cmd.md", "---\ndescription: spec cmd\n---\nRun spec command $ARGUMENTS\n")
	writeTestFile(t, extDir, ".agents/rules/spec-rule.md", "---\npaths: [\"**/*.go\"]\n---\nCheck spec rule.\n")
	writeTestFile(t, extDir, "AGENTS.md", "External spec memory.")

	cfgDir := filepath.Join(home, ".blitz")
	extFO := filepath.Join(base, "ext-fo")
	require.NoError(t, os.MkdirAll(extFO, 0o755))
	_, _, err := config.AddExternalDirWithContext(cfgDir, primary, extDir, config.ModeReadOnly, true)
	require.NoError(t, err)
	_, _, err = config.AddExternalDirWithContext(cfgDir, primary, extFO, config.ModeReadOnly, false)
	require.NoError(t, err)

	var listenerCalls sync.Mutex
	notified := 0
	w, _ := openWorkspaceInDir(t, home, primary, nil, Options{})
	stopWatch := w.OnSettingsChanged(func() {
		listenerCalls.Lock()
		notified++
		listenerCalls.Unlock()
	})
	defer stopWatch()

	assert.Len(t, w.ExternalAgentDirs(), 1)
	assert.Equal(t, "spec-skill", skillByName(t, w, "spec-skill").Name)
	_, hasAgent := w.agents.Get("spec-agent")
	assert.True(t, hasAgent)
	assert.Contains(t, w.instructions(), "External spec memory.")

	// Toggle include_context = false -> ReloadExternalContext removes external context live without reopen.
	_, _, err = config.UpdateExternalDirWithOptions(cfgDir, primary, extDir, config.ExternalDirUpdate{
		Mode:           config.ModeReadOnly,
		IncludeContext: new(false),
	})
	require.NoError(t, err)

	needsReopen, err := w.ReloadExternalContext(context.Background())
	require.NoError(t, err)
	assert.False(t, needsReopen)
	assert.Empty(t, w.ExternalAgentDirs())
	_, hasAgent = w.agents.Get("spec-agent")
	assert.False(t, hasAgent, "external agent should unload when switched to files-only")
	for _, sk := range w.ListSkills() {
		assert.NotEqual(t, "spec-skill", sk.Name)
	}
	assert.NotContains(t, w.instructions(), "External spec memory.")
	listenerCalls.Lock()
	assert.Equal(t, 1, notified)
	listenerCalls.Unlock()

	// Concurrent reloads/reads under race detector while toggling back on.
	_, _, err = config.UpdateExternalDirWithOptions(cfgDir, primary, extDir, config.ExternalDirUpdate{
		Mode:           config.ModeReadOnly,
		IncludeContext: new(true),
	})
	require.NoError(t, err)

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		_, _ = w.ReloadExternalContext(context.Background())
	}()
	go func() {
		defer wg.Done()
		_, _ = w.ReloadMemory(context.Background())
	}()
	go func() {
		defer wg.Done()
		w.RefreshAgents(context.Background())
	}()
	wg.Wait()

	// Ensure final enabled state is applied.
	needsReopen, err = w.ReloadExternalContext(context.Background())
	require.NoError(t, err)
	assert.False(t, needsReopen)
	_, hasAgent = w.agents.Get("spec-agent")
	assert.True(t, hasAgent, "external agent should reload when include_context restored")
	assert.Equal(t, "spec-skill", skillByName(t, w, "spec-skill").Name)

	// In-flight turn refuses live reload cleanly and requests reopen.
	w.Close()
	held := &heldModel{release: make(chan struct{})}
	t.Cleanup(held.open)
	wBusy, _ := openWorkspaceInDir(t, home, primary, nil, Options{Model: held})
	sid := newSession(t, wBusy).ID
	done := make(chan error, 1)
	go func() {
		_, rerr := wBusy.Run(context.Background(), sid, api.Turn{Text: "busy"}, nil)
		done <- rerr
	}()
	require.Eventually(t, wBusy.ContextBusy, 5*time.Second, 10*time.Millisecond)
	needsReopen, err = wBusy.ReloadExternalContext(context.Background())
	assert.NoError(t, err)
	assert.True(t, needsReopen)
	held.open()
	require.NoError(t, <-done)
	assert.False(t, wBusy.ContextBusy())
}

func TestWarnPinLoadFailuresCollapsesDuplicates(t *testing.T) {
	base := evalTempRoot(t)
	home, primary, extDir, extFO := filepath.Join(base, "home"), filepath.Join(base, "primary"), filepath.Join(base, "ext-agents"), filepath.Join(base, "ext-fo")
	for _, d := range []string{primary, extDir, extFO} {
		require.NoError(t, os.MkdirAll(d, 0o755))
	}
	writeTestFile(t, extDir, ".agents/agents/alpha.md", "---\nname: alpha\ndescription: a\ndefault_model: missing-pin\n---\nA\n")
	writeTestFile(t, extDir, ".agents/agents/beta.md", "---\nname: beta\ndescription: b\ndefault_model: missing-pin\n---\nB\n")
	writeTestFile(t, extDir, ".agents/agents/solo.md", "---\nname: solo\ndescription: s\ndefault_model: other-pin\n---\nS\n")

	cfgDir := filepath.Join(home, ".blitz")
	_, _, err := config.AddExternalDirWithContext(cfgDir, primary, extDir, config.ModeReadOnly, true)
	require.NoError(t, err)
	_, _, err = config.AddExternalDirWithContext(cfgDir, primary, extFO, config.ModeReadOnly, false)
	require.NoError(t, err)

	_, warnings := openWorkspaceInDir(t, home, primary, nil, Options{
		NewModel: func(ctx context.Context, cfg *config.Config, name string) (model.LLM, error) {
			if name == "missing-pin" || name == "other-pin" {
				return nil, errors.New("not configured")
			}
			return mockModels(ctx, cfg, name)
		},
	})
	joined := strings.Join(*warnings, "\n")
	assert.Contains(t, joined, "alpha, beta are pinned to missing-pin")
	assert.Contains(t, joined, "solo is pinned to other-pin")
	assert.NotContains(t, joined, "alpha is pinned to missing-pin")
}

func TestReloadExternalContextPinsAndErrors(t *testing.T) {
	base := evalTempRoot(t)
	home, primary, extDir := filepath.Join(base, "home"), filepath.Join(base, "primary"), filepath.Join(base, "ext-pins")
	for _, d := range []string{primary, extDir} {
		require.NoError(t, os.MkdirAll(d, 0o755))
	}
	writeTestFile(t, extDir, ".agents/agents/good.md", "---\nname: good\ndescription: g\ndefault_model: ok-pin\n---\nG\n")
	writeTestFile(t, extDir, ".agents/agents/bad.md", "---\nname: bad\ndescription: b\ndefault_model: fail-pin\n---\nB\n")
	writeTestFile(t, extDir, ".agents/agents/bad2.md", "---\nname: bad2\ndescription: b2\ndefault_model: fail-pin\n---\nB2\n")

	cfgDir := filepath.Join(home, ".blitz")
	_, _, err := config.AddExternalDirWithContext(cfgDir, primary, extDir, config.ModeReadOnly, false)
	require.NoError(t, err)

	w, warnings := openWorkspaceInDir(t, home, primary, nil, Options{
		NewModel: func(ctx context.Context, cfg *config.Config, name string) (model.LLM, error) {
			if name == "fail-pin" {
				return nil, errors.New("bad pin")
			}
			return mockModels(ctx, cfg, name)
		},
	})
	assert.Empty(t, *warnings)

	_, _, err = config.UpdateExternalDirWithOptions(cfgDir, primary, extDir, config.ExternalDirUpdate{IncludeContext: new(true)})
	require.NoError(t, err)
	needsReopen, err := w.ReloadExternalContext(context.Background())
	require.NoError(t, err)
	assert.False(t, needsReopen)
	assert.Contains(t, strings.Join(*warnings, "\n"), "bad, bad2 are pinned to fail-pin")

	_, _, err = config.UpdateExternalDirWithOptions(cfgDir, primary, extDir, config.ExternalDirUpdate{IncludeContext: new(false)})
	require.NoError(t, err)
	_, err = w.ReloadExternalContext(context.Background())
	require.NoError(t, err)

	wsToml := filepath.Join(config.WorkspaceSettingsDir(cfgDir, primary), ".env.toml")
	require.NoError(t, os.WriteFile(wsToml, []byte("[sandbox\nbroken"), 0o600))
	needsReopen, err = w.ReloadExternalContext(context.Background())
	require.Error(t, err)
	assert.False(t, needsReopen)
}

func TestConcurrentReloadAndTrustReadsRaceFree(t *testing.T) {
	base := evalTempRoot(t)
	home, primary, extDir := filepath.Join(base, "home"), filepath.Join(base, "primary"), filepath.Join(base, "ext-race")
	require.NoError(t, os.MkdirAll(primary, 0o755))
	require.NoError(t, os.MkdirAll(extDir, 0o755))
	writeTestFile(t, primary, ".blitz/settings.toml", "model = \"gpt-4o\"\n")
	writeTestFile(t, extDir, "AGENTS.md", "Ext\n")

	_, _, err := config.AddExternalDirWithContext(filepath.Join(home, ".blitz"), primary, extDir, config.ModeReadOnly, true)
	require.NoError(t, err)
	w, _ := openWorkspaceInDir(t, home, primary, nil, Options{TrustProject: true})
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				if id%2 == 0 {
					w.RefreshSkillPolicy()
					if i%4 == 0 {
						_, _ = w.ReloadExternalContext(context.Background())
					}
				} else {
					_ = w.LanguageTrusted()
					_ = w.ProjectSettings()
					_ = w.ConnectorCatalog()
				}
			}
		}(g)
	}
	wg.Wait()
}
