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
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/ostrash"
)

// DefaultMaxFileSize bounds how much of a single file the tools will load into memory.
const DefaultMaxFileSize int64 = config.DefaultMaxFileSizeBytes

var (
	// ErrOutsideWorkspace is returned when a path is not under any sandbox root
	// (.agents/specs/003 SEC-03).
	ErrOutsideWorkspace = errors.New("path is outside the workspace")
	// ErrReadOnlyPath is returned when writing under a read-only root.
	ErrReadOnlyPath = errors.New("path is read-only")
	// ErrBlockedPath is returned when a path matches a blocked-path pattern.
	ErrBlockedPath = errors.New("path is blocked by sandbox policy")
	// ErrHiddenPath is a read of a file kept from the model (hidden_paths):
	// a key, a certificate, a .env. It is an ErrBlockedPath too.
	ErrHiddenPath = fmt.Errorf("%w: its contents are kept from the model (hidden_paths); commands can still use it", ErrBlockedPath)
)

// WorkspaceOptions configures the file sandbox.
type WorkspaceOptions struct {
	Dir            string   // the workspace (read-write); defaults to "."
	AllowedPaths   []string // additional read-write roots
	ReadOnlyPaths  []string // additional read-only roots
	FilesOnlyPaths []string // external roots opted out of automatic context import
	BlockedPaths   []string // glob patterns never readable or writable
	HiddenPaths    []string // glob patterns the file tools never read (they may write them)
	MaxFileSize    int64
	// ReadOnly, when set, makes the workspace itself read-only and says
	// why (a Viewer's clone of an organization workspace, spec_053 EN-60).
	ReadOnly string
	// SystemTrash sends deleted files to the system's trash (tools.trash,
	// spec_029_files FIL-37a): the agent's delete_file, and the file
	// tree's Delete through UserTrash.
	SystemTrash bool
}

// Workspace is the file sandbox. Every file tool goes through it: paths must
// fall under one of its roots, writes need a writable root, and blocked
// patterns are refused even inside a root. Each root is an os.Root, which
// rejects ".." traversal and symlinks leaving the root at the OS level.
type Workspace struct {
	rootMu      sync.RWMutex
	roots       []*fsRoot // roots[0] is the workspace
	readOnly    string    // why the workspace is read-only ("" when it isn't)
	blocked     *PathMatcher
	hidden      *PathMatcher
	maxFileSize int64
	checkpoints *Checkpoints // nil when disabled
	locks       pathLocks
	reads       *ReadLog
	systemTrash bool // WorkspaceOptions.SystemTrash
}

type fsRoot struct {
	dir       string // absolute, symlink-resolved
	root      *os.Root
	writable  bool
	filesOnly bool
}

// location is a resolved path: a root plus a clean path relative to it.
type location struct {
	root *fsRoot
	rel  string
}

func (l location) abs() string { return filepath.Join(l.root.dir, l.rel) }

