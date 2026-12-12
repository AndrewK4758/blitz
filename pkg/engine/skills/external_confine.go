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
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/retail-cortex/blitz/pkg/config"
)

// SetBlocked sets the blocked-path predicate applied when discovering or
// stamping skills inside external workspace roots, refreshing cached confined
// skills via copy-on-write reload and invalidating versioned lookups.
func (p *Provider) SetBlocked(blocked func(string) bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.blocked = blocked
	p.versionGen++
	clear(p.byDir)
	p.reconfineSkillsLocked(true)
}

// LoadExternalFolder loads dir under external root confinement when dir belongs
// to any registered external origin. matched is false for non-external folders.
func (p *Provider) LoadExternalFolder(dir string) (*Skill, bool, error) {
	p.mu.RLock()
	origins := slices.Clone(p.origins)
	rawOrigins := slices.Clone(p.rawOrigins)
	blocked := p.blocked
	p.mu.RUnlock()
	origin, mode := matchExternalOrigin(origins, rawOrigins, dir)
	if origin == "" {
		return nil, false, nil
	}
	s, err := loadConfinedFolder(dir, origin, blocked)
	if err != nil {
		return nil, true, err
	}
	s.OriginRoot, s.Mode = origin, mode
	return s, true, nil
}

func (p *Provider) reconfineSkillsLocked(forceReload bool) {
	for name, s := range p.skills {
		if s == nil || s.hostDir == "" {
			continue
		}
		origin, mode := matchExternalOrigin(p.origins, p.rawOrigins, s.hostDir)
		if origin == "" {
			if s.OriginRoot == "" && s.Mode == "" && !s.confined {
				continue
			}
			delete(p.skills, name)
			continue
		}
		if !forceReload && s.confined && s.OriginRoot == origin {
			if mode == s.Mode {
				continue
			}
			cp := *s
			cp.Mode = mode
			p.skills[name] = &cp
			continue
		}
		reloaded, err := loadConfinedFolder(s.hostDir, origin, p.blocked)
		if err != nil || reloaded.Name != name {
			delete(p.skills, name)
			continue
		}
		reloaded.OriginRoot, reloaded.Mode = origin, mode
		p.skills[name] = reloaded
	}
}

func loadConfinedFolder(dir, extReal string, blocked func(string) bool) (*Skill, error) {
	dirClean := filepath.Clean(dir)
	if !filepath.IsAbs(dirClean) {
		if abs, err := filepath.Abs(dirClean); err == nil {
			dirClean = abs
		}
	}
	extReal = config.EvalPathOrClean(extReal)
	prefix, relDir, ok := config.OutermostRootAlias(dirClean, extReal)
	if !ok {
		return nil, fmt.Errorf("%w: %q is outside external root", ErrBadPath, dir)
	}
	relDirSlash := path.Clean(filepath.ToSlash(relDir))
	if config.HasGitPathComponent(relDirSlash) {
		return nil, fmt.Errorf("%w: %q is under .git", ErrBadPath, dir)
	}
	skillRelSlash := path.Join(relDirSlash, "SKILL.md")
	skillRelOS := filepath.FromSlash(skillRelSlash)
	absPath := filepath.Join(extReal, skillRelOS)
	if config.IsTreeBlocked(blocked, filepath.Join(dirClean, "SKILL.md"), prefix) || config.IsTreeBlocked(blocked, absPath, extReal) {
		return nil, fmt.Errorf("%w: %q is blocked", ErrBadPath, dir)
	}
	root, err := os.OpenRoot(extReal)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	linfo, bad := config.LstatNoSymlinks(root, skillRelSlash)
	if bad || !linfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %q isn't a regular file", ErrBadPath, skillRelSlash)
	}
	data, err := root.ReadFile(skillRelOS)
	if err != nil {
		return nil, err
	}
	s, err := ParseSkillMD(data, absPath)
	if err != nil {
		return nil, err
	}
	skillDir := filepath.Dir(absPath)
	s.fsys, s.root, s.hostDir = os.DirFS(skillDir), ".", skillDir
	s.confined, s.extRoot, s.extReal, s.blocked = true, extReal, extReal, blocked
	s.scanBundle()
	return s, nil
}

func (p *Provider) stampsLocked(dirs []string) map[string]string {
	out := make(map[string]string, len(dirs))
	for _, d := range dirs {
		expanded := config.ExpandHome(d)
		if extRoot, extReal, subRel, ok := p.matchOriginLocked(expanded); ok {
			out[d] = confinedFolderStamp(extRoot, extReal, subRel, p.blocked)
			continue
		}
		out[d] = folderStamp(expanded)
	}
	return out
}

func (p *Provider) matchOriginLocked(expandedDir string) (extRoot, extReal, subRel string, ok bool) {
	if len(p.origins) == 0 || strings.TrimSpace(expandedDir) == "" {
		return "", "", "", false
	}
	bestLen := -1
	for i, o := range p.origins {
		rawRoot := o.Dir
		if i < len(p.rawOrigins) && p.rawOrigins[i] != "" {
			rawRoot = p.rawOrigins[i]
		}
		oReal := config.EvalPathOrClean(o.Dir)
		prefix, subSlash, matched, _ := config.MatchConfinedSubdir(expandedDir, rawRoot, oReal)
		if !matched {
			continue
		}
		if len(oReal) > bestLen {
			extRoot, extReal, subRel, ok, bestLen = prefix, oReal, subSlash, true, len(oReal)
		}
	}
	return extRoot, extReal, subRel, ok
}

