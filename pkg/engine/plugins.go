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

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/retail-cortex/blitz/pkg/plugins"
)

// Sentinel errors returned by Workspace plugin trust and micro-CLI operations.
// Implements: SRV-09, PLG-45, PLG-48, PLG-50, PLG-52, PLG-53, PLG-54
var (
	// ErrPluginNotFound means no loaded plugin has that name.
	ErrPluginNotFound = api.ErrPluginNotFound
	// ErrPluginNotTrusted means the plugin has not been globally trusted at its
	// current content hash (PLG-52).
	ErrPluginNotTrusted = api.ErrPluginNotTrusted
	// ErrPluginHashMismatch means the plugin's files changed or gained a
	// symbolic link since it was installed or reviewed (PLG-45, PLG-52).
	ErrPluginHashMismatch = api.ErrPluginHashMismatch
	// ErrPluginNoCLI means the plugin does not declare cli.toml (PLG-50).
	ErrPluginNoCLI = api.ErrPluginNoCLI
	// ErrPluginCommandNotFound means the plugin's cli.toml has no such command.
	ErrPluginCommandNotFound = api.ErrPluginCommandNotFound
	// ErrPluginOrgDisabled means the organization's policy disables personal plugins (PLG-48).
	ErrPluginOrgDisabled = api.ErrPluginOrgDisabled
	// ErrPluginApplyExpired means the staged write token is unknown or expired (PLG-53).
	ErrPluginApplyExpired = api.ErrPluginApplyExpired
)

// Type aliases to pkg/api plugin contract types so *Workspace implements
// api.ExtensionBackend directly without duplicating structs.
// Implements: SRV-09, PLG-50, PLG-52, PLG-53, PLG-54
type (
	PluginStatus             = api.PluginStatus
	PluginReview             = api.PluginReview
	RunPluginCommandInput    = api.RunPluginCommandInput
	RunPluginCommandResult   = api.RunPluginCommandResult
	ApplyPluginChangesResult = api.ApplyPluginChangesResult
)

func (w *Workspace) pluginsOrgOff() bool {
	w.cfgMu.RLock()
	defer w.cfgMu.RUnlock()
	return w.cfg.Org.PluginsOff()
}

// PluginsOrgOff reports whether organization policy disables personal plugins
// for this workspace (PLG-48).
// Implements: SRV-09, PLG-48
func (w *Workspace) PluginsOrgOff() bool { return w.pluginsOrgOff() }

// RefreshPluginTools rebuilds the agent tool registry after global plugin
// trust or preference changes take effect (PLG-54).
// Implements: SRV-09, PLG-54
func (w *Workspace) RefreshPluginTools() { w.rebuildAfterPluginTrustChange(context.Background()) }

// ReloadPlugins re-reads enabled plugins from the plugin store and updates
// loaded plugins, slash command dirs, skills, agents, hooks, MCP servers,
// agent instructions, and the agent tool registry without restarting blitzd.
// Implements: SRV-09, PLG-48, PLG-52, PLG-54
func (w *Workspace) ReloadPlugins(ctx context.Context) {
	if w == nil || w.cfg == nil {
		return
	}
	warn := func(msg string) {
		if w.warn != nil {
			w.warn(msg)
		}
	}
	skillsChanged, agentsChanged := func() (bool, bool) {
		w.pluginReloadMu.Lock()
		defer w.pluginReloadMu.Unlock()

		scratch, skillsEnabled, baseMCPCount := w.buildPluginScratchConfig()
		loaded, problems := plugins.Apply(&scratch, w.pluginStoreOrDefault())

		newSkillDirs := slices.Clone(scratch.Skills.Paths[len(w.pluginState.baseSkillPaths):])
		newAgentDirs := slices.Clone(scratch.PluginAgentDirs[len(w.pluginState.baseAgentDirs):])
		newMCPNames := mcpServerNames(scratch.MCP.Servers[baseMCPCount:])

		w.pluginsMu.Lock()
		w.plugins = loaded
		w.pluginsMu.Unlock()

		w.cfgMu.Lock()
		w.cfg.PluginAgentDirs = scratch.PluginAgentDirs
		w.cfg.PluginCommandDirs = scratch.PluginCommandDirs
		cfgCopy := *w.cfg
		w.cfgMu.Unlock()

		for _, p := range problems {
			warn(p)
		}
		extStates := w.externalDirStatesFrom(&cfgCopy, w.toolsWorkspace())
		sChanged := skillsEnabled && w.skills != nil && (len(w.pluginState.skillDirs) > 0 || len(newSkillDirs) > 0)
		if sChanged {
			if err := w.skills.SetDirs(skillSearchDirs(&cfgCopy, w.pluginState.baseSkillPaths, newSkillDirs, extStates)); err != nil {
				warn(err.Error())
			}
		}
		aChanged := w.agents != nil && (len(w.pluginState.agentDirs) > 0 || len(newAgentDirs) > 0)
		if aChanged {
			if err := w.agents.SetExternalDirs(agentSearchDirs(&cfgCopy, extStates)...); err != nil {
				warn(err.Error())
			}
		}
		if w.tools != nil && w.tools.ScriptHooks() != nil {
			if err := w.tools.ScriptHooks().Reload(scratch.Hooks); err != nil {
				warn(err.Error())
			}
		}
		if w.tools != nil && (len(w.pluginState.mcpNames) > 0 || len(newMCPNames) > 0) {
			if _, err := w.replaceMCP(scratch.MCP); err != nil {
				warn(err.Error())
			}
		}

		w.pluginState.skillDirs = newSkillDirs
		w.pluginState.agentDirs = newAgentDirs
		w.pluginState.mcpNames = newMCPNames
		return sChanged, aChanged
	}()

	if skillsChanged {
		w.RefreshSkillPolicy()
	}
	if agentsChanged && w.engine != nil {
		w.rebuildMu.Lock()
		w.syncAgentModelPinsLocked(ctx)
		if err := w.engine.Rebuild(ctx); err != nil {
			warn(err.Error())
		}
		w.rebuildMu.Unlock()
	}
	w.rebuildAfterPluginTrustChange(ctx)
}

