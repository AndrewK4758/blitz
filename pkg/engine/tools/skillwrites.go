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
	"sort"
	"strings"

	"github.com/retail-cortex/blitz/pkg/api"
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

// copyWorkspace copies ws's files into a new temporary directory: not .git,
// symbolic links, blocked paths or files over the size limit, which the
// script neither sees nor may change.
func copyWorkspace(ws *Workspace) (*wsCopy, error) {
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
		if d.IsDir() {
			if (d.Name() == ".git" || isGrepSkip(d.Name())) && p != root {
				return filepath.SkipDir
			}
			if _, blocked := ws.KeptFromModel(p); blocked && p != root {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(tmp, rel), 0o700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if _, blocked := ws.KeptFromModel(p); blocked {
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
		if err := os.WriteFile(filepath.Join(tmp, rel), data, info.Mode().Perm()|0o600); err != nil {
			return err
		}
		c.hashes[filepath.ToSlash(rel)] = sha256.Sum256(data)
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
	for _, ch := range changes {
		if err := c.unchanged(ws, ch.path); err != nil {
			return nil, err
		}
	}
	// A skill's script never gets, so never makes, a hidden file: a key
	// or .env it wrote stays in its copy. Refused before anything is
	// written, so the changes are kept all or none.
	for _, ch := range changes {
		if pat, kept := ws.KeptFromModel(filepath.Join(ws.Dir(), ch.path)); kept {
			return nil, fmt.Errorf("%s: %w (%s)", ch.path, ErrBlockedPath, pat)
		}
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

// remove deletes the copy.
func (c *wsCopy) remove() { os.RemoveAll(c.dir) }