// OpenWorkspace opens the workspace and any additional roots. Additional
// roots that don't exist are an error, so a typo can't silently widen or
// narrow the sandbox.
func OpenWorkspace(opts WorkspaceOptions) (*Workspace, error) {
	if opts.Dir == "" {
		opts.Dir = "."
	}
	w := &Workspace{maxFileSize: opts.MaxFileSize, readOnly: opts.ReadOnly, reads: &ReadLog{}, systemTrash: opts.SystemTrash}
	if w.maxFileSize <= 0 {
		w.maxFileSize = DefaultMaxFileSize
	}

	add := func(dir string, writable bool) error {
		real, err := canonicalDir(dir)
		if err != nil {
			return fmt.Errorf("sandbox root %q: %w", dir, err)
		}
		root, err := os.OpenRoot(real)
		if err != nil {
			return fmt.Errorf("open sandbox root %q: %w", real, err)
		}
		w.roots = append(w.roots, &fsRoot{dir: real, root: root, writable: writable})
		return nil
	}
	if err := add(opts.Dir, opts.ReadOnly == ""); err != nil {
		return nil, err
	}
	// Additional roots are relative to the workspace.
	base := w.roots[0].dir
	filesOnlyKeys := filesOnlyKeyMap(base, opts.FilesOnlyPaths)
	roSeen := map[string]bool{}
	roCanon := make([]string, 0, len(opts.ReadOnlyPaths))
	for _, d := range opts.ReadOnlyPaths {
		real, err := canonicalDir(resolveIn(base, d))
		if err != nil {
			w.Close()
			return nil, fmt.Errorf("sandbox root %q: %w", d, err)
		}
		key := canonicalRootKey(real)
		if roSeen[key] {
			continue
		}
		roSeen[key] = true
		roCanon = append(roCanon, real)
	}
	for _, d := range opts.AllowedPaths {
		real, err := canonicalDir(resolveIn(base, d))
		if err != nil {
			w.Close()
			return nil, fmt.Errorf("sandbox root %q: %w", d, err)
		}
		key := canonicalRootKey(real)
		// Explicit read-only entries win over read-write on overlap.
		if roSeen[key] {
			continue
		}
		if err := add(real, true); err != nil {
			w.Close()
			return nil, err
		}
		w.roots[len(w.roots)-1].filesOnly = filesOnlyKeys[key]
	}
	for _, real := range roCanon {
		if err := add(real, false); err != nil {
			w.Close()
			return nil, err
		}
		w.roots[len(w.roots)-1].filesOnly = filesOnlyKeys[canonicalRootKey(real)]
	}

	blocked, err := NewPathMatcher(opts.BlockedPaths, w.RootDirs())
	if err != nil {
		w.Close()
		return nil, err
	}
	w.blocked = blocked
	if w.hidden, err = NewPathMatcher(opts.HiddenPaths, w.RootDirs()); err != nil {
		w.Close()
		return nil, err
	}
	return w, nil
}

// ReadOnly is why the workspace itself is read-only ("" when it isn't).
func (w *Workspace) ReadOnly() string { return w.readOnly }

// Dir returns the absolute workspace path.
func (w *Workspace) Dir() string { return w.roots[0].dir }

// MaxFileSize returns the per-file read limit in bytes.
func (w *Workspace) MaxFileSize() int64 { return w.maxFileSize }

// RootDirs returns every root directory, workspace first.
func (w *Workspace) RootDirs() []string {
	out := make([]string, 0, len(w.roots))
	for _, r := range w.roots {
		out = append(out, r.dir)
	}
	return out
}

// WritableDirs returns the roots that may be written to.
func (w *Workspace) WritableDirs() []string {
	var out []string
	for _, r := range w.roots {
		if r.writable {
			out = append(out, r.dir)
		}
	}
	return out
}

// ExternalRoot describes an additional root mounted beside the primary workspace.
type ExternalRoot struct {
	Dir       string
	Writable  bool
	FilesOnly bool
}

// ExternalRoots returns the configured external roots (excluding the primary
// workspace at roots[0]) in mount order along with their writable and context modes.
func (w *Workspace) ExternalRoots() []ExternalRoot {
	if w == nil || len(w.roots) <= 1 {
		return nil
	}
	w.rootMu.RLock()
	defer w.rootMu.RUnlock()
	out := make([]ExternalRoot, 0, len(w.roots)-1)
	for _, r := range w.roots[1:] {
		out = append(out, ExternalRoot{Dir: r.dir, Writable: r.writable, FilesOnly: r.filesOnly})
	}
	return out
}

// ExternalRootDirs returns the directory paths of configured external roots in mount order.
func (w *Workspace) ExternalRootDirs() []string {
	if w == nil || len(w.roots) <= 1 {
		return nil
	}
	out := make([]string, 0, len(w.roots)-1)
	for _, r := range w.roots[1:] {
		out = append(out, r.dir)
	}
	return out
}

// ReadOnlyDirs returns the read-only roots.
func (w *Workspace) ReadOnlyDirs() []string {
	var out []string
	for _, r := range w.roots {
		if !r.writable {
			out = append(out, r.dir)
		}
	}
	return out
}

// Reads returns the record of which read_file results each agent was
// shown (FS-83).
func (w *Workspace) Reads() *ReadLog {
	if w == nil {
		return nil
	}
	return w.reads
}

