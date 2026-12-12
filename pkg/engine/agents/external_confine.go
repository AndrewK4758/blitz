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

package agents

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/retail-cortex/blitz/pkg/config"
)

func cleanConfinedRoots(roots []string) []string {
	cleaned := make([]string, 0, len(roots))
	for _, root := range roots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		cleaned = append(cleaned, filepath.Clean(config.ExpandHome(root)))
	}
	return cleaned
}

// SetExternalConfinement records the external root directories and blocked-path
// predicate used to confine external agent discovery to each owning os.Root,
// pruning removed external search dirs and reloading affected agents atomically.
func (r *Registry) SetExternalConfinement(roots []string, blocked func(string) bool) {
	r.reload.Lock()
	defer r.reload.Unlock()
	cleaned := cleanConfinedRoots(roots)
	r.mu.RLock()
	prevRoots := append([]string(nil), r.confinedRoots...)
	prevDirs := append([]string(nil), r.dirs...)
	r.mu.RUnlock()
	if len(prevDirs) == 0 {
		r.mu.Lock()
		r.confinedRoots = cleaned
		r.blocked = blocked
		r.mu.Unlock()
		return
	}
	kept := make([]string, 0, len(prevDirs))
	for _, d := range prevDirs {
		_, _, _, wasConfined := matchConfinedRoot(prevRoots, d)
		_, _, _, stillConfined := matchConfinedRoot(cleaned, d)
		if wasConfined && !stillConfined {
			continue
		}
		kept = append(kept, d)
	}
	_ = r.setExternalDirsLocked(cleaned, blocked, true, kept...)
}

// ListFilesConfined behaves like ListFiles for dirs rooted under ownerRoot,
// confining traversal with os.Root, rejecting .git entries and escaping
// symlinks, and skipping paths excluded by blocked.
func ListFilesConfined(ownerRoot, dir string, blocked func(string) bool, builtin func(string) bool) ([]File, error) {
	if strings.TrimSpace(ownerRoot) == "" {
		return ListFiles(dir, builtin)
	}
	ownerClean := filepath.Clean(config.ExpandHome(ownerRoot))
	matchedRoot, ownerReal, subRel, ok := matchConfinedRoot([]string{ownerClean}, dir)
	if !ok {
		return nil, nil
	}
	var out []File
	walkErr := walkConfinedAgentFiles(matchedRoot, ownerReal, subRel, blocked, true, func(absPath string, _ fs.FileInfo, data []byte, readErr error) {
		f := File{Path: absPath}
		err := readErr
		if err == nil {
			f.Spec, err = ReadMarkdownSpec(data)
		}
		switch {
		case err != nil:
			f.Problem = err.Error()
		case builtin(f.Spec.Name):
			f.Problem = fmt.Sprintf("agent name %q is reserved by a built-in agent", f.Spec.Name)
		}
		if f.Spec != nil {
			f.Spec.Path = absPath
		}
		out = append(out, f)
	})
	markDuplicateAgentFiles(out)
	return out, walkErr
}

func matchConfinedRoot(roots []string, dir string) (ownerRoot, ownerReal, subRel string, ok bool) {
	if len(roots) == 0 || strings.TrimSpace(dir) == "" {
		return "", "", "", false
	}
	bestLen := -1
	for _, rt := range roots {
		rtClean := filepath.Clean(config.ExpandHome(rt))
		rtReal := config.EvalPathOrClean(rtClean)
		prefix, subSlash, matched, _ := config.MatchConfinedSubdir(dir, rtClean, rtReal)
		if !matched {
			continue
		}
		if len(rtReal) > bestLen {
			ownerRoot, ownerReal, subRel, ok, bestLen = prefix, rtReal, subSlash, true, len(rtReal)
		}
	}
	return ownerRoot, ownerReal, subRel, ok
}

func walkConfinedAgentFiles(ownerRoot, ownerReal, subRel string, blocked func(string) bool, readBytes bool, fn func(absPath string, info fs.FileInfo, data []byte, readErr error)) error {
	walkSub := path.Clean(subRel)
	if config.HasGitPathComponent(walkSub) {
		return nil
	}
	walkSubOS := filepath.FromSlash(walkSub)
	if config.IsTreeBlocked(blocked, filepath.Join(ownerRoot, walkSubOS), ownerRoot) || config.IsTreeBlocked(blocked, filepath.Join(ownerReal, walkSubOS), ownerReal) {
		return nil
	}
	root, err := os.OpenRoot(ownerReal)
	if err != nil {
		return nil
	}
	defer root.Close()
	if walkSub != "." {
		if _, bad := config.LstatNoSymlinks(root, walkSub); bad {
			return nil
		}
	}
	_ = fs.WalkDir(root.FS(), walkSub, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == walkSub && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if strings.EqualFold(d.Name(), ".git") || config.HasGitPathComponent(p) {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 || !d.Type().IsRegular() || config.HasGitPathComponent(p) || !strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			return nil
		}
		relOS := filepath.FromSlash(p)
		info, statErr := root.Stat(relOS)
		absPath := filepath.Join(ownerReal, relOS)
		real, realErr := filepath.EvalSymlinks(absPath)
		if statErr != nil || !info.Mode().IsRegular() || realErr != nil {
			return nil
		}
		realRel, inRoot := config.RelWithinRoot(ownerReal, real)
		if !inRoot || config.HasGitPathComponent(filepath.ToSlash(realRel)) || config.IsTreeBlocked(blocked, filepath.Join(ownerRoot, relOS), ownerRoot) || config.IsTreeBlocked(blocked, real, ownerReal) {
			return nil
		}
		if !readBytes {
			fn(absPath, info, nil, nil)
			return nil
		}
		data, readErr := root.ReadFile(relOS)
		fn(absPath, info, data, readErr)
		return nil
	})
	return nil
}
