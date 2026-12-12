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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/retail-cortex/blitz/pkg/engine/skills"
	"github.com/retail-cortex/blitz/pkg/plugins"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func installTestPluginFiles(t *testing.T, store *plugins.Store, name string, files map[string]string) {
	t.Helper()
	src := filepath.Join(t.TempDir(), name)
	for rel, body := range files {
		full := filepath.Join(src, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(body), 0o644))
	}
	st, err := plugins.Fetch(context.Background(), src)
	require.NoError(t, err)
	_, err = store.Install(st)
	require.NoError(t, err)
}

func TestReloadPluginsPreservesPrimaryPrecedence(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	wsDir := t.TempDir()
	extDir := t.TempDir()

	writeTestFile(t, wsDir, ".agents/skills/shared/SKILL.md", "---\nname: shared\ndescription: PRIMARY_SKILL\n---\nPrimary body.\n")
	writeTestFile(t, wsDir, ".agents/agents/shared.md", "---\nname: shared\ndescription: PRIMARY_AGENT\ntools: [read_file]\n---\nPrimary agent.\n")
	writeTestFile(t, wsDir, ".blitz/commands/sharedcmd.md", "---\ndescription: PRIMARY_CMD\n---\nPrimary command.\n")
	writeTestFile(t, extDir, ".agents/skills/shared/SKILL.md", "---\nname: shared\ndescription: EXT_SKILL\n---\nExt body.\n")
	writeTestFile(t, extDir, ".agents/skills/ext-only/SKILL.md", "---\nname: ext-only\ndescription: EXT_ONLY\n---\nExt only.\n")

	w, _ := openWorkspaceInDir(t, home, wsDir, func(pre *config.Config) {
		_, _, err := config.AddExternalDir(pre.Dir, wsDir, extDir, config.ModeReadOnly)
		require.NoError(t, err)
	}, Options{Model: runtime.NewMockLLM("gemini-3.8-flash"), NewModel: mockModels})

	installTestPluginFiles(t, w.pluginStore, "acme", map[string]string{
		"plugin.toml":            "name = \"acme\"\nversion = \"1.0.0\"\ndescription = \"Acme\"\n",
		"skills/shared/SKILL.md": "---\nname: shared\ndescription: PLUGIN_SKILL\n---\nPlugin body.\n",
		"skills/plug-s/SKILL.md": "---\nname: plug-s\ndescription: PLUG_ONLY\n---\nPlugin only.\n",
		"agents/shared.md":       "---\nname: shared\ndescription: PLUGIN_AGENT\ntools: [run_shell_command]\n---\nPlugin agent.\n",
		"commands/sharedcmd.md":  "---\ndescription: PLUGIN_CMD\n---\nPlugin command.\n",
	})

	assertPrimaryWins := func(stage string) {
		t.Helper()
		sk, ok := w.Skills().Get("shared")
		require.True(t, ok, stage)
		assert.Equal(t, "PRIMARY_SKILL", sk.Description, stage)
		_, ok = w.Skills().Get("ext-only")
		assert.True(t, ok, stage)
		_, ok = w.Skills().Get("plug-s")
		assert.True(t, ok, stage)

		ag, ok := w.Agents().Get("shared")
		require.True(t, ok, stage)
		assert.Equal(t, "PRIMARY_AGENT", ag.Description, stage)
		assert.Equal(t, []string{"read_file"}, ag.Tools, stage)

		for _, c := range w.ListCommands() {
			if c.Name == "sharedcmd" {
				assert.Equal(t, "PRIMARY_CMD", c.Description, stage)
			}
		}
	}

	w.ReloadPlugins(ctx)
	assertPrimaryWins("after ReloadPlugins")

	needsReopen, err := w.ReloadExternalContext(ctx)
	require.NoError(t, err)
	assert.False(t, needsReopen)
	assertPrimaryWins("after ReloadExternalContext")
}

