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
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/retail-cortex/blitz/pkg/plugins"
)

// stagedPluginTTL bounds how long unapplied staged plugin writes stay alive.
const stagedPluginTTL = 30 * time.Minute

// EligiblePlugins implements tools.PluginCommandProvider: returns loaded CLI
// plugins that are globally trusted (live hash, no symlinks) and have
// allow_agent_tools == true (PLG-54).
// Implements: PLG-45, PLG-48, PLG-52, PLG-54
func (w *Workspace) EligiblePlugins() []tools.AgentPlugin {
	if w.pluginsOrgOff() {
		return nil
	}
	w.pluginsMu.RLock()
	loaded := slices.Clone(w.plugins)
	w.pluginsMu.RUnlock()

	var out []tools.AgentPlugin
	for _, l := range loaded {
		if l.CLI == nil {
			continue
		}
		reviewWrites, allowAgent := w.pluginPrefs(l)
		if !allowAgent {
			continue
		}
		liveHash, err := w.verifyLoadedIntegrity(l)
		if err != nil {
			continue
		}
		if !w.pluginTrustStore().Reviewed(l.Dir, liveHash) {
			continue
		}
		out = append(out, tools.AgentPlugin{
			Plugin:       l.Plugin,
			Hash:         liveHash,
			ReviewWrites: reviewWrites,
		})
	}
	return out
}

// ResolveForAgent implements tools.PluginCommandProvider: re-verifies org
// policy, loaded status, CLI presence, allow_agent_tools, symlinks, live hash,
// and global trust before an agent executes a plugin command (PLG-54).
// Implements: PLG-45, PLG-48, PLG-52, PLG-54
func (w *Workspace) ResolveForAgent(pluginName string) (tools.AgentPlugin, error) {
	if w.pluginsOrgOff() {
		return tools.AgentPlugin{}, ErrPluginOrgDisabled
	}
	l, err := w.findLoadedPlugin(pluginName)
	if err != nil {
		return tools.AgentPlugin{}, err
	}
	if l.CLI == nil {
		return tools.AgentPlugin{}, fmt.Errorf("%w: %s", ErrPluginNoCLI, l.Name)
	}
	reviewWrites, allowAgent := w.pluginPrefs(l)
	if !allowAgent {
		return tools.AgentPlugin{}, fmt.Errorf("plugin %q does not allow agent tool execution (enable allow_agent_tools in Settings › Resources › Plugins)", l.Name)
	}
	liveHash, err := w.verifyLoadedIntegrity(l)
	if err != nil {
		return tools.AgentPlugin{}, err
	}
	if !w.pluginTrustStore().Reviewed(l.Dir, liveHash) {
		return tools.AgentPlugin{}, fmt.Errorf("%w: %s", ErrPluginNotTrusted, l.Name)
	}
	return tools.AgentPlugin{
		Plugin:       l.Plugin,
		Hash:         liveHash,
		ReviewWrites: reviewWrites,
	}, nil
}

// OnPluginApplied implements tools.PluginCommandProvider: triggers
// Workspace.Reload after an agent-invoked plugin command applies writes.
// Implements: PLG-53, PLG-54
func (w *Workspace) OnPluginApplied(ctx context.Context, reload bool) (string, error) {
	if !reload {
		return "", nil
	}
	_, summary, err := w.reloadAfterPlugin(ctx)
	return summary, err
}

func (w *Workspace) findLoadedPlugin(name string) (plugins.Loaded, error) {
	w.pluginsMu.RLock()
	defer w.pluginsMu.RUnlock()
	for _, l := range w.plugins {
		if l.Name == name {
			return l, nil
		}
	}
	return plugins.Loaded{}, fmt.Errorf("%w: %s", ErrPluginNotFound, name)
}

func (w *Workspace) verifyLoadedIntegrity(l plugins.Loaded) (string, error) {
	if plugins.HasSymlink(l.Dir) {
		return "", fmt.Errorf("%w: plugin %s contains a symbolic link", ErrPluginHashMismatch, l.Name)
	}
	liveHash, err := plugins.Hash(l.Dir)
	if err != nil {
		return "", fmt.Errorf("hashing plugin %s: %w", l.Name, err)
	}
	if l.Installed != nil && l.Installed.Hash != "" && liveHash != l.Installed.Hash {
		return "", fmt.Errorf("%w: plugin %s files changed since install", ErrPluginHashMismatch, l.Name)
	}
	return liveHash, nil
}

func (w *Workspace) pluginTrustStore() *config.HashTrust {
	if w.pluginTrust != nil {
		return w.pluginTrust
	}
	return config.OpenPluginTrust(settingsDir(w.settings()))
}

func (w *Workspace) pluginPrefs(l plugins.Loaded) (reviewWrites, allowAgentTools bool) {
	if l.Installed == nil {
		return true, false
	}
	inst := *l.Installed
	if w.pluginStore != nil {
		if fresh, err := w.pluginStore.Get(l.Name); err == nil {
			inst = fresh
		}
	}
	return inst.ReviewWritesEnabled(), inst.AllowAgentTools
}

func (w *Workspace) reloadAfterPlugin(ctx context.Context) (*api.ReloadResult, string, error) {
	reloaded, err := w.Reload(ctx)
	if err != nil {
		return &reloaded, formatReloadSummary(reloaded, 0), err
	}
	cmdCount := 0
	if byName, cerr := w.commands(); cerr == nil {
		for _, c := range byName {
			if c.Source == "project" {
				cmdCount++
			}
		}
	}
	return &reloaded, formatReloadSummary(reloaded, cmdCount), nil
}

