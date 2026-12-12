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

// Package agents loads the agents a workspace offers: the built-in ones and
// Markdown files with YAML frontmatter from ~/.blitz/agents, the project's
// .agents/agents (prompt text, loaded without trust; a project's agent
// may loosen the permission mode only once the project is trusted) and
// enabled plugins, each a name, a description, a system
// prompt, the tools it may use and optionally its own model
// (spec_014_agents).
package agents

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/agents/builtin"
)

// Registry manages discovered and built-in agents.
type Registry struct {
	mu      sync.RWMutex
	agents  map[string]*AgentSpec
	builtin map[string]bool
	// dirs are the external folders loaded, in order; stamp is what they
	// held then (see Refresh).
	dirs  []string
	stamp string
	// locked are the organization's locked folders (see Lock).
	locked []string
	// reload keeps one load at a time, so an older one can't win.
	reload sync.Mutex
	// hide, set before the first load, skips a file's agent (its folder,
	// its name): a global agent switched off in this workspace (STU-15).
	hide          func(dir, name string) bool
	confinedRoots []string
	blocked       func(string) bool
}

// Hide makes loading skip the agents f picks (by folder and name): the
// global agents this workspace turned off. Call it before loading; f is
// asked at each load, so a change shows once the agents load again
// (Invalidate, then Refresh).
func (r *Registry) Hide(f func(dir, name string) bool) { r.hide = f }

// NewRegistry creates a new Registry and loads built-in embedded agent specs.
func NewRegistry() (*Registry, error) {
	r := &Registry{
		agents:  make(map[string]*AgentSpec),
		builtin: make(map[string]bool),
	}

	if err := r.loadEmbeddedAgents(); err != nil {
		return nil, fmt.Errorf("failed to load embedded agents: %w", err)
	}

	return r, nil
}

func (r *Registry) loadEmbeddedAgents() error {
	entries, err := builtin.FS.ReadDir(".")
	if err != nil {
		return err
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}

		data, err := builtin.FS.ReadFile(entry.Name())
		if err != nil {
			return fmt.Errorf("failed to read embedded agent %s: %w", entry.Name(), err)
		}

		spec, err := ParseMarkdownSpec(data)
		if err != nil {
			return fmt.Errorf("failed to parse embedded agent %s: %w", entry.Name(), err)
		}

		r.agents[spec.Name] = spec
		r.builtin[spec.Name] = true
	}

	return nil
}

// LoadExternalAgents scans directories for user-defined .md agent specifications.
// A leading "~" is expanded. External specs may add new agents but may not
// replace built-in ones, since that would let a directory silently swap the
// system prompt and tool list of a trusted persona. Rejected or unparsable
// specs are reported in the returned (joined) error; valid ones are still
// loaded. The directories are remembered for Refresh.
func (r *Registry) LoadExternalAgents(dirs ...string) error {
	r.reload.Lock()
	defer r.reload.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, dir := range dirs {
		r.dirs = append(r.dirs, config.ExpandHome(dir))
	}
	r.stamp = stamp(r.dirs, r.confinedRoots, r.blocked)
	return errors.Join(r.load(r.agents, dirs, r.confinedRoots, r.blocked)...)
}

// SetExternalDirs replaces the external agent search directories in exact
// precedence order and reloads all non-builtin agents while preserving built-ins,
// SwitchOff removals, Hide filters, and organization Lock directories.
func (r *Registry) SetExternalDirs(dirs ...string) error {
	r.reload.Lock()
	defer r.reload.Unlock()
	r.mu.RLock()
	roots := append([]string(nil), r.confinedRoots...)
	blocked := r.blocked
	r.mu.RUnlock()
	return r.setExternalDirsLocked(roots, blocked, false, dirs...)
}

// SetExternalContext atomically updates external root confinement, blocked-path
// filtering, and search directories under r.reload so Refresh never observes
// mismatched dirs and confinedRoots during live context reload.
func (r *Registry) SetExternalContext(roots []string, blocked func(string) bool, dirs ...string) error {
	r.reload.Lock()
	defer r.reload.Unlock()
	return r.setExternalDirsLocked(cleanConfinedRoots(roots), blocked, true, dirs...)
}

