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
	"io/fs"
	"os"
	"path"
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
	Path           string
	RawPath        string
	Mode           ExternalDirMode
	Scope          ExternalDirScope
	IncludeContext bool
}

// ExternalDirState pairs a canonical root directory with its writability and context mode.
type ExternalDirState struct {
	Dir       string
	Writable  bool
	FilesOnly bool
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

// CanonicalSandboxKey returns the canonical comparison key for raw relative to
// workspace, normalizing case on case-insensitive filesystems.
func CanonicalSandboxKey(workspace, raw string) string {
	k := CanonicalSandboxPath(workspace, raw)
	if k == "" {
		return ""
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(k)
	}
	return k
}

func canonicalBestEffort(p string) string {
	abs, err := filepath.Abs(ExpandHome(strings.TrimSpace(p)))
	if err != nil {
		return filepath.Clean(p)
	}
	cur := abs
	var rest []string
	for {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			if len(rest) == 0 {
				return filepath.Clean(real)
			}
			slices.Reverse(rest)
			return filepath.Clean(filepath.Join(append([]string{real}, rest...)...))
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs)
		}
		rest = append(rest, filepath.Base(cur))
		cur = parent
	}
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
	if withinSandboxPath(canonical, wsCanonical) && mode == ModeReadOnly {
		return "", fmt.Errorf("%w: %q is a parent of the workspace and cannot be added read-only", ErrInvalidExternalDir, rawPath)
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
	if filepath.Dir(canonical) == canonical {
		return fmt.Sprintf("filesystem root %q cannot be added", canonical), true
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		homeClean := filepath.Clean(home)
		homeReal := canonicalBestEffort(home)
		for _, h := range uniqueStrings(homeClean, homeReal) {
			if sameSandboxPath(canonical, h) || withinSandboxPath(canonical, h) {
				return fmt.Sprintf("home directory %q is too broad", canonical), true
			}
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

	for _, exactOnly := range []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/var", "/Users", "/home", "/private", `C:\Users`} {
		for _, root := range expandedTargets(exactOnly) {
			if sameSandboxPath(canonical, root) {
				return fmt.Sprintf("system directory %q cannot be added", exactOnly), true
			}
		}
	}
	treeBlocked := []string{"/etc", "/proc", "/sys", "/dev", "/System", "/Library", `C:\Windows`, `C:\ProgramData`}
	if sysRoot := strings.TrimSpace(os.Getenv("SystemRoot")); sysRoot != "" {
		treeBlocked = append(treeBlocked, sysRoot)
	}
	for _, blocked := range uniqueStrings(treeBlocked...) {
		for _, root := range expandedTargets(blocked) {
			if withinSandboxPath(root, canonical) {
				return fmt.Sprintf("system directory %q cannot be added", blocked), true
			}
		}
	}

	if cfgDir := ConfigDir(prefixDir); cfgDir != "" {
		for _, root := range expandedTargets(cfgDir) {
			if matchesBlockedTarget(canonical, root) {
				return fmt.Sprintf("blitz config directory %q cannot be added", cfgDir), true
			}
		}
		for _, root := range expandedTargets(filepath.Join(cfgDir, "run")) {
			if matchesBlockedTarget(canonical, root) {
				return "blitz runtime directory cannot be added", true
			}
		}
	}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		for _, root := range expandedTargets(filepath.Join(xdg, "blitz")) {
			if matchesBlockedTarget(canonical, root) {
				return "blitz runtime directory cannot be added", true
			}
		}
	}
	tmpRun := filepath.Join(os.TempDir(), fmt.Sprintf("blitz-%d", os.Getuid()))
	for _, root := range expandedTargets(tmpRun) {
		if matchesBlockedTarget(canonical, root) {
			return "blitz runtime directory cannot be added", true
		}
	}
	return "", false
}

