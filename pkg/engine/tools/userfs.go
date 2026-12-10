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
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/ostrash"
)

// The user's own file operations (the desktop app's files, spec_029_files):
// confined to the owning primary or configured external root through per-root
// os.Root handles, enforcing per-root read-only modes and top-level .git
// exclusion without turn checkpoints; paths are workspace-relative or
// canonical external paths.

// ErrGitDir means the path is in the repository's .git directory, which is
// never read or written.
var ErrGitDir = errors.New("the .git directory can't be opened here")

// UserPath cleans a workspace-relative path from the user ("" is the
// workspace itself).
func UserPath(p string) (string, error) {
	if p == "" {
		return ".", nil
	}
	if filepath.IsAbs(p) || IsAbsExternalPath(p) {
		return "", fmt.Errorf("%w: %q is not relative to the workspace", ErrOutsideWorkspace, p)
	}
	c := filepath.Clean(filepath.FromSlash(p))
	if escapesRoot(c) {
		return "", fmt.Errorf("%w: %q", ErrOutsideWorkspace, p)
	}
	// Any spelling of it on a disk that ignores case (.GIT/hooks), where
	// it's the same folder (security review files#8).
	first, _, _ := strings.Cut(c, string(filepath.Separator))
	if first == ".git" || caseInsensitiveFS && IsGitPathComponent(first) {
		return "", ErrGitDir
	}
	return c, nil
}

// AgentRule is the agent's rule for p (workspace-relative or external
// path): "blocked" (a hidden file's too: the agent never reads it),
// "read_only", or "" when the agent may read and write it.
func (w *Workspace) AgentRule(p string) string {
	p = config.ExpandHome(p)
	var abs string
	if filepath.IsAbs(p) {
		abs = filepath.Clean(p)
	} else {
		clean := filepath.Clean(p)
		if escapesRoot(clean) {
			return "blocked"
		}
		abs = filepath.Join(w.Dir(), clean)
	}
	loc, ok := w.locate(abs)
	if !ok {
		if resolved, err := resolveExistingPrefix(abs); err == nil {
			loc, ok = w.locate(resolved)
		}
	}
	if !ok {
		return "blocked"
	}
	// Check read policy (blocked, hidden, and symlink targets) independently of
	// write permission so blocked files inside read-only roots never return
	// "read_only".
	if err := w.check(loc, false); errors.Is(err, ErrBlockedPath) {
		return "blocked"
	}
	err := w.check(loc, true)
	switch {
	case errors.Is(err, ErrBlockedPath):
		return "blocked"
	case errors.Is(err, ErrReadOnlyPath):
		return "read_only"
	}
	return ""
}

// UserReadDir lists the directory p across primary or configured external roots.
func (w *Workspace) UserReadDir(p string) ([]fs.DirEntry, error) {
	loc, err := w.userLocation(p, false)
	if err != nil {
		return nil, err
	}
	return fs.ReadDir(loc.root.root.FS(), filepath.ToSlash(loc.rel))
}

// UserStat stats p (following a symlink, which must stay inside its owning root).
func (w *Workspace) UserStat(p string) (fs.FileInfo, error) {
	loc, err := w.userLocation(p, false)
	if err != nil {
		return nil, err
	}
	return loc.root.root.Stat(loc.rel)
}

// UserReadFile reads the regular file p if it's at most limit bytes;
// larger, it returns the file's information and ErrTooLarge.
func (w *Workspace) UserReadFile(p string, limit int64) ([]byte, fs.FileInfo, error) {
	loc, err := w.userLocation(p, false)
	if err != nil {
		return nil, nil, err
	}
	f, err := loc.root.root.Open(loc.rel)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if info.IsDir() {
		return nil, info, fmt.Errorf("%s is a folder", filepath.ToSlash(w.display(loc.abs())))
	}
	if info.Size() > limit {
		return nil, info, ErrTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, info, err
	}
	if int64(len(data)) > limit {
		return nil, info, ErrTooLarge
	}
	return data, info, nil
}

