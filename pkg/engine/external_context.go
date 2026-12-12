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
	"maps"
	"path/filepath"
	"strings"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/memory"
	"github.com/retail-cortex/blitz/pkg/engine/skills"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
)

func (w *Workspace) externalDirStatesFrom(cfg *config.Config, ws *tools.Workspace) []config.ExternalDirState {
	var live []config.ExternalDirState
	if ws != nil {
		live = ws.ExternalDirStates()
	}
	entries := config.ResolveExternalContext(cfg)
	if len(entries) == 0 {
		return live
	}
	byKey := make(map[string]config.ExternalDirState, len(live))
	for _, st := range live {
		if k := config.CanonicalSandboxKey(cfg.Tools.WorkspaceDir, st.Dir); k != "" {
			byKey[k] = st
		}
	}
	out := make([]config.ExternalDirState, 0, len(entries))
	used := map[string]bool{}
	for _, e := range entries {
		k := config.CanonicalSandboxKey(cfg.Tools.WorkspaceDir, e.Path)
		st := config.ExternalDirState{
			Dir:       e.Path,
			Writable:  e.Mode == config.ModeReadWrite,
			FilesOnly: !e.IncludeContext,
		}
		if cur, ok := byKey[k]; ok {
			st = cur
			used[k] = true
		}
		out = append(out, st)
	}
	for _, cur := range live {
		k := config.CanonicalSandboxKey(cfg.Tools.WorkspaceDir, cur.Dir)
		if !used[k] {
			out = append(out, cur)
		}
	}
	return out
}

func (w *Workspace) contextExternalDirs() []config.ExternalDirState {
	var ws *tools.Workspace
	if w.tools != nil {
		ws = w.tools.Workspace()
	}
	return w.externalDirStatesFrom(w.settings(), ws)
}

func externalSkillOrigins(states []config.ExternalDirState) []skills.ExternalOrigin {
	out := make([]skills.ExternalOrigin, 0, len(states))
	for _, st := range states {
		if st.FilesOnly || strings.TrimSpace(st.Dir) == "" {
			continue
		}
		mode := string(config.ModeReadOnly)
		if st.Writable {
			mode = string(config.ModeReadWrite)
		}
		out = append(out, skills.ExternalOrigin{Dir: st.Dir, Mode: mode})
	}
	return out
}

func blockedFromToolsWorkspace(ws *tools.Workspace) func(string) bool {
	if ws == nil {
		return nil
	}
	return func(p string) bool {
		_, blocked := ws.KeptFromModel(p)
		return blocked
	}
}

func externalRootDirs(states []config.ExternalDirState) []string {
	var roots []string
	for _, st := range states {
		if !st.FilesOnly && strings.TrimSpace(st.Dir) != "" {
			roots = append(roots, st.Dir)
		}
	}
	return roots
}

// IsPathBlocked reports whether abs matches sandbox blocked_paths or hidden_paths.
func (w *Workspace) IsPathBlocked(abs string) bool {
	if w.tools == nil || w.tools.Workspace() == nil {
		return false
	}
	_, blocked := w.tools.Workspace().KeptFromModel(abs)
	return blocked
}

func configureExternalSkillProvider(cfg *config.Config, sk *skills.Provider, states []config.ExternalDirState) {
	if sk == nil {
		return
	}
	if ws, err := tools.OpenWorkspaceForConfig(cfg); err == nil && ws != nil {
		defer ws.Close()
		sk.SetBlocked(blockedFromToolsWorkspace(ws))
	}
	sk.SetExternalOrigins(externalSkillOrigins(states))
	if cfg.Skills.Enabled {
		_ = sk.DiscoverExternal(skillSearchDirs(cfg, cfg.Skills.Paths, nil, states))
	}
}