// Blocked returns the blocked-path matcher: what neither the file tools
// nor the OS sandbox's commands read or write.
func (w *Workspace) Blocked() *PathMatcher { return w.blocked }

// KeptFromModel reports the pattern that keeps abs's contents from the
// model, blocked or hidden, if any.
func (w *Workspace) KeptFromModel(abs string) (string, bool) {
	if pat, ok := w.blocked.Match(abs); ok {
		return pat, true
	}
	return w.hidden.Match(abs)
}

// Close releases all root handles.
func (w *Workspace) Close() error {
	var errs []error
	for _, r := range w.roots {
		errs = append(errs, r.root.Close())
	}
	return errors.Join(errs...)
}

// resolve maps a caller-supplied path to the most specific root containing
// it and enforces write access and blocked patterns. Relative paths are
// relative to the workspace.
func (w *Workspace) resolve(p string, write bool) (location, error) {
	p = config.ExpandHome(p)
	if p == "" {
		p = "."
	}
	abs := p
	if !filepath.IsAbs(p) {
		clean := filepath.Clean(p)
		if escapesRoot(clean) {
			return location{}, fmt.Errorf("%w: %q", ErrOutsideWorkspace, p)
		}
		abs = filepath.Join(w.roots[0].dir, clean)
	}
	abs = filepath.Clean(abs)

	loc, ok := w.locate(abs)
	if !ok {
		// The caller may have used a non-canonical spelling of a root
		// (e.g. /var vs /private/var on macOS).
		if resolved, err := resolveExistingPrefix(abs); err == nil {
			loc, ok = w.locate(resolved)
		}
	}
	if !ok {
		return location{}, fmt.Errorf("%w: %q is not under %s", ErrOutsideWorkspace, p, strings.Join(w.RootDirs(), ", "))
	}
	if err := w.check(loc, write); err != nil {
		return location{}, err
	}
	return loc, nil
}

// locate finds the deepest root containing abs, so a read-only root nested
// inside the workspace takes precedence. Where the file system ignores
// case, so does the match: VENDOR/x.go is inside the read-only vendor.
func (w *Workspace) locate(abs string) (location, bool) {
	var best *fsRoot
	var bestRel string
	for _, r := range w.roots {
		rel, ok := relIn(r.dir, abs)
		if !ok {
			continue
		}
		if best == nil || len(r.dir) > len(best.dir) {
			best, bestRel = r, rel
		}
	}
	return location{root: best, rel: bestRel}, best != nil
}

// relIn is abs relative to dir, and whether abs is dir or inside it,
// ignoring case where the file system does (caseInsensitiveFS).
func relIn(dir, abs string) (string, bool) {
	if !caseInsensitiveFS {
		rel, err := filepath.Rel(dir, abs)
		return rel, err == nil && !escapesRoot(rel)
	}
	switch {
	case strings.EqualFold(dir, abs):
		return ".", true
	case len(abs) > len(dir) && strings.EqualFold(abs[:len(dir)], dir) &&
		(abs[len(dir)] == filepath.Separator || strings.HasSuffix(dir, string(filepath.Separator))):
		return strings.TrimPrefix(abs[len(dir):], string(filepath.Separator)), true
	}
	return "", false
}

