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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// ExternalDirMode identifies whether an external workspace root is read-only or read-write.
type ExternalDirMode string

const (
	// ModeReadOnly restricts agent file tools and OS sandboxes to reading under the directory.
	ModeReadOnly ExternalDirMode = "ro"
	// ModeReadWrite permits reading and writing under the directory, subject to blocked paths and git control protection.
	ModeReadWrite ExternalDirMode = "rw"
)

// ExternalDirScope identifies where an external directory entry originates.
type ExternalDirScope string

const (
	// ScopeWorkspace marks entries persisted in ~/.blitz/workspaces/<ws>/.env.toml.
	ScopeWorkspace ExternalDirScope = "workspace"
	// ScopeGlobal marks entries inherited from ~/.blitz/.env.toml.
	ScopeGlobal ExternalDirScope = "global"
	// ScopeCLI marks ephemeral launch-time --add-dir entries.
	ScopeCLI ExternalDirScope = "cli"
)

var (
	// ErrInvalidExternalDir indicates a malformed, non-existent, non-directory, or redundant workspace path.
	ErrInvalidExternalDir = errors.New("invalid external directory")
	// ErrBlockedExternalDir indicates a broad or sensitive root disallowed as an external directory.
	ErrBlockedExternalDir = errors.New("external directory is blocked by policy")
	// ErrExternalDirExists indicates the canonical directory is already configured for the workspace.
	ErrExternalDirExists = errors.New("external directory already exists")
	// ErrExternalDirNotFound indicates the target directory is not configured for the workspace.
	ErrExternalDirNotFound = errors.New("external directory not found")
	// ErrExternalDirGlobalReadOnly indicates an entry inherited solely from global config cannot be mutated at workspace scope.
	ErrExternalDirGlobalReadOnly = errors.New("global external directory cannot be modified or removed from workspace settings")
)

// ExternalDirEntry describes an effective external directory entry across scopes.
type ExternalDirEntry struct {
	Path    string
	RawPath string
	Mode    ExternalDirMode
	Scope   ExternalDirScope
}

// ExternalDirState pairs a canonical root directory with its writability mode.
type ExternalDirState struct {
	Dir      string
	Writable bool
}

// CanonicalSandboxPath normalizes rawPath relative to workspace after expanding ~
// and resolving symlinks when the path exists on disk. Missing paths fall back
// cleanly to cleaned absolute paths so broken entries remain removable.
func CanonicalSandboxPath(workspace, rawPath string) string {
	p := ExpandHome(strings.TrimSpace(rawPath))
	if p == "" {
		return ""
	}
	if !filepath.IsAbs(p) && strings.TrimSpace(workspace) != "" {
		wsBase := canonicalBestEffort(workspace)
		p = filepath.Join(wsBase, p)
	}
	return canonicalBestEffort(p)
}

func canonicalBestEffort(p string) string {
	abs, err := filepath.Abs(ExpandHome(strings.TrimSpace(p)))
	if err != nil {
		return filepath.Clean(p)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(real)
	}
	return filepath.Clean(abs)
}

// ValidateExternalDir canonicalizes rawPath relative to workspace and verifies
// it is an existing directory permitted under mode without exposing broad OS
// roots, credential stores, or Blitz internals.
func ValidateExternalDir(prefixDir, workspace, rawPath string, mode ExternalDirMode) (string, error) {
	if mode != ModeReadOnly && mode != ModeReadWrite {
		return "", fmt.Errorf("%w: unsupported mode %q", ErrInvalidExternalDir, mode)
	}
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", fmt.Errorf("%w: path is empty", ErrInvalidExternalDir)
	}
	if strings.TrimSpace(workspace) == "" || !filepath.IsAbs(ExpandHome(workspace)) {
		return "", fmt.Errorf("%w: workspace path must be absolute", ErrInvalidExternalDir)
	}
	wsCanonical, err := canonicalExistingDir(workspace)
	if err != nil {
		return "", fmt.Errorf("%w: workspace: %v", ErrInvalidExternalDir, err)
	}

	expanded := ExpandHome(trimmed)
	if !filepath.IsAbs(expanded) {
		expanded = filepath.Join(wsCanonical, expanded)
	}
	canonical, err := canonicalExistingDir(expanded)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidExternalDir, err)
	}

	if reason, blocked := blockedExternalReason(prefixDir, canonical); blocked {
		return "", fmt.Errorf("%w: %s", ErrBlockedExternalDir, reason)
	}
	if sameSandboxPath(canonical, wsCanonical) {
		return "", fmt.Errorf("%w: %q is already the primary workspace root", ErrInvalidExternalDir, rawPath)
	}
	if withinSandboxPath(wsCanonical, canonical) && mode == ModeReadWrite {
		return "", fmt.Errorf("%w: %q is already writable inside the workspace", ErrInvalidExternalDir, rawPath)
	}
	return canonical, nil
}

