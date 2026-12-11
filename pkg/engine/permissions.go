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
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/retail-cortex/blitz/pkg/api"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
)

// ListPermissionRules returns the rules in force: deny, then ask, then
// allow. A rule from the settings is labelled with the file it's in:
// global, or the workspace's.
func (w *Workspace) ListPermissionRules() []api.PermissionRule {
	own, _, _ := config.ScopePermissions("", w.Dir())
	inWorkspace := func(effect, rule string) bool {
		list := map[string][]string{"allow": own.Allow, "ask": own.Ask, "deny": own.Deny}[effect]
		for _, r := range list {
			if c, err := config.ValidatePermissionRule(effect, r); err == nil && c == rule {
				return true
			}
		}
		return false
	}
	var out []api.PermissionRule
	for _, r := range w.tools.Rules().List() {
		source := r.Source
		if source == tools.SourceConfig {
			source = string(api.ScopeGlobal)
			if inWorkspace(string(r.Effect), r.String()) {
				source = string(api.ScopeWorkspace)
			}
		}
		out = append(out, api.PermissionRule{Effect: string(r.Effect), Rule: r.String(), Source: source})
	}
	return out
}

// AddPermissionRule adds a rule for this session and, with a scope, to
// that settings file's [permissions]: global, or the workspace's own. It
// applies at once, except read rules, which need saving and apply from the
// next start.
func (w *Workspace) AddPermissionRule(effect, rule string, save api.Scope) (api.PermissionChange, error) {
	r, err := tools.ParsePermissionRule(tools.Effect(effect), rule, tools.SourceSession)
	if err != nil {
		return api.PermissionChange{}, err
	}
	out := api.PermissionChange{Rule: r.String()}
	if r.Kind == tools.RuleRead {
		out.NextStart = true
		if save == api.ScopeSession {
			return out, errors.New("read rules become blocked paths, fixed when the workspace opens: save it (it applies from the next start)")
		}
	}
	if save != api.ScopeSession {
		// Saved, the rule comes back with the settings; only if saving
		// failed is it this session's.
		out.Saved.Path, _, out.Saved.Err = config.AddPermissionRule("", w.scopeDir(save), effect, out.Rule)
		if out.Saved.Err == nil {
			if err := w.reloadSavedPermissions(); err == nil {
				return out, nil
			}
			// Saved, but not read back: it's this session's until then.
		}
	}
	if r.Kind != tools.RuleRead {
		if err := w.tools.Rules().Add(r.Effect, rule, tools.SourceSession); err != nil {
			return api.PermissionChange{}, err
		}
	}
	return out, nil
}

// RemovePermissionRule removes a rule (any effect) for this session and,
// with a scope, from that settings file. A project file's rule or a
// built-in one isn't removed: it's refused, naming where it's changed
// (spec_031 PRJ-41).
func (w *Workspace) RemovePermissionRule(rule string, save api.Scope) (api.PermissionChange, error) {
	return w.RemovePermissionRuleOf(rule, "", save)
}

// RemovePermissionRuleOf is RemovePermissionRule for the rule with one
// effect ("allow", "ask" or "deny"; "" every effect), so removing a
// session's ask leaves a deny of the same text (N26 desktop-1#15).
func (w *Workspace) RemovePermissionRuleOf(rule, effect string, save api.Scope) (api.PermissionChange, error) {
	out := api.PermissionChange{Rule: strings.TrimSpace(rule)}
	switch tools.Effect(effect) {
	case "", tools.EffectAllow, tools.EffectAsk, tools.EffectDeny:
	default:
		return out, fmt.Errorf("%w: effect %q is none of allow, ask and deny", api.ErrBadRule, effect)
	}
	if r, err := tools.ParsePermissionRule(tools.EffectDeny, rule, ""); err == nil {
		out.Rule = r.String()
	}
	// The organization's tools.off are merged into the deny rules: removing
	// one would switch an org-disabled tool back on (N26 engine-top-2#3).
	for _, off := range w.settings().Org.Policy.Tools.Off {
		if effect != "" && tools.Effect(effect) != tools.EffectDeny {
			break
		}
		if c, err := tools.ParsePermissionRule(tools.EffectDeny, off, ""); err == nil && c.String() == out.Rule {
			return out, fmt.Errorf("%s is turned off by your organization's policy: it can't be removed", out.Rule)
		}
	}
	for _, r := range w.tools.Rules().List() {
		if r.String() != out.Rule || (effect != "" && string(r.Effect) != effect) {
			continue
		}
		switch r.Source {
		case tools.SourceProject:
			return out, fmt.Errorf("%s comes from the project's %s: change it there", out.Rule, filepath.Join(".blitz", "settings.toml"))
		case tools.SourceBuiltIn:
			return out, fmt.Errorf("%s is one of the built-in read-only rules: turn them off with read_only_defaults = false under [permissions]", out.Rule)
		}
	}
	out.Removed = w.tools.Rules().Remove(rule, tools.Effect(effect), tools.SourceConfig, tools.SourceFlag, tools.SourceSession)
	if save != api.ScopeSession {
		var n int
		out.Saved.Path, n, out.Saved.Err = config.RemovePermissionRule("", w.scopeDir(save), out.Rule)
		out.Removed = max(out.Removed, n) // a saved rule this session didn't load still counts
		_ = w.reloadSavedPermissions()    // the rule is gone already; it warns
	}
	return out, nil
}

// scopeDir is the workspace argument config's functions take for a
// scope: "" for global, the workspace's directory for its own.
func (w *Workspace) scopeDir(s api.Scope) string {
	if s == api.ScopeWorkspace {
		return w.Dir()
	}
	return ""
}

// reloadSavedPermissions reads the saved rules again after a change here.
// What it couldn't read or apply is a warning, and its error.
func (w *Workspace) reloadSavedPermissions() error {
	cfg, err := config.LoadWorkspace("", w.Dir())
	if err == nil {
		err = w.ReloadPermissions(cfg)
	}
	if err != nil {
		w.warn("reading the saved permission rules again: " + err.Error())
	}
	return err
}

// ReloadPermissions applies cfg's [permissions] (global and the
// workspace's, and the built-in read-only rules if on) in place of the
// ones from the settings: after a settings change while a session runs.
// Session and flag rules stay; read rules apply from the next start.
// Rules that can't be read are left out, and PermissionsProblem says why
// until a reload applies them all.
func (w *Workspace) ReloadPermissions(cfg *config.Config) error {
	w.setSettings(func(c *config.Config) { c.Permissions, c.ProjectPermissions = cfg.Permissions, cfg.ProjectPermissions })
	err := errors.Join(w.tools.Rules().ReplaceConfigured(cfg.Permissions), w.tools.Rules().ReplaceProject(cfg.ProjectPermissions))
	w.permMu.Lock()
	w.permProblem = err
	w.permMu.Unlock()
	return err
}

// PermissionsProblem is why some of the settings' permission rules were
// left out at the last reload, or nil when all apply. Until they're fixed
// those rules aren't enforced, and the workspace won't open with them at
// the next start.
func (w *Workspace) PermissionsProblem() error {
	w.permMu.Lock()
	defer w.permMu.Unlock()
	return w.permProblem
}
