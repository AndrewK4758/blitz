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

package memory

import (
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/textutil"
)

func (l *loader) loadExternal(extDirs []config.ExternalDirState, primaryRoot string, globalEnd, primaryEnd int) {
	type docSpan struct{ start, end int }
	var spans []docSpan
	primaryReal := evalSymlinksOrClean(primaryRoot)

	for _, ext := range extDirs {
		if ext.FilesOnly || strings.TrimSpace(ext.Dir) == "" {
			continue
		}
		extRoot, err := os.OpenRoot(ext.Dir)
		if err != nil {
			continue
		}
		start := len(l.out.Docs)
		origin := filepath.Clean(ext.Dir)
		extReal := evalSymlinksOrClean(ext.Dir)
		mode := config.ModeReadOnly
		if ext.Writable {
			mode = config.ModeReadWrite
		}
		for _, name := range l.cfg.Files {
			l.addInRoot(extRoot, origin, extReal, mode, name, "", false, 0)
		}
		for _, name := range l.cfg.LocalFiles {
			l.addInRoot(extRoot, origin, extReal, mode, name, "", true, 0)
		}
		for _, rd := range l.cfg.RuleDirs {
			l.rulesInRoot(extRoot, origin, extReal, primaryReal, mode, rd)
		}
		_ = extRoot.Close()
		if len(l.out.Docs) > start {
			spans = append(spans, docSpan{start: start, end: len(l.out.Docs)})
		}
	}
	if len(spans) == 0 {
		return
	}
	// Place external docs after global docs and before primary docs so
	// higher-precedence sources appear last in the rendered prompt while
	// having already won SHA-256 content deduplication.
	reordered := make([]Doc, 0, len(l.out.Docs))
	reordered = append(reordered, l.out.Docs[:globalEnd]...)
	for i := len(spans) - 1; i >= 0; i-- {
		reordered = append(reordered, l.out.Docs[spans[i].start:spans[i].end]...)
	}
	reordered = append(reordered, l.out.Docs[globalEnd:primaryEnd]...)
	l.out.Docs = reordered
}

func (l *loader) readInRoot(root *os.Root, extDir, extReal, rel string) (text, absPath, real string, ok bool) {
	relSlash := path.Clean(filepath.ToSlash(strings.TrimSpace(rel)))
	if relSlash == "." || relSlash == ".." || strings.HasPrefix(relSlash, "../") || strings.HasPrefix(relSlash, "/") {
		return "", "", "", false
	}
	relOS := filepath.FromSlash(relSlash)
	info, err := root.Stat(relOS)
	if err != nil || !info.Mode().IsRegular() {
		return "", "", "", false
	}
	absPath = filepath.Join(extDir, relOS)
	real, err = filepath.EvalSymlinks(absPath)
	if err != nil || !isWithinRoot(extReal, real) || l.seen[real] {
		return "", "", "", false
	}
	if l.blocked != nil && (l.blocked(absPath) || l.blocked(real)) {
		return "", "", "", false
	}
	f, err := root.Open(relOS)
	if err != nil {
		return "", "", "", false
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return "", "", "", false
	}
	l.seen[real] = true
	return string(data), absPath, real, true
}

func (l *loader) addInRoot(root *os.Root, origin, extReal string, mode config.ExternalDirMode, rel, importedFrom string, local bool, depth int) {
	text, absPath, _, ok := l.readInRoot(root, origin, extReal, rel)
	if !ok {
		return
	}
	content, truncated, ok := l.clean(text)
	if !ok {
		return
	}
	l.out.Docs = append(l.out.Docs, Doc{
		Path:         absPath,
		Content:      content,
		Truncated:    truncated,
		ImportedFrom: importedFrom,
		Local:        local,
		OriginRoot:   origin,
		Mode:         mode,
	})
	if depth >= maxImportDepth {
		return
	}
	relSlash := path.Clean(filepath.ToSlash(strings.TrimSpace(rel)))
	curDir := path.Dir(relSlash)
	for _, imp := range Imports(content) {
		targetRel, ok := resolveImportInRoot(imp, curDir, origin, extReal)
		if ok {
			l.addInRoot(root, origin, extReal, mode, targetRel, absPath, local, depth+1)
		}
	}
}

func resolveImportInRoot(imp, curDirSlash, extDir, extReal string) (string, bool) {
	if strings.HasPrefix(imp, "~/") {
		return "", false
	}
	var candSlash string
	if filepath.IsAbs(imp) {
		real, err := filepath.EvalSymlinks(imp)
		if err != nil || !isWithinRoot(extReal, real) {
			return "", false
		}
		r, err := filepath.Rel(extReal, real)
		if err != nil && isFoldCaseOS() {
			r, err = relFolded(extReal, real)
		}
		if err != nil || r == "." || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return "", false
		}
		candSlash = filepath.ToSlash(r)
	} else {
		candSlash = path.Clean(path.Join(curDirSlash, filepath.ToSlash(imp)))
	}
	if candSlash == "." || candSlash == ".." || strings.HasPrefix(candSlash, "../") || strings.HasPrefix(candSlash, "/") {
		return "", false
	}
	real, err := filepath.EvalSymlinks(filepath.Join(extDir, filepath.FromSlash(candSlash)))
	if err != nil || !isWithinRoot(extReal, real) {
		return "", false
	}
	return candSlash, true
}