func canonicalExistingDir(raw string) (string, error) {
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%q is not a directory", real)
	}
	return filepath.Clean(real), nil
}

func blockedExternalReason(prefixDir, canonical string) (string, bool) {
	if canonical == "/" || filepath.Dir(canonical) == canonical {
		return fmt.Sprintf("filesystem root %q cannot be added", canonical), true
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		homeClean := filepath.Clean(home)
		homeReal := canonicalBestEffort(home)
		if sameSandboxPath(canonical, homeClean) || sameSandboxPath(canonical, homeReal) {
			return fmt.Sprintf("home directory %q is too broad", canonical), true
		}
		for _, sub := range []string{".ssh", ".gnupg", ".aws", filepath.Join(".config", "gcloud"), ".azure", ".kube", ".docker", ".blitz"} {
			for _, h := range uniqueStrings(homeClean, homeReal) {
				target := filepath.Join(h, sub)
				if matchesBlockedTarget(canonical, target) {
					return fmt.Sprintf("sensitive directory %q cannot be added", target), true
				}
			}
		}
	}

	for _, exactOnly := range []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/var"} {
		for _, root := range expandedTargets(exactOnly) {
			if sameSandboxPath(canonical, root) {
				return fmt.Sprintf("system directory %q cannot be added", exactOnly), true
			}
		}
	}
	for _, treeBlocked := range []string{"/etc", "/proc", "/sys", "/dev", "/System", "/Library", `C:\Windows`} {
		for _, root := range expandedTargets(treeBlocked) {
			if withinSandboxPath(root, canonical) {
				return fmt.Sprintf("system directory %q cannot be added", treeBlocked), true
			}
		}
	}

	if cfgDir := ConfigDir(prefixDir); cfgDir != "" {
		for _, root := range expandedTargets(cfgDir) {
			if withinSandboxPath(root, canonical) {
				return fmt.Sprintf("blitz config directory %q cannot be added", cfgDir), true
			}
		}
		for _, root := range expandedTargets(filepath.Join(cfgDir, "run")) {
			if withinSandboxPath(root, canonical) {
				return "blitz runtime directory cannot be added", true
			}
		}
	}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		for _, root := range expandedTargets(filepath.Join(xdg, "blitz")) {
			if withinSandboxPath(root, canonical) {
				return "blitz runtime directory cannot be added", true
			}
		}
	}
	tmpRun := filepath.Join(os.TempDir(), fmt.Sprintf("blitz-%d", os.Getuid()))
	for _, root := range expandedTargets(tmpRun) {
		if withinSandboxPath(root, canonical) {
			return "blitz runtime directory cannot be added", true
		}
	}
	return "", false
}

func matchesBlockedTarget(canonical, target string) bool {
	return withinSandboxPath(target, canonical)
}

func expandedTargets(raw string) []string {
	cleaned := filepath.Clean(raw)
	real := canonicalBestEffort(raw)
	return uniqueStrings(cleaned, real)
}

func uniqueStrings(vals ...string) []string {
	var out []string
	for _, v := range vals {
		if v == "" {
			continue
		}
		if !slices.ContainsFunc(out, func(existing string) bool { return sameSandboxPath(existing, v) }) {
			out = append(out, v)
		}
	}
	return out
}

