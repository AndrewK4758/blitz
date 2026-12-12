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

package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/skills/builtin"
)

// ExternalOrigin identifies a mounted external workspace root and its mode.
type ExternalOrigin struct {
	Dir  string
	Mode string // "ro" or "rw"
}

// Provider discovers, indexes, and activates skills across embedded and external paths.
type Provider struct {
	mu      sync.RWMutex
	skills  map[string]*Skill
	builtin map[string]bool
	// dirs are the folders searched, and stamps what they held when last
	// searched: a skill added, edited, replaced or removed (by a registry
	// install, /skills update, the agent, an editor) changes its stamp,
	// and the next look searches again (SK-95).
	dirs   []string
	stamps map[string]string
	// locked are the folders whose skills the organization locks
	// (spec_053 EN-81), and lockedBy the skills found in them, by name:
	// a skill of a locked name from any other folder isn't used.
	locked   map[string]bool
	lockedBy map[string]string
	// versions are each agent's own versions of its skills, by folder
	// (SetVersions), and byDir each such folder's skill, loaded once.
	versions   func(agent string) map[string]string
	byDir      map[string]*Skill
	versionGen uint64
	origins    []ExternalOrigin
	rawOrigins []string
	blocked    func(string) bool
}

// NewProvider initializes the skills provider with embedded built-in skills.
func NewProvider() (*Provider, error) {
	return NewProviderFromFS(builtin.FS)
}

// NewProviderFromFS initializes the skills provider with built-in skills from fsys.
func NewProviderFromFS(fsys fs.FS) (*Provider, error) {
	p := &Provider{
		skills:   make(map[string]*Skill),
		builtin:  make(map[string]bool),
		locked:   make(map[string]bool),
		lockedBy: make(map[string]string),
	}

	if err := p.loadBuiltins(fsys); err != nil {
		return nil, fmt.Errorf("failed to load embedded skills: %w", err)
	}

	return p, nil
}

// Builtins are the skills Blitz ships with, by name: what every workspace
// has before it finds any of its own (Settings › Resources › Skills lists them).
func Builtins() ([]*Skill, error) {
	p, err := NewProvider()
	if err != nil {
		return nil, err
	}
	return p.listLocked(), nil
}

func (p *Provider) loadEmbeddedSkills() error { return p.loadBuiltins(builtin.FS) }

// loadBuiltins adds the skills in fsys as built-in ones.
func (p *Provider) loadBuiltins(fsys fs.FS) error {
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "SKILL.md" {
			return nil
		}

		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}

		skill, err := ParseSkillMD(data, "builtin://"+path)
		if err != nil {
			return err // a broken built-in is Blitz's bug, not to vanish quietly
		}
		if skill.Name != "" {
			skill.fsys, skill.root = fsys, filepath.ToSlash(filepath.Dir(path))
			skill.scanBundle()
			p.skills[skill.Name] = skill
			p.builtin[skill.Name] = true
		}
		return nil
	})

	return err
}

// LoadFolder reads the skill in folder dir (its SKILL.md and what's
// beside it), as discovery would.
func LoadFolder(dir string) (*Skill, error) {
	p := filepath.Join(dir, "SKILL.md")
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	s, err := ParseSkillMD(data, p)
	if err != nil {
		return nil, err
	}
	s.fsys, s.root, s.hostDir = os.DirFS(dir), ".", dir
	s.scanBundle()
	return s, nil
}

// Lock marks dirs as the organization's locked skill folders (spec_053
// EN-81): a skill found in one wins over a skill of its name in any
// other folder, whichever is searched first, and the clash is reported.
// An empty dir is ignored. Call it before DiscoverExternal.
func (p *Provider) Lock(dirs ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, d := range dirs {
		if d != "" {
			p.locked[d] = true
		}
	}
}

// DiscoverExternal scans search directories for SKILL.md files. External
// skills cannot replace built-in ones; conflicts are reported in the returned
// (joined) error while other skills still load.
func (p *Provider) DiscoverExternal(dirs []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, d := range dirs {
		if !slices.Contains(p.dirs, d) {
			p.dirs = append(p.dirs, d)
		}
	}
	err := p.discover(dirs)
	p.stamps = p.stampsLocked(p.dirs)
	return err
}

func (p *Provider) setOriginsLocked(origins []ExternalOrigin) {
	out := make([]ExternalOrigin, 0, len(origins))
	raw := make([]string, 0, len(origins))
	for _, o := range origins {
		dir := filepath.Clean(config.ExpandHome(o.Dir))
		raw = append(raw, dir)
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			dir = real
		}
		out = append(out, ExternalOrigin{Dir: filepath.Clean(dir), Mode: o.Mode})
	}
	p.origins = out
	p.rawOrigins = raw
}

