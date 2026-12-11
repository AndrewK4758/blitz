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
	"os"
	"path/filepath"
	"strings"
)

// ErrCrossRootMove is returned when Rename tries to move entries across
// distinct workspace or external sandbox roots.
var ErrCrossRootMove = errors.New("cannot move across different workspace roots")

// IsAbsExternalPath reports whether p is an OS-independent absolute path:
// POSIX leading "/", UNC "//" or "\\", or a Windows drive root "C:/" / "C:\".
func IsAbsExternalPath(p string) bool {
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\\`) {
		return true
	}
	return len(p) >= 3 &&
		((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) &&
		p[1] == ':' && (p[2] == '/' || p[2] == '\\')
}

// IsGitPathComponent reports whether name names a top-level .git directory or
// worktree pointer file (case-insensitively).
func IsGitPathComponent(name string) bool {
	return strings.EqualFold(name, ".git")
}

// ResolveUserPath resolves p (workspace-relative or canonical external path)
// across all active roots and reports its OS path, slash path, owning external
// root directory ("" for primary), whether it sits in an external root, and
// whether writes are disallowed by read-only policy.
func (w *Workspace) ResolveUserPath(p string) (osPath, slashPath, rootDir string, external, readOnly bool, err error) {
	loc, err := w.userLocation(p, false)
	if err != nil {
		return "", "", "", false, false, err
	}
	disp := w.display(loc.abs())
	external = !within(w.roots[0].dir, loc.root.dir)
	if external {
		rootDir = filepath.ToSlash(loc.root.dir)
	}
	readOnly = w.isLocationReadOnly(loc)
	return disp, filepath.ToSlash(disp), rootDir, external, readOnly, nil
}

// UserIsReadOnly reports whether user writes to p are disallowed (either the
// workspace is read-only or p belongs to a read-only external/nested root or
// symlink target).
func (w *Workspace) UserIsReadOnly(p string) bool {
	_, _, _, _, ro, err := w.ResolveUserPath(p)
	return err == nil && ro
}

// UserRootDir returns the canonical slash-form root directory owning p, or ""
// when p resides in the primary workspace root.
func (w *Workspace) UserRootDir(p string) string {
	_, _, rootDir, _, _, err := w.ResolveUserPath(p)
	if err != nil {
		return ""
	}
	return rootDir
}

// UserContainsReadOnly reports whether p resolves to a directory containing a
// nested read-only root beneath it, so deleting/trashing/renaming p would
// delete or detach read-only content.
func (w *Workspace) UserContainsReadOnly(p string) bool {
	loc, err := w.userLocation(p, false)
	if err != nil {
		return false
	}
	return w.containsReadOnlyRoot(loc)
}

// UserIsRoot reports whether p resolves directly to the top directory of its
// owning root (primary or external) rather than a subdirectory.
func (w *Workspace) UserIsRoot(p string) bool {
	loc, err := w.userLocation(p, false)
	return err == nil && loc.rel == "."
}

// UserOpen opens the readable file at p through its owning *os.Root.
func (w *Workspace) UserOpen(p string) (*os.File, error) {
	loc, err := w.userLocation(p, false)
	if err != nil {
		return nil, err
	}
	return loc.root.root.Open(loc.rel)
}

func (w *Workspace) isLocationReadOnly(loc location) bool {
	if w.readOnly != "" || !loc.root.writable {
		return true
	}
	if real, err := resolveExistingPrefix(loc.abs()); err == nil && real != loc.abs() {
		if target, ok := w.locate(real); ok && !target.root.writable {
			return true
		}
	}
	return false
}

func (w *Workspace) userLocation(p string, write bool) (location, error) {
	if p == "" {
		p = "."
	}
	var loc location
	if filepath.IsAbs(p) || IsAbsExternalPath(p) {
		if !filepath.IsAbs(p) {
			return location{}, fmt.Errorf("%w: %q is not under %s", ErrOutsideWorkspace, p, strings.Join(w.RootDirs(), ", "))
		}
		abs := filepath.Clean(filepath.FromSlash(p))
		found, ok := w.locate(abs)
		if !ok {
			if resolved, err := resolveExistingPrefix(abs); err == nil {
				found, ok = w.locate(resolved)
			}
		}
		if !ok {
			return location{}, fmt.Errorf("%w: %q is not under %s", ErrOutsideWorkspace, p, strings.Join(w.RootDirs(), ", "))
		}
		loc = found
	} else {
		rel, err := UserPath(p)
		if err != nil {
			return location{}, err
		}
		abs := filepath.Join(w.roots[0].dir, rel)
		found, ok := w.locate(abs)
		if !ok {
			if resolved, err := resolveExistingPrefix(abs); err == nil {
				found, ok = w.locate(resolved)
			}
		}
		if !ok {
			found = location{root: w.roots[0], rel: rel}
		}
		loc = found
	}

	if err := w.checkGitComponent(loc); err != nil {
		return location{}, err
	}
	if real, err := resolveExistingPrefix(loc.abs()); err == nil && real != loc.abs() {
		if target, ok := w.locate(real); ok {
			if err := w.checkGitComponent(target); err != nil {
				return location{}, err
			}
		}
	}
	if write {
		if err := w.userWritableLoc(loc); err != nil {
			return location{}, err
		}
	}
	return loc, nil
}

func (w *Workspace) checkGitComponent(loc location) error {
	if loc.rel == "." {
		return nil
	}
	for _, seg := range strings.Split(filepath.ToSlash(loc.rel), "/") {
		if seg == ".git" || ((caseInsensitiveFS || loc.root != w.roots[0]) && IsGitPathComponent(seg)) {
			return ErrGitDir
		}
	}
	return nil
}

func (w *Workspace) userWritableLoc(loc location) error {
	if w.readOnly != "" {
		return fmt.Errorf("%w: %s", ErrReadOnlyPath, w.readOnly)
	}
	if !loc.root.writable {
		return fmt.Errorf("%w: %s", ErrReadOnlyPath, w.display(loc.abs()))
	}
	if real, err := resolveExistingPrefix(loc.abs()); err == nil && real != loc.abs() {
		target, ok := w.locate(real)
		if !ok {
			return fmt.Errorf("%w: %s points outside the workspace", ErrOutsideWorkspace, w.display(loc.abs()))
		}
		if !target.root.writable {
			return fmt.Errorf("%w (via symlink): %s", ErrReadOnlyPath, w.display(loc.abs()))
		}
		if err := w.checkGitComponent(target); err != nil {
			return err
		}
	}
	return nil
}

func (w *Workspace) containsReadOnlyRoot(loc location) bool {
	abs := loc.abs()
	info, err := os.Lstat(abs)
	if err != nil || !info.IsDir() {
		return false
	}
	resolved, err := resolveExistingPrefix(abs)
	if err != nil {
		resolved = abs
	}
	for _, r := range w.roots {
		if !r.writable && r != loc.root && (within(abs, r.dir) || within(resolved, r.dir)) {
			return true
		}
	}
	return false
}

func (w *Workspace) userAbsLoc(loc location) (string, error) {
	parent, err := filepath.EvalSymlinks(filepath.Join(loc.root.dir, filepath.Dir(loc.rel)))
	if err != nil {
		return "", err
	}
	if !within(loc.root.dir, parent) {
		return "", fmt.Errorf("%s: outside the workspace", w.display(loc.abs()))
	}
	return filepath.Join(parent, filepath.Base(loc.rel)), nil
}