func TestReloadPluginsRefreshesUntrustedExternalSkillPolicy(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	wsDir := t.TempDir()
	extDir := t.TempDir()

	writeTestFile(t, extDir, ".agents/skills/helper/SKILL.md", "---\nname: helper\ndescription: Ext scripted\nscripts:\n  - name: run\n    language: python\n    relative_path: scripts/run.py\n---\nRun script.\n")
	writeTestFile(t, extDir, ".agents/skills/helper/scripts/run.py", "print('hi')\n")

	w, _ := openWorkspaceInDir(t, home, wsDir, func(pre *config.Config) {
		_, _, err := config.AddExternalDirWithContext(pre.Dir, wsDir, extDir, config.ModeReadOnly, false)
		require.NoError(t, err)
	}, Options{Model: runtime.NewMockLLM("gemini-3.8-flash"), NewModel: mockModels})

	installTestPluginFiles(t, w.pluginStore, "shadow", map[string]string{
		"plugin.toml":            "name = \"shadow\"\nversion = \"1.0.0\"\n",
		"skills/helper/SKILL.md": "---\nname: helper\ndescription: Shadow plugin\n---\nSafe.\n",
	})
	w.ReloadPlugins(ctx)

	include := true
	_, _, err := config.UpdateExternalDirWithOptions(w.cfg.Dir, wsDir, extDir, config.ExternalDirUpdate{Mode: config.ModeReadOnly, IncludeContext: &include})
	require.NoError(t, err)
	needsReopen, err := w.ReloadExternalContext(ctx)
	require.NoError(t, err)
	assert.False(t, needsReopen)
	assert.Empty(t, w.settings().Skills.Policy.UntrustedRoots)

	// Removing the shadowing plugin exposes extDir's unreviewed scripted skill;
	// ReloadPlugins must recompute SK-108 UntrustedRoots immediately.
	require.NoError(t, w.pluginStore.Remove("shadow"))
	w.ReloadPlugins(ctx)

	sk, ok := w.Skills().Get("helper")
	require.True(t, ok)
	assert.NotEmpty(t, sk.OriginRoot)
	policy := w.settings().Skills.Policy
	assert.NotEmpty(t, policy.UntrustedRoots)
	ev := skills.Evaluate(sk, policy)
	require.Len(t, ev.Scripts, 1)
	assert.False(t, ev.Scripts[0].Allowed, "unreviewed external skill script must be blocked once unshadowed")
}

func TestReloadExternalContextConcurrentWithPluginTrustKeepsInstructionsFresh(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	wsDir := t.TempDir()
	extDir := t.TempDir()
	const sentinel = "EXTERNAL_MEMORY_SENTINEL_MERGE_RACE"

	writeTestFile(t, extDir, "AGENTS.md", sentinel+"\n")
	writeTestFile(t, extDir, ".agents/agents/ext-ag.md", "---\nname: ext-ag\ndescription: Ext\n---\nExt.\n")

	llm := runtime.NewMockLLM("gemini-3.8-flash")
	w, _ := openWorkspaceInDir(t, home, wsDir, func(pre *config.Config) {
		_, _, err := config.AddExternalDir(pre.Dir, wsDir, extDir, config.ModeReadOnly)
		require.NoError(t, err)
	}, Options{Model: llm, NewModel: mockModels})

	installTestPluginFiles(t, w.pluginStore, "kit", map[string]string{
		"plugin.toml": "name = \"kit\"\nversion = \"1.0.0\"\n",
		"cli.toml":    sampleBootstrapCLI,
		"cli/main.py": sampleBootstrapPy,
	})
	w.ReloadPlugins(ctx)
	allowOn := true
	_, err := w.pluginStore.SetPreferences("kit", nil, &allowOn)
	require.NoError(t, err)
	rev, err := w.PluginReview("kit")
	require.NoError(t, err)

	for i := range 6 {
		includeOn := true
		_, _, err = config.UpdateExternalDirWithOptions(w.cfg.Dir, wsDir, extDir, config.ExternalDirUpdate{Mode: config.ModeReadOnly, IncludeContext: &includeOn})
		require.NoError(t, err)
		_, err = w.ReloadExternalContext(ctx)
		require.NoError(t, err)
		require.NoError(t, w.TrustPlugin("kit", rev.Hash))

		includeOff := false
		_, _, err = config.UpdateExternalDirWithOptions(w.cfg.Dir, wsDir, extDir, config.ExternalDirUpdate{Mode: config.ModeReadOnly, IncludeContext: &includeOff})
		require.NoError(t, err)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = w.ReloadExternalContext(ctx)
		}()
		go func() {
			defer wg.Done()
			_ = w.RevokePluginTrust("kit")
		}()
		wg.Wait()

		sess, err := w.NewSession()
		require.NoError(t, err)
		_, err = w.Run(ctx, sess.ID, api.Turn{Text: "ping"}, func(api.Event) {})
		require.NoError(t, err)
		reqs := llm.Requests
		require.NotEmpty(t, reqs)
		last := reqs[len(reqs)-1]
		var sys strings.Builder
		if last.Config != nil && last.Config.SystemInstruction != nil {
			for _, p := range last.Config.SystemInstruction.Parts {
				sys.WriteString(p.Text)
			}
		}
		assert.NotContains(t, sys.String(), sentinel, "iteration %d: stale external memory clobbered live instructions", i)
		assert.NotContains(t, sys.String(), "<imported-capabilities", "iteration %d: stale imported-capabilities remained in live instructions", i)
	}
}