func sameSandboxPath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func withinSandboxPath(parent, child string) bool {
	cp, cc := filepath.Clean(parent), filepath.Clean(child)
	if sameSandboxPath(cp, cc) {
		return true
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		lp := strings.ToLower(cp)
		lc := strings.ToLower(cc)
		rel, err := filepath.Rel(lp, lc)
		return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))))
	}
	rel, err := filepath.Rel(cp, cc)
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))))
}

// MergeSandboxPaths unions global and workspace external roots in deterministic
// order while deduplicating canonical overlaps so read_only_paths always wins
// over allowed_paths.
func MergeSandboxPaths(workspace string, globalAllowed, globalRO, wsAllowed, wsRO []string) (allowed, ro []string) {
	seenRO := map[string]bool{}
	seenRW := map[string]bool{}
	roKey := func(p string) string {
		k := CanonicalSandboxPath(workspace, p)
		if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
			return strings.ToLower(k)
		}
		return k
	}

	for _, list := range [][]string{globalRO, wsRO} {
		for _, p := range list {
			k := roKey(p)
			if k == "" || seenRO[k] {
				continue
			}
			seenRO[k] = true
			ro = append(ro, p)
		}
	}
	for _, list := range [][]string{globalAllowed, wsAllowed} {
		for _, p := range list {
			k := roKey(p)
			if k == "" || seenRO[k] || seenRW[k] {
				continue
			}
			seenRW[k] = true
			allowed = append(allowed, p)
		}
	}
	return allowed, ro
}

// ScopeSandboxPaths reads only the scope's own [sandbox] allowed_paths and
// read_only_paths (global when workspace == "", else the workspace file).
func ScopeSandboxPaths(prefixDir, workspace string) (allowed, ro []string, path string, err error) {
	dir := scopeDir(prefixDir, workspace)
	if dir == "" {
		return nil, nil, "", errors.New("no settings directory")
	}
	path = filepath.Join(dir, ".env.toml")
	var f struct {
		Sandbox struct {
			AllowedPaths  []string `toml:"allowed_paths"`
			ReadOnlyPaths []string `toml:"read_only_paths"`
		} `toml:"sandbox"`
	}
	if _, err := toml.DecodeFile(path, &f); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, path, fmt.Errorf("%s: %w", path, err)
	}
	return f.Sandbox.AllowedPaths, f.Sandbox.ReadOnlyPaths, path, nil
}

// EffectiveExternalDirs returns canonicalized external directory entries merged
// across global and workspace settings files with RO-wins deduplication and
// accurate origin scope attribution.
func EffectiveExternalDirs(prefixDir, workspace string) ([]ExternalDirEntry, error) {
	gAllowed, gRO, _, err := ScopeSandboxPaths(prefixDir, "")
	if err != nil {
		return nil, err
	}
	var wAllowed, wRO []string
	if strings.TrimSpace(workspace) != "" {
		wAllowed, wRO, _, err = ScopeSandboxPaths(prefixDir, workspace)
		if err != nil {
			return nil, err
		}
	}
	globalKeys := map[string]bool{}
	wsKeys := map[string]bool{}
	keyFor := func(raw string) string {
		k := CanonicalSandboxPath(workspace, raw)
		if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
			return strings.ToLower(k)
		}
		return k
	}
	for _, p := range append(slices.Clone(gAllowed), gRO...) {
		if k := keyFor(p); k != "" {
			globalKeys[k] = true
		}
	}
	for _, p := range append(slices.Clone(wAllowed), wRO...) {
		if k := keyFor(p); k != "" {
			wsKeys[k] = true
		}
	}

	mergedAllowed, mergedRO := MergeSandboxPaths(workspace, gAllowed, gRO, wAllowed, wRO)
	var out []ExternalDirEntry
	appendList := func(list []string, mode ExternalDirMode) {
		for _, raw := range list {
			k := keyFor(raw)
			canon := CanonicalSandboxPath(workspace, raw)
			scope := ScopeWorkspace
			if globalKeys[k] && !wsKeys[k] {
				scope = ScopeGlobal
			}
			out = append(out, ExternalDirEntry{Path: canon, RawPath: raw, Mode: mode, Scope: scope})
		}
	}
	appendList(mergedAllowed, ModeReadWrite)
	appendList(mergedRO, ModeReadOnly)
	return out, nil
}