func (p *Provider) setDirsLocked(dirs []string) {
	p.dirs = make([]string, 0, len(dirs))
	for _, d := range dirs {
		if d != "" && !slices.Contains(p.dirs, d) {
			p.dirs = append(p.dirs, d)
		}
	}
}

func (p *Provider) pruneRemovedOriginDirsLocked(prevOrigins []ExternalOrigin, prevRaw []string) {
	if len(prevOrigins) == 0 || len(p.dirs) == 0 {
		return
	}
	kept := p.dirs[:0]
	for _, d := range p.dirs {
		expanded := config.ExpandHome(d)
		oldOrigin, _ := matchExternalOrigin(prevOrigins, prevRaw, expanded)
		newOrigin, _ := matchExternalOrigin(p.origins, p.rawOrigins, expanded)
		if oldOrigin != "" && newOrigin == "" {
			continue
		}
		kept = append(kept, d)
	}
	clear(p.dirs[len(kept):])
	p.dirs = kept
}

// SetExternalOrigins records the mounted external roots so discovered skills
// carry their external OriginRoot and ro/rw Mode across reloads.
func (p *Provider) SetExternalOrigins(origins []ExternalOrigin) {
	p.mu.Lock()
	defer p.mu.Unlock()
	prevOrigins, prevRaw := p.origins, p.rawOrigins
	p.setOriginsLocked(origins)
	p.pruneRemovedOriginDirsLocked(prevOrigins, prevRaw)
	p.versionGen++
	clear(p.byDir)
	p.reconfineSkillsLocked(false)
	p.stamps = p.stampsLocked(p.dirs)
}

// SetExternalContext atomically updates external-root confinement, origins, and
// search directories under a single lock so concurrent readers never observe
// mismatched dirs and origins during live context reload. When dirs is nil,
// existing discovered skills are re-confined without changing non-removed dirs.
func (p *Provider) SetExternalContext(origins []ExternalOrigin, blocked func(string) bool, dirs []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	prevOrigins, prevRaw := p.origins, p.rawOrigins
	p.blocked = blocked
	p.setOriginsLocked(origins)
	p.versionGen++
	clear(p.byDir)
	if dirs == nil {
		p.pruneRemovedOriginDirsLocked(prevOrigins, prevRaw)
		p.reconfineSkillsLocked(true)
		p.stamps = p.stampsLocked(p.dirs)
		return nil
	}
	p.setDirsLocked(dirs)
	return p.rediscover(p.stampsLocked(p.dirs))
}

// SetDirs replaces the external search directories in exact precedence order
// and rediscovers non-builtin skills while keeping built-ins, SwitchOff,
// SetVersions, and organization Lock directories intact.
func (p *Provider) SetDirs(dirs []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.setDirsLocked(dirs)
	return p.rediscover(p.stampsLocked(p.dirs))
}

func matchExternalOrigin(origins []ExternalOrigin, rawOrigins []string, hostDir string) (string, string) {
	if hostDir == "" || len(origins) == 0 {
		return "", ""
	}
	rawCand := filepath.Clean(hostDir)
	if !filepath.IsAbs(rawCand) {
		if abs, err := filepath.Abs(rawCand); err == nil {
			rawCand = abs
		}
	}
	realCand := config.EvalPathOrClean(rawCand)
	bestRoot, bestMode := "", ""
	for i, o := range origins {
		oDir := filepath.Clean(o.Dir)
		oReal := config.EvalPathOrClean(oDir)
		matched := withinOriginRoot(oDir, rawCand) || withinOriginRoot(oReal, realCand) || withinOriginRoot(oDir, realCand)
		if !matched && i < len(rawOrigins) && rawOrigins[i] != "" {
			matched = withinOriginRoot(filepath.Clean(rawOrigins[i]), rawCand)
		}
		if !matched {
			continue
		}
		if bestRoot == "" || len(oReal) > len(bestRoot) {
			bestRoot, bestMode = oReal, o.Mode
		}
	}
	return bestRoot, bestMode
}

func withinOriginRoot(root, cand string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		rel, err := filepath.Rel(strings.ToLower(root), strings.ToLower(cand))
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
	}
	rel, err := filepath.Rel(root, cand)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// heavyDirs are folders a skill may keep an environment or a repository
// in, which hold no skill: each turn's look skips them.
var heavyDirs = []string{".git", "node_modules", ".venv", "venv", "__pycache__"}

func folderStamp(dir string) string {
	if _, err := os.Stat(dir); err != nil {
		return ""
	}
	h := sha256.New()
	_ = walkSkillFiles(dir, func(path string) {
		if info, err := os.Stat(path); err == nil {
			fmt.Fprintf(h, "%s\x00%d\x00%d", path, info.Size(), info.ModTime().UnixNano())
		}
		if info, err := os.Stat(filepath.Dir(path)); err == nil {
			fmt.Fprintf(h, "\x00%d", info.ModTime().UnixNano())
		}
		h.Write([]byte{'\n'})
	})
	return hex.EncodeToString(h.Sum(nil))
}