func matchesBlockedTarget(canonical, target string) bool {
	return withinSandboxPath(target, canonical) || withinSandboxPath(canonical, target)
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

	for _, list := range [][]string{globalRO, wsRO} {
		for _, p := range list {
			k := CanonicalSandboxKey(workspace, p)
			if k == "" || seenRO[k] {
				continue
			}
			seenRO[k] = true
			ro = append(ro, p)
		}
	}
	for _, list := range [][]string{globalAllowed, wsAllowed} {
		for _, p := range list {
			k := CanonicalSandboxKey(workspace, p)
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
	gFilesOnly, _, err := ScopeFilesOnlyPaths(prefixDir, "")
	if err != nil {
		return nil, err
	}
	var wAllowed, wRO, wFilesOnly []string
	if strings.TrimSpace(workspace) != "" {
		wAllowed, wRO, _, err = ScopeSandboxPaths(prefixDir, workspace)
		if err != nil {
			return nil, err
		}
		wFilesOnly, _, err = ScopeFilesOnlyPaths(prefixDir, workspace)
		if err != nil {
			return nil, err
		}
	}
	globalKeys := map[string]bool{}
	wsKeys := map[string]bool{}
	for _, p := range append(slices.Clone(gAllowed), gRO...) {
		if k := CanonicalSandboxKey(workspace, p); k != "" {
			globalKeys[k] = true
		}
	}
	for _, p := range append(slices.Clone(wAllowed), wRO...) {
		if k := CanonicalSandboxKey(workspace, p); k != "" {
			wsKeys[k] = true
		}
	}
	filesOnlyKeys := map[string]bool{}
	for _, p := range append(slices.Clone(gFilesOnly), wFilesOnly...) {
		if k := CanonicalSandboxKey(workspace, p); k != "" {
			filesOnlyKeys[k] = true
		}
	}

	mergedAllowed, mergedRO := MergeSandboxPaths(workspace, gAllowed, gRO, wAllowed, wRO)
	var out []ExternalDirEntry
	appendList := func(list []string, mode ExternalDirMode) {
		for _, raw := range list {
			k := CanonicalSandboxKey(workspace, raw)
			canon := CanonicalSandboxPath(workspace, raw)
			scope := ScopeWorkspace
			if globalKeys[k] && !wsKeys[k] {
				scope = ScopeGlobal
			}
			out = append(out, ExternalDirEntry{
				Path:           canon,
				RawPath:        raw,
				Mode:           mode,
				Scope:          scope,
				IncludeContext: !filesOnlyKeys[k],
			})
		}
	}
	appendList(mergedAllowed, ModeReadWrite)
	appendList(mergedRO, ModeReadOnly)
	return out, nil
}

// SnapshotExternalDirs captures sorted canonical (Dir, Writable, FilesOnly) tuples
// for workspace from persisted global + workspace settings.
func SnapshotExternalDirs(prefixDir, workspace string) ([]ExternalDirState, error) {
	entries, err := EffectiveExternalDirs(prefixDir, workspace)
	if err != nil {
		return nil, err
	}
	return normalizeExternalDirStates(StatesFromEntries(entries)), nil
}

// StatesFromEntries converts ExternalDirEntry items into state tuples while
// preserving first-seen declaration order (RO-wins and FilesOnly-wins on duplicates).
func StatesFromEntries(entries []ExternalDirEntry) []ExternalDirState {
	if len(entries) == 0 {
		return nil
	}
	out := make([]ExternalDirState, 0, len(entries))
	idxByKey := make(map[string]int, len(entries))
	for _, e := range entries {
		clean := filepath.Clean(e.Path)
		k := clean
		if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
			k = strings.ToLower(k)
		}
		st := ExternalDirState{
			Dir:       clean,
			Writable:  e.Mode == ModeReadWrite,
			FilesOnly: !e.IncludeContext,
		}
		if idx, ok := idxByKey[k]; ok {
			out[idx].Writable = out[idx].Writable && st.Writable
			out[idx].FilesOnly = out[idx].FilesOnly || st.FilesOnly
			continue
		}
		idxByKey[k] = len(out)
		out = append(out, st)
	}
	return out
}

// ExternalDirsEqual reports whether two sets of external root tuples match
// across directory path, writability mode, and files-only context opt-out.
func ExternalDirsEqual(a, b []ExternalDirState) bool {
	na := normalizeExternalDirStates(a)
	nb := normalizeExternalDirStates(b)
	if len(na) != len(nb) {
		return false
	}
	for i := range na {
		if !sameSandboxPath(na[i].Dir, nb[i].Dir) || na[i].Writable != nb[i].Writable || na[i].FilesOnly != nb[i].FilesOnly {
			return false
		}
	}
	return true
}

// ExternalMountsEqual reports whether two sets of external root tuples match
// across directory path and writability mode, ignoring files-only context flags.
func ExternalMountsEqual(a, b []ExternalDirState) bool {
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
			// Read-only and files-only win if duplicates appear.
			byKey[k] = ExternalDirState{
				Dir:       cur.Dir,
				Writable:  cur.Writable && s.Writable,
				FilesOnly: cur.FilesOnly || s.FilesOnly,
			}
			continue
		}
		byKey[k] = ExternalDirState{Dir: clean, Writable: s.Writable, FilesOnly: s.FilesOnly}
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
	return FormatExternalDirsSummary(dirs, nil)
}

// HasGitPathComponent reports whether any slash-delimited component of relSlash
// is a .git control directory (case-insensitively).
func HasGitPathComponent(relSlash string) bool {
	for _, seg := range strings.Split(path.Clean(filepath.ToSlash(relSlash)), "/") {
		if strings.EqualFold(seg, ".git") {
			return true
		}
	}
	return false
}

// EvalPathOrClean returns the symlink-resolved cleaned form of p, falling back
// to filepath.Clean(p) when resolution fails.
func EvalPathOrClean(p string) string {
	clean := filepath.Clean(p)
	if real, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(real)
	}
	return clean
}

