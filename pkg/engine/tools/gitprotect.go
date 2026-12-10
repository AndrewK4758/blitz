// Copyright 2026 Retail Cortex
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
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
	"regexp"
	"strings"
)

// gitControlPattern is, relative to a writable root, the files git runs
// commands from in the root's repository and its submodules'
// (.git/modules/…): its config (core.fsmonitor, core.hooksPath, filter
// and diff drivers, aliases), hooks and attributes. The agent never
// writes them (spec_007 SH-23b): the person's own terminal, git GUI or
// shell prompt runs git there outside the sandbox (security review
// terminal#1). A repository the agent makes further down (git clone, git
// init) is its own and isn't covered.
const gitControlPattern = `\.git/(modules/(.+/)?)?(config|config\.worktree|hooks(/.*)?|info/attributes)$`

var gitControl = func() *regexp.Regexp {
	if caseInsensitiveFS {
		return regexp.MustCompile("(?i)^" + gitControlPattern)
	}
	return regexp.MustCompile("^" + gitControlPattern)
}()

// ErrGitControl means a write reached a file git runs commands from.
var ErrGitControl = fmt.Errorf("%w: git's config, hooks and attributes aren't the agent's to change (they run commands outside the sandbox); the person changes them", ErrReadOnlyPath)

// isGitControl reports whether rel (relative to a writable root, slash
// or OS separators) is one of the root's repository's files git runs
// commands from.
func isGitControl(rel string) bool {
	return gitControl.MatchString(filepath.ToSlash(rel))
}

type worktreeGitPaths struct {
	gitFile   string
	gitDir    string
	commonDir string
}

// resolveWorktreeGit resolves worktree pointer metadata when root/.git is a
// regular gitdir pointer file rather than a directory.
func resolveWorktreeGit(root string) (worktreeGitPaths, bool) {
	if root == "" {
		return worktreeGitPaths{}, false
	}
	rootCanon := root
	if r, err := filepath.EvalSymlinks(root); err == nil {
		rootCanon = r
	}
	gitPath := filepath.Join(rootCanon, ".git")
	info, err := os.Lstat(gitPath)
	if err != nil || info.IsDir() || !info.Mode().IsRegular() {
		return worktreeGitPaths{}, false
	}
	data, err := readSmallText(gitPath, 4096)
	if err != nil {
		return worktreeGitPaths{gitFile: gitPath}, true
	}
	var rawGitDir string
	for line := range strings.SplitSeq(data, "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "gitdir:"); ok {
			rawGitDir = strings.TrimSpace(rest)
			break
		}
	}
	out := worktreeGitPaths{gitFile: gitPath}
	if rawGitDir == "" {
		return out, true
	}
	gd := rawGitDir
	if !filepath.IsAbs(gd) {
		gd = filepath.Join(rootCanon, gd)
	}
	gd = filepath.Clean(gd)
	if real, err := filepath.EvalSymlinks(gd); err == nil {
		gd = filepath.Clean(real)
	}
	out.gitDir = gd
	if commonRaw, err := readSmallText(filepath.Join(gd, "commondir"), 4096); err == nil {
		cd := strings.TrimSpace(commonRaw)
		if cd != "" {
			if !filepath.IsAbs(cd) {
				cd = filepath.Join(gd, cd)
			}
			cd = filepath.Clean(cd)
			if real, err := filepath.EvalSymlinks(cd); err == nil {
				cd = filepath.Clean(real)
			}
			out.commonDir = cd
		}
	}
	return out, true
}

func readSmallText(path string, maxBytes int64) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		return "", errors.New("not a small regular file")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func isGitDirControlRel(rel string, includeWorktreeConfig bool) bool {
	s := filepath.ToSlash(rel)
	if caseInsensitiveFS {
		s = strings.ToLower(s)
	}
	switch {
	case s == "config", s == "hooks", strings.HasPrefix(s, "hooks/"), s == "info/attributes":
		return true
	case includeWorktreeConfig && s == "config.worktree":
		return true
	}
	return false
}

func pathInAnyWritable(abs string, writable []string) bool {
	if abs == "" {
		return false
	}
	target := abs
	if r, err := resolveExistingPrefix(target); err == nil {
		target = r
	}
	for _, w := range writable {
		if _, ok := relUnderDir(w, target); ok {
			return true
		}
	}
	return false
}