// agentSearchDirs orders agent discovery directories so later entries win:
// [OrgAvailable, External[N-1..0], User, Plugins, Primary, OrgRequired].
func agentSearchDirs(cfg *config.Config, states []config.ExternalDirState) []string {
	var middle []string
	for i := len(states) - 1; i >= 0; i-- {
		if !states[i].FilesOnly && states[i].Dir != "" {
			middle = append(middle, filepath.Join(states[i].Dir, filepath.FromSlash(config.ProjectAgentsDir)))
		}
	}
	middle = append(middle, config.ExpandHome(config.UserAgentsDir))
	middle = append(middle, cfg.PluginAgentDirs...)
	if cfg.Tools.WorkspaceDir != "" {
		middle = append(middle, filepath.Join(cfg.Tools.WorkspaceDir, filepath.FromSlash(config.ProjectAgentsDir)))
	}
	return wrapOrgDirs(cfg.Org, "agents", middle)
}

// skillSearchDirs orders skill discovery directories so later entries win:
// [OrgAvailable, External[N-1..0], User, Plugins, Primary, OrgRequired].
func skillSearchDirs(cfg *config.Config, basePaths, pluginPaths []string, states []config.ExternalDirState) []string {
	var extDirs, userDirs, primaryDirs []string
	for i := len(states) - 1; i >= 0; i-- {
		if states[i].FilesOnly || states[i].Dir == "" {
			continue
		}
		for _, p := range basePaths {
			if config.IsWorkspaceRelative(p) && !config.HasGitPathComponent(p) {
				extDirs = append(extDirs, filepath.Join(states[i].Dir, filepath.FromSlash(p)))
			}
		}
	}
	for _, p := range basePaths {
		if config.IsWorkspaceRelative(p) {
			if cfg.Tools.WorkspaceDir != "" {
				primaryDirs = append(primaryDirs, filepath.Join(cfg.Tools.WorkspaceDir, filepath.FromSlash(p)))
			}
		} else {
			userDirs = append(userDirs, config.ExpandHome(p))
		}
	}
	middle := make([]string, 0, len(extDirs)+len(userDirs)+len(pluginPaths)+len(primaryDirs))
	middle = append(middle, extDirs...)
	middle = append(middle, userDirs...)
	middle = append(middle, pluginPaths...)
	middle = append(middle, primaryDirs...)
	return wrapOrgDirs(cfg.Org, "skills", middle)
}

func wrapOrgDirs(org config.OrgLayer, sub string, middle []string) []string {
	if org.PolicyDir == "" {
		return middle
	}
	out := make([]string, 0, len(middle)+2)
	if avail := org.ItemDir(config.OrgAvailable, sub); avail != "" {
		out = append(out, avail)
	}
	out = append(out, middle...)
	if req := org.ItemDir(config.OrgRequired, sub); req != "" {
		out = append(out, req)
	}
	return out
}

func (w *Workspace) memoryOptions() memory.Options {
	var ws *tools.Workspace
	if w.tools != nil {
		ws = w.tools.Workspace()
	}
	return memory.Options{
		Blocked: func(p string) bool {
			if ws == nil {
				return false
			}
			_, b := ws.KeptFromModel(p)
			return b
		},
		ExternalDirs: w.externalDirStatesFrom(w.settings(), ws),
		RootPrimary:  w.Dir(),
	}
}

