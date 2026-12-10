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
	"context"
	"errors"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
)

// FolderChanges is what WatchFolders reports (spec_029_files FIL-33b):
// the folders whose entries changed (an entry added, removed, renamed or
// written), to list again; or, with Polling, that some folders can't be
// watched (the system's limit), so the caller lists them on a timer.
type FolderChanges struct {
	Folders []string
	Polling bool
}

// Bounds on a watch: the most folders, and on systems whose watches hold
// a file open for each entry of a folder (kqueue: macOS and the BSDs) the
// most entries, so a watch never runs the service out of files. Variables
// so tests can lower them.
var (
	watchMaxFolders = 256
	watchMaxEntries = 4000
	// watchMaxStreams bounds the watches running at once across every
	// window and workspace (each holds its own files open): past it a
	// window polls (security review service#4).
	watchMaxStreams int64 = 16
)

// watchStreams counts the watches running.
var watchStreams atomic.Int64

// watchSettle is how long a burst of changes settles before they're sent
// together (a build writing many files is one message).
const watchSettle = 150 * time.Millisecond

// kqueueWatches reports whether the system's watches hold a file open
// for each entry of a watched folder.
var kqueueWatches = goruntime.GOOS != "linux" && goruntime.GOOS != "windows"

// WatchFolders watches folders of the workspace (primary relative paths, "" for
// primary root, or canonical active external paths) until ctx or workspace bgCtx
// ends, sending which changed. The first send has no folders: the watch is on.
// Folders it can't watch are reported once as Polling; .git, symlinks, and
// unconfigured paths are never watched.
func (w *Workspace) WatchFolders(ctx context.Context, folders []string, send func(FolderChanges) error) error {
	if w.bgCtx != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(w.bgCtx, cancel)
		defer stop()
	}
	var extDirs []string
	if w.tools != nil {
		if fsys := w.files(); fsys != nil {
			for _, ext := range fsys.ExternalRoots() {
				if !w.isNestedInPrimary(ext.Dir) {
					extDirs = append(extDirs, ext.Dir)
				}
			}
		}
	}
	return watchFoldersMulti(ctx, w.Dir(), extDirs, folders, send)
}

// watchFolders is WatchFolders for the single workspace root.
func watchFolders(ctx context.Context, root string, folders []string, send func(FolderChanges) error) error {
	return watchFoldersMulti(ctx, root, nil, folders, send)
}

func watchFoldersMulti(ctx context.Context, root string, extRoots []string, folders []string, send func(FolderChanges) error) error {
	if watchStreams.Add(1) > watchMaxStreams {
		watchStreams.Add(-1)
		if err := send(FolderChanges{Polling: true}); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	}
	defer watchStreams.Add(-1)
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		slog.Warn("watching the workspace's folders", "error", err)
		if err := send(FolderChanges{Polling: true}); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	}
	defer watcher.Close()

	watched, absToFolder, polling := addWatchesWithMap(watcher, root, extRoots, folders)
	if err := send(FolderChanges{Polling: polling}); err != nil {
		return err
	}

	pending := map[string]bool{}
	settle := time.NewTimer(time.Hour)
	settle.Stop()
	defer settle.Stop()
	flush := func() error {
		if len(pending) == 0 {
			return nil
		}
		out := make([]string, 0, len(pending))
		for f := range pending {
			out = append(out, f)
		}
		slices.Sort(out)
		clear(pending)
		return send(FolderChanges{Folders: out})
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-watcher.Events:
			if !ok {
				return nil
			}
			if ev.Op == fsnotify.Chmod {
				continue // a mode or time touched: nothing the tree shows
			}
			if f, ok := absToFolder[normalizeWatchKey(filepath.Dir(ev.Name))]; ok {
				pending[f] = true
				settle.Reset(watchSettle)
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				return nil
			}
			if errors.Is(err, fsnotify.ErrEventOverflow) { // changes were lost: list them all again
				for _, f := range watched {
					pending[f] = true
				}
				settle.Reset(watchSettle)
				continue
			}
			slog.Warn("watching the workspace's folders", "error", err)
		case <-settle.C:
			if err := flush(); err != nil {
				return err
			}
		}
	}
}

// addWatches watches folders under primary root (legacy helper kept for tests).
func addWatches(watcher *fsnotify.Watcher, root string, folders []string) (watched []string, polling bool) {
	w, _, p := addWatchesWithMap(watcher, root, nil, folders)
	return w, p
}

func addWatchesMulti(watcher *fsnotify.Watcher, root string, extRoots []string, folders []string) (watched []string, polling bool) {
	w, _, p := addWatchesWithMap(watcher, root, extRoots, folders)
	return w, p
}

// addWatchesWithMap watches each of folders under root or extRoots that is a
// real folder (not a link or under a symlink, not .git), within FIL-33c bounds,
// returning watched caller tokens, the abs-dir -> token map, and polling state.
func addWatchesWithMap(watcher *fsnotify.Watcher, root string, extRoots []string, folders []string) (watched []string, absToFolder map[string]string, polling bool) {
	absToFolder = map[string]string{}
	entries := 0
	seen := map[string]bool{}
	for _, f := range folders {
		abs, matchRoot, token, ok := watchableForRoots(f, root, extRoots)
		if !ok || seen[token] {
			continue
		}
		seen[token] = true
		realAbs, ok := realWatchDir(matchRoot, abs)
		if !ok {
			continue // gone, a file, a link, or escaping root: nothing to watch
		}
		if len(watched) == watchMaxFolders {
			polling = true
			continue
		}
		if kqueueWatches {
			n := countEntries(abs)
			if entries+n > watchMaxEntries {
				polling = true
				continue
			}
			entries += n
		}
		if err := watcher.Add(abs); err != nil {
			if errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) || errors.Is(err, syscall.ENOSPC) {
				polling = true // the system's limit (Linux's inotify watches)
			}
			continue
		}
		watched = append(watched, token)
		absToFolder[normalizeWatchKey(abs)] = token
		if realAbs != "" {
			absToFolder[normalizeWatchKey(realAbs)] = token
		}
	}
	return watched, absToFolder, polling
}

