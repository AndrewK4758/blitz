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

package tools

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/retail-cortex/blitz/pkg/config"
)

func canonicalRootKey(p string) string {
	k := filepath.Clean(p)
	if caseInsensitiveFS {
		k = strings.ToLower(k)
	}
	return k
}

func filesOnlyKeyMap(base string, paths []string) map[string]bool {
	out := make(map[string]bool, len(paths))
	for _, raw := range paths {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		resolved := resolveIn(base, raw)
		if real, err := canonicalDir(resolved); err == nil {
			resolved = real
		} else if resolvedPrefix, perr := resolveExistingPrefix(resolved); perr == nil {
			resolved = resolvedPrefix
		}
		out[canonicalRootKey(resolved)] = true
	}
	return out
}

// ExternalContextRoots returns configured external roots that participate in
// automatic Tier A context discovery (i.e. not opted out via files_only_paths).
func (w *Workspace) ExternalContextRoots() []ExternalRoot {
	var out []ExternalRoot
	for _, r := range w.ExternalRoots() {
		if !r.FilesOnly {
			out = append(out, r)
		}
	}
	return out
}

// ExternalContextRootDirs returns the directory paths of context-enabled
// external roots in mount order.
func (w *Workspace) ExternalContextRootDirs() []string {
	var out []string
	for _, r := range w.ExternalRoots() {
		if !r.FilesOnly {
			out = append(out, r.Dir)
		}
	}
	return out
}

// ExternalDirStates converts active external roots into config state tuples
// carrying Dir, Writable, and FilesOnly for reopen comparisons.
func (w *Workspace) ExternalDirStates() []config.ExternalDirState {
	ext := w.ExternalRoots()
	if len(ext) == 0 {
		return nil
	}
	out := make([]config.ExternalDirState, 0, len(ext))
	for _, r := range ext {
		out = append(out, config.ExternalDirState{
			Dir:       r.Dir,
			Writable:  r.Writable,
			FilesOnly: r.FilesOnly,
		})
	}
	return out
}

// SetExternalContextDirs updates each mounted external root's files-only opt-out
// flag in place without reopening its underlying os.Root handle.
func (w *Workspace) SetExternalContextDirs(filesOnlyPaths []string) {
	if w == nil || len(w.roots) <= 1 {
		return
	}
	keys := filesOnlyKeyMap(w.roots[0].dir, filesOnlyPaths)
	w.rootMu.Lock()
	defer w.rootMu.Unlock()
	for _, r := range w.roots[1:] {
		r.filesOnly = keys[canonicalRootKey(r.dir)]
	}
}

func (w *Workspace) findRoot(rootDir string) (*fsRoot, bool) {
	if w == nil || len(w.roots) == 0 {
		return nil, false
	}
	base := w.roots[0].dir
	candidate := resolveIn(base, rootDir)
	if real, err := canonicalDir(candidate); err == nil {
		candidate = real
	}
	want := canonicalRootKey(candidate)
	for _, r := range w.roots {
		if canonicalRootKey(r.dir) == want {
			return r, true
		}
	}
	return nil, false
}

func (w *Workspace) rootLocation(rootDir, rel string) (location, error) {
	r, ok := w.findRoot(rootDir)
	if !ok {
		return location{}, fmt.Errorf("%w: %q", ErrOutsideWorkspace, rootDir)
	}
	clean := filepath.Clean(filepath.FromSlash(strings.TrimSpace(rel)))
	if clean == "" || clean == "." {
		clean = "."
	} else {
		if filepath.IsAbs(clean) || IsAbsExternalPath(clean) || escapesRoot(clean) {
			return location{}, fmt.Errorf("%w: %q", ErrOutsideWorkspace, rel)
		}
	}
	loc := location{root: r, rel: clean}
	if err := w.checkGitComponent(loc); err != nil {
		return location{}, err
	}
	if err := w.check(loc, false); err != nil {
		return location{}, err
	}
	if real, err := resolveExistingPrefix(loc.abs()); err == nil {
		if target, tok := w.locate(real); !tok || target.root != r {
			return location{}, fmt.Errorf("%w: %s escapes root", ErrOutsideWorkspace, rel)
		} else if err := w.checkGitComponent(target); err != nil {
			return location{}, err
		}
	}
	return loc, nil
}