func relUnderDir(root, abs string) (string, bool) {
	rRoot := root
	if r, err := filepath.EvalSymlinks(root); err == nil {
		rRoot = r
	}
	rAbs := abs
	if r, err := resolveExistingPrefix(abs); err == nil {
		rAbs = r
	}
	if caseInsensitiveFS {
		rRoot = strings.ToLower(filepath.Clean(rRoot))
		rAbs = strings.ToLower(filepath.Clean(rAbs))
	} else {
		rRoot = filepath.Clean(rRoot)
		rAbs = filepath.Clean(rAbs)
	}
	rel, err := filepath.Rel(rRoot, rAbs)
	if err != nil || escapesRoot(rel) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// isGitControlPath reports whether abs is a protected git control target under
// any writable root, covering standard .git directories, worktree .git pointer
// files, and in-writable-root worktree gitdir/commondir targets (SH-23b).
func isGitControlPath(abs string, writable []string) bool {
	if abs == "" || len(writable) == 0 {
		return false
	}
	for _, w := range writable {
		if rel, ok := relUnderDir(w, abs); ok && isGitControl(rel) {
			return true
		}
		wt, ok := resolveWorktreeGit(w)
		if !ok {
			continue
		}
		if rel, ok := relUnderDir(wt.gitFile, abs); ok && rel == "." {
			return true
		}
		if wt.gitDir != "" && pathInAnyWritable(wt.gitDir, writable) {
			if rel, ok := relUnderDir(wt.gitDir, abs); ok && isGitDirControlRel(rel, true) {
				return true
			}
		}
		if wt.commonDir != "" && pathInAnyWritable(wt.commonDir, writable) {
			if rel, ok := relUnderDir(wt.commonDir, abs); ok && isGitDirControlRel(rel, false) {
				return true
			}
		}
	}
	return false
}

// gitControlSBPL is the macOS profile's rule keeping commands from
// writing those files under the writable dirs: last among the write
// rules, so it wins over them. Seatbelt matches its regexes without case
// on a case-insensitive disk.
func gitControlSBPL(writable []string) string {
	if len(writable) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("(deny file-write*\n")
	for _, d := range writable {
		fmt.Fprintf(&sb, "  (regex #\"^%s/%s\")\n", regexp.QuoteMeta(filepath.ToSlash(d)), gitControlPattern)
		wt, ok := resolveWorktreeGit(d)
		if !ok {
			continue
		}
		fmt.Fprintf(&sb, "  (literal %s)\n", sbplString(filepath.ToSlash(wt.gitFile)))
		if wt.gitDir != "" && pathInAnyWritable(wt.gitDir, writable) {
			gd := filepath.ToSlash(wt.gitDir)
			fmt.Fprintf(&sb, "  (literal %s)\n", sbplString(gd+"/config"))
			fmt.Fprintf(&sb, "  (literal %s)\n", sbplString(gd+"/config.worktree"))
			fmt.Fprintf(&sb, "  (literal %s)\n", sbplString(gd+"/hooks"))
			fmt.Fprintf(&sb, "  (regex #\"^%s/hooks/\")\n", regexp.QuoteMeta(gd))
			fmt.Fprintf(&sb, "  (literal %s)\n", sbplString(gd+"/info/attributes"))
		}
		if wt.commonDir != "" && pathInAnyWritable(wt.commonDir, writable) {
			cd := filepath.ToSlash(wt.commonDir)
			fmt.Fprintf(&sb, "  (literal %s)\n", sbplString(cd+"/config"))
			fmt.Fprintf(&sb, "  (literal %s)\n", sbplString(cd+"/hooks"))
			fmt.Fprintf(&sb, "  (regex #\"^%s/hooks/\")\n", regexp.QuoteMeta(cd))
			fmt.Fprintf(&sb, "  (literal %s)\n", sbplString(cd+"/info/attributes"))
		}
	}
	sb.WriteString(")\n")
	return sb.String()
}

// gitControlFiles are the files and folders bubblewrap binds read-only
// under the writable dirs: each repository's at the top of one, its
// submodules', and any git worktree pointer file plus in-writable-root
// gitdir/commondir control files. A bind needs its target, so a repository
// inside writable roots without hooks/ or info/attributes gets an empty
// one first, made by Blitz outside the sandbox (never mutating unmounted
// parent repositories outside writable).
func gitControlFiles(writable []string) []string {
	var out []string
	seen := map[string]bool{}
	addExisting := func(p string) {
		if seen[p] {
			return
		}
		if _, err := os.Lstat(p); err == nil {
			seen[p] = true
			out = append(out, p)
		}
	}
	appendGitControlDir := func(g string, rels ...string) {
		ensureGitControl(g)
		for _, rel := range rels {
			addExisting(filepath.Join(g, rel))
		}
	}

	for _, d := range writable {
		gitDir := filepath.Join(d, ".git")
		if info, err := os.Stat(gitDir); err == nil && info.IsDir() {
			dirs := []string{gitDir}
			if mods, _ := filepath.Glob(filepath.Join(gitDir, "modules", "*")); len(mods) > 0 {
				dirs = append(dirs, mods...)
			}
			for _, g := range dirs {
				appendGitControlDir(g, "config", "config.worktree", "hooks", filepath.Join("info", "attributes"))
			}
			continue
		}
		wt, ok := resolveWorktreeGit(d)
		if !ok {
			continue
		}
		addExisting(wt.gitFile)
		if wt.gitDir != "" && pathInAnyWritable(wt.gitDir, writable) {
			appendGitControlDir(wt.gitDir, "config", "config.worktree", "hooks", filepath.Join("info", "attributes"))
		}
		if wt.commonDir != "" && pathInAnyWritable(wt.commonDir, writable) {
			appendGitControlDir(wt.commonDir, "config", "hooks", filepath.Join("info", "attributes"))
		}
	}
	return out
}

// ensureGitControl makes git dir g's hooks folder and info/attributes
// when they're missing, empty, so bubblewrap can bind them read-only.
// One that can't be made is left; the bind then skips it, as before.
func ensureGitControl(g string) {
	if _, err := os.Lstat(filepath.Join(g, "hooks")); os.IsNotExist(err) {
		_ = os.Mkdir(filepath.Join(g, "hooks"), 0o755)
	}
	attrs := filepath.Join(g, "info", "attributes")
	if _, err := os.Lstat(attrs); os.IsNotExist(err) {
		if os.MkdirAll(filepath.Join(g, "info"), 0o755) == nil {
			if f, err := os.OpenFile(attrs, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644); err == nil {
				_ = f.Close()
			}
		}
	}
}