func realWatchDir(matchRoot, abs string) (string, bool) {
	info, err := os.Lstat(abs)
	if err != nil || !info.IsDir() {
		return "", false
	}
	rel, err := filepath.Rel(matchRoot, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	if rel != "." {
		cur := matchRoot
		for _, seg := range strings.Split(rel, string(filepath.Separator)) {
			cur = filepath.Join(cur, seg)
			st, err := os.Lstat(cur)
			if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
				return "", false
			}
		}
	}
	realRoot, err := filepath.EvalSymlinks(matchRoot)
	if err != nil {
		return "", false
	}
	realAbs, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", false
	}
	relReal, err := filepath.Rel(realRoot, realAbs)
	if err != nil || relReal == ".." || strings.HasPrefix(relReal, ".."+string(filepath.Separator)) {
		return "", false
	}
	return realAbs, true
}

func watchableForRoots(folder, primary string, extRoots []string) (absDir, matchedRoot, token string, ok bool) {
	if !tools.IsAbsExternalPath(folder) {
		rel, ok := watchable(folder)
		if !ok {
			return "", "", "", false
		}
		abs := primary
		if rel != "" {
			abs = filepath.Join(primary, filepath.FromSlash(rel))
		}
		return abs, primary, rel, true
	}
	rawSlash := strings.ReplaceAll(folder, "\\", "/")
	if slices.Contains(strings.Split(rawSlash, "/"), "..") {
		return "", "", "", false
	}
	pSlash := cleanExtSlash(rawSlash)
	bestExt := ""
	bestExtSlash := ""
	for _, ext := range extRoots {
		extSlash := cleanExtSlash(ext)
		if withinExtSlash(extSlash, pSlash) && len(extSlash) > len(bestExtSlash) {
			bestExt = ext
			bestExtSlash = extSlash
		}
	}
	if bestExt == "" {
		return "", "", "", false
	}
	tail := strings.TrimPrefix(pSlash[len(bestExtSlash):], "/")
	if tail != "" {
		first, _, _ := strings.Cut(tail, "/")
		if tools.IsGitPathComponent(first) {
			return "", "", "", false
		}
	}
	abs := bestExt
	if tail != "" {
		if strings.Contains(bestExt, `\`) {
			abs = strings.TrimRight(bestExt, `\`) + `\` + strings.ReplaceAll(tail, "/", `\`)
		} else {
			abs = filepath.Join(bestExt, filepath.FromSlash(tail))
		}
	}
	return abs, bestExt, pSlash, true
}

func cleanExtSlash(p string) string {
	s := strings.ReplaceAll(p, `\`, "/")
	switch {
	case strings.HasPrefix(s, "//"):
		return "/" + path.Clean(s[1:])
	case len(s) >= 3 && s[1] == ':' && s[2] == '/':
		return s[:2] + path.Clean("/"+s[2:])
	default:
		return strings.TrimRight(path.Clean(s), "/")
	}
}

func withinExtSlash(root, p string) bool {
	fold := goruntime.GOOS == "windows" || goruntime.GOOS == "darwin" || (len(root) >= 2 && root[1] == ':')
	if len(p) == len(root) {
		if fold {
			return strings.EqualFold(p, root)
		}
		return p == root
	}
	if len(p) > len(root) && p[len(root)] == '/' {
		if fold {
			return strings.EqualFold(p[:len(root)], root)
		}
		return p[:len(root)] == root
	}
	return false
}

func normalizeWatchKey(p string) string {
	c := filepath.Clean(p)
	if goruntime.GOOS == "windows" || goruntime.GOOS == "darwin" {
		return strings.ToLower(c)
	}
	return c
}

// watchable is folder as a clean relative path ("" for the root) and
// whether it may be watched: inside the workspace, and not .git.
func watchable(folder string) (string, bool) {
	p := filepath.ToSlash(folder)
	if strings.HasPrefix(p, "/") || slices.Contains(strings.Split(p, "/"), "..") {
		return "", false
	}
	rel := strings.Trim(path.Clean("/"+p), "/")
	if rel == ".git" || strings.HasPrefix(rel, ".git/") {
		return "", false
	}
	return rel, true
}

// changedFolder is the workspace folder whose entries an event on name
// changed (its parent), and whether the tree shows it.
func changedFolder(root, name string) (string, bool) {
	rel, err := filepath.Rel(root, filepath.Dir(name))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	rel = filepath.ToSlash(rel)
	if rel == "." {
		rel = ""
	}
	if _, ok := watchable(rel); !ok {
		return "", false
	}
	return rel, true
}

// countEntries is how many entries folder holds (0 when it can't be read).
func countEntries(folder string) int {
	f, err := os.Open(folder)
	if err != nil {
		return 0
	}
	defer f.Close()
	names, _ := f.Readdirnames(-1)
	return len(names)
}