// SnapshotExternalDirs captures canonical (Dir, Writable) tuples for workspace
// from persisted global + workspace settings.
func SnapshotExternalDirs(prefixDir, workspace string) ([]ExternalDirState, error) {
	entries, err := EffectiveExternalDirs(prefixDir, workspace)
	if err != nil {
		return nil, err
	}
	return StatesFromEntries(entries), nil
}

// StatesFromEntries converts ExternalDirEntry items into sorted comparable state tuples.
func StatesFromEntries(entries []ExternalDirEntry) []ExternalDirState {
	out := make([]ExternalDirState, 0, len(entries))
	for _, e := range entries {
		out = append(out, ExternalDirState{Dir: e.Path, Writable: e.Mode == ModeReadWrite})
	}
	return normalizeExternalDirStates(out)
}

// ExternalDirsEqual reports whether two sets of external root tuples match
// regardless of ordering or case sensitivity on case-insensitive filesystems.
func ExternalDirsEqual(a, b []ExternalDirState) bool {
	na := normalizeExternalDirStates(a)
	nb := normalizeExternalDirStates(b)
	if len(na) != len(nb) {
		return false
	}
	for i := range na {
		if !sameSandboxPath(na[i].Dir, nb[i].Dir) || na[i].Writable != nb[i].Writable {
			return false
		}
	}
	return true
}

func normalizeExternalDirStates(in []ExternalDirState) []ExternalDirState {
	if len(in) == 0 {
		return nil
	}
	byKey := map[string]ExternalDirState{}
	for _, s := range in {
		clean := filepath.Clean(s.Dir)
		k := clean
		if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
			k = strings.ToLower(k)
		}
		if cur, ok := byKey[k]; ok {
			// Read-only wins if both appear.
			byKey[k] = ExternalDirState{Dir: cur.Dir, Writable: cur.Writable && s.Writable}
			continue
		}
		byKey[k] = ExternalDirState{Dir: clean, Writable: s.Writable}
	}
	out := make([]ExternalDirState, 0, len(byKey))
	for _, v := range byKey {
		out = append(out, v)
	}
	slices.SortFunc(out, func(x, y ExternalDirState) int {
		lx, ly := x.Dir, y.Dir
		if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
			lx, ly = strings.ToLower(lx), strings.ToLower(ly)
		}
		return strings.Compare(lx, ly)
	})
	return out
}

