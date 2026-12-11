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
	"fmt"
	"path/filepath"
	"slices"
	"sort"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/memory"
	"github.com/retail-cortex/blitz/pkg/engine/skills"
	"github.com/retail-cortex/blitz/pkg/i18n"
)

// ReviewProject is what the project files of cfg's workspace
// (cfg.Tools.WorkspaceDir, loaded with config.LoadWorkspace) say, and the
// trust decision for them, without opening the workspace: the CLI asks
// before it opens one.
func ReviewProject(cfg *config.Config) (api.ProjectSettings, error) {
	sk, err := skills.NewProvider()
	if err != nil {
		return api.ProjectSettings{}, err
	}
	states := config.StatesFromEntries(config.ResolveExternalContext(cfg))
	sk.SetExternalOrigins(externalSkillOrigins(states))
	if cfg.Skills.Enabled {
		_ = sk.DiscoverExternal(skillSearchDirs(cfg, cfg.Skills.Paths, nil, states))
	}
	return reviewProject(cfg, sk, states), nil
}

// TrustProject records the decision for cfg's workspace's project
// settings, whose hash the person was shown (api.ErrProjectChanged if
// they have changed since).
func TrustProject(cfg *config.Config, hash string, trusted bool) error {
	fresh, err := config.LoadWorkspace(configDirArg(cfg), cfg.Tools.WorkspaceDir)
	if err != nil {
		return err
	}
	fresh.Tools.WorkspaceDir = cfg.Tools.WorkspaceDir
	now, err := ReviewProject(fresh)
	if err != nil {
		return err
	}
	if now.Hash == "" || now.Hash != hash {
		return api.ErrProjectChanged
	}
	dir, err := config.CanonicalWorkspace(cfg.Tools.WorkspaceDir)
	if err != nil {
		return err
	}
	if err := trustStore(cfg).Set(dir, hash, trusted); err != nil || !trusted {
		return err
	}
	sk, err := skills.NewProvider()
	if err != nil {
		return err
	}
	states := config.StatesFromEntries(config.ResolveExternalContext(fresh))
	sk.SetExternalOrigins(externalSkillOrigins(states))
	if fresh.Skills.Enabled {
		_ = sk.DiscoverExternal(skillSearchDirs(fresh, fresh.Skills.Paths, nil, states))
	}
	trustProjectSkills(fresh, sk, states)
	return nil
}

// skillTrust is the store of reviewed skills in cfg's settings directory.
func skillTrust(cfg *config.Config) *config.HashTrust {
	return config.OpenSkillTrust(settingsDir(cfg))
}

// trustProjectSkills records the workspace's skills with scripts as
// reviewed with their content now: trusting the project's settings,
// whose hash includes that content, reviewed them (SK-108).
func trustProjectSkills(cfg *config.Config, sk *skills.Provider, states []config.ExternalDirState) {
	dir, err := config.CanonicalWorkspace(cfg.Tools.WorkspaceDir)
	if err != nil {
		return
	}
	store := skillTrust(cfg)
	for _, s := range projectSkillsWithScripts(sk, dir, states) {
		if h, err := s.ContentHash(); err == nil {
			_ = store.Trust(s.HostDir(), h)
		}
	}
}

// ForgetProjectTrust removes the decision for cfg's workspace, so it's
// asked again.
func ForgetProjectTrust(cfg *config.Config) error {
	dir, err := config.CanonicalWorkspace(cfg.Tools.WorkspaceDir)
	if err != nil {
		return err
	}
	return trustStore(cfg).Forget(dir)
}

// reviewProject is ReviewProject with the workspace's skills loaded: the
// project's skills with scripts need trust too, and their content is
// part of what is trusted.
func reviewProject(cfg *config.Config, sk *skills.Provider, states []config.ExternalDirState) api.ProjectSettings {
	p := cfg.Project
	if p == nil {
		return api.ProjectSettings{State: api.TrustNone}
	}
	out := api.ProjectSettings{
		Files: p.Files, Problems: p.Problems,
		Applied: items(p.Applied), Pending: items(p.Pending), Ignored: items(p.Ignored),
	}
	dir, err := config.CanonicalWorkspace(cfg.Tools.WorkspaceDir)
	if err != nil {
		out.State = api.TrustNone
		return out
	}
	var extra []string
	for _, s := range projectSkillsWithScripts(sk, dir, states) {
		h, err := s.ContentHash()
		if err != nil {
			h = "unreadable"
		}
		extra = append(extra, "skill:"+s.Name+":"+h)
		rel := projectSkillDisplayRel(dir, states, s.HostDir())
		out.Pending = append(out.Pending, api.ProjectItem{File: rel, Kind: "skill_scripts", Key: s.Name, Value: fmt.Sprint(len(s.Scripts))})
	}
	out.Hash = p.Hash(extra...)
	out.State = trustStore(cfg).State(dir, out.Hash)
	return out
}

