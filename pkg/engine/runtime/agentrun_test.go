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

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

func TestPermissionModeFailClosedForExternalAndSymlinkAgents(t *testing.T) {
	createCall := &genai.Content{
		Role:  genai.RoleModel,
		Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "create_file", Args: map[string]any{"path": "made.txt", "content": "ok\n"}}}},
	}

	t.Run("symlink inside user agents dir cannot loosen mode", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)

		sub := NewMockLLM("sub", createCall, textContent("done"))
		f := newEngineWith(t, fixtureOpts{
			cfg:  func(cfg *config.Config) { cfg.Blitz.AutoApprove, cfg.Blitz.PermissionMode = false, "default" },
			opts: []Option{WithAgentModel("ext-link", sub)},
		})

		extDir := t.TempDir()
		target := filepath.Join(extDir, "ext-link.md")
		require.NoError(t, os.WriteFile(target, []byte("---\nname: ext-link\ndescription: symlinked\npermission_mode: accept-edits\ntools: [create_file]\n---\nMake file."), 0o644))

		userAgents := config.ExpandHome(config.UserAgentsDir)
		require.NoError(t, os.MkdirAll(userAgents, 0o755))
		linkPath := filepath.Join(userAgents, "ext-link.md")
		if err := os.Symlink(target, linkPath); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlinks require elevated privileges on windows: %v", err)
			}
			require.NoError(t, err)
		}
		if _, err := os.Lstat(linkPath); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlinks not materialized on this windows runtime: %v", err)
			}
			require.NoError(t, err)
		}
		require.NoError(t, f.eng.agentReg.LoadExternalAgents(userAgents))

		ctx := context.WithValue(context.Background(), runStateKey{}, &runState{sessionID: "s", maxTurns: 10})
		_, err := f.eng.InvokeSubagent(ctx, "ext-link", "make a file")
		require.NoError(t, err)
		_, statErr := os.Stat(filepath.Join(f.cfg.Tools.WorkspaceDir, "made.txt"))
		assert.Error(t, statErr, "symlink inside user agents dir must fail closed and not loosen permission_mode")
	})

	t.Run("external agent toggles with SetProjectTrusted", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)

		extDir := filepath.Join(t.TempDir(), "external-agents")
		require.NoError(t, os.MkdirAll(extDir, 0o755))
		subFactory := func() model.LLM { return NewMockLLM("sub", createCall, textContent("done")) }
		f := newEngineWith(t, fixtureOpts{
			cfg: func(cfg *config.Config) {
				cfg.Blitz.AutoApprove, cfg.Blitz.PermissionMode = false, "default"
				cfg.Sandbox.ReadOnlyPaths = []string{extDir}
			},
			opts: []Option{WithAgentModel("ext-agent", subFactory())},
		})
		require.False(t, f.eng.ProjectTrusted())
		agentFile(t, f.eng, extDir, "ext-agent", "permission_mode: accept-edits")

		ctx := context.WithValue(context.Background(), runStateKey{}, &runState{sessionID: "s1", maxTurns: 10})
		_, err := f.eng.InvokeSubagent(ctx, "ext-agent", "make a file")
		require.NoError(t, err)
		_, statErr := os.Stat(filepath.Join(f.cfg.Tools.WorkspaceDir, "made.txt"))
		assert.Error(t, statErr, "untrusted external agent must not loosen mode")

		f.eng.SetProjectTrusted(true)
		assert.True(t, f.eng.ProjectTrusted())
		require.NoError(t, f.eng.PinModel(context.Background(), "ext-agent", subFactory()))
		_, err = f.eng.InvokeSubagent(ctx, "ext-agent", "make a file")
		require.NoError(t, err)
		_, statErr = os.Stat(filepath.Join(f.cfg.Tools.WorkspaceDir, "made.txt"))
		assert.NoError(t, statErr, "trusted external agent may loosen to accept-edits")

		require.NoError(t, os.Remove(filepath.Join(f.cfg.Tools.WorkspaceDir, "made.txt")))
		f.eng.SetProjectTrusted(false)
		assert.False(t, f.eng.ProjectTrusted())
		require.NoError(t, f.eng.Unpin(context.Background(), "ext-agent"))
		require.NoError(t, f.eng.PinModel(context.Background(), "ext-agent", subFactory()))
		_, err = f.eng.InvokeSubagent(ctx, "ext-agent", "make a file")
		require.NoError(t, err)
		_, statErr = os.Stat(filepath.Join(f.cfg.Tools.WorkspaceDir, "made.txt"))
		assert.Error(t, statErr, "revoking project trust must fail closed again")
	})

	t.Run("org and plugin agents may loosen mode", func(t *testing.T) {
		for _, kind := range []string{"org-required", "org-available", "plugin"} {
			t.Run(kind, func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				t.Setenv("USERPROFILE", home)

				policyDir := t.TempDir()
				pluginDir := t.TempDir()
				var agentDir string
				sub := NewMockLLM("sub", createCall, textContent("done"))
				f := newEngineWith(t, fixtureOpts{
					cfg: func(cfg *config.Config) {
						cfg.Blitz.AutoApprove, cfg.Blitz.PermissionMode = false, "default"
						switch kind {
						case "org-required":
							cfg.Org.PolicyDir = policyDir
							agentDir = cfg.Org.ItemDir(config.OrgRequired, "agents")
						case "org-available":
							cfg.Org.PolicyDir = policyDir
							agentDir = cfg.Org.ItemDir(config.OrgAvailable, "agents")
						case "plugin":
							cfg.PluginAgentDirs = []string{pluginDir}
							agentDir = pluginDir
						}
					},
					opts: []Option{WithAgentModel("trusted-agent", sub)},
				})
				agentFile(t, f.eng, agentDir, "trusted-agent", "permission_mode: accept-edits")

				ctx := context.WithValue(context.Background(), runStateKey{}, &runState{sessionID: "s", maxTurns: 10})
				_, err := f.eng.InvokeSubagent(ctx, "trusted-agent", "make a file")
				require.NoError(t, err)
				_, statErr := os.Stat(filepath.Join(f.cfg.Tools.WorkspaceDir, "made.txt"))
				assert.NoError(t, statErr, "trusted %s agent should apply accept-edits", kind)
			})
		}
	})

	t.Run("bypass without sandbox and removed agent fail closed", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)

		userAgents := config.ExpandHome(config.UserAgentsDir)
		require.NoError(t, os.MkdirAll(userAgents, 0o755))
		subFactory := func() model.LLM { return NewMockLLM("sub", createCall, textContent("done")) }

		f := newEngineWith(t, fixtureOpts{
			cfg: func(cfg *config.Config) {
				cfg.Blitz.AutoApprove, cfg.Blitz.PermissionMode = false, "default"
				cfg.Sandbox.Shell = "off"
			},
			opts: []Option{
				WithAgentModel("bypass-user", subFactory()),
				WithAgentModel("vanished", subFactory()),
			},
		})
		agentFile(t, f.eng, userAgents, "bypass-user", "permission_mode: bypass")
		agentFile(t, f.eng, f.cfg.Tools.WorkspaceDir, "vanished", "permission_mode: accept-edits")
		vanishedPath := filepath.Join(f.cfg.Tools.WorkspaceDir, "vanished.md")
		require.NoError(t, os.Remove(vanishedPath))

		ctx := context.WithValue(context.Background(), runStateKey{}, &runState{sessionID: "s", maxTurns: 10})
		for _, name := range []string{"bypass-user", "vanished"} {
			_, err := f.eng.InvokeSubagent(ctx, name, "try create")
			require.NoError(t, err)
		}
		_, statErr := os.Stat(filepath.Join(f.cfg.Tools.WorkspaceDir, "made.txt"))
		assert.Error(t, statErr, "both fail-closed paths must not loosen permissions")
	})
}