// FormatExternalDirsInstructions renders active external directories as bounded
// system-instruction XML when any external root is configured.
func FormatExternalDirsInstructions(dirs []ExternalDirState) string {
	if len(dirs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<external-directories>\n")
	for _, d := range dirs {
		mode := ModeReadOnly
		if d.Writable {
			mode = ModeReadWrite
		}
		fmt.Fprintf(&b, "<directory path=%q mode=%q />\n", d.Dir, string(mode))
	}
	b.WriteString("</external-directories>")
	return b.String()
}

// AddExternalDir validates rawPath and adds it under mode to workspace's .env.toml.
func AddExternalDir(prefixDir, workspace, rawPath string, mode ExternalDirMode) (path, canonical string, err error) {
	if strings.TrimSpace(workspace) == "" || !filepath.IsAbs(ExpandHome(workspace)) {
		return "", "", fmt.Errorf("%w: workspace path must be absolute", ErrInvalidExternalDir)
	}
	canonical, err = ValidateExternalDir(prefixDir, workspace, rawPath, mode)
	if err != nil {
		return "", "", err
	}
	gAllowed, gRO, _, err := ScopeSandboxPaths(prefixDir, "")
	if err != nil {
		return "", "", err
	}
	globalKeys := sandboxKeySet(workspace, gAllowed, gRO)

	wsDir := WorkspaceSettingsDir(prefixDir, workspace)
	var opErr error
	var wantAllowed, wantRO []string
	path, err = editConfigFile(wsDir,
		func(doc string) string {
			allowed, ro := decodeDocSandboxPaths(doc)
			wsKeys := sandboxKeySet(workspace, allowed, ro)
			k := canonicalKey(workspace, canonical)
			if globalKeys[k] || wsKeys[k] {
				opErr = fmt.Errorf("%w: %s", ErrExternalDirExists, canonical)
				return doc
			}
			if mode == ModeReadWrite {
				allowed = append(allowed, canonical)
			} else {
				ro = append(ro, canonical)
			}
			wantAllowed, wantRO = allowed, ro
			return applySandboxListsTOML(doc, allowed, ro)
		},
		func(check map[string]any) error {
			if opErr != nil {
				return opErr
			}
			return verifySandboxLists(check, wantAllowed, wantRO)
		})
	if err != nil {
		return path, "", err
	}
	return path, canonical, nil
}

// UpdateExternalDir moves an existing workspace-scoped directory between
// ModeReadOnly and ModeReadWrite. Global-only entries are rejected.
func UpdateExternalDir(prefixDir, workspace, rawPath string, mode ExternalDirMode) (path, canonical string, err error) {
	if strings.TrimSpace(workspace) == "" || !filepath.IsAbs(ExpandHome(workspace)) {
		return "", "", fmt.Errorf("%w: workspace path must be absolute", ErrInvalidExternalDir)
	}
	canonical, err = ValidateExternalDir(prefixDir, workspace, rawPath, mode)
	if err != nil {
		return "", "", err
	}
	gAllowed, gRO, _, err := ScopeSandboxPaths(prefixDir, "")
	if err != nil {
		return "", "", err
	}
	globalKeys := sandboxKeySet(workspace, gAllowed, gRO)
	globalROKeys := sandboxKeySet(workspace, gRO)

	wsDir := WorkspaceSettingsDir(prefixDir, workspace)
	var opErr error
	var wantAllowed, wantRO []string
	path, err = editConfigFile(wsDir,
		func(doc string) string {
			allowed, ro := decodeDocSandboxPaths(doc)
			wsKeys := sandboxKeySet(workspace, allowed, ro)
			k := canonicalKey(workspace, canonical)
			if !wsKeys[k] {
				if globalKeys[k] {
					opErr = fmt.Errorf("%w: %s", ErrExternalDirGlobalReadOnly, canonical)
				} else {
					opErr = fmt.Errorf("%w: %s", ErrExternalDirNotFound, canonical)
				}
				return doc
			}
			if mode == ModeReadWrite && globalROKeys[k] {
				opErr = fmt.Errorf("%w: %s", ErrExternalDirGlobalReadOnly, canonical)
				return doc
			}
			allowed = filterSandboxKey(workspace, allowed, k)
			ro = filterSandboxKey(workspace, ro, k)
			if mode == ModeReadWrite {
				allowed = append(allowed, canonical)
			} else {
				ro = append(ro, canonical)
			}
			wantAllowed, wantRO = allowed, ro
			return applySandboxListsTOML(doc, allowed, ro)
		},
		func(check map[string]any) error {
			if opErr != nil {
				return opErr
			}
			return verifySandboxLists(check, wantAllowed, wantRO)
		})
	if err != nil {
		return path, "", err
	}
	return path, canonical, nil
}

// RemoveExternalDir removes rawPath (even if the folder no longer exists on
// disk) from workspace's .env.toml. Global-only entries are rejected.
func RemoveExternalDir(prefixDir, workspace, rawPath string) (path, canonical string, err error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", "", fmt.Errorf("%w: path is empty", ErrInvalidExternalDir)
	}
	if strings.TrimSpace(workspace) == "" || !filepath.IsAbs(ExpandHome(workspace)) {
		return "", "", fmt.Errorf("%w: workspace path must be absolute", ErrInvalidExternalDir)
	}
	canonical = CanonicalSandboxPath(workspace, trimmed)
	gAllowed, gRO, _, err := ScopeSandboxPaths(prefixDir, "")
	if err != nil {
		return "", "", err
	}
	globalKeys := sandboxKeySet(workspace, gAllowed, gRO)

	wsDir := WorkspaceSettingsDir(prefixDir, workspace)
	var opErr error
	var wantAllowed, wantRO []string
	path, err = editConfigFile(wsDir,
		func(doc string) string {
			allowed, ro := decodeDocSandboxPaths(doc)
			k := canonicalKey(workspace, trimmed)
			newAllowed := filterSandboxEntry(workspace, allowed, trimmed, k)
			newRO := filterSandboxEntry(workspace, ro, trimmed, k)
			if len(newAllowed) == len(allowed) && len(newRO) == len(ro) {
				if globalKeys[k] {
					opErr = fmt.Errorf("%w: %s", ErrExternalDirGlobalReadOnly, canonical)
				} else {
					opErr = fmt.Errorf("%w: %s", ErrExternalDirNotFound, canonical)
				}
				return doc
			}
			wantAllowed, wantRO = newAllowed, newRO
			return applySandboxListsTOML(doc, newAllowed, newRO)
		},
		func(check map[string]any) error {
			if opErr != nil {
				return opErr
			}
			return verifySandboxLists(check, wantAllowed, wantRO)
		})
	if err != nil {
		return path, "", err
	}
	return path, canonical, nil
}