// Plugins returns the status of every loaded plugin in the workspace, checking
// live content hashes, symbolic links (PLG-45), global trust (PLG-52), and
// store preferences. Returns nil when organization policy disables plugins (PLG-48).
// Implements: PLG-45, PLG-48, PLG-50, PLG-52, PLG-53, PLG-54
func (w *Workspace) Plugins() []PluginStatus {
	if w.pluginsOrgOff() {
		return nil
	}
	w.pluginsMu.RLock()
	loaded := slices.Clone(w.plugins)
	w.pluginsMu.RUnlock()

	out := make([]PluginStatus, 0, len(loaded))
	for _, l := range loaded {
		out = append(out, w.statusFor(l))
	}
	return out
}

// PluginReview returns the live review summary for loaded plugin name.
// Enforces org policy (PLG-48), symlink rejection (PLG-45), and live hash check (PLG-52).
// Implements: PLG-45, PLG-48, PLG-52
func (w *Workspace) PluginReview(name string) (*PluginReview, error) {
	if w.pluginsOrgOff() {
		return nil, ErrPluginOrgDisabled
	}
	l, err := w.findLoadedPlugin(name)
	if err != nil {
		return nil, err
	}
	liveHash, err := w.verifyLoadedIntegrity(l)
	if err != nil {
		return nil, err
	}
	return w.reviewFor(l, liveHash), nil
}

// TrustPlugin records global hash-pinned trust for loaded plugin name at hash
// in ~/.blitz/plugin-trust.json (PLG-52). If hash is non-empty it must match
// the live directory hash. Rejects plugins with symlinks (PLG-45) or org
// policy disabling plugins (PLG-48).
// Implements: PLG-45, PLG-48, PLG-52, PLG-54
func (w *Workspace) TrustPlugin(name, hash string) error {
	if w.pluginsOrgOff() {
		return ErrPluginOrgDisabled
	}
	l, err := w.findLoadedPlugin(name)
	if err != nil {
		return err
	}
	liveHash, err := w.verifyLoadedIntegrity(l)
	if err != nil {
		return err
	}
	if hash != "" && liveHash != hash {
		return fmt.Errorf("%w: expected %s, got %s", ErrPluginHashMismatch, hash, liveHash)
	}
	if err := w.pluginTrustStore().Trust(l.Dir, liveHash); err != nil {
		return err
	}
	w.rebuildAfterPluginTrustChange(context.Background())
	return nil
}

// RevokePluginTrust removes global trust for loaded plugin name (PLG-52).
// Implements: PLG-48, PLG-52, PLG-54
func (w *Workspace) RevokePluginTrust(name string) error {
	if w.pluginsOrgOff() {
		return ErrPluginOrgDisabled
	}
	l, err := w.findLoadedPlugin(name)
	if err != nil {
		return err
	}
	if err := w.pluginTrustStore().Forget(l.Dir); err != nil {
		return err
	}
	w.rebuildAfterPluginTrustChange(context.Background())
	return nil
}

