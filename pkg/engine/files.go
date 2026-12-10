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

package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/retail-cortex/blitz/pkg/docx"
	pkgignore "github.com/retail-cortex/blitz/pkg/engine/ignore"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
)

// The workspace's files for the user (the desktop app's explorer and
// editor, spec_029_files §3–4): paths are relative to the workspace, with
// "/" separators.

// FileKind is what a directory entry is.
type FileKind string

// The kinds of entry ListDir reports; a symlink to a folder in the
// workspace is reported as a folder.
const (
	KindFile    FileKind = "file"
	KindFolder  FileKind = "folder"
	KindSymlink FileKind = "symlink"
)

// FileEntry is one entry of a folder.
type FileEntry struct {
	Name     string
	Path     string
	Kind     FileKind
	Size     int64
	Modified time.Time
	// Git is the entry's git status ("modified", "added", "renamed",
	// "untracked", "conflicted"; "changed" for a folder with changes
	// under it), "" when clean or outside a repository.
	Git string
	// Staged says how much of a file's change is in git's index: "all"
	// (staged), "some" (staged, then changed again), or "" (none, or a
	// folder).
	Staged string
	// Hidden says why the entry is hidden by default: "blocked" (the
	// agent's blocked paths), "ignored" (git), "dot", "agent" (an agent
	// instruction file such as AGENTS.md, memory.files), or "".
	Hidden string
	// Ignored says git ignores it, whatever Hidden says (a dotfile git
	// ignores is hidden as "dot").
	Ignored bool
	// AgentRule is the agent's rule for the path: "blocked", "read_only"
	// or "".
	AgentRule string
	// ReadOnly reports whether user writes to this entry are disallowed.
	ReadOnly bool
}

// DirListing is a folder's entries.
type DirListing struct {
	Entries   []FileEntry
	Truncated bool
	// Repo means the workspace is in a git repository.
	Repo bool
	// ReadOnly reports whether the listed directory is read-only for the user.
	ReadOnly bool
	// ExternalRoots lists configured external sandbox roots (populated on root listing "").
	ExternalRoots []tools.ExternalRoot
}

// FileContent is a file as the editor opens it.
type FileContent struct {
	Path      string
	Text      string
	Version   string
	Size      int64
	Binary    bool
	TooLarge  bool
	AgentRule string
	ReadOnly  bool
}

// FileChangedError reports that a write's version doesn't match the file's
// (it was changed since it was read, or it exists when it was expected not
// to).
type FileChangedError struct {
	Path string
	// Current is the file's version now ("" when it doesn't exist).
	Current string
}

// Error says the file changed, or was deleted, since it was opened.
func (e *FileChangedError) Error() string {
	if e.Current == "" {
		return e.Path + " was deleted since it was opened"
	}
	return e.Path + " was changed since it was opened"
}

const (
	maxListed      = 5000
	maxEditorBytes = 2 << 20
)

// maxWalked is the most files a listing keeps (Go to file, @mentions,
// search's scan); a variable for tests.
var maxWalked = 50000

// isClutterDir reports whether name is a dependency, build or cache folder,
// or a bazel-* symlink/directory.
func isClutterDir(name string) bool {
	return pkgignore.IsCacheOrClutterDir(name)
}

// isClutterPath reports whether p, or any folder in its path, is a clutter directory.
func isClutterPath(p string) bool {
	return pkgignore.IsCacheOrClutterPath(p)
}

// FileVersion is the version of content: its SHA-256.
func FileVersion(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (w *Workspace) files() *tools.Workspace { return w.tools.Workspace() }

// ErrBadPath means the path is outside the workspace, or in .git.
var ErrBadPath = errors.New("not a path in the workspace")

// userPath checks a path from the user; it returns the OS form and the
// "/" form, strictly relative to the primary workspace.
func userPath(p string) (string, string, error) {
	rel, err := tools.UserPath(p)
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", ErrBadPath, err)
	}
	return rel, filepath.ToSlash(rel), nil
}