func (w *Workspace) check(loc location, write bool) error {
	if write && !loc.root.writable {
		if loc.root == w.roots[0] && w.readOnly != "" {
			return fmt.Errorf("%w: %s: %s", ErrReadOnlyPath, w.display(loc.abs()), w.readOnly)
		}
		return fmt.Errorf("%w: %s", ErrReadOnlyPath, w.display(loc.abs()))
	}
	if pat, blocked := w.blocked.Match(loc.abs()); blocked {
		return fmt.Errorf("%w (%s): %s", ErrBlockedPath, pat, w.display(loc.abs()))
	}
	if write && loc.root.writable && isGitControlPath(loc.abs(), w.WritableDirs()) {
		return fmt.Errorf("%w: %s", ErrGitControl, w.display(loc.abs()))
	}
	// A hidden file may be written (made), never read.
	if pat, hidden := w.hidden.Match(loc.abs()); hidden && !write {
		return fmt.Errorf("%w (%s): %s", ErrHiddenPath, pat, w.display(loc.abs()))
	}
	// A symlink can point at a blocked or read-only location that the
	// lexical path doesn't reveal; check where it really leads. A file not
	// made yet is checked where its folder really is: a new file through a
	// linked folder lands in the folder the link leads to.
	if real, err := resolveExistingPrefix(loc.abs()); err == nil && real != loc.abs() {
		if pat, blocked := w.blocked.Match(real); blocked {
			return fmt.Errorf("%w (%s via symlink): %s", ErrBlockedPath, pat, w.display(loc.abs()))
		}
		if pat, hidden := w.hidden.Match(real); hidden && !write {
			return fmt.Errorf("%w (%s via symlink): %s", ErrHiddenPath, pat, w.display(loc.abs()))
		}
		if write {
			if target, ok := w.locate(real); ok && !target.root.writable {
				return fmt.Errorf("%w (via symlink): %s", ErrReadOnlyPath, w.display(loc.abs()))
			}
			if target, ok := w.locate(real); ok && target.root.writable && isGitControlPath(real, w.WritableDirs()) {
				return fmt.Errorf("%w (via symlink): %s", ErrGitControl, w.display(loc.abs()))
			}
		}
	}
	return nil
}

// display renders abs relative to the workspace when inside it, else absolute.
func (w *Workspace) display(abs string) string {
	if rel, err := filepath.Rel(w.roots[0].dir, abs); err == nil && !escapesRoot(rel) {
		return rel
	}
	return abs
}

// Rel resolves p for reading and returns its display form: relative to the
// workspace when inside it, otherwise absolute.
func (w *Workspace) Rel(p string) (string, error) {
	loc, err := w.resolve(p, false)
	if err != nil {
		return "", err
	}
	return w.display(loc.abs()), nil
}

// WritablePath resolves p for writing and returns its display form. Tools call
// it before asking for approval so users aren't asked to approve a write the
// sandbox would refuse anyway.
func (w *Workspace) WritablePath(p string) (string, error) {
	loc, err := w.resolve(p, true)
	if err != nil {
		return "", err
	}
	return w.display(loc.abs()), nil
}

// Abs resolves p for reading and returns its absolute path after verifying,
// through os.Root, that it exists and does not escape via symlinks.
func (w *Workspace) Abs(p string) (string, error) {
	loc, err := w.resolve(p, false)
	if err != nil {
		return "", err
	}
	if _, err := loc.root.root.Stat(loc.rel); err != nil {
		return "", err
	}
	return loc.abs(), nil
}

// Stat stats p.
func (w *Workspace) Stat(p string) (fs.FileInfo, error) {
	loc, err := w.resolve(p, false)
	if err != nil {
		return nil, err
	}
	return loc.root.root.Stat(loc.rel)
}

// Open opens p for reading.
func (w *Workspace) Open(p string) (*os.File, error) {
	loc, err := w.resolve(p, false)
	if err != nil {
		return nil, err
	}
	return loc.root.root.Open(loc.rel)
}

// ReadFile reads a regular file, refusing files over the size limit.
func (w *Workspace) ReadFile(p string) ([]byte, error) {
	return w.ReadFileLimit(p, w.maxFileSize)
}

// ReadFileLimit reads a regular file of at most limit bytes.
func (w *Workspace) ReadFileLimit(p string, limit int64) ([]byte, error) {
	f, err := w.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%s is a directory", p)
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%s is %d bytes, exceeding the %d byte limit", p, info.Size(), limit)
	}
	// Guard against files that grow between Stat and Read.
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s exceeds the %d byte limit", p, limit)
	}
	return data, nil
}

// CreateExclusive creates a new file, failing with fs.ErrExist if it exists.
func (w *Workspace) CreateExclusive(ctx context.Context, p string, data []byte) error {
	return w.createExclusive(ctx, p, data, 0o644)
}

