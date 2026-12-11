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

package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// ExternalDirUpdate configures changes to an existing workspace-scoped
// external directory entry.
type ExternalDirUpdate struct {
	Mode           ExternalDirMode
	IncludeContext *bool
}

// ExternalCapabilitiesSummary records counts of imported Tier A capabilities
// discovered inside an external workspace directory for system instructions.
type ExternalCapabilitiesSummary struct {
	Skills     int
	Agents     int
	Commands   int
	MemoryDocs int
	Rules      int
	Workflows  int
	Guardrails int
	Specs      int
}

// HasAny reports whether any capability was imported from the external root.
func (s ExternalCapabilitiesSummary) HasAny() bool {
	return s.Skills+s.Agents+s.Commands+s.MemoryDocs+s.Rules+s.Workflows+s.Guardrails+s.Specs > 0
}

// MergeFilesOnlyPaths merges global and workspace [sandbox].files_only_paths
// additively while deduplicating canonical sandbox keys.
func MergeFilesOnlyPaths(workspace string, globalFilesOnly, wsFilesOnly []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range [][]string{globalFilesOnly, wsFilesOnly} {
		for _, p := range list {
			k := CanonicalSandboxKey(workspace, p)
			if k == "" || seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, p)
		}
	}
	return out
}

// ScopeFilesOnlyPaths reads only the scope's own [sandbox].files_only_paths
// (global when workspace == "", else the workspace file).
func ScopeFilesOnlyPaths(prefixDir, workspace string) (filesOnly []string, path string, err error) {
	dir := scopeDir(prefixDir, workspace)
	if dir == "" {
		return nil, "", errors.New("no settings directory")
	}
	path = filepath.Join(dir, ".env.toml")
	var f struct {
		Sandbox struct {
			FilesOnlyPaths []string `toml:"files_only_paths"`
		} `toml:"sandbox"`
	}
	if _, err := toml.DecodeFile(path, &f); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, path, fmt.Errorf("%s: %w", path, err)
	}
	return f.Sandbox.FilesOnlyPaths, path, nil
}

// ResolveExternalContext computes the canonical ordered list of external
// directory entries from cfg (reconciling Global -> Workspace -> CLI order and
// RO-wins precedence plus files_only_paths opt-out) before registries or trust
// evaluation run.
func ResolveExternalContext(cfg *Config) []ExternalDirEntry {
	if cfg == nil {
		return nil
	}
	ws := cfg.Tools.WorkspaceDir
	filesOnlyKeys := sandboxKeySet(ws, cfg.Sandbox.FilesOnlyPaths)

	roKeys := sandboxKeySet(ws, cfg.Sandbox.ReadOnlyPaths)
	var persisted []ExternalDirEntry
	globalOrder := map[string]int{}
	wsOrder := map[string]int{}
	if strings.TrimSpace(cfg.Dir) != "" {
		if eff, err := EffectiveExternalDirs(cfg.Dir, ws); err == nil {
			persisted = eff
			for i, e := range persisted {
				k := CanonicalSandboxKey(ws, e.Path)
				if e.Scope == ScopeGlobal {
					globalOrder[k] = i
				} else {
					wsOrder[k] = i
				}
			}
		}
	}

	type rawItem struct {
		raw       string
		canon     string
		key       string
		mode      ExternalDirMode
		scopeRank int
		order     int
	}
	byKey := map[string]rawItem{}
	var order []string
	seq := 0
	record := func(raw string, roHint bool) {
		canon := CanonicalSandboxPath(ws, raw)
		k := CanonicalSandboxKey(ws, raw)
		if k == "" || canon == "" {
			return
		}
		mode := ModeReadWrite
		if roHint || roKeys[k] {
			mode = ModeReadOnly
		}
		scopeRank := 2 // CLI / in-memory after Global and Workspace
		ord := seq
		if idx, ok := globalOrder[k]; ok {
			scopeRank, ord = 0, idx
		} else if idx, ok := wsOrder[k]; ok {
			scopeRank, ord = 1, idx
		}
		seq++
		if cur, exists := byKey[k]; exists {
			if cur.mode == ModeReadOnly || mode == ModeReadOnly {
				cur.mode = ModeReadOnly
				byKey[k] = cur
			}
			return
		}
		byKey[k] = rawItem{raw: raw, canon: canon, key: k, mode: mode, scopeRank: scopeRank, order: ord}
		order = append(order, k)
	}

	// Only evaluate paths actually active in cfg.Sandbox; persisted lists provide
	// Global -> Workspace ordering when present.
	for _, raw := range cfg.Sandbox.AllowedPaths {
		record(raw, false)
	}
	for _, raw := range cfg.Sandbox.ReadOnlyPaths {
		record(raw, true)
	}

	items := make([]rawItem, 0, len(order))
	for _, k := range order {
		items = append(items, byKey[k])
	}
	slices.SortStableFunc(items, func(a, b rawItem) int {
		if a.scopeRank != b.scopeRank {
			return a.scopeRank - b.scopeRank
		}
		return a.order - b.order
	})

	out := make([]ExternalDirEntry, 0, len(items))
	for _, it := range items {
		scope := ScopeWorkspace
		if it.scopeRank == 0 {
			scope = ScopeGlobal
		} else if it.scopeRank == 2 && len(persisted) > 0 {
			scope = ScopeCLI
		}
		out = append(out, ExternalDirEntry{
			Path:           it.canon,
			RawPath:        it.raw,
			Mode:           it.mode,
			Scope:          scope,
			IncludeContext: !filesOnlyKeys[it.key],
		})
	}
	return out
}