// resolveUserPath resolves p across primary and configured external roots,
// reporting whether it sits outside the primary root and whether it is read-only.
func (w *Workspace) resolveUserPath(p string) (osPath, slashPath string, external, readOnly bool, err error) {
	osPath, slashPath, _, external, readOnly, err = w.files().ResolveUserPath(p)
	if err != nil {
		return "", "", false, false, fmt.Errorf("%w: %w", ErrBadPath, err)
	}
	return osPath, slashPath, external, readOnly, nil
}

// agentFile reports whether name is an agent instruction file's
// (memory.files and memory.local_files, AGENTS.md and the like): support
// files, hidden in the tree like dotfiles (FIL-12).
func (w *Workspace) agentFile(name string) bool {
	return slices.Contains(w.cfg.Memory.Files, name) || slices.Contains(w.cfg.Memory.LocalFiles, name)
}

// ListDir lists the folder p (the workspace for ""), folders first, at
// most maxListed of them. Hidden entries are left out unless showHidden.
func (w *Workspace) ListDir(ctx context.Context, p string, showHidden bool) (DirListing, error) {
	return w.ListDirUpTo(ctx, p, showHidden, 0)
}

// ListDirUpTo is ListDir listing at most limit entries (maxListed for 0):
// the tree's "Show more" lists a big folder further (FIL-39).
func (w *Workspace) ListDirUpTo(ctx context.Context, p string, showHidden bool, limit int) (DirListing, error) {
	if limit <= 0 {
		limit = maxListed
	}
	rel, slash, external, readOnly, err := w.resolveUserPath(p)
	if err != nil {
		return DirListing{}, err
	}
	fsys := w.files()
	entries, err := fsys.UserReadDir(rel)
	if err != nil {
		return DirListing{}, err
	}
	var g gitStatus
	if !external {
		g = w.gitInfo(ctx, slash)
	}
	out := DirListing{Repo: g.repo, ReadOnly: readOnly}
	if p == "" {
		for _, ext := range fsys.ExternalRoots() {
			if w.isNestedInPrimary(ext.Dir) {
				continue
			}
			out.ExternalRoots = append(out.ExternalRoots, ext)
		}
	}
	isRoot := fsys.UserIsRoot(rel)
	for _, e := range entries {
		if isRoot && tools.IsGitPathComponent(e.Name()) {
			continue
		}
		child := path.Join(slash, e.Name())
		if slash == "." {
			child = e.Name()
		}
		childOS := filepath.FromSlash(child)
		entry := FileEntry{Name: e.Name(), Path: child, Kind: KindFile, ReadOnly: fsys.UserIsReadOnly(childOS)}
		if info, err := e.Info(); err == nil {
			entry.Size, entry.Modified = info.Size(), info.ModTime()
			switch {
			case info.Mode()&fs.ModeSymlink != 0:
				entry.Kind = KindSymlink
				// A link to a folder in the root opens as a folder.
				if t, err := fsys.UserStat(childOS); err == nil && t.IsDir() {
					entry.Kind = KindFolder
				}
			case info.IsDir():
				entry.Kind = KindFolder
				entry.Size = 0
			}
		}
		entry.AgentRule = fsys.AgentRule(childOS)
		if entry.AgentRule == "blocked" {
			entry.Hidden = "blocked"
		} else if strings.HasPrefix(entry.Name, ".") {
			entry.Hidden = "dot"
		} else if entry.Kind != KindFolder && w.agentFile(entry.Name) {
			entry.Hidden = "agent"
		}
		entry.Git = g.status(child, entry.Kind == KindFolder)
		if entry.Kind != KindFolder {
			entry.Staged = g.staged[child]
		}
		out.Entries = append(out.Entries, entry)
	}
	if g.repo {
		ignored := w.gitIgnored(ctx, out.Entries)
		for i := range out.Entries {
			out.Entries[i].Ignored = ignored[out.Entries[i].Path]
			if out.Entries[i].Hidden == "" && out.Entries[i].Ignored {
				out.Entries[i].Hidden = "ignored"
			}
		}
	}
	if !showHidden {
		out.Entries = slices.DeleteFunc(out.Entries, func(e FileEntry) bool { return e.Hidden != "" })
	}
	sort.SliceStable(out.Entries, func(i, j int) bool {
		a, b := out.Entries[i], out.Entries[j]
		if (a.Kind == KindFolder) != (b.Kind == KindFolder) {
			return a.Kind == KindFolder
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	if len(out.Entries) > limit {
		out.Entries, out.Truncated = out.Entries[:limit], true
	}
	return out, nil
}

// ReadFile opens the file p for the editor: binary files and files over
// the editor's limit come without their text.
func (w *Workspace) ReadFile(p string) (FileContent, error) {
	rel, slash, _, readOnly, err := w.resolveUserPath(p)
	if err != nil {
		return FileContent{}, err
	}
	limit := int64(maxEditorBytes)
	if m := w.cfg.Tools.MaxFileSizeBytes; m > 0 && m < limit {
		limit = m
	}
	fsys := w.files()
	data, info, err := fsys.UserReadFile(rel, limit)
	out := FileContent{Path: slash, AgentRule: fsys.AgentRule(rel), ReadOnly: readOnly}
	if info != nil {
		out.Size = info.Size()
	}
	switch {
	case errors.Is(err, tools.ErrTooLarge):
		out.TooLarge = true
		return out, nil
	case err != nil:
		return FileContent{}, err
	}
	out.Version = FileVersion(data)
	if isBinary(data) {
		out.Binary = true
		return out, nil
	}
	out.Text = string(data)
	return out, nil
}

// maxPreviewBytes is the largest image, PDF or sound ReadPreview sends.
const maxPreviewBytes = 32 << 20

// previewTypes are the files ReadPreview shows, by extension.
var previewTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
	".svg": "image/svg+xml", ".bmp": "image/bmp", ".ico": "image/x-icon", ".pdf": "application/pdf",
	".wav": "audio/wav", ".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac",
	".ogg": "audio/ogg", ".opus": "audio/ogg", ".flac": "audio/flac",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".mov": "video/quicktime", ".webm": "video/webm",
}

// PreviewType is the media type the preview shows p as ("" when it has none).
func PreviewType(p string) string { return previewTypes[strings.ToLower(path.Ext(p))] }

// ErrNoPreview means the file has no preview: ReadPreview shows only
// images, PDFs, sound and video, up to 32 MB, and Word documents as
// Markdown.
var ErrNoPreview = errors.New("no preview")

// ReadPreview returns an image, PDF, sound or video file's bytes and media type,
// for the editor to show or play (FIL-54); a Word document's, its text as
// Markdown.
func (w *Workspace) ReadPreview(p string) (string, []byte, error) {
	rel, _, _, _, err := w.resolveUserPath(p)
	if err != nil {
		return "", nil, err
	}
	mime := PreviewType(p)
	isDocx := strings.EqualFold(path.Ext(p), ".docx")
	if mime == "" && !isDocx {
		return "", nil, fmt.Errorf("%w for %s: not an image, a PDF or sound", ErrNoPreview, p)
	}
	data, _, err := w.files().UserReadFile(rel, maxPreviewBytes)
	if errors.Is(err, tools.ErrTooLarge) {
		return "", nil, fmt.Errorf("%w for %s: over %d MB", ErrNoPreview, p, maxPreviewBytes>>20)
	}
	if err != nil {
		return "", nil, err
	}
	if isDocx {
		// A Word document previews as its text, in Markdown.
		md, err := docx.ToMarkdown(data)
		if err != nil {
			return "", nil, fmt.Errorf("%w for %s: %v", ErrNoPreview, p, err)
		}
		return "text/markdown; charset=utf-8", []byte(md), nil
	}
	return mime, data, nil
}

// isBinary reports whether data has a NUL in the first 8 kB, or isn't
// UTF-8.
func isBinary(data []byte) bool {
	head := data
	if len(head) > 8192 {
		head = head[:8192]
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return true
	}
	return !utf8.Valid(data)
}

// WriteFile writes text to p if the file still has version ("" when it
// must not exist yet), and returns the new version. Otherwise it returns
// a *FileChangedError.
func (w *Workspace) WriteFile(ctx context.Context, p, text, version string) (string, error) {
	return w.WriteBinaryFile(ctx, p, []byte(text), version)
}

// WriteBinaryFile is WriteFile for bytes: a PDF the editor exported.
func (w *Workspace) WriteBinaryFile(ctx context.Context, p string, data []byte, version string) (string, error) {
	rel, slash, _, _, err := w.resolveUserPath(p)
	if err != nil {
		return "", err
	}
	created := false
	err = w.files().UserWriteFile(ctx, rel, data, func(current []byte, exists bool) error {
		now := ""
		if exists {
			now = FileVersion(current)
		}
		if now != version {
			return &FileChangedError{Path: slash, Current: now}
		}
		created = !exists
		return nil
	})
	if err != nil {
		return "", err
	}
	w.userEdited(slash, map[bool]string{true: "created", false: "edited"}[created])
	return FileVersion(data), nil
}

// CreateFolder creates the folder p.
func (w *Workspace) CreateFolder(p string) error {
	rel, slash, _, _, err := w.resolveUserPath(p)
	if err != nil {
		return err
	}
	if err := w.files().UserMkdir(rel); err != nil {
		return err
	}
	w.userEdited(slash, "created")
	return nil
}

// RenameFile moves from to to (a file or a folder); to must not exist.
func (w *Workspace) RenameFile(ctx context.Context, from, to string) error {
	fromRel, fromSlash, fromExt, _, err := w.resolveUserPath(from)
	if err != nil {
		return err
	}
	toRel, toSlash, toExt, _, err := w.resolveUserPath(to)
	if err != nil {
		return err
	}
	if err := w.files().UserRename(ctx, fromRel, toRel); err != nil {
		return err
	}
	if !fromExt && !toExt {
		if files := w.unstageGone(ctx, fromSlash); len(files) > 0 {
			w.restage(ctx, movedTo(files, fromSlash, toSlash)...) // the new names in git in the old ones' place (FIL-61)
		}
	}
	w.userEdited(fromSlash, "renamed to "+toSlash)
	return nil
}

// DeleteFile deletes p, a folder with everything in it.
func (w *Workspace) DeleteFile(ctx context.Context, p string) error {
	rel, slash, external, _, err := w.resolveUserPath(p)
	if err != nil {
		return err
	}
	if err := w.files().UserRemove(ctx, rel); err != nil {
		return err
	}
	if !external {
		w.unstageGone(ctx, slash) // FIL-61
	}
	w.userEdited(slash, "deleted")
	return nil
}

// CopyFile copies from (a file, or a folder with everything in it) to to;
// to must not exist (FIL-38).
func (w *Workspace) CopyFile(ctx context.Context, from, to string) error {
	fromRel, fromSlash, _, _, err := w.resolveUserPath(from)
	if err != nil {
		return err
	}
	toRel, toSlash, _, _, err := w.resolveUserPath(to)
	if err != nil {
		return err
	}
	if err := w.files().UserCopy(ctx, fromRel, toRel); err != nil {
		return err
	}
	w.userEdited(toSlash, "copied from "+fromSlash)
	return nil
}

// StatFiles returns each file's version, "" for one that's gone (or isn't
// a readable file). Files over the editor's limit get their size and time
// instead of a hash.
func (w *Workspace) StatFiles(paths []string) map[string]string {
	out := make(map[string]string, len(paths))
	for _, p := range paths {
		rel, slash, _, _, err := w.resolveUserPath(p)
		if err != nil {
			continue
		}
		data, info, err := w.files().UserReadFile(rel, maxEditorBytes)
		switch {
		case err == nil:
			out[slash] = FileVersion(data)
		case errors.Is(err, tools.ErrTooLarge):
			out[slash] = fmt.Sprintf("size:%d:%d", info.Size(), info.ModTime().UnixNano())
		default:
			out[slash] = ""
		}
	}
	return out
}

// ---- The agent learns of the user's edits (FIL-20).

type userEdit struct{ path, what string }

// userEdited records a change the user made, for the agent's next turn.
func (w *Workspace) userEdited(p, what string) {
	w.editsMu.Lock()
	defer w.editsMu.Unlock()
	w.userEdits = slices.DeleteFunc(w.userEdits, func(e userEdit) bool { return e.path == p })
	w.userEdits = append(w.userEdits, userEdit{p, what})
}

// takeUserEdits returns the note about the user's edits since the last
// turn, and forgets them.
func (w *Workspace) takeUserEdits() string {
	w.editsMu.Lock()
	edits := w.userEdits
	w.userEdits = nil
	w.editsMu.Unlock()
	if len(edits) == 0 {
		return ""
	}
	parts := make([]string, len(edits))
	for i, e := range edits {
		parts[i] = e.path + " (" + e.what + ")"
	}
	return "The user changed these files in the editor since your last turn: " + strings.Join(parts, ", ") +
		". Read them again before relying on what you saw."
}

const userEditsTag = "user-edits"

// withUserEdits adds the note about the user's edits to a prompt.
func withUserEdits(prompt, note string) string {
	if note == "" {
		return prompt
	}
	return prompt + "\n\n<" + userEditsTag + ">" + note + "</" + userEditsTag + ">"
}

// DisplayPrompt is a prompt as the user wrote it: without the note about
// their edits (withUserEdits), which is for the agent.
func DisplayPrompt(text string) string {
	open := "\n\n<" + userEditsTag + ">"
	i := strings.Index(text, open)
	if i < 0 {
		return text
	}
	end := strings.Index(text[i:], "</"+userEditsTag+">")
	if end < 0 {
		return text
	}
	return text[:i] + text[i+end+len("</"+userEditsTag+">"):]
}

// ---- Git: status and ignored files, running none of the repository's
// configured programs (filters, fsmonitor), as GitDiff.

type gitStatus struct {
	repo   bool
	files  map[string]string // workspace-relative path → status
	staged map[string]string // workspace-relative path → "all" or "some"
}

// status is the status of path (a folder: whether anything under it changed).
func (g gitStatus) status(p string, folder bool) string {
	if !folder {
		return g.files[p]
	}
	prefix := p + "/"
	for f := range g.files {
		if strings.HasPrefix(f, prefix) {
			return "changed"
		}
	}
	return ""
}

// gitArgs are args with the options every git run here (but a remote
// action's) has: fsmonitor off and, unless filters, every filter blanked.
func gitArgs(ctx context.Context, dir string, filters bool, args ...string) []string {
	base := []string{"-c", "core.fsmonitor=false"}
	if !filters {
		base = append(base, noFilters(ctx, dir)...)
	}
	return append(base, args...)
}

// gitEnv is the environment every git run here (but a remote action's)
// has: no optional locks, so reading the status doesn't hold up the user's
// own git, and never a prompt.
func gitEnv() []string { return append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0") }

func (w *Workspace) git(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", gitArgs(ctx, w.Dir(), false, args...)...)
	cmd.Dir = w.Dir()
	cmd.Env = gitEnv()
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	return cmd.Output()
}

// gitInfo is the status of the files under the folder dir.
func (w *Workspace) gitInfo(ctx context.Context, dir string) gitStatus {
	prefix, err := w.git(ctx, nil, "rev-parse", "--show-prefix")
	if err != nil {
		return gitStatus{}
	}
	top := strings.TrimSpace(string(prefix)) // the workspace, from the repository's top
	g := gitStatus{repo: true, files: map[string]string{}, staged: map[string]string{}}
	out, err := w.git(ctx, nil, "--literal-pathspecs", "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored=no", "--", dir)
	if err != nil {
		return g
	}
	recs := strings.Split(string(out), "\x00")
	for i := 0; i < len(recs); i++ {
		r := recs[i]
		if len(r) < 4 {
			continue
		}
		xy, p := r[:2], r[3:]
		if xy[0] == 'R' || xy[0] == 'C' {
			i++ // the original path follows
		}
		rel, ok := strings.CutPrefix(p, top)
		if !ok {
			continue
		}
		g.files[rel] = gitState(xy)
		if s := stagedState(xy); s != "" {
			g.staged[rel] = s
		}
	}
	return g
}

// stagedState is how much of a porcelain XY status is in the index: "all"
// (X set, Y clean), "some" (both set), "" (none, untracked, conflicted).
func stagedState(xy string) string {
	x, y := xy[0], xy[1]
	switch {
	case xy == "??" || x == 'U' || y == 'U' || xy == "DD" || xy == "AA":
		return ""
	case x != ' ' && y == ' ':
		return "all"
	case x != ' ':
		return "some"
	}
	return ""
}

// gitState names a porcelain XY status.
func gitState(xy string) string {
	switch {
	case xy == "??":
		return "untracked"
	case xy == "DD" || xy == "AA" || strings.ContainsRune(xy, 'U'):
		return "conflicted"
	case xy[0] == 'R' || xy[1] == 'R':
		return "renamed"
	case xy[0] == 'A':
		return "added"
	case xy[0] == 'D' || xy[1] == 'D':
		return "deleted"
	}
	return "modified"
}

// gitIgnored reports which entries git ignores.
func (w *Workspace) gitIgnored(ctx context.Context, entries []FileEntry) map[string]bool {
	var in bytes.Buffer
	for _, e := range entries {
		in.WriteString(e.Path)
		if e.Kind == KindFolder {
			in.WriteByte('/')
		}
		in.WriteByte(0)
	}
	out, _ := w.git(ctx, in.Bytes(), "check-ignore", "-z", "--stdin") // exit 1: none ignored
	ignored := map[string]bool{}
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			ignored[strings.TrimSuffix(p, "/")] = true
		}
	}
	return ignored
}

// ---- Go to file (FIL-17).

type fileIndex struct {
	mu    sync.Mutex
	at    time.Time
	paths []string
	// truncated is whether paths stopped at maxWalked.
	truncated bool
}

// FilesTruncated reports whether the workspace's last file listing (Go
// to file, @mentions) stopped at its limit, so a file past it isn't
// found (N26 engine-top-1#14: it said nothing).
func (w *Workspace) FilesTruncated() bool {
	w.index.mu.Lock()
	defer w.index.mu.Unlock()
	return w.index.truncated
}

// FindFiles returns up to limit files whose path matches query, best
// first. Hidden files are left out.
func (w *Workspace) FindFiles(ctx context.Context, query string, limit int) ([]string, error) {
	return w.FindPaths(ctx, query, limit, false)
}

// FindPaths is FindFiles, with folders also the folders the files are in
// ("src/cart/", with a trailing slash), matched the same way. With
// extensions ("png", any case), only files that have one of them (and no
// folders).
func (w *Workspace) FindPaths(ctx context.Context, query string, limit int, folders bool, extensions ...string) ([]string, error) {
	paths, err := w.allFiles(ctx)
	if err != nil {
		return nil, err
	}
	if len(extensions) > 0 {
		paths = slices.DeleteFunc(slices.Clone(paths), func(p string) bool {
			ext := strings.TrimPrefix(path.Ext(p), ".")
			return !slices.ContainsFunc(extensions, func(e string) bool { return strings.EqualFold(strings.TrimPrefix(e, "."), ext) })
		})
		folders = false
	}
	if folders {
		paths = withFolders(paths, w.externalRootSlashes())
	}
	if limit <= 0 {
		limit = 50
	}
	type hit struct {
		p     string
		score int
	}
	var hits []hit
	for _, p := range paths {
		if s, ok := fuzzyScore(query, p); ok {
			hits = append(hits, hit{p, s})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return len(hits[i].p) < len(hits[j].p)
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.p
	}
	return out, nil
}

// withFolders adds the folders of paths (each once, with a trailing slash),
// stopping external paths at their owning root boundary.
func withFolders(paths, extRoots []string) []string {
	seen := map[string]bool{}
	out := slices.Clone(paths)
	for _, p := range paths {
		bound := matchingSlashRoot(p, extRoots)
		for d := path.Dir(p); d != "." && d != "/" && !seen[d]; d = path.Dir(d) {
			if bound != "" && !withinSlashRoot(bound, d) {
				break
			}
			seen[d] = true
			out = append(out, d+"/")
		}
	}
	return out
}

func (w *Workspace) externalRootSlashes() []string {
	var out []string
	for _, ext := range w.files().ExternalRoots() {
		if w.isNestedInPrimary(ext.Dir) {
			continue
		}
		out = append(out, strings.TrimRight(filepath.ToSlash(ext.Dir), "/"))
	}
	return out
}

func (w *Workspace) isNestedInPrimary(dir string) bool {
	root := strings.TrimRight(filepath.ToSlash(w.Dir()), "/")
	sub := strings.TrimRight(filepath.ToSlash(dir), "/")
	return withinSlashRoot(root, sub)
}

func matchingSlashRoot(p string, roots []string) string {
	best := ""
	for _, r := range roots {
		if withinSlashRoot(r, p) && len(r) > len(best) {
			best = r
		}
	}
	return best
}

func withinSlashRoot(root, p string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(p, root) || (len(p) > len(root) && strings.EqualFold(p[:len(root)], root) && p[len(root)] == '/')
	}
	return p == root || strings.HasPrefix(p, root+"/")
}

// allFiles lists the workspace's files that aren't hidden, kept for 5 seconds.
func (w *Workspace) allFiles(ctx context.Context) ([]string, error) {
	w.index.mu.Lock()
	defer w.index.mu.Unlock()
	if time.Since(w.index.at) < 5*time.Second && w.index.paths != nil {
		return w.index.paths, nil
	}
	paths, truncated, err := w.listFilesCapped(ctx, false)
	if err != nil {
		return nil, err
	}
	w.index.paths, w.index.at, w.index.truncated = paths, time.Now(), truncated
	return paths, nil
}

// listFiles lists the workspace's files as they are now: git's that
// aren't ignored (all files outside a repository), without blocked paths.
// Without dots, files in dot folders and dotfiles are left out too (Go to
// file); with them only .git and .blitz are (search: .agents, .github and
// .gitignore are worth finding; .blitz holds plans, searched as notes, and
// worktrees, whole checkouts). Search's scans call it directly, so they
// don't fill allFiles' cache with a list from before a file was made.
func (w *Workspace) listFiles(ctx context.Context, dots bool) ([]string, error) {
	paths, _, err := w.listFilesCapped(ctx, dots)
	return paths, err
}

// listFilesCapped is listFiles, and whether it stopped at maxWalked. The
// limit counts the files kept, not those left out (dot, blocked and
// clutter paths), so a workspace with many of those still lists maxWalked.
func (w *Workspace) listFilesCapped(ctx context.Context, dots bool) ([]string, bool, error) {
	var paths []string
	truncated := false
	if out, err := w.git(ctx, nil, "ls-files", "--cached", "--others", "--exclude-standard", "--deduplicate", "-z"); err == nil {
		// Each is stat'ed below: twice the limit read at most, which leaves
		// room for those left out.
		for _, p := range strings.Split(string(out), "\x00") {
			if p == "" || isClutterPath(p) {
				continue
			}
			if len(paths) == 2*maxWalked {
				truncated = true
				break
			}
			paths = append(paths, p)
		}
	} else {
		var werr error
		paths, werr = w.walkFiles(dots)
		if werr != nil {
			return nil, false, werr
		}
		truncated = len(paths) >= maxWalked
	}
	fsys := w.files()
	paths = filterWalkedPaths(paths, dots, func(p string) bool {
		if _, err := fsys.UserStat(filepath.FromSlash(p)); err != nil {
			return false // deleted, or symlink outside root
		}
		return fsys.AgentRule(filepath.FromSlash(p)) != "blocked"
	})
	if len(paths) > maxWalked {
		paths, truncated = paths[:maxWalked], true
	}

	// Enumerate non-nested external roots within the remaining budget so
	// primary files always retain priority and nested roots do not duplicate.
	if !truncated && len(paths) < maxWalked {
		seen := make(map[string]bool, len(paths))
		for _, p := range paths {
			seen[p] = true
		}
		var topExts []tools.ExternalRoot
		for _, ext := range fsys.ExternalRoots() {
			if !w.isNestedInPrimary(ext.Dir) {
				topExts = append(topExts, ext)
			}
		}
		for _, ext := range topExts {
			if ctx.Err() != nil || len(paths) >= maxWalked {
				if len(paths) >= maxWalked {
					truncated = true
				}
				break
			}
			extSlash := strings.TrimRight(filepath.ToSlash(ext.Dir), "/")
			nestedInExt := false
			for _, other := range topExts {
				otherSlash := strings.TrimRight(filepath.ToSlash(other.Dir), "/")
				if otherSlash != extSlash && !withinSlashRoot(extSlash, otherSlash) && withinSlashRoot(otherSlash, extSlash) {
					nestedInExt = true
					break
				}
			}
			if nestedInExt {
				continue
			}
			rem := maxWalked - len(paths)
			extRels, err := walkRootFiles(ext.Dir, dots, false, rem)
			if err != nil {
				slog.Warn("external_root_unreadable", "root", ext.Dir, "error", err)
				continue
			}
			extRels = filterWalkedPaths(extRels, dots, func(rel string) bool {
				full := filepath.Join(ext.Dir, filepath.FromSlash(rel))
				if _, err := fsys.UserStat(full); err != nil {
					return false
				}
				return fsys.AgentRule(full) != "blocked"
			})
			for _, rel := range extRels {
				if len(paths) >= maxWalked {
					truncated = true
					break
				}
				full := extSlash + "/" + rel
				if !seen[full] {
					seen[full] = true
					paths = append(paths, full)
				}
			}
			if len(extRels) >= rem {
				truncated = true
			}
		}
	}
	return paths, truncated, nil
}

func filterWalkedPaths(paths []string, dots bool, allow func(rel string) bool) []string {
	return slices.DeleteFunc(paths, func(p string) bool {
		if isClutterPath(p) {
			return true
		}
		for i, seg := range strings.Split(p, "/") {
			if tools.IsGitPathComponent(seg) || (i == 0 && seg == ".blitz") {
				return true
			}
			if !dots && strings.HasPrefix(seg, ".") {
				return true
			}
		}
		return !allow(p)
	})
}

// walkFiles lists the files outside a repository, skipping dot folders
// and common caches/dependencies (with dots, only .git and the top .blitz).
func (w *Workspace) walkFiles(dots bool) ([]string, error) {
	return walkRootFiles(w.Dir(), dots, true, maxWalked)
}

func walkRootFiles(dir string, dots, skipTopBlitz bool, limit int) ([]string, error) {
	var paths []string
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if p != "." && isClutterDir(name) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if p != "." && (tools.IsGitPathComponent(name) || (skipTopBlitz && p == ".blitz") || (!dots && strings.HasPrefix(name, "."))) {
				return fs.SkipDir
			}
			return nil
		}
		if len(paths) >= limit {
			return fs.SkipAll
		}
		paths = append(paths, p)
		return nil
	})
	return paths, err
}

