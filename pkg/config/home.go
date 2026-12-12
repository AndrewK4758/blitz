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

package config

import (
	"os"
	"path/filepath"
)

// HomeWorkspace is the folder the user's global workers run in
// (~/.blitz/home, spec_023_workers WK-60): a workspace of its own, for
// work that belongs to no project.
func HomeWorkspace(prefixDir string) string {
	return filepath.Join(ConfigDir(prefixDir), "home")
}

// EnsureHomeWorkspace makes the home workspace when it's missing and
// returns it, symlinks resolved (as workspaces are keyed).
func EnsureHomeWorkspace(prefixDir string) (string, error) {
	dir := HomeWorkspace(prefixDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

// UserWorkersDir holds the user's global workers,
// ~/.blitz/workers/<name>/WORKER.md.
func UserWorkersDir(prefixDir string) string {
	return filepath.Join(ConfigDir(prefixDir), "workers")
}

// UserEvalsDir holds the user's global evals, ~/.blitz/evals/<name>.md:
// the evals of the global agents and skills, run in the home workspace.
func UserEvalsDir(prefixDir string) string {
	return filepath.Join(ConfigDir(prefixDir), "evals")
}

// IsHomeWorkspace reports whether dir is the home workspace, symlinks
// resolved.
func IsHomeWorkspace(prefixDir, dir string) bool {
	return sameDir(HomeWorkspace(prefixDir), dir)
}

// ScratchWorkspace is the folder project-less Desktop scratch threads run in
// (~/.blitz/scratch-workspace; Implements: DESK-10, DSK-124).
func ScratchWorkspace(prefixDir string) string {
	return filepath.Join(ConfigDir(prefixDir), "scratch-workspace")
}

// EnsureScratchWorkspace creates the scratch workspace directory when missing
// and returns its symlink-resolved path (Implements: DESK-10, DSK-124).
func EnsureScratchWorkspace(prefixDir string) (string, error) {
	dir := ScratchWorkspace(prefixDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

// IsScratchWorkspace reports whether dir is the scratch workspace directory
// (Implements: DESK-10, DSK-124). Relative paths always return false.
func IsScratchWorkspace(prefixDir, dir string) bool {
	if !filepath.IsAbs(dir) {
		return false
	}
	return sameDir(ScratchWorkspace(prefixDir), dir)
}

func sameDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	resolve := func(p string) string {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Clean(real)
		}
		// Resolve the parent when the leaf directory has not been created yet
		// (e.g. macOS /var -> /private/var).
		if parent, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
			return filepath.Clean(filepath.Join(parent, filepath.Base(p)))
		}
		return filepath.Clean(p)
	}
	return resolve(a) == resolve(b)
}
