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
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/retail-cortex/blitz/pkg/i18n"
)

// ExternalAgentDir identifies an agent folder discovered from an active
// context-enabled external workspace root.
type ExternalAgentDir struct {
	Dir        string
	OriginRoot string
	ReadOnly   bool
}

// ExternalAgentDirs returns agent discovery folders from context-enabled
// external roots in mount order. External agent files are read-only in Studio.
func (w *Workspace) ExternalAgentDirs() []ExternalAgentDir {
	states := w.contextExternalDirs()
	var out []ExternalAgentDir
	for _, st := range states {
		if st.FilesOnly || st.Dir == "" {
			continue
		}
		out = append(out, ExternalAgentDir{
			Dir:        filepath.Join(st.Dir, filepath.FromSlash(config.ProjectAgentsDir)),
			OriginRoot: st.Dir,
			ReadOnly:   true,
		})
	}
	return out
}

type pinFailure struct {
	agent      string
	modelRef   string
	errSummary string
}

func warnPinLoadFailures(warn func(string), failed []pinFailure) {
	if warn == nil || len(failed) == 0 {
		return
	}
	type pinKey struct {
		modelRef   string
		errSummary string
	}
	grouped := map[pinKey][]string{}
	var order []pinKey
	for _, f := range failed {
		k := pinKey{modelRef: f.modelRef, errSummary: f.errSummary}
		if _, exists := grouped[k]; !exists {
			order = append(order, k)
		}
		grouped[k] = append(grouped[k], f.agent)
	}
	sort.Slice(order, func(i, j int) bool {
		if order[i].modelRef != order[j].modelRef {
			return order[i].modelRef < order[j].modelRef
		}
		return order[i].errSummary < order[j].errSummary
	})
	for _, k := range order {
		names := slices.Clone(grouped[k])
		sort.Strings(names)
		if len(names) == 1 {
			warn(i18n.T("pin.load_failed", "agent", names[0], "model", k.modelRef, "error", k.errSummary))
			continue
		}
		warn(i18n.T("pin.load_failed_many", "agents", strings.Join(names, ", "), "model", k.modelRef, "error", k.errSummary))
	}
}

// ContextBusy reports whether a workspace turn, reload operation, or background
// subagent task is actively running, in which case external context changes
// wait for reopen instead of mutating live state mid-flight. Open terminals
// alone do not count as busy.
func (w *Workspace) ContextBusy() bool {
	if w.Busy() || w.activeOps.Load() > 0 {
		return true
	}
	return w.engine != nil && w.engine.HasActiveTasks()
}

// RefreshSkillPolicy recomputes SK-108 untrusted skill roots and live project
// trust state from the current skill trust store and pushes them to tools and engine.
func (w *Workspace) RefreshSkillPolicy() {
	w.contextReloadMu.Lock()
	defer w.contextReloadMu.Unlock()
	w.refreshSkillPolicyLocked()
}

func (w *Workspace) refreshSkillPolicyLocked() {
	cfgCopy := w.settings()
	states := w.contextExternalDirs()
	w.syncSkillTrustLocked(cfgCopy, states)
}

func (w *Workspace) syncSkillTrustLocked(cfgCopy *config.Config, states []config.ExternalDirState) {
	proj := reviewProject(cfgCopy, w.skills, states)
	untrusted := skillUntrustedRoots(cfgCopy, w.skills, states, w.forRunTrust, proj)
	trusted := w.forRunTrust || proj.State == api.TrustTrusted
	w.cfgMu.Lock()
	proj.Loaded = w.project.Loaded
	proj.Ignored = slices.Clone(w.project.Ignored)
	if w.project.Loaded && w.project.State == api.TrustTrusted && proj.State != api.TrustTrusted {
		proj.State = api.TrustTrusted
	}
	w.project = proj
	w.cfg.Skills.Policy.UntrustedRoots = slices.Clone(untrusted)
	livePolicy := w.cfg.Skills.Policy
	w.cfgMu.Unlock()
	if w.tools != nil {
		w.tools.SetSkillPolicy(livePolicy)
	}
	if w.engine != nil {
		w.engine.SetProjectTrusted(trusted)
	}
}