// walkSkillFiles calls found with each SKILL.md under dir, skipping
// heavyDirs, which both the stamp and discovery skip (a SKILL.md an npm
// package ships in node_modules isn't the workspace's skill), and
// returns the folders it couldn't read.
func walkSkillFiles(dir string, found func(path string)) error {
	var errs []error
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			errs = append(errs, err)
			return nil
		}
		if d.IsDir() && path != dir && slices.Contains(heavyDirs, d.Name()) {
			return filepath.SkipDir
		}
		if !d.IsDir() && d.Name() == "SKILL.md" {
			found(path)
		}
		return nil
	})
	return errors.Join(append(errs, err)...)
}

// Refresh searches the folders again when what they hold changed since it
// last did, so skills installed, edited or removed meanwhile come and go
// without a restart, and reports whether it did. Their problems were
// reported when the workspace opened; doctor reports a new one.
func (p *Provider) Refresh() bool {
	p.mu.RLock()
	if len(p.dirs) == 0 {
		p.mu.RUnlock()
		return false
	}
	same := maps.Equal(p.stampsLocked(p.dirs), p.stamps)
	p.mu.RUnlock()
	if same {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.stampsLocked(p.dirs)
	if maps.Equal(now, p.stamps) {
		return false // another look did it
	}
	p.rediscover(now)
	return true
}

// Reload searches the folders again whether or not they look changed
// (/reload), and returns what couldn't be loaded.
func (p *Provider) Reload() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.rediscover(p.stampsLocked(p.dirs))
}

// rediscover drops the external skills and searches the folders again,
// which now holds; p.mu is held.
func (p *Provider) rediscover(now map[string]string) error {
	for name := range p.skills {
		if !p.builtin[name] {
			delete(p.skills, name)
		}
	}
	clear(p.lockedBy)
	p.versionGen++
	clear(p.byDir)
	err := p.discover(p.dirs)
	p.stamps = now
	return err
}

// SwitchOff takes the built-in skills named out (the organization's
// policy, spec_053 EN-31); a name that isn't a built-in skill's is
// ignored. A search again doesn't bring them back.
func (p *Provider) SwitchOff(names []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, name := range names {
		if p.builtin[name] {
			if s := p.skills[name]; s != nil && s.hostDir == "" { // the built-in one, not a file in its place
				delete(p.skills, name)
			}
		}
	}
}

// refresh is Refresh for a look at the skills.
func (p *Provider) refresh() { p.Refresh() }

// External counts the skills found in the folders (not built in).
func (p *Provider) External() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	n := 0
	for name := range p.skills {
		if !p.builtin[name] {
			n++
		}
	}
	return n
}

