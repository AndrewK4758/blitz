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
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/textutil"
)

// Scripts of skills that declare writes_workspace (BL-SK-02) run in a copy
// of the workspace. Afterwards what they changed is shown as a diff and,
// once approved, written through the workspace, so it joins the turn's
// checkpoint and /undo reverts it.

const (
	// wsCopyMaxBytes and wsCopyMaxFiles bound the copy a script gets.
	wsCopyMaxBytes = 512 << 20
	wsCopyMaxFiles = 50_000
)

// errWorkspaceTooBig refuses a copy past the bounds.
var errWorkspaceTooBig = fmt.Errorf("the workspace is too large to copy for a script that writes it (over %d MiB or %d files)", wsCopyMaxBytes>>20, wsCopyMaxFiles)

// wsCopy is a workspace's copy for a script: the files as copied, by
// relative path, with their hashes.
type wsCopy struct {
	dir    string
	hashes map[string][32]byte
}

// ErrPluginWriteScope is returned when a writes_workspace plugin writes
// outside its declared write_scope globs (spec_033_plugins PLG-50, PLG-53).
// Implements: PLG-50, PLG-53
var ErrPluginWriteScope = errors.New("path is outside declared write_scope")

// writeScopeMatcher matches workspace-relative slash paths against a command's
// write_scope globs (PLG-50, PLG-53).
type writeScopeMatcher struct {
	patterns []string
	globs    []string
	regexes  []*regexp.Regexp
}

func newWriteScopeMatcher(patterns []string) (*writeScopeMatcher, error) {
	if len(patterns) == 0 {
		return nil, nil
	}
	m := &writeScopeMatcher{patterns: append([]string(nil), patterns...)}
	for _, raw := range patterns {
		p := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"), "./")
		if p == "" {
			continue
		}
		for _, expanded := range textutil.ExpandBraces(p) {
			re, err := regexp.Compile("^" + textutil.GlobToRegex(expanded) + "$")
			if err != nil {
				return nil, fmt.Errorf("invalid write_scope glob %q: %w", raw, err)
			}
			m.globs = append(m.globs, expanded)
			m.regexes = append(m.regexes, re)
		}
	}
	if len(m.regexes) == 0 {
		return nil, nil
	}
	return m, nil
}

// Match reports whether rel (slash-separated, relative to workspace root) is
// allowed by the write_scope matcher. A nil matcher allows all paths.
func (m *writeScopeMatcher) Match(rel string) bool {
	if m == nil {
		return true
	}
	rel = strings.TrimPrefix(filepath.ToSlash(rel), "./")
	for _, re := range m.regexes {
		if re.MatchString(rel) {
			return true
		}
	}
	return false
}

// mayContain reports whether directory dirRel (slash-separated) could contain
// any path matching m. Used to prune WalkDir during copyWorkspaceScoped.
func (m *writeScopeMatcher) mayContain(dirRel string) bool {
	if m == nil || dirRel == "" || dirRel == "." {
		return true
	}
	dirRel = strings.TrimPrefix(filepath.ToSlash(dirRel), "./")
	for _, g := range m.globs {
		if globMayContainDir(g, dirRel) {
			return true
		}
	}
	return false
}

func globMayContainDir(g, dirRel string) bool {
	idx := strings.IndexAny(g, "*?[")
	if idx < 0 {
		return strings.HasPrefix(g, dirRel+"/")
	}
	if !strings.Contains(g, "/") && !strings.Contains(g, "**") {
		return false // matches top-level files only
	}
	lastSlash := strings.LastIndex(g[:idx], "/")
	if lastSlash < 0 {
		return true // wildcard in first segment; conservatively descend
	}
	prefix := g[:lastSlash]
	return dirRel == prefix || strings.HasPrefix(dirRel, prefix+"/") || strings.HasPrefix(prefix, dirRel+"/")
}

// isGitPath reports whether rel targets a .git directory or anything beneath it.
func isGitPath(rel string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if strings.EqualFold(seg, ".git") {
			return true
		}
	}
	return false
}

