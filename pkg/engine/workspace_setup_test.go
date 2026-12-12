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
	"testing"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkspaceSetupUncoveredBranches(t *testing.T) {
	t.Run("openRegistries warnings and worker policy problems", func(t *testing.T) {
		dir := t.TempDir()
		cfg := config.DefaultConfig()
		cfg.Warnings = []string{"test-config-warning"}
		cfg.Workers.Policy.DefaultTimeout = "not-a-duration"

		// Create an unreadable/bad agent file in the workspace's .blitz/agents dir.
		agentDir := filepath.Join(dir, ".blitz", "agents")
		require.NoError(t, os.MkdirAll(agentDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(agentDir, "bad.md"), []byte("---\ninvalid: [yaml\n---\n"), 0o600))

		w := &Workspace{}
		var warnings []string
		err := w.openRegistries(cfg, dir, nil, nil, func(msg string) {
			warnings = append(warnings, msg)
		})
		require.NoError(t, err)
		assert.Contains(t, warnings, "test-config-warning")
		assert.GreaterOrEqual(t, len(warnings), 2)
	})

	t.Run("loadPlugins default store and plugin agent/skill errors", func(t *testing.T) {
		dir := t.TempDir()
		cfg := config.DefaultConfig()
		cfg.Skills.Enabled = true

		// Create a bad agent file in PluginAgentDirs to trigger LoadExternalAgents error.
		badAgentDir := filepath.Join(dir, "bad-agents")
		require.NoError(t, os.MkdirAll(badAgentDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(badAgentDir, "bad.md"), []byte("---\ninvalid: [yaml\n---\n"), 0o600))
		cfg.PluginAgentDirs = []string{badAgentDir}

		// Create a plugin in a temp store that contributes a skill path so len(cfg.Skills.Paths) increases.
		// Using an unreadable/empty settingsDir makes settingsDir(cfg) == "" (plugins.Default()).
		w := &Workspace{}
		var warnings []string
		require.NoError(t, w.openRegistries(cfg, dir, nil, nil, func(msg string) {
			warnings = append(warnings, msg)
		}))

		w.loadPlugins(cfg, nil, func(msg string) {
			warnings = append(warnings, msg)
		})
		assert.NotNil(t, w.pluginStore)
		assert.NotEmpty(t, warnings)
	})
}

func TestWorkspaceSetupHelpers(t *testing.T) {
	t.Run("ModelErrorSummary strips secondary lines", func(t *testing.T) {
		cfg := config.DefaultConfig()
		got := ModelErrorSummary(errors.New("first line\nsecond line"), cfg)
		assert.Equal(t, "first line", got)
	})

	t.Run("FindBrowser returns error for missing path", func(t *testing.T) {
		_, err := FindBrowser(filepath.Join(t.TempDir(), "no-such-browser"))
		require.Error(t, err)
	})

	t.Run("Open fails for nonexistent workspace directory", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		cfg := config.DefaultConfig()
		cfg.Tools.WorkspaceDir = filepath.Join(t.TempDir(), "does-not-exist")
		cfg.Session.StorageDir = t.TempDir()
		_, err := Open(context.Background(), cfg, Options{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid workspace directory")
	})

	t.Run("Open warns on bad CAFile, bypass without sandbox, and missing plugin", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("MODENV_PREFIX", "")
		t.Chdir(t.TempDir())
		cfg := config.DefaultConfig()
		cfg.Tools.WorkspaceDir = t.TempDir()
		cfg.Session.StorageDir = t.TempDir()
		cfg.Tools.ApprovalsFile = filepath.Join(t.TempDir(), "a.json")
		cfg.Network.CAFile = filepath.Join(t.TempDir(), "missing.pem")
		cfg.Sandbox.Shell = "off"
		cfg.Blitz.PermissionMode = "bypass"
		cfg.Plugins.Enable = []string{"not-installed-plugin"}

		var warnings []string
		llm := runtime.NewMockLLM("gemini-3.8-flash")
		w, err := Open(context.Background(), cfg, Options{
			Model:    llm,
			NewModel: mockModels,
			Warn:     func(msg string) { warnings = append(warnings, msg) },
		})
		require.NoError(t, err)
		t.Cleanup(func() { w.Close() })

		joined := ""
		for _, msg := range warnings {
			joined += msg + "\n"
		}
		assert.Contains(t, joined, "not-installed-plugin")
		assert.GreaterOrEqual(t, len(warnings), 3)
	})

	t.Run("Open fails when tools.NewRegistry rejects permission mode", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("MODENV_PREFIX", "")
		t.Chdir(t.TempDir())
		cfg := config.DefaultConfig()
		cfg.Tools.WorkspaceDir = t.TempDir()
		cfg.Session.StorageDir = t.TempDir()
		cfg.Blitz.PermissionMode = "yolo"

		_, err := Open(context.Background(), cfg, Options{
			Model:    runtime.NewMockLLM("gemini-3.8-flash"),
			NewModel: mockModels,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to initialize tools")
	})
}