// RunPluginCommand runs a declared micro-CLI command on a loaded plugin
// inside ScriptBox (PLG-50..PLG-54). When the plugin is untrusted at its live
// hash, it returns a RunPluginCommandResult with NeedsTrust=true and Review
// populated alongside ErrPluginNotTrusted.
// Implements: PLG-45, PLG-48, PLG-50, PLG-51, PLG-52, PLG-53, PLG-54
func (w *Workspace) RunPluginCommand(ctx context.Context, in RunPluginCommandInput) (*RunPluginCommandResult, error) {
	l, liveHash, err := w.resolveRunnablePlugin(in.Plugin, in.Command)
	if err != nil {
		return nil, err
	}
	if !w.pluginTrustStore().Reviewed(l.Dir, liveHash) {
		return &RunPluginCommandResult{
			Plugin:     l.Name,
			Command:    in.Command,
			NeedsTrust: true,
			Review:     w.reviewFor(l, liveHash),
		}, fmt.Errorf("%w: %s", ErrPluginNotTrusted, l.Name)
	}
	reviewWrites, _ := w.pluginPrefs(l)
	runRes, runErr := w.pluginCLI.Run(ctx, tools.PluginCLIRequest{
		Plugin:       l.Plugin,
		Hash:         liveHash,
		Command:      in.Command,
		Args:         in.Args,
		ReviewWrites: reviewWrites,
		FromAgent:    false,
	})
	return w.finalizePluginCommand(ctx, l.Name, in.Command, runRes, runErr)
}

func (w *Workspace) resolveRunnablePlugin(pluginName, command string) (plugins.Loaded, string, error) {
	if w.pluginsOrgOff() {
		return plugins.Loaded{}, "", ErrPluginOrgDisabled
	}
	l, err := w.findLoadedPlugin(pluginName)
	if err != nil {
		return plugins.Loaded{}, "", err
	}
	if l.CLI == nil {
		return plugins.Loaded{}, "", fmt.Errorf("%w: %s", ErrPluginNoCLI, l.Name)
	}
	if _, ok := l.CLI.Command(command); !ok {
		return plugins.Loaded{}, "", fmt.Errorf("%w: %s %s", ErrPluginCommandNotFound, l.Name, command)
	}
	liveHash, err := w.verifyLoadedIntegrity(l)
	if err != nil {
		return plugins.Loaded{}, "", err
	}
	return l, liveHash, nil
}

func (w *Workspace) finalizePluginCommand(ctx context.Context, pluginName, command string, runRes *tools.PluginCLIResult, runErr error) (*RunPluginCommandResult, error) {
	if runRes == nil {
		return nil, runErr
	}
	out := &RunPluginCommandResult{
		Plugin:   pluginName,
		Command:  command,
		ExitCode: runRes.ExitCode,
		Stdout:   runRes.Stdout,
		Stderr:   runRes.Stderr,
		TimedOut: runRes.TimedOut,
		Sandbox:  runRes.Sandbox,
		Diff:     runRes.Diff,
		Changed:  runRes.Changed,
		Deleted:  runRes.Deleted,
	}
	if runRes.Envelope != nil {
		out.Status = runRes.Envelope.Status
		out.Message = runRes.Envelope.Message
		out.Artifacts = slices.Clone(runRes.Envelope.Artifacts)
		out.NextPrompt = runRes.Envelope.NextPrompt
	}
	if runErr != nil {
		return out, runErr
	}
	if runRes.Staged != nil {
		w.storeStagedPlugin(runRes.Staged)
		out.Staged = true
		out.ApplyToken = runRes.Staged.ApplyToken
		return out, nil
	}
	if runRes.ExitCode == 0 && !runRes.TimedOut && runRes.NeedsReload {
		reloaded, summary, rerr := w.reloadAfterPlugin(ctx)
		out.Reloaded = reloaded
		out.ReloadSummary = summary
		return out, rerr
	}
	return out, nil
}