// fuzzyScore matches query's characters in order in p, ignoring case and
// spaces. Runs of consecutive characters and characters at the start of a
// name or after a separator score higher, and so does a match that starts
// the file's name (more if it is the whole name but its extension).
func fuzzyScore(query, p string) (int, bool) {
	q := strings.ToLower(strings.ReplaceAll(query, " ", ""))
	if q == "" {
		return 0, true
	}
	lp := strings.ToLower(p)
	score, ok := matchFrom(q, lp)
	if !ok {
		return 0, false
	}
	name := lp[strings.LastIndex(lp, "/")+1:]
	if strings.HasPrefix(name, q[:1]) {
		if s, ok := matchFrom(q, name); ok {
			s += 20
			if stem, _, _ := strings.Cut(name, "."); stem == q {
				s += 15
			}
			score = max(score, s)
		}
	}
	return score, true
}

func matchFrom(q, lp string) (int, bool) {
	score, qi, prev := 0, 0, -2
	for i := 0; i < len(lp) && qi < len(q); i++ {
		if lp[i] != q[qi] {
			continue
		}
		score++
		if i == prev+1 {
			score += 5
		}
		if i == 0 || strings.ContainsRune("/_-. ", rune(lp[i-1])) {
			score += 8
		}
		prev = i
		qi++
	}
	if qi < len(q) {
		return 0, false
	}
	return score - len(lp)/16, true
}