func projectSkillDisplayRel(primaryDir string, states []config.ExternalDirState, host string) string {
	hostReal := host
	if real, err := filepath.EvalSymlinks(host); err == nil {
		hostReal = real
	}
	if primaryDir != "" && (pathUnderRoot(primaryDir, host) || pathUnderRoot(primaryDir, hostReal)) {
		if rel, err := filepath.Rel(primaryDir, hostReal); err == nil {
			return filepath.ToSlash(rel)
		}
	}
	for _, st := range states {
		if st.FilesOnly || st.Dir == "" {
			continue
		}
		extReal := st.Dir
		if real, err := filepath.EvalSymlinks(st.Dir); err == nil {
			extReal = real
		}
		if pathUnderRoot(st.Dir, host) || pathUnderRoot(extReal, hostReal) {
			if rel, err := filepath.Rel(extReal, hostReal); err == nil {
				return filepath.ToSlash(filepath.Join(filepath.Base(st.Dir), rel))
			}
		}
	}
	return filepath.ToSlash(host)
}

// projectSkillsWithScripts are the skills in the workspace and context-enabled
// external directories that ship scripts, by name.
func projectSkillsWithScripts(sk *skills.Provider, dir string, states []config.ExternalDirState) []*skills.Skill {
	var roots []string
	if dir != "" {
		roots = append(roots, dir)
		if real, err := filepath.EvalSymlinks(dir); err == nil && real != "" {
			roots = append(roots, real)
		}
	}
	for _, st := range states {
		if st.FilesOnly || st.Dir == "" {
			continue
		}
		roots = append(roots, st.Dir)
		if real, err := filepath.EvalSymlinks(st.Dir); err == nil && real != "" {
			roots = append(roots, real)
		}
	}
	var out []*skills.Skill
	for _, s := range sk.List() {
		if len(s.Scripts) == 0 || s.HostDir() == "" {
			continue
		}
		host := s.HostDir()
		hostReal := host
		if real, err := filepath.EvalSymlinks(host); err == nil {
			hostReal = real
		}
		if slices.ContainsFunc(roots, func(r string) bool {
			return pathUnderRoot(r, host) || pathUnderRoot(r, hostReal)
		}) {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func skillUntrustedRoots(cfg *config.Config, sk *skills.Provider, states []config.ExternalDirState, forRun bool, proj api.ProjectSettings) []string {
	if forRun || cfg == nil {
		return nil
	}
	var roots []string
	seen := map[string]bool{}
	addRoot := func(r string) {
		if r == "" {
			return
		}
		c := filepath.Clean(r)
		if !seen[c] {
			seen[c] = true
			roots = append(roots, c)
		}
		if real, err := filepath.EvalSymlinks(c); err == nil && real != "" {
			real = filepath.Clean(real)
			if !seen[real] {
				seen[real] = true
				roots = append(roots, real)
			}
		}
	}
	dir, _ := config.CanonicalWorkspace(cfg.Tools.WorkspaceDir)
	if cfg.Project != nil && proj.State != api.TrustTrusted && proj.State != api.TrustNone {
		addRoot(cfg.Tools.WorkspaceDir)
		addRoot(dir)
	}
	trust := skillTrust(cfg)
	for _, s := range projectSkillsWithScripts(sk, dir, states) {
		if h, err := s.ContentHash(); err == nil && isSkillReviewed(trust, s.HostDir(), h) {
			continue
		}
		matched := false
		if s.OriginRoot != "" {
			addRoot(s.OriginRoot)
			matched = true
		}
		hostReal := s.HostDir()
		if real, err := filepath.EvalSymlinks(hostReal); err == nil {
			hostReal = real
		}
		for _, st := range states {
			if st.FilesOnly || st.Dir == "" {
				continue
			}
			extReal := st.Dir
			if real, err := filepath.EvalSymlinks(st.Dir); err == nil {
				extReal = real
			}
			if pathUnderRoot(st.Dir, s.HostDir()) || pathUnderRoot(extReal, hostReal) {
				addRoot(st.Dir)
				matched = true
			}
		}
		if !matched {
			addRoot(cfg.Tools.WorkspaceDir)
			addRoot(dir)
		}
	}
	return roots
}

func isSkillReviewed(trust *config.HashTrust, hostDir, hash string) bool {
	if trust == nil || hostDir == "" {
		return false
	}
	if trust.Reviewed(hostDir, hash) {
		return true
	}
	if real, err := filepath.EvalSymlinks(hostDir); err == nil && real != "" && real != hostDir {
		return trust.Reviewed(real, hash)
	}
	return false
}

// loadProject decides, as the workspace opens, whether its project
// settings that need trust apply: trusted as they are now, or for this
// run (--trust-project, or the deprecated trust_workspace). Otherwise its
// skills' scripts don't run. It reports what the files ask that a
// project may not.
func (w *Workspace) loadProject(cfg *config.Config, forRun bool, warn func(string)) {
	w.forRunTrust = forRun
	states := w.contextExternalDirs()
	w.project = reviewProject(cfg, w.skills, states)
	p := cfg.Project
	if p == nil {
		cfg.Skills.Policy.UntrustedRoots = skillUntrustedRoots(cfg, w.skills, states, forRun, w.project)
		return
	}
	for _, it := range p.Ignored {
		switch it.Reason {
		case config.ReasonNever:
			warn(i18n.T("project.ignored_never", "file", it.File, "key", it.Key))
		case config.ReasonUnknown:
			warn(i18n.T("project.ignored_unknown", "file", it.File, "key", it.Key))
		}
	}
	for _, prob := range p.Problems {
		warn(i18n.T("project.unreadable", "problem", prob))
	}
	if local := filepath.Join(cfg.Tools.WorkspaceDir, config.ProjectFiles[1]); memory.TrackedByGit(local) {
		warn(i18n.T("project.local_tracked", "path", local))
	}
	switch {
	case w.project.State == api.TrustNone:
	case w.project.State == api.TrustTrusted || forRun:
		p.ApplyTrusted(cfg)
		w.project.Loaded = true
		w.project.Ignored = items(p.Ignored)
		if w.project.State == api.TrustTrusted {
			trustProjectSkills(cfg, w.skills, states) // reviewed with the project
		}
	default:
	}
	cfg.Skills.Policy.UntrustedRoots = skillUntrustedRoots(cfg, w.skills, states, forRun, w.project)
}

// ProjectSettings are the workspace's project settings, as they were when
// it opened, with the trust decision as it is now.
func (w *Workspace) ProjectSettings() api.ProjectSettings {
	w.cfgMu.RLock()
	out := w.project
	w.cfgMu.RUnlock()
	if dir, err := config.CanonicalWorkspace(w.Dir()); err == nil && out.Hash != "" {
		out.State = trustStore(w.cfg).State(dir, out.Hash)
	}
	return out
}

// TrustProject records trusting or declining the workspace's project
// settings as they are now (their hash): they load when it next opens.
func (w *Workspace) TrustProject(hash string, trusted bool) error {
	if err := TrustProject(w.settings(), hash, trusted); err != nil {
		return err
	}
	w.RefreshSkillPolicy()
	if w.engine != nil {
		w.cfgMu.RLock()
		loaded := w.project.Loaded || w.forRunTrust
		w.cfgMu.RUnlock()
		st := w.ProjectSettings().State
		w.engine.SetProjectTrusted(w.forRunTrust || st == api.TrustTrusted || (loaded && st != api.TrustDeclined))
	}
	return nil
}

// ForgetProjectTrust forgets the decision about the workspace's project
// settings: they wait for trust again.
func (w *Workspace) ForgetProjectTrust() error { return ForgetProjectTrust(w.cfg) }

func trustStore(cfg *config.Config) *config.TrustStore {
	dir := cfg.Dir
	if dir == "" {
		dir = config.ConfigDir("")
	}
	return config.OpenTrustStore(dir)
}

// configDirArg is the settings directory to load cfg's again from.
func configDirArg(cfg *config.Config) string { return cfg.Dir }

func items(in []config.ProjectItem) []api.ProjectItem {
	out := make([]api.ProjectItem, len(in))
	for i, it := range in {
		out[i] = api.ProjectItem{File: it.File, Kind: it.Kind, Key: it.Key, Value: it.Value, Reason: it.Reason}
	}
	return out
}