// ApplyPluginChanges confirms (confirm=true) or discards (confirm=false) a
// staged plugin micro-CLI write set identified by token (PLG-53). When
// applied and the command requested reload, Workspace.Reload is invoked.
// Implements: PLG-48, PLG-53
func (w *Workspace) ApplyPluginChanges(ctx context.Context, token string, confirm bool) (*ApplyPluginChangesResult, error) {
	if w.pluginsOrgOff() {
		return nil, ErrPluginOrgDisabled
	}
	staged := w.takeStagedPlugin(token)
	if staged == nil {
		return nil, ErrPluginApplyExpired
	}
	if !confirm {
		staged.Discard()
		return &ApplyPluginChangesResult{Applied: false}, nil
	}
	changed, deleted, err := staged.Apply(ctx)
	if err != nil {
		return nil, err
	}
	out := &ApplyPluginChangesResult{
		Applied: true,
		Changed: changed,
		Deleted: deleted,
	}
	if staged.NeedsReload {
		reloaded, summary, rerr := w.reloadAfterPlugin(ctx)
		out.Reloaded = reloaded
		out.ReloadSummary = summary
		if rerr != nil {
			return out, rerr
		}
	}
	return out, nil
}

func (w *Workspace) statusFor(l plugins.Loaded) PluginStatus {
	liveHash, hashErr := plugins.Hash(l.Dir)
	return w.statusWithHash(l, liveHash, hashErr != nil)
}

func (w *Workspace) statusWithHash(l plugins.Loaded, liveHash string, hashErr bool) PluginStatus {
	hasSym := plugins.HasSymlink(l.Dir)
	hashChanged := hashErr || (l.Installed != nil && l.Installed.Hash != "" && liveHash != l.Installed.Hash)
	trusted := !hasSym && !hashChanged && liveHash != "" && w.pluginTrustStore().Reviewed(l.Dir, liveHash)
	reviewWrites, allowAgent := w.pluginPrefs(l)
	source := ""
	if l.Installed != nil {
		source = l.Installed.Source
	}
	return PluginStatus{
		Name:            l.Name,
		Version:         l.Version,
		Description:     l.Description,
		Author:          l.Author,
		Homepage:        l.Homepage,
		Dir:             l.Dir,
		Source:          source,
		Hash:            liveHash,
		Trusted:         trusted,
		HasSymlink:      hasSym,
		HashChanged:     hashChanged,
		ReviewWrites:    reviewWrites,
		AllowAgentTools: allowAgent,
		RunsCode:        l.RunsCode(),
		Skills:          slices.Clone(l.Skills),
		Commands:        slices.Clone(l.Commands),
		Agents:          slices.Clone(l.Agents),
		Hooks:           l.HookDescriptions(),
		MCPServers:      l.MCPDescriptions(),
		Summary:         l.Summary(),
		CLI:             pluginCLIToAPI(l.CLI),
	}
}

func (w *Workspace) reviewFor(l plugins.Loaded, liveHash string) *PluginReview {
	s := w.statusWithHash(l, liveHash, false)
	return &PluginReview{
		Name:            s.Name,
		Version:         s.Version,
		Description:     s.Description,
		Author:          s.Author,
		Homepage:        s.Homepage,
		Dir:             s.Dir,
		Source:          s.Source,
		Hash:            s.Hash,
		Trusted:         s.Trusted,
		HashChanged:     s.HashChanged,
		HasSymlink:      s.HasSymlink,
		RunsCode:        s.RunsCode,
		ReviewWrites:    s.ReviewWrites,
		AllowAgentTools: s.AllowAgentTools,
		Summary:         s.Summary,
		CLI:             s.CLI,
		Skills:          s.Skills,
		Commands:        s.Commands,
		Agents:          s.Agents,
		Hooks:           s.Hooks,
		MCPServers:      s.MCPServers,
	}
}

func pluginCLIToAPI(c *plugins.CLISpec) *api.PluginCLI {
	if c == nil {
		return nil
	}
	cmds := make([]api.PluginCLICommand, len(c.Commands))
	for i, cmd := range c.Commands {
		cmds[i] = api.PluginCLICommand{
			Name:            cmd.Name,
			Summary:         cmd.Summary,
			Usage:           cmd.Usage,
			WritesWorkspace: cmd.WritesWorkspace,
			WriteScope:      slices.Clone(cmd.WriteScope),
			Network:         cmd.Network,
			ReloadWorkspace: cmd.ReloadWorkspace,
		}
	}
	return &api.PluginCLI{
		Protocol:     c.Protocol,
		Runtime:      string(c.Runtime),
		Entrypoint:   c.Entrypoint,
		Python:       c.Python,
		Dependencies: slices.Clone(c.Dependencies),
		Binary:       c.Binary,
		Source:       c.Source,
		Timeout:      c.Timeout,
		Commands:     cmds,
	}
}