// RelWithinRoot reports whether abs sits inside or equals root and returns its
// relative path preserving suffix case on case-folding OSes.
func RelWithinRoot(root, abs string) (string, bool) {
	cleanRoot, cleanAbs := filepath.Clean(root), filepath.Clean(abs)
	a, b := cleanRoot, cleanAbs
	fold := runtime.GOOS == "windows" || runtime.GOOS == "darwin"
	if fold {
		a, b = strings.ToLower(cleanRoot), strings.ToLower(cleanAbs)
	}
	sep := string(filepath.Separator)
	rel, err := filepath.Rel(a, b)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+sep) || filepath.IsAbs(rel) {
		return "", false
	}
	if fold && rel != "." && len(a) == len(cleanRoot) && len(b) == len(cleanAbs) && len(cleanAbs) >= len(rel) {
		return cleanAbs[len(cleanAbs)-len(rel):], true
	}
	return rel, true
}

// AbsCleanPath expands ~, cleans p, and converts relative paths to absolute.
func AbsCleanPath(p string) string {
	clean := filepath.Clean(ExpandHome(p))
	if !filepath.IsAbs(clean) {
		if abs, err := filepath.Abs(clean); err == nil {
			return abs
		}
	}
	return clean
}

// AbsEvalPath returns the absolute, symlink-resolved canonical form of p.
func AbsEvalPath(p string) string {
	return EvalPathOrClean(AbsCleanPath(p))
}

// OutermostRootAlias finds the outermost (shortest) ancestor of dir whose
// resolved path equals extReal, returning that ancestor and dir's unresolved
// lexical path relative to it. Returning the outermost ancestor preserves any
// inner symlink, .git, or blocked prefix instead of collapsing it.
func OutermostRootAlias(dir, extReal string) (prefix, rel string, ok bool) {
	if strings.TrimSpace(dir) == "" || strings.TrimSpace(extReal) == "" {
		return "", "", false
	}
	dirClean := AbsCleanPath(dir)
	extCanon := AbsEvalPath(extReal)
	for cur := dirClean; ; cur = filepath.Dir(cur) {
		if r, same := RelWithinRoot(extCanon, EvalPathOrClean(cur)); same && r == "." {
			if sub, within := RelWithinRoot(cur, dirClean); within {
				prefix, rel, ok = cur, sub, true
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return prefix, rel, ok
		}
	}
}

// MatchConfinedSubdir checks whether dir belongs to an external root (raw or
// canonical). When dir shares an alias prefix with rootReal it returns that
// prefix and the unresolved slash subpath; when dir is an outside symlink
// pointing inside rootReal it returns matched=true, denied=true so callers
// fail closed without falling through to unconfined walks.
func MatchConfinedSubdir(dir, rootRaw, rootReal string) (aliasPrefix, subSlash string, matched, denied bool) {
	if strings.TrimSpace(dir) == "" || strings.TrimSpace(rootReal) == "" {
		return "", "", false, false
	}
	dirClean := AbsCleanPath(dir)
	realClean := AbsEvalPath(rootReal)
	if prefix, sub, ok := OutermostRootAlias(dirClean, realClean); ok {
		return prefix, path.Clean(filepath.ToSlash(sub)), true, false
	}
	if strings.TrimSpace(rootRaw) != "" {
		rawClean := AbsCleanPath(rootRaw)
		if sub, ok := RelWithinRoot(rawClean, dirClean); ok {
			return rawClean, path.Clean(filepath.ToSlash(sub)), true, false
		}
	}
	if _, within := RelWithinRoot(realClean, EvalPathOrClean(dirClean)); within {
		return realClean, ".git", true, true
	}
	return "", "", false, false
}

// LstatNoSymlinks checks cleanRel (a slash-separated path relative to root)
// component by component via root.Lstat, rejecting any missing component,
// symbolic link, or irregular reparse point (e.g. Windows junction) along the path.
func LstatNoSymlinks(root *os.Root, cleanRel string) (fs.FileInfo, bool) {
	cur := ""
	var last fs.FileInfo
	for _, part := range strings.Split(cleanRel, "/") {
		if cur == "" {
			cur = part
		} else {
			cur += "/" + part
		}
		info, err := root.Lstat(filepath.FromSlash(cur))
		if err != nil || info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			return nil, true
		}
		last = info
	}
	return last, false
}

// IsTreeBlocked reports whether target or any ancestor directory strictly
// beneath stopRoot is matched by blocked.
func IsTreeBlocked(blocked func(string) bool, target, stopRoot string) bool {
	if blocked == nil {
		return false
	}
	if blocked(target) {
		return true
	}
	stopClean := filepath.Clean(stopRoot)
	for dir := filepath.Dir(target); ; dir = filepath.Dir(dir) {
		relDir, ok := RelWithinRoot(stopClean, dir)
		if !ok || relDir == "." {
			break
		}
		if blocked(dir) {
			return true
		}
	}
	return false
}