// ErrTooLarge means the file is over the size the caller reads.
var ErrTooLarge = errors.New("file too large")

// UserWriteFile replaces p with data atomically (its mode kept), or
// creates it, under the same per-path lock as the agent's edits. check, if
// set, runs under the lock with the file's current content (nil, false
// when it doesn't exist) and can refuse the write.
func (w *Workspace) UserWriteFile(ctx context.Context, p string, data []byte, check func(current []byte, exists bool) error) error {
	loc, err := w.userLocation(p, true)
	if err != nil {
		return err
	}
	if loc.rel == "." {
		return errors.New("path must name a file")
	}
	unlock, err := w.lockPaths(ctx, w.display(loc.abs()))
	if err != nil {
		return err
	}
	defer unlock()
	if check != nil {
		current, err := loc.root.root.ReadFile(loc.rel)
		exists := err == nil
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := check(current, exists); err != nil {
			return err
		}
	}
	return w.writeAtomic(loc, data, nil)
}

// UserMkdir creates the folder p (and missing parents); it must not exist.
func (w *Workspace) UserMkdir(p string) error {
	loc, err := w.userLocation(p, true)
	if err != nil {
		return err
	}
	if loc.rel == "." {
		return fs.ErrExist
	}
	if _, err := loc.root.root.Lstat(loc.rel); err == nil {
		return fmt.Errorf("%s: %w", filepath.ToSlash(w.display(loc.abs())), fs.ErrExist)
	}
	return loc.root.root.MkdirAll(loc.rel, 0o755)
}

// UserRename moves from to to within the same root; to must not exist.
func (w *Workspace) UserRename(ctx context.Context, from, to string) error {
	fromLoc, err := w.userLocation(from, true)
	if err != nil {
		return err
	}
	toLoc, err := w.userLocation(to, true)
	if err != nil {
		return err
	}
	if fromLoc.rel == "." || toLoc.rel == "." {
		return errors.New("can't rename the workspace")
	}
	if w.containsReadOnlyRoot(fromLoc) {
		return fmt.Errorf("%w: %s", ErrReadOnlyPath, w.display(fromLoc.abs()))
	}
	if fromLoc.root != toLoc.root {
		return fmt.Errorf("%w: %s -> %s", ErrCrossRootMove, from, to)
	}
	unlock, err := w.lockPaths(ctx, w.display(fromLoc.abs()), w.display(toLoc.abs()))
	if err != nil {
		return err
	}
	defer unlock()
	r := fromLoc.root.root
	if _, err := r.Lstat(fromLoc.rel); err != nil {
		return err
	}
	if _, err := r.Lstat(toLoc.rel); err == nil {
		return fmt.Errorf("%s: %w", filepath.ToSlash(w.display(toLoc.abs())), fs.ErrExist)
	}
	if err := mkdirParent(r, toLoc.rel); err != nil {
		return err
	}
	return r.Rename(fromLoc.rel, toLoc.rel)
}

