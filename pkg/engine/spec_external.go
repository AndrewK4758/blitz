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
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/retail-cortex/blitz/pkg/api"
	specdoc "github.com/retail-cortex/blitz/pkg/engine/specs"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
)

func (w *Workspace) toolsWorkspace() *tools.Workspace {
	if w.tools == nil {
		return nil
	}
	return w.tools.Workspace()
}

type specTarget struct {
	external bool
	rootDir  string
	file     string
}

func externalSpecPath(extDir, file string) string {
	return path.Join(filepath.ToSlash(filepath.Clean(extDir)), specdoc.Dir, file)
}

func (w *Workspace) resolveSpecTarget(p string) (specTarget, error) {
	pSlash := path.Clean(filepath.ToSlash(strings.TrimSpace(p)))
	file := path.Base(pSlash)
	if !strings.EqualFold(path.Ext(file), ".md") || file == "." || file == ".." || strings.Contains(file, "/") {
		return specTarget{}, fmt.Errorf("%w: %s", ErrNotASpec, p)
	}
	dirPart := path.Dir(pSlash)
	if dirPart == specdoc.Dir {
		return specTarget{external: false, file: file}, nil
	}
	if ws := w.toolsWorkspace(); ws != nil {
		for _, r := range ws.ExternalContextRoots() {
			if matchExternalSpecDir(dirPart, r.Dir) {
				return specTarget{external: true, rootDir: r.Dir, file: file}, nil
			}
		}
	}
	return specTarget{}, fmt.Errorf("%w: %s", ErrNotASpec, p)
}

func matchExternalSpecDir(dirPart, rootDir string) bool {
	dirCands := []string{dirPart}
	if dirPart != "" && dirPart != "." {
		if realDir, err := filepath.EvalSymlinks(filepath.FromSlash(dirPart)); err == nil {
			if realSlash := path.Clean(filepath.ToSlash(realDir)); realSlash != dirPart {
				dirCands = append(dirCands, realSlash)
			}
		}
	}
	want := path.Join(filepath.ToSlash(filepath.Clean(rootDir)), specdoc.Dir)
	for _, dp := range dirCands {
		if dp == want || ((runtime.GOOS == "windows" || runtime.GOOS == "darwin") && strings.EqualFold(dp, want)) {
			return true
		}
	}
	return false
}

func (w *Workspace) readExternalRootSpecs(rootDir string, edited map[string]string) ([]specdoc.Spec, map[string]string, bool) {
	ws := w.toolsWorkspace()
	if ws == nil {
		return nil, nil, false
	}
	entries, err := ws.ReadDirInRoot(rootDir, filepath.FromSlash(specdoc.Dir))
	if errors.Is(err, fs.ErrNotExist) || err != nil {
		if len(edited) == 0 {
			return nil, nil, false
		}
		entries = nil
	}
	texts := map[string]string{}
	for _, e := range entries {
		if e.IsDir() || !strings.EqualFold(path.Ext(e.Name()), ".md") {
			continue
		}
		data, err := ws.ReadFileInRoot(rootDir, filepath.FromSlash(path.Join(specdoc.Dir, e.Name())), specMaxBytes)
		if err != nil {
			continue // blocked/escaped file excluded via os.Root
		}
		texts[e.Name()] = string(data)
	}
	for f, t := range edited {
		texts[f] = t
	}
	all := make([]specdoc.Spec, 0, len(texts))
	for f, t := range texts {
		all = append(all, specdoc.Parse(f, t))
	}
	specdoc.Sort(all)
	return all, texts, true
}

func (w *Workspace) listExternalSpecs() []api.SpecSummary {
	ws := w.toolsWorkspace()
	if ws == nil {
		return nil
	}
	var out []api.SpecSummary
	for _, r := range ws.ExternalContextRoots() {
		all, texts, ok := w.readExternalRootSpecs(r.Dir, nil)
		if !ok || len(all) == 0 {
			continue
		}
		// External specs have no local execution ledger; compute order isolated to each external root.
		order := specdoc.Progress(all, map[int]bool{})
		for _, s := range all {
			sum := api.SpecSummary{
				File:          s.File,
				Path:          externalSpecPath(r.Dir, s.File),
				Number:        s.Number,
				Title:         s.Title,
				Status:        s.Status,
				DependsOn:     s.DependsOn,
				Items:         len(s.Items),
				OpenQuestions: len(s.OpenQuestions),
				Next:          s.Number > 0 && s.Number == order.Next,
				BlockedBy:     order.Blocked[s.Number],
				SourceRoot:    r.Dir,
				ReadOnly:      true,
				External:      true,
			}
			for _, f := range specFindings(s, all, texts) {
				switch f.Severity {
				case "error":
					sum.Errors++
				case "warning":
					sum.Warnings++
				}
			}
			out = append(out, sum)
		}
	}
	return out
}

func (w *Workspace) reviewExternalSpec(ctx context.Context, tgt specTarget, text string, judge bool) (api.SpecReview, error) {
	if _, err := w.tools.Workspace().StatInRoot(tgt.rootDir, filepath.FromSlash(path.Join(specdoc.Dir, tgt.file))); err != nil {
		return api.SpecReview{}, err
	}
	all, texts, _ := w.readExternalRootSpecs(tgt.rootDir, map[string]string{tgt.file: text})
	i := slices.IndexFunc(all, func(s specdoc.Spec) bool { return s.File == tgt.file })
	s := all[i]
	out := api.SpecReview{Findings: specFindings(s, all, texts)}
	if !judge || strings.EqualFold(tgt.file, specdoc.Index) {
		return out, nil
	}
	judged, cost, problem := w.judgeSpec(ctx, s, text, all)
	out.Findings = append(out.Findings, judged...)
	out.CostUSD, out.Problem = cost, problem
	return out, nil
}

func (w *Workspace) traceExternalSpec(tgt specTarget) ([]api.SpecRequirement, error) {
	if strings.EqualFold(tgt.file, specdoc.Index) {
		return nil, fmt.Errorf("%w: %s", ErrNotASpec, externalSpecPath(tgt.rootDir, tgt.file))
	}
	if _, err := w.tools.Workspace().ReadFileInRoot(tgt.rootDir, filepath.FromSlash(path.Join(specdoc.Dir, tgt.file)), specMaxBytes); err != nil {
		return nil, err
	}
	all, _, _ := w.readExternalRootSpecs(tgt.rootDir, nil)
	for _, s := range all {
		if s.File == tgt.file {
			return requirements(s, specdoc.Ledger{}), nil
		}
	}
	return nil, fs.ErrNotExist
}

func (w *Workspace) traceAllExternalSpecs() []api.SpecRequirement {
	ws := w.toolsWorkspace()
	if ws == nil {
		return nil
	}
	var out []api.SpecRequirement
	for _, r := range ws.ExternalContextRoots() {
		all, _, ok := w.readExternalRootSpecs(r.Dir, nil)
		if !ok {
			continue
		}
		for _, s := range all {
			if s.Number == 0 && strings.EqualFold(s.File, specdoc.Index) {
				continue
			}
			out = append(out, requirements(s, specdoc.Ledger{})...)
		}
	}
	return out
}