// ReadDirInRoot lists directory rel directly inside rootDir (primary or external)
// through its owning os.Root after enforcing containment, .git, and blocked/hidden policy.
func (w *Workspace) ReadDirInRoot(rootDir, rel string) ([]fs.DirEntry, error) {
	loc, err := w.rootLocation(rootDir, rel)
	if err != nil {
		return nil, err
	}
	return fs.ReadDir(loc.root.root.FS(), filepath.ToSlash(loc.rel))
}

// StatInRoot stats rel inside rootDir through its owning os.Root after policy checks.
func (w *Workspace) StatInRoot(rootDir, rel string) (fs.FileInfo, error) {
	loc, err := w.rootLocation(rootDir, rel)
	if err != nil {
		return nil, err
	}
	return loc.root.root.Stat(loc.rel)
}

// ReadFileInRoot reads the file rel inside rootDir through its owning os.Root,
// enforcing blocked/hidden policy and per-file size bounds.
func (w *Workspace) ReadFileInRoot(rootDir, rel string, limit int64) ([]byte, error) {
	loc, err := w.rootLocation(rootDir, rel)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = w.maxFileSize
	}
	f, err := loc.root.root.Open(loc.rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%s is a directory", rel)
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%s is %d bytes, exceeding the %d byte limit", rel, info.Size(), limit)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s exceeds the %d byte limit", rel, limit)
	}
	return data, nil
}

// OpenWorkspaceForConfig constructs the sandbox Workspace for cfg using the same
// permission, blocked, hidden, external, and files-only rules enforced by NewRegistry.
func OpenWorkspaceForConfig(cfg *config.Config) (*Workspace, error) {
	if cfg == nil {
		return nil, errors.New("config is nil")
	}
	rules, err := buildPermissionRules(cfg)
	if err != nil {
		return nil, err
	}
	sb := cfg.Sandbox
	return OpenWorkspace(WorkspaceOptions{
		Dir:            cfg.Tools.WorkspaceDir,
		AllowedPaths:   sb.AllowedPaths,
		ReadOnlyPaths:  sb.ReadOnlyPaths,
		FilesOnlyPaths: sb.FilesOnlyPaths,
		BlockedPaths:   blockedPatternsFromConfig(cfg, rules),
		HiddenPaths:    sb.HiddenPaths,
		MaxFileSize:    cfg.Tools.MaxFileSizeBytes,
		ReadOnly:       cfg.Tools.ReadOnly,
		SystemTrash:    cfg.Tools.SystemTrash(),
	})
}

func buildPermissionRules(cfg *config.Config) (*PermissionRules, error) {
	rules, err := NewPermissionRules(cfg.Permissions, "config")
	if err != nil {
		return nil, fmt.Errorf("[permissions]: %w", err)
	}
	if err := rules.addProject(cfg.ProjectPermissions); err != nil {
		return nil, fmt.Errorf("the project's [permissions]: %w", err)
	}
	return rules, nil
}

func blockedPatternsFromConfig(cfg *config.Config, rules *PermissionRules) []string {
	blocked := append(append([]string(nil), cfg.Sandbox.BlockedPaths...), rules.Patterns(RuleRead, EffectDeny)...)
	blocked = append(blocked, settingsBlocked(cfg.Dir)...)
	if !cfg.LLM.Anthropic.UsesOAuth() {
		if dir, _ := cfg.LLM.Anthropic.OAuthProfile(); dir != "" {
			blocked = append(blocked, dir)
		}
	}
	return blocked
}