// discover adds the skills in dirs; p.mu is held.
func (p *Provider) discover(dirs []string) error {
	var errs []error
	addSkill := func(path string, data []byte, locked, confined bool, extRoot, extReal string) {
		skill, err := ParseSkillMD(data, path)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", path, err))
			return
		}
		if p.builtin[skill.Name] {
			errs = append(errs, fmt.Errorf("%s: skill name %q is reserved by a built-in skill", path, skill.Name))
			return
		}
		if skill.Name == "" {
			return
		}
		if by, ok := p.lockedBy[skill.Name]; ok && !locked {
			errs = append(errs, fmt.Errorf("%s: skill %q is locked by your organization (%s); this one isn't used", path, skill.Name, by))
			return
		}
		if old := p.skills[skill.Name]; old != nil && locked && p.lockedBy[skill.Name] == "" {
			errs = append(errs, fmt.Errorf("%s: skill %q is locked by your organization; %s isn't used", old.Path, skill.Name, path))
		}
		if locked {
			p.lockedBy[skill.Name] = path
		}
		// Its resources, references and scripts, from its folder.
		skillDir := filepath.Dir(path)
		skill.fsys, skill.root, skill.hostDir = os.DirFS(skillDir), ".", skillDir
		skill.OriginRoot, skill.Mode = matchExternalOrigin(p.origins, p.rawOrigins, skillDir)
		if confined {
			skill.confined, skill.extRoot, skill.extReal, skill.blocked = true, extRoot, extReal, p.blocked
		}
		skill.scanBundle()
		p.skills[skill.Name] = skill
	}

	for _, dir := range dirs {
		expandedDir := config.ExpandHome(dir)
		locked := p.locked[dir] || p.locked[expandedDir]
		if extRoot, extReal, subRel, ok := p.matchOriginLocked(expandedDir); ok {
			if err := walkConfinedSkillFiles(extRoot, extReal, subRel, p.blocked, true, func(path string, _ fs.FileInfo, data []byte) {
				addSkill(path, data, locked, true, extRoot, extReal)
			}); err != nil {
				errs = append(errs, err)
			}
			continue
		}

		if _, err := os.Stat(expandedDir); os.IsNotExist(err) {
			continue
		}

		// Reported rather than skipped silently: a typo in the front
		// matter, or a folder that can't be read, shouldn't make a skill
		// vanish without a word.
		if err := walkSkillFiles(expandedDir, func(path string) {
			data, err := os.ReadFile(path)
			if err != nil {
				errs = append(errs, err)
				return
			}
			addSkill(path, data, locked, false, "", "")
		}); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// IsBuiltin reports whether name is a built-in skill's, which a skill on
// disk can't take.
func (p *Provider) IsBuiltin(name string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.builtin[name]
}

// List returns all discovered skills sorted by name.
func (p *Provider) List() []*Skill {
	p.refresh()
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.listLocked()
}

// listLocked requires p.mu to be held. Search uses it rather than List because
// re-acquiring an RWMutex read lock can deadlock when a writer is waiting.
func (p *Provider) listLocked() []*Skill {
	result := make([]*Skill, 0, len(p.skills))
	for _, skill := range p.skills {
		result = append(result, skill)
	}

	sort.Slice(result, func(i, j int) bool {
		return result[i].Name < result[j].Name
	})

	return result
}

// Search filters skills matching query in name, description, or tags.
func (p *Provider) Search(query string) []*Skill {
	p.refresh()
	p.mu.RLock()
	defer p.mu.RUnlock()

	if query == "" {
		return p.listLocked()
	}

	matches := []*Skill{}
	for _, skill := range p.skills {
		if skill.Matches(query) {
			matches = append(matches, skill)
		}
	}

	sort.Slice(matches, func(i, j int) bool {
		return matches[i].Name < matches[j].Name
	})

	return matches
}

// Get returns a skill by name.
func (p *Provider) Get(name string) (*Skill, bool) {
	p.refresh()
	p.mu.RLock()
	defer p.mu.RUnlock()

	s, ok := p.skills[name]
	return s, ok
}

// SetVersions gives the provider each agent's own versions of its skills
// (spec_053 EN-82): versions(agent) is, by skill name, the folder of the
// version that agent was published with, or nil for none. Called once,
// before the provider's first use by an agent.
func (p *Provider) SetVersions(versions func(agent string) map[string]string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.versions = versions
}

// GetFor is the skill name as agent runs it: its own version when the
// organization published it with one (EN-82), else the provider's.
func (p *Provider) GetFor(agent, name string) (*Skill, bool) {
	if s, ok := p.versionOf(agent, name); ok {
		return s, true
	}
	return p.Get(name)
}

// ListFor is every skill as agent runs it: the provider's, with each its
// own version replaces.
func (p *Provider) ListFor(agent string) []*Skill {
	all := p.List()
	for i, s := range all {
		if v, ok := p.versionOf(agent, s.Name); ok {
			all[i] = v
		}
	}
	return all
}

// versionOf is agent's own version of the skill name, loaded once a folder.
func (p *Provider) versionOf(agent, name string) (*Skill, bool) {
	for attempt := 0; ; attempt++ {
		p.mu.RLock()
		versions := p.versions
		origins := slices.Clone(p.origins)
		rawOrigins := slices.Clone(p.rawOrigins)
		blocked := p.blocked
		gen := p.versionGen
		p.mu.RUnlock()
		if versions == nil || agent == "" {
			return nil, false
		}
		dir := versions(agent)[name]
		if dir == "" {
			return nil, false
		}
		p.mu.RLock()
		s, ok := p.byDir[dir]
		curGen := p.versionGen
		p.mu.RUnlock()
		if ok && curGen == gen {
			return s, s != nil
		}
		origin, mode := matchExternalOrigin(origins, rawOrigins, dir)
		var err error
		if origin != "" {
			s, err = loadConfinedFolder(dir, origin, blocked)
			if err == nil {
				s.OriginRoot, s.Mode = origin, mode
			}
		} else {
			s, err = LoadFolder(dir)
		}
		if err != nil || s.Name != name {
			s = nil // the provider's own, then
		}
		p.mu.Lock()
		if p.versionGen != gen && attempt == 0 {
			p.mu.Unlock()
			continue
		}
		if p.versionGen == gen {
			if p.byDir == nil {
				p.byDir = map[string]*Skill{}
			}
			p.byDir[dir] = s
		}
		p.mu.Unlock()
		return s, s != nil
	}
}
