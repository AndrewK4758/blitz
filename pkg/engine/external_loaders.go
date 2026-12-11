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
	"cmp"
	"errors"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/retail-cortex/blitz/pkg/engine/commands"
	"github.com/retail-cortex/blitz/pkg/engine/flows"
	"github.com/retail-cortex/blitz/pkg/engine/gates"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
)

const maxExternalAssetBytes int64 = 1 << 20

type externalAssetFile struct {
	rel  string
	path string
	data []byte
}

func foldAssetPath(p string) string {
	c := filepath.Clean(p)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(c)
	}
	return c
}

func (w *Workspace) matchExternalSubdir(dir string, subs ...string) (extDir, subDir string, ok bool) {
	cand := foldAssetPath(dir)
	for _, st := range w.contextExternalDirs() {
		if st.FilesOnly || st.Dir == "" {
			continue
		}
		for _, sub := range subs {
			if cand == foldAssetPath(filepath.Join(st.Dir, filepath.FromSlash(sub))) {
				return st.Dir, filepath.ToSlash(sub), true
			}
		}
	}
	return "", "", false
}

func isMarkdownName(name string) bool {
	return strings.HasSuffix(strings.ToLower(name), ".md")
}

func (w *Workspace) walkExternalFiles(extDir, subDir string, recursive bool, match func(string) bool) []externalAssetFile {
	ws := w.toolsWorkspace()
	if ws == nil {
		return nil
	}
	subSlash := path.Clean(filepath.ToSlash(strings.TrimSpace(subDir)))
	if subSlash == "." || subSlash == ".." || strings.HasPrefix(subSlash, "../") || strings.HasPrefix(subSlash, "/") {
		return nil
	}
	return walkWithToolsWorkspace(ws, extDir, subSlash, recursive, match)
}

func walkWithToolsWorkspace(ws *tools.Workspace, extDir, subSlash string, recursive bool, match func(string) bool) []externalAssetFile {
	var out []externalAssetFile
	seenDirs := map[string]bool{}
	var walk func(relPrefix, curDir string)
	walk = func(relPrefix, curDir string) {
		entries, err := ws.ReadDirInRoot(extDir, curDir)
		if err != nil {
			return
		}
		if realDir, err := filepath.EvalSymlinks(filepath.Join(extDir, filepath.FromSlash(curDir))); err == nil {
			key := foldAssetPath(realDir)
			if seenDirs[key] {
				return
			}
			seenDirs[key] = true
		}
		for _, e := range entries {
			name := e.Name()
			if tools.IsGitPathComponent(name) {
				continue
			}
			childRel := path.Join(curDir, name)
			info, err := ws.StatInRoot(extDir, childRel)
			if err != nil {
				continue // skip symlinks escaping extDir or blocked/hidden paths
			}
			nextPrefix := name
			if relPrefix != "" {
				nextPrefix = relPrefix + "/" + name
			}
			if info.IsDir() {
				if recursive {
					walk(nextPrefix, childRel)
				}
				continue
			}
			if !info.Mode().IsRegular() || !match(name) {
				continue
			}
			data, err := ws.ReadFileInRoot(extDir, childRel, maxExternalAssetBytes)
			if err != nil {
				continue
			}
			out = append(out, externalAssetFile{
				rel:  nextPrefix,
				path: filepath.Join(extDir, filepath.FromSlash(childRel)),
				data: data,
			})
		}
	}
	walk("", subSlash)
	return out
}

func (w *Workspace) loadExternalCommands(extDir, subDir, source string) ([]commands.Command, error) {
	files := w.walkExternalFiles(extDir, subDir, true, isMarkdownName)
	var out []commands.Command
	var errs []error
	for _, f := range files {
		name := strings.ToLower(strings.TrimSuffix(f.rel, path.Ext(f.rel)))
		name = strings.ReplaceAll(name, "/", ":")
		if !commands.ValidName(name) {
			errs = append(errs, errors.New(f.path+": invalid command name "+name))
			continue
		}
		c, err := commands.Parse(name, source, f.path, f.data)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, errors.Join(errs...)
}

func (w *Workspace) loadExternalRules(extDir, subDir string) []gates.Rule {
	files := w.walkExternalFiles(extDir, subDir, true, isMarkdownName)
	out := make([]gates.Rule, 0, len(files))
	for _, f := range files {
		name := strings.TrimSuffix(f.rel, path.Ext(f.rel))
		out = append(out, gates.Parse(name, f.path, f.data))
	}
	return out
}

func (w *Workspace) loadExternalFlows(extDir string) []flows.Flow {
	files := w.walkExternalFiles(extDir, ".agents/workflows", false, flows.IsFlow)
	out := make([]flows.Flow, 0, len(files))
	for _, f := range files {
		name := f.rel[:len(f.rel)-len(flows.Suffix)]
		out = append(out, flows.Parse(name, f.path, f.data))
	}
	slices.SortFunc(out, func(a, b flows.Flow) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

func (w *Workspace) loadExternalGuardrails(extDir string) []gates.Guardrail {
	files := w.walkExternalFiles(extDir, ".agents/guardrails", false, isMarkdownName)
	out := make([]gates.Guardrail, 0, len(files))
	for _, f := range files {
		name := strings.TrimSuffix(f.rel, path.Ext(f.rel))
		out = append(out, gates.ParseGuardrail(name, f.path, f.data))
	}
	return out
}

func sortGatesRules(rules []gates.Rule) {
	rank := func(r gates.Rule) int {
		switch r.When {
		case gates.BeforeAgent:
			return 0
		case gates.AfterAgent:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(rules, func(a, b gates.Rule) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a.Order, b.Order), cmp.Compare(a.Name, b.Name))
	})
}

func sortGuardrails(all []gates.Guardrail) {
	rank := func(g gates.Guardrail) int {
		if i := slices.IndexFunc(gates.Builtins, func(x gates.Builtin) bool { return x.ID == g.Builtin }); i >= 0 {
			return i
		}
		stage := slices.Index([]string{gates.StageInput, gates.StageToolResult, gates.StageOutput, gates.StageAction}, g.Stage)
		if stage < 0 {
			stage = 4
		}
		return len(gates.Builtins) + stage
	}
	slices.SortStableFunc(all, func(a, b gates.Guardrail) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a.Name, b.Name))
	})
}