// AddExternalDirWithContext validates rawPath and adds it under mode and
// includeContext to workspace's .env.toml.
func AddExternalDirWithContext(prefixDir, workspace, rawPath string, mode ExternalDirMode, includeContext bool) (path, canonical string, err error) {
	if strings.TrimSpace(workspace) == "" || !filepath.IsAbs(ExpandHome(workspace)) {
		return "", "", fmt.Errorf("%w: workspace path must be absolute", ErrInvalidExternalDir)
	}
	canonical, err = ValidateExternalDir(prefixDir, workspace, rawPath, mode)
	if err != nil {
		return "", "", err
	}
	gAllowed, gRO, _, err := ScopeSandboxPaths(prefixDir, "")
	if err != nil {
		return "", "", err
	}
	globalKeys := sandboxKeySet(workspace, gAllowed, gRO)

	wsDir := WorkspaceSettingsDir(prefixDir, workspace)
	var opErr error
	var wantAllowed, wantRO, wantFilesOnly []string
	var wroteFilesOnly bool
	path, err = editConfigFile(wsDir,
		func(doc string) string {
			allowed, ro, filesOnly := decodeDocSandboxConfigLists(doc)
			wsKeys := sandboxKeySet(workspace, allowed, ro)
			k := CanonicalSandboxKey(workspace, canonical)
			if globalKeys[k] || wsKeys[k] {
				opErr = fmt.Errorf("%w: %s", ErrExternalDirExists, canonical)
				return doc
			}
			if mode == ModeReadWrite {
				allowed = append(allowed, canonical)
			} else {
				ro = append(ro, canonical)
			}
			newFilesOnly := filterSandboxEntry(workspace, filesOnly, canonical, k)
			if !includeContext {
				newFilesOnly = append(newFilesOnly, canonical)
			}
			wantAllowed, wantRO, wantFilesOnly = allowed, ro, newFilesOnly
			wroteFilesOnly = !slices.Equal(newFilesOnly, filesOnly)
			doc = applySandboxListsTOML(doc, allowed, ro)
			if wroteFilesOnly {
				doc = applySandboxFilesOnlyTOML(doc, newFilesOnly)
			}
			return doc
		},
		func(check map[string]any) error {
			if opErr != nil {
				return opErr
			}
			if err := verifySandboxLists(check, wantAllowed, wantRO); err != nil {
				return err
			}
			if wroteFilesOnly {
				return verifySandboxFilesOnly(check, wantFilesOnly)
			}
			return nil
		})
	if err != nil {
		return path, "", err
	}
	return path, canonical, nil
}

