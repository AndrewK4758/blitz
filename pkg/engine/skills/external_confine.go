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
// stamping skills inside external workspace roots.
func (p *Provider) SetBlocked(blocked func(string) bool) {
	p.mu.Lock()
	p.blocked = blocked
	p.mu.Unlock()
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
	dirClean := filepath.Clean(expandedDir)
	dirReal := config.EvalPathOrClean(dirClean)
	bestLen := -1
	for i, o := range p.origins {
		rawRoot := o.Dir
		if i < len(p.rawOrigins) && p.rawOrigins[i] != "" {
			rawRoot = p.rawOrigins[i]
		}
		rawClean, oReal := filepath.Clean(rawRoot), filepath.Clean(o.Dir)
		candRoot, candReal, rel := "", "", ""
		if r, within := config.RelWithinRoot(rawClean, dirClean); within {
			candRoot, candReal, rel = rawClean, config.EvalPathOrClean(rawClean), r
		} else if r, within := config.RelWithinRoot(oReal, dirReal); within {
			candRoot, candReal, rel = oReal, oReal, r
		} else {
			continue
		}
		subSlash := path.Clean(filepath.ToSlash(rel))
		if config.HasGitPathComponent(subSlash) {
			continue
		}
		if len(candRoot) > bestLen {
			extRoot, extReal, subRel, ok, bestLen = candRoot, candReal, subSlash, true, len(candRoot)
		}
	}
	return extRoot, extReal, subRel, ok
}

func confinedFolderStamp(extRoot, extReal, subRel string, blocked func(string) bool) string {
	dirTarget := filepath.Join(extRoot, filepath.FromSlash(subRel))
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
	root, err := os.OpenRoot(extRoot)
	if err != nil {
		return nil
	}
	defer root.Close()
	walkSub := path.Clean(subRel)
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
		absPath := filepath.Join(extRoot, relOS)
		real, realErr := filepath.EvalSymlinks(absPath)
		if statErr != nil || !info.Mode().IsRegular() || realErr != nil {
			return nil
		}
		realRel, inRoot := config.RelWithinRoot(extReal, real)
		if !inRoot || config.HasGitPathComponent(filepath.ToSlash(realRel)) || (blocked != nil && (blocked(absPath) || blocked(real) || blocked(filepath.Dir(absPath)) || blocked(filepath.Dir(real)))) {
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
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return true
	}
	hostReal := config.EvalPathOrClean(s.hostDir)
	realHostRel, okHost := config.RelWithinRoot(hostReal, real)
	extReal := s.extReal
	if extReal == "" && s.extRoot != "" {
		extReal = config.EvalPathOrClean(s.extRoot)
	}
	okExt := true
	realExtRel := ""
	if extReal != "" {
		realExtRel, okExt = config.RelWithinRoot(extReal, real)
	}
	if !okHost || !okExt || config.HasGitPathComponent(filepath.ToSlash(realHostRel)) || config.HasGitPathComponent(filepath.ToSlash(realExtRel)) {
		return true
	}
	return s.pathTreeBlocked(real, hostReal)
}

func (s *Skill) pathTreeBlocked(target, stopRoot string) bool {
	if s.blocked == nil {
		return false
	}
	if s.blocked(target) {
		return true
	}
	stopClean := filepath.Clean(stopRoot)
	for dir := filepath.Dir(target); ; dir = filepath.Dir(dir) {
		relDir, ok := config.RelWithinRoot(stopClean, dir)
		if !ok || relDir == "." {
			break
		}
		if s.blocked(dir) {
			return true
		}
	}
	return false
}