func (r *Registry) setExternalDirsLocked(roots []string, blocked func(string) bool, updateConfinement bool, dirs ...string) error {
	expanded := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if d != "" {
			expanded = append(expanded, config.ExpandHome(d))
		}
	}
	r.mu.RLock()
	agents := make(map[string]*AgentSpec, len(r.agents))
	for name, spec := range r.agents {
		if r.builtin[name] {
			agents[name] = spec
		}
	}
	r.mu.RUnlock()
	now := stamp(expanded, roots, blocked)
	errs := r.load(agents, expanded, roots, blocked)
	r.mu.Lock()
	if updateConfinement {
		r.confinedRoots, r.blocked = roots, blocked
	}
	r.dirs, r.agents, r.stamp = expanded, agents, now
	r.mu.Unlock()
	return errors.Join(errs...)
}

// ReplaceExternalDirs removes dirs in remove from the tracked external
// directories, appends dirs in add, and invalidates the stamp so the next
// Refresh reloads external agents from the updated directory list.
func (r *Registry) ReplaceExternalDirs(remove, add []string) {
	r.reload.Lock()
	defer r.reload.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(remove) > 0 {
		drop := make(map[string]bool, len(remove))
		for _, dir := range remove {
			drop[config.ExpandHome(dir)] = true
		}
		r.dirs = slices.DeleteFunc(r.dirs, func(dir string) bool { return drop[dir] })
	}
	for _, dir := range add {
		expanded := config.ExpandHome(dir)
		if !slices.Contains(r.dirs, expanded) {
			r.dirs = append(r.dirs, expanded)
		}
	}
	r.stamp = ""
}

// Refresh loads the external agents again if a file in their directories
// was added, changed or removed since they were last loaded, and reports
// whether it did. An agent whose file is gone is gone.
func (r *Registry) Refresh() (bool, error) {
	r.reload.Lock()
	defer r.reload.Unlock()
	r.mu.RLock()
	dirs, was := r.dirs, r.stamp
	roots := append([]string(nil), r.confinedRoots...)
	blocked := r.blocked
	r.mu.RUnlock()
	now := stamp(dirs, roots, blocked)
	if now == was {
		return false, nil
	}
	r.mu.RLock()
	agents := make(map[string]*AgentSpec, len(r.agents))
	for name, spec := range r.agents {
		if r.builtin[name] {
			agents[name] = spec
		}
	}
	r.mu.RUnlock()
	errs := r.load(agents, dirs, roots, blocked)
	r.mu.Lock()
	r.agents, r.stamp = agents, now
	r.mu.Unlock()
	return true, errors.Join(errs...)
}

// Lock marks dirs as the organization's locked agent folders (spec_053
// EN-81): an agent loaded from one can't be replaced by a later folder's
// of the same name, such as a plugin's; that one is reported instead.
// Call it before loading.
func (r *Registry) Lock(dirs ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, dir := range dirs {
		r.locked = append(r.locked, filepath.Clean(config.ExpandHome(dir)))
	}
}