func (l *loader) rulesInRoot(root *os.Root, origin, extReal, primaryReal string, mode config.ExternalDirMode, rd string) {
	rdSlash := path.Clean(filepath.ToSlash(strings.TrimSpace(rd)))
	if rdSlash == "." || rdSlash == ".." || strings.HasPrefix(rdSlash, "../") || strings.HasPrefix(rdSlash, "/") {
		return
	}
	var files []string
	rootFS := root.FS()
	_ = fs.WalkDir(rootFS, rdSlash, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if (d.Type().IsRegular() || d.Type()&fs.ModeSymlink != 0) && strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	roots := uniqueNonEmpty(extReal, primaryReal)
	for _, f := range files {
		text, absPath, real, ok := l.readInRoot(root, origin, extReal, f)
		if !ok {
			continue
		}
		paths, gate, off, body, err := splitRule(text)
		if err != nil {
			l.out.Problems = append(l.out.Problems, fmt.Sprintf("%s: the front matter can't be read, so the rule isn't used (quote globs: paths: \"*.go\"): %v", absPath, err))
			continue
		}
		if gate || off {
			continue
		}
		if len(paths) == 0 {
			delete(l.seen, real)
			l.addInRoot(root, origin, extReal, mode, f, "", false, 0)
			continue
		}
		content, truncated, ok := l.clean(body)
		if !ok {
			continue
		}
		if truncated {
			content += "\n(truncated)"
		}
		r := Rule{Path: absPath, Content: content, Paths: paths, Root: extReal, Roots: roots}
		for _, g := range paths {
			expr := "^" + textutil.GlobToRegex(strings.TrimPrefix(filepath.ToSlash(g), "./")) + "$"
			if re, err := regexp.Compile(expr); err == nil {
				r.res = append(r.res, re)
			}
		}
		if len(r.res) > 0 {
			l.out.Rules = append(l.out.Rules, r)
		} else {
			l.out.Problems = append(l.out.Problems, fmt.Sprintf("%s: none of its paths can be read as a glob, so the rule isn't used", absPath))
		}
	}
}

func stampExternal(h hash.Hash, cfg config.MemoryConfig, extDirs []config.ExternalDirState) {
	for _, ext := range extDirs {
		fmt.Fprintf(h, "ext\x00%s\x00%t\x00%t\n", ext.Dir, ext.Writable, ext.FilesOnly)
		if ext.FilesOnly || strings.TrimSpace(ext.Dir) == "" {
			continue
		}
		root, err := os.OpenRoot(ext.Dir)
		if err != nil {
			fmt.Fprintf(h, "ext-missing\x00%s\n", ext.Dir)
			continue
		}
		statRoot := func(relSlash string) {
			relOS := filepath.FromSlash(path.Clean(relSlash))
			full := filepath.Join(ext.Dir, relOS)
			if info, err := root.Stat(relOS); err == nil {
				fmt.Fprintf(h, "%s\x00%d\x00%d\n", full, info.Size(), info.ModTime().UnixNano())
			} else {
				fmt.Fprintf(h, "%s\x00-\n", full)
			}
		}
		for _, name := range append(slices.Clone(cfg.Files), cfg.LocalFiles...) {
			statRoot(filepath.ToSlash(name))
		}
		rootFS := root.FS()
		for _, rd := range cfg.RuleDirs {
			rdSlash := path.Clean(filepath.ToSlash(strings.TrimSpace(rd)))
			if rdSlash == "." || rdSlash == ".." || strings.HasPrefix(rdSlash, "../") || strings.HasPrefix(rdSlash, "/") {
				continue
			}
			_ = fs.WalkDir(rootFS, rdSlash, func(p string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() && strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
					statRoot(p)
				}
				return nil
			})
		}
		_ = root.Close()
	}
}

func matchRuleRoot(root, abs string, res []*regexp.Regexp) bool {
	rel, ok := relWithin(root, abs)
	if !ok {
		return false
	}
	rel = filepath.ToSlash(rel)
	for _, re := range res {
		if re.MatchString(rel) {
			return true
		}
	}
	return false
}

func relWithin(root, abs string) (string, bool) {
	cleanRoot := filepath.Clean(root)
	cleanAbs := filepath.Clean(abs)
	sep := string(filepath.Separator)
	rel, err := filepath.Rel(cleanRoot, cleanAbs)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+sep) {
		return rel, true
	}
	if !isFoldCaseOS() {
		return "", false
	}
	folded, err := relFolded(cleanRoot, cleanAbs)
	if err != nil || folded == ".." || strings.HasPrefix(folded, ".."+sep) {
		return "", false
	}
	if folded == "." {
		return ".", true
	}
	// Recover original relative case by slicing the same number of trailing segments.
	foldSegs := strings.Split(filepath.ToSlash(folded), "/")
	absSegs := strings.Split(strings.TrimRight(filepath.ToSlash(cleanAbs), "/"), "/")
	if len(absSegs) >= len(foldSegs) {
		return filepath.FromSlash(strings.Join(absSegs[len(absSegs)-len(foldSegs):], "/")), true
	}
	return folded, true
}

func relFolded(root, abs string) (string, error) {
	return filepath.Rel(strings.ToLower(filepath.Clean(root)), strings.ToLower(filepath.Clean(abs)))
}

func isWithinRoot(rootReal, targetReal string) bool {
	_, ok := relWithin(rootReal, targetReal)
	return ok
}

func evalSymlinksOrClean(dir string) string {
	clean := filepath.Clean(dir)
	if real, err := filepath.EvalSymlinks(clean); err == nil {
		return real
	}
	return clean
}

func uniqueNonEmpty(vals ...string) []string {
	var out []string
	for _, v := range vals {
		if v == "" {
			continue
		}
		dup := false
		for _, cur := range out {
			if isFoldCaseOS() && strings.EqualFold(cur, v) {
				dup = true
				break
			}
			if cur == v {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, v)
		}
	}
	return out
}

func isFoldCaseOS() bool {
	return runtime.GOOS == "windows" || runtime.GOOS == "darwin"
}