func confinedFolderStamp(extRoot, extReal, subRel string, blocked func(string) bool) string {
	walkSub := path.Clean(subRel)
	if config.HasGitPathComponent(walkSub) {
		return ""
	}
	dirTarget := filepath.Join(extReal, filepath.FromSlash(walkSub))
	if _, err := os.Stat(dirTarget); err != nil {
		return ""
	}
	h := sha256.New()
	_ = walkConfinedSkillFiles(extRoot, extReal, subRel, blocked, false, func(absPath string, info fs.FileInfo, _ []byte) {
		fmt.Fprintf(h, "%s\x00%d\x00%d", absPath, info.Size(), info.ModTime().UnixNano())
		if dinfo, err := os.Stat(filepath.Dir(absPath)); err == nil {
			fmt.Fprintf(h, "\x00%d", dinfo.ModTime().UnixNano())
		}
		h.Write([]byte{'\n'})
	})
	return hex.EncodeToString(h.Sum(nil))
}

func walkConfinedSkillFiles(extRoot, extReal, subRel string, blocked func(string) bool, readBytes bool, found func(absPath string, info fs.FileInfo, data []byte)) error {
	walkSub := path.Clean(subRel)
	if config.HasGitPathComponent(walkSub) {
		return nil
	}
	walkSubOS := filepath.FromSlash(walkSub)
	if config.IsTreeBlocked(blocked, filepath.Join(extRoot, walkSubOS), extRoot) || config.IsTreeBlocked(blocked, filepath.Join(extReal, walkSubOS), extReal) {
		return nil
	}
	root, err := os.OpenRoot(extReal)
	if err != nil {
		return nil
	}
	defer root.Close()
	if walkSub != "." {
		if _, bad := config.LstatNoSymlinks(root, walkSub); bad {
			return nil
		}
	}
	return fs.WalkDir(root.FS(), walkSub, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if p == walkSub && errors.Is(walkErr, fs.ErrNotExist) {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if (p != walkSub && slices.Contains(heavyDirs, d.Name())) || strings.EqualFold(d.Name(), ".git") || config.HasGitPathComponent(p) {
				return fs.SkipDir
			}
			return nil
		}
		// Reject symlinked SKILL.md inside confined external roots so neither
		// escaping targets nor unhashed symlinked definitions load into runtime.
		if d.Name() != "SKILL.md" || d.Type()&fs.ModeSymlink != 0 || !d.Type().IsRegular() || config.HasGitPathComponent(p) {
			return nil
		}
		relOS := filepath.FromSlash(p)
		info, statErr := root.Stat(relOS)
		absPath := filepath.Join(extReal, relOS)
		real, realErr := filepath.EvalSymlinks(absPath)
		if statErr != nil || !info.Mode().IsRegular() || realErr != nil {
			return nil
		}
		realRel, inRoot := config.RelWithinRoot(extReal, real)
		if !inRoot || config.HasGitPathComponent(filepath.ToSlash(realRel)) || config.IsTreeBlocked(blocked, filepath.Join(extRoot, relOS), extRoot) || config.IsTreeBlocked(blocked, real, extReal) {
			return nil
		}
		if !readBytes {
			found(absPath, info, nil)
			return nil
		}
		data, readErr := root.ReadFile(relOS)
		if readErr != nil {
			return nil
		}
		found(absPath, info, data)
		return nil
	})
}

func (s *Skill) bundleRel(fsPath string) string {
	if s == nil || s.root == "" || s.root == "." {
		return strings.TrimPrefix(fsPath, "./")
	}
	if fsPath == s.root {
		return "."
	}
	return strings.TrimPrefix(strings.TrimPrefix(fsPath, s.root), "/")
}

func (s *Skill) isConfinedGitDir(fsPath string) bool {
	if s == nil || !s.confined {
		return false
	}
	rel := s.bundleRel(fsPath)
	return strings.EqualFold(path.Base(fsPath), ".git") || config.HasGitPathComponent(rel)
}

func (s *Skill) isBlockedBundlePath(rel string) bool {
	if s == nil || !s.confined || s.hostDir == "" {
		return false
	}
	cleanRel := path.Clean(rel)
	if strings.Contains(rel, "\\") || path.IsAbs(rel) || cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") || config.HasGitPathComponent(cleanRel) {
		return true
	}
	abs := filepath.Join(s.hostDir, filepath.FromSlash(cleanRel))
	if s.pathTreeBlocked(abs, s.hostDir) {
		return true
	}
	hostRoot, err := os.OpenRoot(s.hostDir)
	if err != nil {
		return true
	}
	_, bad := config.LstatNoSymlinks(hostRoot, cleanRel)
	_ = hostRoot.Close()
	if bad {
		return true
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return true
	}
	hostReal := config.EvalPathOrClean(s.hostDir)
	realHostRel, okHost := config.RelWithinRoot(hostReal, real)
	okExt, realExtRel := true, ""
	if s.extReal != "" {
		realExtRel, okExt = config.RelWithinRoot(s.extReal, real)
	}
	if !okHost || !okExt || config.HasGitPathComponent(filepath.ToSlash(realHostRel)) || config.HasGitPathComponent(filepath.ToSlash(realExtRel)) {
		return true
	}
	return s.pathTreeBlocked(real, hostReal)
}

func (s *Skill) pathTreeBlocked(target, stopRoot string) bool {
	return config.IsTreeBlocked(s.blocked, target, stopRoot)
}