// syncAgentModelPinsLocked reconciles pinned agent models against agentRefs with
// w.rebuildMu held.
func (w *Workspace) syncAgentModelPinsLocked(ctx context.Context) {
	cfgCopy := w.settings()
	refs := agentModelRefs(cfgCopy, w.agents, func(string) {})
	names := slices.Sorted(maps.Keys(refs))
	var failed []pinFailure
	for _, agent := range names {
		ref := refs[agent]
		if w.agentRefs[agent] == ref {
			continue
		}
		m, err := w.newModel(ctx, cfgCopy, ref)
		if err == nil && w.engine != nil {
			err = w.engine.PinModel(ctx, agent, m)
		}
		if err != nil {
			failed = append(failed, pinFailure{
				agent:      agent,
				modelRef:   ref,
				errSummary: ModelErrorSummary(err, cfgCopy),
			})
			delete(refs, agent)
		}
	}
	warnPinLoadFailures(w.warn, failed)
	for _, agent := range slices.Sorted(maps.Keys(w.agentRefs)) {
		if _, ok := refs[agent]; ok {
			continue
		}
		if w.engine != nil {
			_ = w.engine.Unpin(ctx, agent)
		}
	}
	w.agentRefs = refs
}

func (w *Workspace) notifySettingsListeners() {
	w.settingsMu.Lock()
	listeners := slices.Collect(maps.Values(w.settingsListeners))
	w.settingsMu.Unlock()
	for _, f := range listeners {
		f()
	}
}

// ReloadExternalContext reloads context-enabled external directories when only
// [sandbox].files_only_paths changed (mounts unchanged). Returns
// needsReopen=true when a turn or background task is active so live runs are
// never mutated mid-flight; terminals stay open across reload.
func (w *Workspace) ReloadExternalContext(ctx context.Context) (needsReopen bool, err error) {
	w.contextReloadMu.Lock()
	if w.ContextBusy() {
		w.contextReloadMu.Unlock()
		return true, nil
	}
	fresh, err := config.LoadWorkspace(w.cfg.Dir, w.Dir())
	if err != nil {
		w.contextReloadMu.Unlock()
		return false, err
	}

	var ws *tools.Workspace
	if w.tools != nil {
		ws = w.tools.Workspace()
		if ws != nil {
			ws.SetExternalContextDirs(fresh.Sandbox.FilesOnlyPaths)
		}
	}

	w.pluginReloadMu.Lock()
	w.cfgMu.Lock()
	w.cfg.Sandbox.FilesOnlyPaths = slices.Clone(fresh.Sandbox.FilesOnlyPaths)
	cfgCopy := *w.cfg
	w.cfgMu.Unlock()

	states := w.externalDirStatesFrom(&cfgCopy, ws)
	blockedFn := blockedFromToolsWorkspace(ws)
	if w.skills != nil {
		var dirs []string
		if cfgCopy.Skills.Enabled {
			dirs = skillSearchDirs(&cfgCopy, w.pluginState.baseSkillPaths, w.pluginState.skillDirs, states)
		}
		_ = w.skills.SetExternalContext(externalSkillOrigins(states), blockedFn, dirs)
	}
	if w.agents != nil {
		_ = w.agents.SetExternalContext(externalRootDirs(states), blockedFn, agentSearchDirs(&cfgCopy, states)...)
	}
	w.pluginReloadMu.Unlock()

	w.syncSkillTrustLocked(&cfgCopy, states)

	w.rebuildMu.Lock()
	w.syncAgentModelPinsLocked(ctx)
	w.rebuildMu.Unlock()

	w.memoryMu.Lock()
	_, memErr := w.reloadMemory(ctx)
	w.memoryMu.Unlock()

	w.contextReloadMu.Unlock()
	w.notifySettingsListeners()
	return false, memErr
}