func decodeDocSandboxPaths(doc string) (allowed, ro []string) {
	var f struct {
		Sandbox struct {
			AllowedPaths  []string `toml:"allowed_paths"`
			ReadOnlyPaths []string `toml:"read_only_paths"`
		} `toml:"sandbox"`
	}
	_, _ = toml.Decode(doc, &f)
	return f.Sandbox.AllowedPaths, f.Sandbox.ReadOnlyPaths
}

func canonicalKey(workspace, raw string) string {
	k := CanonicalSandboxPath(workspace, raw)
	if k == "" {
		return ""
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(k)
	}
	return k
}

func sandboxKeySet(workspace string, lists ...[]string) map[string]bool {
	out := map[string]bool{}
	for _, list := range lists {
		for _, raw := range list {
			if k := canonicalKey(workspace, raw); k != "" {
				out[k] = true
			}
		}
	}
	return out
}

func filterSandboxKey(workspace string, list []string, key string) []string {
	var kept []string
	for _, item := range list {
		if canonicalKey(workspace, item) != key {
			kept = append(kept, item)
		}
	}
	return kept
}

func filterSandboxEntry(workspace string, list []string, raw, key string) []string {
	var kept []string
	for _, item := range list {
		if canonicalKey(workspace, item) == key || strings.TrimSpace(item) == raw {
			continue
		}
		kept = append(kept, item)
	}
	return kept
}

func applySandboxListsTOML(doc string, allowed, ro []string) string {
	if len(allowed) == 0 {
		doc = removeTOMLKey(doc, "sandbox", "allowed_paths")
	} else {
		doc = setTOMLKey(doc, "sandbox", "allowed_paths", tomlList(allowed))
	}
	if len(ro) == 0 {
		doc = removeTOMLKey(doc, "sandbox", "read_only_paths")
	} else {
		doc = setTOMLKey(doc, "sandbox", "read_only_paths", tomlList(ro))
	}
	return doc
}

func verifySandboxLists(check map[string]any, wantAllowed, wantRO []string) error {
	sb, _ := check["sandbox"].(map[string]any)
	gotAllowed := stringList(sb["allowed_paths"])
	gotRO := stringList(sb["read_only_paths"])
	if !slices.Equal(gotAllowed, wantAllowed) || !slices.Equal(gotRO, wantRO) {
		return errors.New("could not update [sandbox] external directories")
	}
	return nil
}

func stringList(v any) []string {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, x := range raw {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