func (w *Workspace) externalCapabilitiesSummary(states []config.ExternalDirState, mem memory.Loaded) map[string]config.ExternalCapabilitiesSummary {
	type extEntry struct {
		state config.ExternalDirState
		key   string
		real  string
	}
	var active []extEntry
	for _, st := range states {
		if st.FilesOnly || st.Dir == "" {
			continue
		}
		k := config.CanonicalSandboxKey("", st.Dir)
		if k == "" {
			continue
		}
		real := st.Dir
		if resolved, err := filepath.EvalSymlinks(st.Dir); err == nil {
			real = resolved
		}
		active = append(active, extEntry{state: st, key: k, real: real})
	}
	if len(active) == 0 {
		return nil
	}
	matchKey := func(p string) string {
		if p == "" {
			return ""
		}
		cand := filepath.Clean(p)
		if resolved, err := filepath.EvalSymlinks(cand); err == nil {
			cand = resolved
		}
		bestKey := ""
		bestLen := -1
		for _, a := range active {
			if pathUnderRoot(a.real, cand) || pathUnderRoot(a.state.Dir, p) {
				if len(a.real) > bestLen {
					bestKey = a.key
					bestLen = len(a.real)
				}
			}
		}
		return bestKey
	}

	out := map[string]config.ExternalCapabilitiesSummary{}
	if w.skills != nil {
		for _, s := range w.skills.List() {
			if s.OriginRoot == "" {
				continue
			}
			if k := config.CanonicalSandboxKey("", s.OriginRoot); k != "" {
				c := out[k]
				c.Skills++
				out[k] = c
			}
		}
	}
	if w.agents != nil {
		for _, a := range w.agents.List() {
			if w.agents.IsBuiltin(a.Name) {
				continue
			}
			if k := matchKey(a.Path); k != "" {
				c := out[k]
				c.Agents++
				out[k] = c
			}
		}
	}
	if cmds, err := w.commands(); err == nil {
		for _, cmd := range cmds {
			if cmd.OriginRoot == "" {
				continue
			}
			if k := config.CanonicalSandboxKey("", cmd.OriginRoot); k != "" {
				c := out[k]
				c.Commands++
				out[k] = c
			}
		}
	}
	for _, d := range mem.Docs {
		if d.OriginRoot == "" {
			continue
		}
		if k := config.CanonicalSandboxKey("", d.OriginRoot); k != "" {
			c := out[k]
			c.MemoryDocs++
			out[k] = c
		}
	}
	seenRules := map[string]bool{}
	for _, r := range mem.Rules {
		if r.Path == "" || seenRules[r.Path] {
			continue
		}
		seenRules[r.Path] = true
		if k := matchKey(r.Path); k != "" {
			c := out[k]
			c.Rules++
			out[k] = c
		}
	}
	for _, r := range w.Rules() {
		if r.Path == "" || seenRules[r.Path] {
			continue
		}
		seenRules[r.Path] = true
		if k := matchKey(r.Path); k != "" {
			c := out[k]
			c.Rules++
			out[k] = c
		}
	}
	for _, f := range w.Workflows() {
		if k := matchKey(f.Path); k != "" {
			c := out[k]
			c.Workflows++
			out[k] = c
		}
	}
	for _, g := range w.Guardrails() {
		if k := matchKey(g.Path); k != "" {
			c := out[k]
			c.Guardrails++
			out[k] = c
		}
	}
	for _, a := range active {
		if extSpecs, _, ok := w.readExternalRootSpecs(a.state.Dir, nil); ok && len(extSpecs) > 0 {
			c := out[a.key]
			c.Specs += len(extSpecs)
			out[a.key] = c
		}
	}
	return maps.Clone(out)
}

func (w *Workspace) externalCommandOrigin(path string) (string, bool) {
	states := w.contextExternalDirs()
	if len(states) == 0 || path == "" {
		return "", false
	}
	cand := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(cand); err == nil {
		cand = resolved
	}
	bestDir := ""
	bestRealLen := -1
	bestWritable := false
	for _, st := range states {
		if st.FilesOnly || st.Dir == "" {
			continue
		}
		rootReal := st.Dir
		if resolved, err := filepath.EvalSymlinks(rootReal); err == nil {
			rootReal = resolved
		}
		if (pathUnderRoot(rootReal, cand) || pathUnderRoot(st.Dir, path)) && len(rootReal) > bestRealLen {
			bestDir = st.Dir
			bestRealLen = len(rootReal)
			bestWritable = st.Writable
		}
	}
	if bestDir == "" {
		return "", false
	}
	return bestDir, !bestWritable
}

func pathUnderRoot(root, cand string) bool {
	if root == "" || cand == "" {
		return false
	}
	_, ok := config.RelWithinRoot(root, cand)
	return ok
}
