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
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/retail-cortex/blitz/pkg/terminal"
)

// Terminals are the workspace's terminals (spec_062_terminal), made when
// first asked for and closed with the workspace (TRM-03).
func (w *Workspace) Terminals() *terminal.Manager {
	w.termsMu.Lock()
	defer w.termsMu.Unlock()
	if w.terms == nil {
		w.terms = terminal.NewManager(0, 0)
	}
	return w.terms
}

// OpenTerminal starts the person's shell in dir, a folder in the workspace
// ("" for the workspace itself), at cols×rows (TRM-01, TRM-04). version is
// Blitz's, for TERM_PROGRAM_VERSION.
func (w *Workspace) OpenTerminal(dir string, cols, rows uint16, version string) (*terminal.Terminal, error) {
	abs := w.Dir()
	rootDir := w.Dir()
	if strings.TrimSpace(dir) != "" {
		rel, _, external, _, err := w.resolveUserPath(dir)
		if err != nil {
			return nil, err
		}
		if external {
			abs = rel
			if rd := w.files().UserRootDir(rel); rd != "" {
				rootDir = filepath.FromSlash(rd)
			}
		} else {
			abs = filepath.Join(abs, rel)
		}
	}
	// A link in the root mustn't start a shell outside it.
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadPath, err)
	}
	root, err := filepath.EvalSymlinks(rootDir)
	if err != nil {
		return nil, err
	}
	sepRoot := strings.TrimSuffix(root, string(filepath.Separator)) + string(filepath.Separator)
	if real != root && !strings.HasPrefix(real, sepRoot) {
		return nil, fmt.Errorf("%w: %s is outside the workspace", ErrBadPath, dir)
	}
	if fi, err := os.Stat(real); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("%w: %s isn't a folder", ErrBadPath, dir)
	}
	// The folder checked is the folder the shell starts in (security
	// review terminal#7): a link swapped in after can't move it.
	t, err := w.Terminals().Open(terminal.Options{Dir: real, Cols: cols, Rows: rows, Version: version})
	if err != nil {
		return nil, err
	}
	info := t.Info()
	slog.Info("terminal opened", "workspace", w.Dir(), "dir", dir, "shell", info.Shell) // never its text (TRM-02)
	go func() {
		<-t.Done()
		slog.Info("terminal ended", "workspace", w.Dir(), "exit_code", t.Info().ExitCode)
	}()
	return t, nil
}

// TerminalDir formats a terminal working directory abs for RPC responses:
// "" for the primary workspace root, workspace-relative slash path inside the
// primary root, canonical slash-form path inside a configured external root,
// or "" if abs is outside configured workspace roots.
func (w *Workspace) TerminalDir(abs string) string {
	_, slash, _, external, _, err := w.files().ResolveUserPath(abs)
	if err != nil {
		return ""
	}
	if !external && slash == "." {
		return ""
	}
	return slash
}

// closeTerminals ends the workspace's terminals as it closes.
func (w *Workspace) closeTerminals() {
	w.termsMu.Lock()
	// A closed manager stays, so Terminals() after Close opens none
	// (security review terminal#4).
	if w.terms == nil {
		w.terms = terminal.NewManager(0, 0)
	}
	m := w.terms
	w.termsMu.Unlock()
	m.CloseAll()
}