// UserCopy copies from (a file, or a folder with everything in it) to to,
// which must not exist; a symbolic link is copied as a link. Folders are
// made as the copy goes, and a copy that fails partway is taken back.
func (w *Workspace) UserCopy(ctx context.Context, from, to string) error {
	fromLoc, err := w.userLocation(from, false)
	if err != nil {
		return err
	}
	toLoc, err := w.userLocation(to, true)
	if err != nil {
		return err
	}
	if fromLoc.rel == "." || toLoc.rel == "." {
		return errors.New("can't copy the workspace")
	}
	toDisp := filepath.ToSlash(w.display(toLoc.abs()))
	if fromLoc.root == toLoc.root && (toLoc.rel == fromLoc.rel || strings.HasPrefix(toLoc.rel, fromLoc.rel+string(filepath.Separator))) {
		return fmt.Errorf("%s: can't copy a folder into itself", toDisp)
	}
	unlock, err := w.lockPaths(ctx, w.display(fromLoc.abs()), w.display(toLoc.abs()))
	if err != nil {
		return err
	}
	defer unlock()
	srcRoot := fromLoc.root.root
	dstRoot := toLoc.root.root
	if _, err := srcRoot.Lstat(fromLoc.rel); err != nil {
		return err
	}
	if _, err := dstRoot.Lstat(toLoc.rel); err == nil {
		return fmt.Errorf("%s: %w", toDisp, fs.ErrExist)
	}
	if err := mkdirParent(dstRoot, toLoc.rel); err != nil {
		return err
	}
	// Into itself by another spelling (a case variant, a linked parent)
	// would copy for ever (security review files#9): the real places are
	// compared.
	if src, err := filepath.EvalSymlinks(fromLoc.abs()); err == nil {
		if parent, err := filepath.EvalSymlinks(filepath.Join(toLoc.root.dir, filepath.Dir(toLoc.rel))); err == nil && within(src, parent) {
			return fmt.Errorf("%s: can't copy a folder into itself", toDisp)
		}
	}
	err = fs.WalkDir(srcRoot.FS(), filepath.ToSlash(fromLoc.rel), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		dst := filepath.Join(toLoc.rel, strings.TrimPrefix(filepath.FromSlash(p), fromLoc.rel))
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return dstRoot.Mkdir(dst, info.Mode().Perm()|0o700)
		case d.Type()&fs.ModeSymlink != 0:
			target, err := srcRoot.Readlink(filepath.FromSlash(p))
			if err != nil {
				return err
			}
			return dstRoot.Symlink(target, dst)
		case !d.Type().IsRegular():
			return nil // devices, sockets and pipes aren't copied
		}
		in, err := srcRoot.Open(filepath.FromSlash(p))
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := dstRoot.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
	if err != nil {
		_ = dstRoot.RemoveAll(toLoc.rel)
	}
	return err
}

// UserCreateUpload starts a file the user uploads to p: an empty hidden
// file beside it (its folders made), which UserAppend fills and
// UserFinishUpload puts in place. It returns the hidden file's path.
func (w *Workspace) UserCreateUpload(p string) (string, error) {
	loc, err := w.userLocation(p, true)
	if err != nil {
		return "", err
	}
	if loc.rel == "." {
		return "", errors.New("path must name a file")
	}
	r := loc.root.root
	if err := mkdirParent(r, loc.rel); err != nil {
		return "", err
	}
	tmp, err := tempName(loc.rel)
	if err != nil {
		return "", err
	}
	f, err := r.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if loc.root == w.roots[0] {
		return tmp, nil
	}
	return w.display(filepath.Join(loc.root.dir, tmp)), nil
}