func formatReloadSummary(r api.ReloadResult, projectCommands int) string {
	var parts []string
	if r.Skills > 0 {
		parts = append(parts, pluralCount(r.Skills, "skill", "skills"))
	}
	if r.Agents > 0 {
		parts = append(parts, pluralCount(r.Agents, "agent", "agents"))
	}
	if projectCommands > 0 {
		parts = append(parts, pluralCount(projectCommands, "command", "commands"))
	}
	if len(r.Files) > 0 {
		parts = append(parts, pluralCount(len(r.Files), "instruction file", "instruction files"))
	}
	if len(parts) == 0 {
		return "workspace reloaded"
	}
	return "reloaded " + strings.Join(parts, ", ")
}

func pluralCount(n int, singular, plural string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", n, plural)
}

func (w *Workspace) storeStagedPlugin(st *tools.StagedPluginChanges) {
	w.stagedMu.Lock()
	defer w.stagedMu.Unlock()
	if w.stagedPlugins == nil {
		w.stagedPlugins = map[string]*tools.StagedPluginChanges{}
	}
	now := time.Now().UTC()
	for k, old := range w.stagedPlugins {
		if now.Sub(old.CreatedAt) > stagedPluginTTL {
			old.Discard()
			delete(w.stagedPlugins, k)
		}
	}
	w.stagedPlugins[st.ApplyToken] = st
}

func (w *Workspace) takeStagedPlugin(token string) *tools.StagedPluginChanges {
	if token == "" {
		return nil
	}
	w.stagedMu.Lock()
	defer w.stagedMu.Unlock()
	st, ok := w.stagedPlugins[token]
	if !ok {
		return nil
	}
	delete(w.stagedPlugins, token)
	if time.Since(st.CreatedAt) > stagedPluginTTL {
		st.Discard()
		return nil
	}
	return st
}

// discardAllStagedPlugins removes every unapplied staged wsCopy temp directory
// when the workspace closes (PLG-53).
func (w *Workspace) discardAllStagedPlugins() {
	w.stagedMu.Lock()
	all := w.stagedPlugins
	w.stagedPlugins = nil
	w.stagedMu.Unlock()
	for _, st := range all {
		st.Discard()
	}
}

// rebuildAfterPluginTrustChange refreshes the agent tree and instructions so
// run_plugin_command and advertised commands appear or disappear immediately
// when plugins or plugin trust change (PLG-54).
func (w *Workspace) rebuildAfterPluginTrustChange(ctx context.Context) {
	if w.engine == nil {
		return
	}
	w.memoryMu.Lock()
	defer w.memoryMu.Unlock()
	w.rebuildMu.Lock()
	defer w.rebuildMu.Unlock()
	_ = w.engine.SetInstructions(ctx, w.instructionsWith(w.memory))
}

func (w *Workspace) pluginStoreOrDefault() *plugins.Store {
	if w.pluginStore != nil {
		return w.pluginStore
	}
	return plugins.Default()
}

func (w *Workspace) buildPluginScratchConfig() (scratch config.Config, skillsEnabled bool, baseMCPCount int) {
	w.cfgMu.RLock()
	org := w.cfg.Org
	pluginsCfg := w.cfg.Plugins
	skillsEnabled = w.cfg.Skills.Enabled
	curMCP := w.cfg.MCP
	w.cfgMu.RUnlock()

	baseMCP := filterOutMCPServers(curMCP, w.pluginState.mcpNames)
	scratch = config.Config{
		Org:               org,
		Plugins:           pluginsCfg,
		PluginAgentDirs:   slices.Clone(w.pluginState.baseAgentDirs),
		PluginCommandDirs: slices.Clone(w.pluginState.baseCommandDirs),
		Hooks:             w.pluginState.baseHooks.Map(slices.Clone),
		MCP:               baseMCP,
	}
	scratch.Skills.Enabled = skillsEnabled
	scratch.Skills.Paths = slices.Clone(w.pluginState.baseSkillPaths)
	return scratch, skillsEnabled, len(baseMCP.Servers)
}

func filterOutMCPServers(m config.MCPConfig, dropNames []string) config.MCPConfig {
	out := m
	if len(dropNames) == 0 || len(m.Servers) == 0 {
		out.Servers = slices.Clone(m.Servers)
		return out
	}
	drop := make(map[string]bool, len(dropNames))
	for _, name := range dropNames {
		drop[name] = true
	}
	filtered := make([]config.MCPServerConfig, 0, len(m.Servers))
	for _, s := range m.Servers {
		if !drop[s.Name] {
			filtered = append(filtered, s)
		}
	}
	out.Servers = filtered
	return out
}

// pluginInstructions lists trusted, agent-enabled plugin CLI commands for the
// agent system instructions; returns "" when none are opted in (PLG-54).
func (w *Workspace) pluginInstructions() string {
	eligible := w.EligiblePlugins()
	if len(eligible) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n\n## Available Plugin CLI Commands (`run_plugin_command`):\n")
	for _, ap := range eligible {
		if ap.Plugin == nil || ap.Plugin.CLI == nil {
			continue
		}
		for _, cmd := range ap.Plugin.CLI.Commands {
			fmt.Fprintf(&sb, "- `%s %s`", ap.Plugin.Name, cmd.Name)
			if cmd.Summary != "" {
				sb.WriteString(": " + cmd.Summary)
			}
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}