// createExclusive is CreateExclusive with the file's mode (a moved file
// keeps its own, its executable bit included).
func (w *Workspace) createExclusive(ctx context.Context, p string, data []byte, mode fs.FileMode) error {
	loc, err := w.resolve(p, true)
	if err != nil {
		return err
	}
	if loc.rel == "." {
		return errors.New("path must name a file")
	}
	r := loc.root.root
	if err := mkdirParent(r, loc.rel); err != nil {
		return err
	}
	added := w.snapshot(ctx, loc)
	fail := func(err error) error {
		if added {
			w.checkpoints.discard(sessionOf(ctx), loc.abs())
		}
		return err
	}
	f, err := r.OpenFile(loc.rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fail(err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		_ = r.Remove(loc.rel)
		return fail(err)
	}
	if err := f.Close(); err != nil {
		_ = r.Remove(loc.rel)
		return fail(err)
	}
	if mode != 0o644 { // past the umask
		if err := r.Chmod(loc.rel, mode); err != nil {
			_ = r.Remove(loc.rel)
			return fail(err)
		}
	}
	w.checkpoints.after(sessionOf(ctx), loc.abs(), data, true)
	return nil
}

// WriteFileAtomic replaces p with data via a temp file and rename, so a crash
// or error never leaves a half-written file. An existing file's mode is kept.
// If p is itself a symlink, the target is rewritten in place (through
// os.Root, so it must stay inside the root) rather than replacing the link.
func (w *Workspace) WriteFileAtomic(ctx context.Context, p string, data []byte) error {
	loc, err := w.resolve(p, true)
	if err != nil {
		return err
	}
	if loc.rel == "." {
		return errors.New("path must name a file")
	}
	added := w.snapshot(ctx, loc)
	if err := w.writeAtomic(loc, data, nil); err != nil {
		if errors.Is(err, errPartialWrite) {
			// The file changed: keep its snapshot so /undo can put it back.
			now, rerr := loc.root.root.ReadFile(loc.rel)
			w.checkpoints.after(sessionOf(ctx), loc.abs(), now, rerr == nil)
		} else if added {
			w.checkpoints.discard(sessionOf(ctx), loc.abs())
		}
		return err
	}
	w.checkpoints.after(sessionOf(ctx), loc.abs(), data, true)
	return nil
}

// writeAtomic implements WriteFileAtomic without checkpointing. mode, if set,
// overrides the file's permissions (used when restoring).
func (w *Workspace) writeAtomic(loc location, data []byte, modeOverride *fs.FileMode) error {
	r := loc.root.root
	if info, err := r.Lstat(loc.rel); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return writeInPlace(r, loc.rel, data)
	}

	mode := fs.FileMode(0o644)
	if info, err := r.Stat(loc.rel); err == nil {
		if info.IsDir() {
			return fmt.Errorf("%s is a directory", w.display(loc.abs()))
		}
		mode = info.Mode().Perm()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := mkdirParent(r, loc.rel); err != nil {
		return err
	}

	tmp, err := tempName(loc.rel)
	if err != nil {
		return err
	}
	f, err := r.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		_ = r.Remove(tmp)
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fail(err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fail(err)
	}
	if err := f.Close(); err != nil {
		return fail(err)
	}
	if modeOverride != nil {
		mode = *modeOverride
	}
	if err := r.Chmod(tmp, mode); err != nil {
		return fail(err)
	}
	if err := r.Rename(tmp, loc.rel); err != nil {
		return fail(err)
	}
	return nil
}

// errPartialWrite marks an in-place write that failed after truncating the
// file.
var errPartialWrite = errors.New("the file was left partly written")

// inPlaceWrite writes an in-place write's data; tests replace it.
var inPlaceWrite = (*os.File).Write

func writeInPlace(r *os.Root, rel string, data []byte) error {
	info, err := r.Stat(rel)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("%s is a directory", rel)
	}
	f, err := r.OpenFile(rel, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	if _, err := inPlaceWrite(f, data); err != nil {
		f.Close()
		return fmt.Errorf("%w: %w", errPartialWrite, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("%w: %w", errPartialWrite, err)
	}
	return nil
}

// remove deletes loc's file: to the system's trash when the workspace
// sends deletions there and the system has one (FIL-37a), else for good.
// The checkpoint keeps its text either way, for Undo.
func (w *Workspace) remove(ctx context.Context, loc location) error {
	if w.systemTrash {
		_, err := trashChecked(ctx, loc.root.root, loc.rel, loc.abs())
		if !errors.Is(err, ostrash.ErrUnavailable) {
			return err
		}
	}
	return loc.root.root.Remove(loc.rel)
}

// trashPath is the system's trash (replaced in tests, which never send
// anything there).
var trashPath = ostrash.Trash

// ErrTrashMoved refuses to trash a path that no longer leads to the file
// checked in the workspace: a folder on its way was swapped for a link
// (security review files#3).
var ErrTrashMoved = errors.New("not moved to the Trash: the path changed while it was being deleted (a folder on its way became a link)")

// trashChecked sends rel's file, in root, to the system's trash by its
// path abs, the only way the system's trash takes it, and makes sure it's
// the same file: the path checked through root (which no link leaves)
// and abs must lead to the same file before, and the item trashed must be
// it after; one that isn't is put back where abs led, and refused.
func trashChecked(ctx context.Context, root *os.Root, rel, abs string) (string, error) {
	want, err := root.Lstat(rel)
	if err != nil {
		return "", err
	}
	if got, err := os.Lstat(abs); err != nil || !os.SameFile(want, got) {
		return "", ErrTrashMoved
	}
	where, err := trashPath(ctx, abs)
	if err != nil || where == "" {
		return where, err
	}
	if got, err := os.Lstat(where); err == nil && !os.SameFile(want, got) {
		// Back where it came from, unless something is there now: then it
		// stays in the trash, where it can be found, never over a file.
		if _, err := os.Lstat(abs); errors.Is(err, fs.ErrNotExist) {
			_ = os.Rename(where, abs)
		}
		return "", ErrTrashMoved
	}
	return where, nil
}

// UsesSystemTrash reports whether deletions go to the system's trash
// (tools.trash, and the system has one).
func (w *Workspace) UsesSystemTrash() bool { return w.systemTrash && ostrash.Available() }

// RemoveFile deletes a single non-directory entry.
func (w *Workspace) RemoveFile(ctx context.Context, p string) error {
	loc, err := w.resolve(p, true)
	if err != nil {
		return err
	}
	if loc.rel == "." {
		return errors.New("refusing to delete a sandbox root")
	}
	info, err := loc.root.root.Lstat(loc.rel)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("%s is a directory; delete_file only removes files", p)
	}
	added := w.snapshot(ctx, loc)
	if err := w.remove(ctx, loc); err != nil {
		if added {
			w.checkpoints.discard(sessionOf(ctx), loc.abs())
		}
		return err
	}
	w.checkpoints.after(sessionOf(ctx), loc.abs(), nil, false)
	return nil
}

// snapshot records loc's current state in the checkpoint store, reporting
// whether it added a new entry (which the caller discards if the change fails).
// Directories are never snapshotted; the operation on them fails anyway.
func (w *Workspace) snapshot(ctx context.Context, loc location) bool {
	if w.checkpoints == nil {
		return false
	}
	st := fileState{}
	var data []byte
	r := loc.root.root
	info, err := r.Lstat(loc.rel)
	if err == nil && info.IsDir() {
		return false
	}
	if err == nil {
		st.Exists = true
		st.Mode = info.Mode().Perm()
		if info.Mode()&fs.ModeSymlink != 0 {
			if real, err := r.Stat(loc.rel); err == nil {
				st.Mode = real.Mode().Perm()
				info = real // the size limit applies to the target, not the link
			}
		}
		if info.Size() > w.maxFileSize {
			st.TooLarge = true
		} else if data, err = r.ReadFile(loc.rel); err != nil {
			st.TooLarge = true
		}
	}
	return w.checkpoints.before(sessionOf(ctx), loc.abs(), w.display(loc.abs()), st, data)
}

// restore puts abs back into state st, with content data, without
// checkpointing.
func (w *Workspace) restore(abs string, st fileState, data []byte) error {
	loc, err := w.resolve(abs, true)
	if err != nil {
		return err
	}
	if !st.Exists {
		err := loc.root.root.Remove(loc.rel)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := mkdirParent(loc.root.root, loc.rel); err != nil {
		return err
	}
	mode := st.Mode
	return w.writeAtomic(loc, data, &mode)
}

// WalkEntry is one entry visited by Walk.
type WalkEntry struct {
	Path   string // display path: workspace-relative, or absolute outside it
	Entry  fs.DirEntry
	IsRoot bool // the starting path itself
	fsys   fs.FS
	fsPath string
}

// Open opens the entry for reading.
func (e WalkEntry) Open() (fs.File, error) { return e.fsys.Open(e.fsPath) }

// Walk visits p and everything beneath it in lexical order, skipping blocked
// and hidden entries. fn may return fs.SkipDir or fs.SkipAll.
func (w *Workspace) Walk(p string, fn func(WalkEntry) error) error {
	loc, err := w.resolve(p, false)
	if err != nil {
		return err
	}
	fsys := loc.root.root.FS()
	start := filepath.ToSlash(loc.rel)
	return fs.WalkDir(fsys, start, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == start {
				return err
			}
			return nil
		}
		abs := filepath.Join(loc.root.dir, filepath.FromSlash(path))
		if path != start {
			if _, kept := w.KeptFromModel(abs); kept {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
		}
		return fn(WalkEntry{Path: w.display(abs), Entry: d, IsRoot: path == start, fsys: fsys, fsPath: path})
	})
}

// Describe summarises the sandbox for display.
func (w *Workspace) Describe() []string {
	lines := []string{"workspace (rw): " + w.Dir()}
	extra := append([]*fsRoot(nil), w.roots[1:]...)
	sort.Slice(extra, func(i, j int) bool { return extra[i].dir < extra[j].dir })
	for _, r := range extra {
		mode := "ro"
		if r.writable {
			mode = "rw"
		}
		lines = append(lines, fmt.Sprintf("allowed (%s): %s", mode, r.dir))
	}
	if pats := w.blocked.Patterns(); len(pats) > 0 {
		lines = append(lines, "blocked: "+strings.Join(pats, ", "))
	}
	if pats := w.hidden.Patterns(); len(pats) > 0 {
		lines = append(lines, "hidden (commands use them; file tools don't read them): "+strings.Join(pats, ", "))
	}
	return lines
}

// OwnDir makes the folder p (and its parents) for files Blitz itself puts
// in the workspace, such as a skill script's output, and returns its
// absolute path. It is checked like a file tool's write (refused in a
// read-only workspace or root, or on a blocked path) and made through
// os.Root, so a link in the way can't lead it out of the workspace.
func (w *Workspace) OwnDir(p string, perm os.FileMode) (string, error) {
	loc, err := w.resolve(p, true)
	if err != nil {
		return "", err
	}
	if err := loc.root.root.MkdirAll(loc.rel, perm); err != nil {
		return "", err
	}
	return loc.abs(), nil
}

// CheckOwnFile checks that Blitz may write the file p itself, outside the
// file tools (a git hook): as a file tool's write, and with its real
// location, links resolved, inside the workspace.
func (w *Workspace) CheckOwnFile(p string) error {
	loc, err := w.resolve(p, true)
	if err != nil {
		return err
	}
	real, err := resolveExistingPrefix(loc.abs())
	if err != nil {
		return err
	}
	if _, ok := relIn(loc.root.dir, real); !ok {
		return fmt.Errorf("%w: %s leads out of the workspace", ErrOutsideWorkspace, w.display(loc.abs()))
	}
	return nil
}

func mkdirParent(r *os.Root, rel string) error {
	dir := filepath.Dir(rel)
	if dir == "." {
		return nil
	}
	return r.MkdirAll(dir, 0o755)
}

func tempName(rel string) (string, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(rel), "."+filepath.Base(rel)+".tmp-"+hex.EncodeToString(b[:])), nil
}

func escapesRoot(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolveExistingPrefix evaluates symlinks in the longest existing ancestor of
// p and re-appends the non-existent remainder.
func resolveExistingPrefix(p string) (string, error) {
	var rest []string
	cur := p
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return filepath.Join(append([]string{resolved}, rest...)...), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		rest = append([]string{filepath.Base(cur)}, rest...)
		cur = parent
	}
}