// UserAppend adds data to the end of the upload tmp.
func (w *Workspace) UserAppend(tmp string, data []byte) error {
	loc, err := w.userLocation(tmp, true)
	if err != nil {
		return err
	}
	f, err := loc.root.root.OpenFile(loc.rel, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// UserFinishUpload puts the upload tmp at p, under p's lock. p must
// not exist unless replace, and a folder is never replaced.
func (w *Workspace) UserFinishUpload(ctx context.Context, tmp, p string, replace bool) error {
	dstLoc, err := w.userLocation(p, true)
	if err != nil {
		return err
	}
	if dstLoc.rel == "." {
		return errors.New("path must name a file")
	}
	tmpLoc, err := w.userLocation(tmp, true)
	if err != nil {
		return err
	}
	if tmpLoc.root != dstLoc.root {
		return fmt.Errorf("%w: upload temp and destination are in different roots", ErrCrossRootMove)
	}
	dstDisp := filepath.ToSlash(w.display(dstLoc.abs()))
	unlock, err := w.lockPaths(ctx, w.display(dstLoc.abs()))
	if err != nil {
		return err
	}
	defer unlock()
	r := dstLoc.root.root
	keep := os.FileMode(0)
	if info, err := r.Lstat(dstLoc.rel); err == nil {
		if !replace {
			return fmt.Errorf("%s: %w", dstDisp, fs.ErrExist)
		}
		if info.IsDir() {
			return fmt.Errorf("%s is a folder", dstDisp)
		}
		keep = info.Mode().Perm()
	}
	f, err := r.OpenFile(tmpLoc.rel, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	// A file replaced keeps its mode: an upload over a 0600 one doesn't
	// make it readable by others (security review files#10).
	if keep != 0 {
		if err := f.Chmod(keep); err != nil {
			f.Close()
			return err
		}
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return r.Rename(tmpLoc.rel, dstLoc.rel)
}

// UserDiscardUpload removes the unfinished upload tmp.
func (w *Workspace) UserDiscardUpload(tmp string) {
	if loc, err := w.userLocation(tmp, true); err == nil && loc.rel != "." {
		_ = loc.root.root.Remove(loc.rel)
	}
}

// UserTrash moves p (a file or a folder) to the system's trash
// (FIL-37a) and returns where it is there, for UserRestoreTrashed;
// ostrash.ErrUnavailable when there's none. The folders above it must be
// the owning root's own, not links out of it.
func (w *Workspace) UserTrash(ctx context.Context, p string) (string, error) {
	loc, err := w.userLocation(p, true)
	if err != nil {
		return "", err
	}
	if loc.rel == "." {
		return "", errors.New("can't delete the workspace")
	}
	if w.containsReadOnlyRoot(loc) {
		return "", fmt.Errorf("%w: %s", ErrReadOnlyPath, w.display(loc.abs()))
	}
	unlock, err := w.lockPaths(ctx, w.display(loc.abs()))
	if err != nil {
		return "", err
	}
	defer unlock()
	abs, err := w.userAbsLoc(loc)
	if err != nil {
		return "", err
	}
	return trashChecked(ctx, loc.root.root, loc.rel, abs)
}

// UserRestoreTrashed puts what UserTrash moved to where back at p,
// which must not exist.
func (w *Workspace) UserRestoreTrashed(ctx context.Context, where, p string) error {
	loc, err := w.userLocation(p, true)
	if err != nil {
		return err
	}
	if loc.rel == "." {
		return errors.New("can't restore over the workspace")
	}
	unlock, err := w.lockPaths(ctx, w.display(loc.abs()))
	if err != nil {
		return err
	}
	defer unlock()
	r := loc.root.root
	if _, err := r.Lstat(loc.rel); err == nil {
		return fmt.Errorf("%s: %w", filepath.ToSlash(w.display(loc.abs())), fs.ErrExist)
	}
	if err := mkdirParent(r, loc.rel); err != nil {
		return err
	}
	abs, err := w.userAbsLoc(loc)
	if err != nil {
		return err
	}
	return ostrash.Restore(where, abs)
}

// UserRemove deletes p, a folder with everything in it.
func (w *Workspace) UserRemove(ctx context.Context, p string) error {
	loc, err := w.userLocation(p, true)
	if err != nil {
		return err
	}
	if loc.rel == "." {
		return errors.New("can't delete the workspace")
	}
	if w.containsReadOnlyRoot(loc) {
		return fmt.Errorf("%w: %s", ErrReadOnlyPath, w.display(loc.abs()))
	}
	unlock, err := w.lockPaths(ctx, w.display(loc.abs()))
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := loc.root.root.Lstat(loc.rel); err != nil {
		return err
	}
	return loc.root.root.RemoveAll(loc.rel)
}

// within reports whether p is dir or inside it, without case on a disk
// that ignores it.
func within(dir, p string) bool {
	if caseInsensitiveFS {
		dir, p = strings.ToLower(dir), strings.ToLower(p)
	}
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}
