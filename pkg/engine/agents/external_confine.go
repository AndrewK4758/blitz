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
// predicate used to confine external agent discovery to each owning os.Root.
func (r *Registry) SetExternalConfinement(roots []string, blocked func(string) bool) {
	r.reload.Lock()
	defer r.reload.Unlock()
	cleaned := cleanConfinedRoots(roots)
	r.mu.Lock()
	r.confinedRoots = cleaned
	r.blocked = blocked
	r.mu.Unlock()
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
	dirClean := filepath.Clean(config.ExpandHome(dir))
	dirReal := config.EvalPathOrClean(dirClean)
	bestLen := -1
	for _, rt := range roots {
		rtClean := filepath.Clean(config.ExpandHome(rt))
		rtReal := config.EvalPathOrClean(rtClean)
		candRoot, candReal, rel := "", "", ""
		if r, within := config.RelWithinRoot(rtClean, dirClean); within {
			candRoot, candReal, rel = rtClean, rtReal, r
		} else if r, within := config.RelWithinRoot(rtReal, dirReal); within {
			candRoot, candReal, rel = rtReal, rtReal, r
		} else {
			continue
		}
		subSlash := path.Clean(filepath.ToSlash(rel))
		if len(candRoot) > bestLen {
			ownerRoot, ownerReal, subRel, ok, bestLen = candRoot, candReal, subSlash, true, len(candRoot)
		}
	}
	return ownerRoot, ownerReal, subRel, ok
}

func walkConfinedAgentFiles(ownerRoot, ownerReal, subRel string, blocked func(string) bool, readBytes bool, fn func(absPath string, info fs.FileInfo, data []byte, readErr error)) error {
	walkSub := path.Clean(subRel)
	if config.HasGitPathComponent(walkSub) {
		return nil
	}
	root, err := os.OpenRoot(ownerRoot)
	if err != nil {
		return nil
	}
	defer root.Close()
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
		if config.HasGitPathComponent(p) || !strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			return nil
		}
		relOS := filepath.FromSlash(p)
		info, statErr := root.Stat(relOS)
		absPath := filepath.Join(ownerRoot, relOS)
		real, realErr := filepath.EvalSymlinks(absPath)
		if statErr != nil || !info.Mode().IsRegular() || realErr != nil {
			return nil
		}
		realRel, inRoot := config.RelWithinRoot(ownerReal, real)
		if !inRoot || config.HasGitPathComponent(filepath.ToSlash(realRel)) || (blocked != nil && (blocked(absPath) || blocked(real))) {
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