// isLocked reports whether path is in a locked folder.
func (r *Registry) isLocked(path string) bool {
	for _, dir := range r.locked {
		if path != "" && strings.HasPrefix(path, dir+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// Invalidate makes the next Refresh load the external agents again
// whether or not their files look changed (/reload): an edit that kept a
// file's size and time is seen too.
func (r *Registry) Invalidate() {
	r.mu.Lock()
	r.stamp = "" // no directory set stamps as ""
	r.mu.Unlock()
}

// External counts the agents loaded from files (not built in).
func (r *Registry) External() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	n := 0
	for name := range r.agents {
		if !r.builtin[name] {
			n++
		}
	}
	return n
}

// SwitchOff takes the built-in agents named out (the organization's
// policy, spec_053 EN-31); a name that isn't a built-in agent's is
// ignored. Their names stay reserved: no file takes their place.
func (r *Registry) SwitchOff(names []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, name := range names {
		if r.builtin[name] {
			delete(r.agents, name)
		}
	}
}

// IsBuiltin reports whether name is a built-in agent's.
func (r *Registry) IsBuiltin(name string) bool { return r.builtin[name] }

// load adds the agents in dirs to into (later directories win, but not
// over a locked folder's), returning what couldn't be loaded. r.builtin
// and r.locked are fixed once loading starts.
func (r *Registry) load(into map[string]*AgentSpec, dirs, roots []string, blocked func(string) bool) []error {
	var errs []error
	for _, dir := range dirs {
		dir = config.ExpandHome(dir)
		seen := map[string]string{} // this folder's names, by file
		addSpec := func(path string, data []byte, readErr error) {
			if readErr != nil {
				errs = append(errs, fmt.Errorf("%s: %w", path, readErr))
				return
			}
			spec, err := ParseMarkdownSpec(data)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", path, err))
				return
			}
			if r.builtin[spec.Name] {
				errs = append(errs, fmt.Errorf("%s: agent name %q is reserved by a built-in agent", path, spec.Name))
				return
			}
			if r.hide != nil && r.hide(dir, spec.Name) {
				return
			}
			if prev := into[spec.Name]; prev != nil && r.isLocked(prev.Path) && !r.isLocked(path) {
				errs = append(errs, fmt.Errorf("%s: agent name %q is the organization's locked agent's (%s)", path, spec.Name, prev.Path))
				return
			}
			if other, ok := seen[spec.Name]; ok {
				errs = append(errs, fmt.Errorf("%s: agent name %q is also defined in %s; this file is used", path, spec.Name, other))
			}
			seen[spec.Name] = path
			spec.Path = path
			into[spec.Name] = spec
		}

		if ownerRoot, ownerReal, subRel, ok := matchConfinedRoot(roots, dir); ok {
			_ = walkConfinedAgentFiles(ownerRoot, ownerReal, subRel, blocked, true, func(path string, _ fs.FileInfo, data []byte, readErr error) {
				addSpec(path, data, readErr)
			})
			continue
		}
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			continue
		}
		// The callback never fails, so neither does the walk.
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".md") {
				return nil
			}
			data, readErr := os.ReadFile(path)
			addSpec(path, data, readErr)
			return nil
		})
	}
	return errs
}

// stamp sums up the agent files in dirs (their paths, sizes and times), so
// a change to any of them changes it.
func stamp(dirs, roots []string, blocked func(string) bool) string {
	h := sha256.New()
	for _, dir := range dirs {
		if ownerRoot, ownerReal, subRel, ok := matchConfinedRoot(roots, dir); ok {
			_ = walkConfinedAgentFiles(ownerRoot, ownerReal, subRel, blocked, false, func(path string, info fs.FileInfo, _ []byte, _ error) {
				fmt.Fprintf(h, "%s\x00%d\x00%d\n", path, info.Size(), info.ModTime().UnixNano())
			})
			continue
		}
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".md") {
				return nil
			}
			if info, err := os.Stat(path); err == nil {
				fmt.Fprintf(h, "%s\x00%d\x00%d\n", path, info.Size(), info.ModTime().UnixNano())
			} else {
				fmt.Fprintf(h, "%s\x00?\n", path)
			}
			return nil
		})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Get retrieves an agent spec by name.
func (r *Registry) Get(name string) (*AgentSpec, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	spec, ok := r.agents[name]
	return spec, ok
}

// List returns all registered agents sorted by name.
func (r *Registry) List() []*AgentSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()

	list := make([]*AgentSpec, 0, len(r.agents))
	for _, spec := range r.agents {
		list = append(list, spec)
	}

	sort.Slice(list, func(i, j int) bool {
		return list[i].Name < list[j].Name
	})

	return list
}