// UpdateExternalDirWithOptions modifies the mode and/or files-only context flag
// of an existing workspace-scoped external directory entry.
func UpdateExternalDirWithOptions(prefixDir, workspace, rawPath string, opts ExternalDirUpdate) (path, canonical string, err error) {
	if opts.Mode == "" && opts.IncludeContext == nil {
		return "", "", fmt.Errorf("%w: update requires mode or include_context", ErrInvalidExternalDir)
	}
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", "", fmt.Errorf("%w: path is empty", ErrInvalidExternalDir)
	}
	if strings.TrimSpace(workspace) == "" || !filepath.IsAbs(ExpandHome(workspace)) {
		return "", "", fmt.Errorf("%w: workspace path must be absolute", ErrInvalidExternalDir)
	}
	if opts.Mode != "" {
		canonical, err = ValidateExternalDir(prefixDir, workspace, rawPath, opts.Mode)
		if err != nil {
			return "", "", err
		}
	} else {
		canonical = CanonicalSandboxPath(workspace, trimmed)
		if canonDisk, cerr := canonicalExistingDir(canonical); cerr == nil {
			canonical = canonDisk
		}
	}

	gAllowed, gRO, _, err := ScopeSandboxPaths(prefixDir, "")
	if err != nil {
		return "", "", err
	}
	gFilesOnly, _, err := ScopeFilesOnlyPaths(prefixDir, "")
	if err != nil {
		return "", "", err
	}
	globalKeys := sandboxKeySet(workspace, gAllowed, gRO)
	globalROKeys := sandboxKeySet(workspace, gRO)
	globalFilesOnlyKeys := sandboxKeySet(workspace, gFilesOnly)

	wsDir := WorkspaceSettingsDir(prefixDir, workspace)
	var opErr error
	var wantAllowed, wantRO, wantFilesOnly []string
	var touchFilesOnly bool
	path, err = editConfigFile(wsDir,
		func(doc string) string {
			allowed, ro, filesOnly := decodeDocSandboxConfigLists(doc)
			wsKeys := sandboxKeySet(workspace, allowed, ro)
			k := CanonicalSandboxKey(workspace, canonical)
			if !wsKeys[k] {
				if globalKeys[k] {
					opErr = fmt.Errorf("%w: %s", ErrExternalDirGlobalReadOnly, canonical)
				} else {
					opErr = fmt.Errorf("%w: %s", ErrExternalDirNotFound, canonical)
				}
				return doc
			}
			if opts.Mode == ModeReadWrite && globalROKeys[k] {
				opErr = fmt.Errorf("%w: %s", ErrExternalDirGlobalReadOnly, canonical)
				return doc
			}
			if opts.IncludeContext != nil && *opts.IncludeContext && globalFilesOnlyKeys[k] {
				opErr = fmt.Errorf("%w: %s", ErrExternalDirGlobalReadOnly, canonical)
				return doc
			}
			if opts.Mode != "" {
				allowed = filterSandboxKey(workspace, allowed, k)
				ro = filterSandboxKey(workspace, ro, k)
				if opts.Mode == ModeReadWrite {
					allowed = append(allowed, canonical)
				} else {
					ro = append(ro, canonical)
				}
			}
			newFilesOnly := filesOnly
			if opts.IncludeContext != nil {
				touchFilesOnly = true
				newFilesOnly = filterSandboxKey(workspace, filesOnly, k)
				if !*opts.IncludeContext {
					newFilesOnly = append(newFilesOnly, canonical)
				}
			}
			wantAllowed, wantRO, wantFilesOnly = allowed, ro, newFilesOnly
			if opts.Mode != "" {
				doc = applySandboxListsTOML(doc, allowed, ro)
			}
			if touchFilesOnly {
				doc = applySandboxFilesOnlyTOML(doc, newFilesOnly)
			}
			return doc
		},
		func(check map[string]any) error {
			if opErr != nil {
				return opErr
			}
			if err := verifySandboxLists(check, wantAllowed, wantRO); err != nil {
				return err
			}
			if touchFilesOnly {
				return verifySandboxFilesOnly(check, wantFilesOnly)
			}
			return nil
		})
	if err != nil {
		return path, "", err
	}
	return path, canonical, nil
}

// FormatExternalDirsSummary renders active external directories and imported
// Tier A capability counts as bounded system-instruction XML.
func FormatExternalDirsSummary(dirs []ExternalDirState, caps map[string]ExternalCapabilitiesSummary) string {
	if len(dirs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<external-directories>\n")
	for _, d := range dirs {
		mode := ModeReadOnly
		if d.Writable {
			mode = ModeReadWrite
		}
		if d.FilesOnly {
			fmt.Fprintf(&b, "<directory path=%q mode=%q files-only=\"true\" />\n", d.Dir, string(mode))
			continue
		}
		fmt.Fprintf(&b, "<directory path=%q mode=%q />\n", d.Dir, string(mode))
		if summary, ok := caps[CanonicalSandboxKey("", d.Dir)]; ok && summary.HasAny() {
			var attrs []string
			for _, p := range []struct {
				name string
				n    int
			}{
				{"skills", summary.Skills},
				{"agents", summary.Agents},
				{"commands", summary.Commands},
				{"memory", summary.MemoryDocs},
				{"rules", summary.Rules},
				{"workflows", summary.Workflows},
				{"guardrails", summary.Guardrails},
				{"specs", summary.Specs},
			} {
				if p.n > 0 {
					attrs = append(attrs, fmt.Sprintf(`%s="%d"`, p.name, p.n))
				}
			}
			fmt.Fprintf(&b, "<imported-capabilities path=%q %s />\n", d.Dir, strings.Join(attrs, " "))
		}
	}
	b.WriteString("</external-directories>")
	return b.String()
}

func decodeDocSandboxConfigLists(doc string) (allowed, ro, filesOnly []string) {
	var f struct {
		Sandbox struct {
			AllowedPaths   []string `toml:"allowed_paths"`
			ReadOnlyPaths  []string `toml:"read_only_paths"`
			FilesOnlyPaths []string `toml:"files_only_paths"`
		} `toml:"sandbox"`
	}
	_, _ = toml.Decode(doc, &f)
	return f.Sandbox.AllowedPaths, f.Sandbox.ReadOnlyPaths, f.Sandbox.FilesOnlyPaths
}

func applySandboxFilesOnlyTOML(doc string, filesOnly []string) string {
	if len(filesOnly) == 0 {
		return removeTOMLKey(doc, "sandbox", "files_only_paths")
	}
	return setTOMLKey(doc, "sandbox", "files_only_paths", tomlList(filesOnly))
}

func verifySandboxFilesOnly(check map[string]any, want []string) error {
	sb, _ := check["sandbox"].(map[string]any)
	got := strs(sb["files_only_paths"])
	if !slices.Equal(got, want) {
		return errors.New("could not update [sandbox] files_only_paths")
	}
	return nil
}