// copyWorkspace copies ws's files into a new temporary directory: not .git,
// symbolic links, blocked paths or files over the size limit, which the
// script neither sees nor may change.
func copyWorkspace(ws *Workspace) (*wsCopy, error) {
	return copyWorkspaceScoped(ws, nil)
}

// copyWorkspaceScoped copies ws's files matching writeScope (all non-blocked
// files when writeScope is empty) into a new temporary directory (PLG-53).
// Implements: PLG-53
func copyWorkspaceScoped(ws *Workspace, writeScope []string) (*wsCopy, error) {
	scope, err := newWriteScopeMatcher(writeScope)
	if err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "blitz-skill-ws-*")
	if err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = real
	}
	c := &wsCopy{dir: tmp, hashes: map[string][32]byte{}}
	var total int64
	root := ws.Dir()
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		slashRel := filepath.ToSlash(rel)
		if d.IsDir() {
			if (d.Name() == ".git" || isGrepSkip(d.Name())) && p != root {
				return filepath.SkipDir
			}
			if _, blocked := ws.KeptFromModel(p); blocked && p != root {
				return filepath.SkipDir
			}
			if p != root && !scope.mayContain(slashRel) {
				return filepath.SkipDir
			}
			if scope == nil {
				return os.MkdirAll(filepath.Join(tmp, rel), 0o700)
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if _, blocked := ws.KeptFromModel(p); blocked {
			return nil
		}
		if !scope.Match(slashRel) {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > ws.maxFileSize {
			return nil
		}
		if total += info.Size(); total > wsCopyMaxBytes || len(c.hashes) >= wsCopyMaxFiles {
			return errWorkspaceTooBig
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil // unreadable: left out
		}
		dst := filepath.Join(tmp, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(dst, data, info.Mode().Perm()|0o600); err != nil {
			return err
		}
		c.hashes[slashRel] = sha256.Sum256(data)
		return nil
	})
	if err != nil {
		os.RemoveAll(tmp)
		return nil, err
	}
	return c, nil
}

// wsChange is one file a script changed in the copy.
type wsChange struct {
	path    string // relative, slash-separated
	after   []byte
	deleted bool
}

// changes lists what the script changed in the copy, sorted: files whose
// content differs, new ones, and deleted ones.
func (c *wsCopy) changes() ([]wsChange, error) {
	var out []wsChange
	seen := map[string]bool{}
	err := filepath.WalkDir(c.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, _ := filepath.Rel(c.dir, p)
		rel = filepath.ToSlash(rel)
		seen[rel] = true
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if h, ok := c.hashes[rel]; ok && h == sha256.Sum256(data) {
			return nil
		}
		out = append(out, wsChange{path: rel, after: data})
		return nil
	})
	if err != nil {
		return nil, err
	}
	for rel := range c.hashes {
		if !seen[rel] {
			out = append(out, wsChange{path: rel, deleted: true})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, nil
}

// diff renders the changes against the workspace as it is now.
func (c *wsCopy) diff(ws *Workspace, changes []wsChange) string {
	var sb strings.Builder
	for _, ch := range changes {
		before, _ := os.ReadFile(filepath.Join(ws.Dir(), filepath.FromSlash(ch.path)))
		after := string(ch.after)
		if ch.deleted {
			after = ""
		}
		sb.WriteString(unifiedDiff(ch.path, string(before), after))
	}
	return sb.String()
}

// unchanged checks that the workspace's rel is as it was when the copy
// was made: the same content, or still missing. One the workspace won't
// read (blocked, too large) is left to the write, which says why.
func (c *wsCopy) unchanged(ws *Workspace, rel string) error {
	before, existed := c.hashes[rel]
	data, err := ws.ReadFile(filepath.FromSlash(rel))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if !existed {
			return nil
		}
	case err != nil:
		return nil
	case existed && sha256.Sum256(data) == before:
		return nil
	}
	return fmt.Errorf("%s %w", rel, errChangedDuringApproval)
}

// validateChanges enforces write_scope (if non-nil), .git protection, and
// ws.KeptFromModel blocked/hidden paths before any file is written.
func validateChanges(ws *Workspace, changes []wsChange, scope *writeScopeMatcher) error {
	for _, ch := range changes {
		if !scope.Match(ch.path) {
			return fmt.Errorf("%s: %w (%s)", ch.path, ErrPluginWriteScope, strings.Join(scope.patterns, ", "))
		}
		if isGitPath(ch.path) {
			return fmt.Errorf("%s: %w (.git)", ch.path, ErrBlockedPath)
		}
		if pat, kept := ws.KeptFromModel(filepath.Join(ws.Dir(), filepath.FromSlash(ch.path))); kept {
			return fmt.Errorf("%s: %w (%s)", ch.path, ErrBlockedPath, pat)
		}
	}
	return nil
}

// applyLocked verifies TOCTOU unchanged, blocked/scope constraints, and applies
// changes all-or-none through ws. Caller must hold ws.lockPaths for changes.
func (c *wsCopy) applyLocked(ctx context.Context, ws *Workspace, changes []wsChange, scope *writeScopeMatcher, checkpointLabel string) ([]string, error) {
	for _, ch := range changes {
		if err := c.unchanged(ws, ch.path); err != nil {
			return nil, err
		}
	}
	if err := validateChanges(ws, changes, scope); err != nil {
		return nil, err
	}
	if checkpointLabel != "" && sessionOf(ctx) == "" && ws.checkpoints != nil {
		ws.checkpoints.Begin(checkpointLabel)
	}
	// All or none (N26 engine-tools-2#13: a failure partway left the
	// earlier files written): what each file was is kept, under the lock,
	// and put back if one fails.
	type was struct {
		path   string
		data   []byte
		absent bool
	}
	var done []was
	undo := func() {
		for i := len(done) - 1; i >= 0; i-- {
			d := done[i]
			if d.absent {
				_ = ws.RemoveFile(ctx, d.path)
			} else {
				_ = ws.WriteFileAtomic(ctx, d.path, d.data)
			}
		}
	}
	var written []string
	for _, ch := range changes {
		prev, rerr := ws.ReadFile(filepath.FromSlash(ch.path))
		if rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			undo()
			return nil, fmt.Errorf("%s: %w", ch.path, rerr)
		}
		var err error
		if ch.deleted {
			err = ws.RemoveFile(ctx, ch.path)
			if errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
		} else {
			err = ws.WriteFileAtomic(ctx, ch.path, bytes.Clone(ch.after))
		}
		if err != nil {
			undo()
			return nil, fmt.Errorf("%s: %w (nothing was kept)", ch.path, err)
		}
		done = append(done, was{path: ch.path, data: prev, absent: errors.Is(rerr, fs.ErrNotExist)})
		written = append(written, ch.path)
	}
	return written, nil
}