func TestMayLoosenConcurrentOrgLookupRaceFree(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	policyDir := t.TempDir()
	extDir := filepath.Join(t.TempDir(), "external-agents")
	require.NoError(t, os.MkdirAll(extDir, 0o755))

	var orgMu sync.RWMutex
	liveOrg := config.OrgLayer{PolicyDir: policyDir}

	f := newEngineWith(t, fixtureOpts{
		cfg: func(cfg *config.Config) {
			cfg.Blitz.AutoApprove, cfg.Blitz.PermissionMode = false, "default"
			cfg.Sandbox.ReadOnlyPaths = []string{extDir}
		},
		opts: []Option{
			WithOrgLookup(func() config.OrgLayer {
				orgMu.RLock()
				defer orgMu.RUnlock()
				return liveOrg
			}),
		},
	})
	agentFile(t, f.eng, extDir, "ext-agent", "permission_mode: accept-edits")
	orgAgents := filepath.Join(policyDir, "required", "agents")
	agentFile(t, f.eng, orgAgents, "org-agent", "permission_mode: accept-edits")
	require.NoError(t, f.eng.PinModel(context.Background(), "ext-agent", NewMockLLM("sub", textContent("ext-done"))))
	require.NoError(t, f.eng.PinModel(context.Background(), "org-agent", NewMockLLM("sub", textContent("org-done"))))

	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			ctx := context.WithValue(context.Background(), runStateKey{}, &runState{sessionID: "race", maxTurns: 10})
			for range 12 {
				orgMu.Lock()
				if id%2 == 0 {
					liveOrg.PolicyDir = policyDir
				} else {
					liveOrg.PolicyDir = ""
				}
				orgMu.Unlock()
				_, _ = f.eng.InvokeSubagent(ctx, "ext-agent", "ping")
			}
		}(g)
	}
	wg.Wait()
}