// keepChanges asks to keep what a script changed and, approved, writes it
// through the workspace (checkpointed with the call's turn). It returns
// the files written.
func (c *wsCopy) keepChanges(ctx context.Context, ws *Workspace, hooks *Hooks, skill string, changes []wsChange) ([]string, error) {
	var files, deleted, paths []string
	for _, ch := range changes {
		files = append(files, ch.path)
		paths = append(paths, filepath.FromSlash(ch.path))
		if ch.deleted {
			deleted = append(deleted, ch.path)
		}
	}
	// As the file tools do: the paths are held while the user decides, and
	// nothing is written if one changed since the copy was made (by the
	// user or a command while the script ran or the question waited).
	unlock, err := ws.lockPaths(ctx, paths...)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := hooks.Approve(ctx, api.ApprovalRequest{
		Tool: "run_skill_script", Kind: api.ActionWrite, MustAsk: true, // as tier 3: every time
		Detail:  fmt.Sprintf("Keep the changes skill %s's script made: %s", skill, strings.Join(files, ", ")),
		Diff:    c.diff(ws, changes),
		Targets: files,
		Deletes: deleted,
	}); err != nil {
		return nil, err
	}
	return c.applyLocked(ctx, ws, changes, nil, "")
}

// remove deletes the copy.
func (c *wsCopy) remove() { os.RemoveAll(c.dir) }