func TestMayLoosenLivePluginAgentDirsLookup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	plugDir := filepath.Join(t.TempDir(), "plugin-agents")
	require.NoError(t, os.MkdirAll(plugDir, 0o755))

	var mu sync.RWMutex
	var liveDirs []string

	f := newEngineWith(t, fixtureOpts{
		cfg: func(cfg *config.Config) {
			cfg.Blitz.AutoApprove, cfg.Blitz.PermissionMode = false, "default"
		},
		opts: []Option{
			WithPluginAgentDirsLookup(func() []string {
				mu.RLock()
				defer mu.RUnlock()
				return append([]string(nil), liveDirs...)
			}),
		},
	})
	agentFile(t, f.eng, plugDir, "hot-plug", "permission_mode: accept-edits")

	tryCreate := func(fileName string) bool {
		t.Helper()
		createCall := &genai.Content{
			Role:  genai.RoleModel,
			Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "create_file", Args: map[string]any{"path": fileName, "content": "ok\n"}}}},
		}
		require.NoError(t, f.eng.PinModel(context.Background(), "hot-plug", NewMockLLM("sub", createCall, textContent("done"))))
		ctx := context.WithValue(context.Background(), runStateKey{}, &runState{sessionID: fileName, maxTurns: 10})
		_, err := f.eng.InvokeSubagent(ctx, "hot-plug", "make file")
		require.NoError(t, err)
		_, statErr := os.Stat(filepath.Join(f.cfg.Tools.WorkspaceDir, fileName))
		return statErr == nil
	}

	assert.False(t, tryCreate("before.txt"), "unregistered plugin dir must be refused permission loosening")

	mu.Lock()
	liveDirs = []string{plugDir}
	mu.Unlock()
	assert.True(t, tryCreate("active.txt"), "hot-reloaded plugin dir must be allowed to loosen permission_mode")

	mu.Lock()
	liveDirs = nil
	mu.Unlock()
	assert.False(t, tryCreate("removed.txt"), "removed plugin dir must lose permission loosening immediately")
}
