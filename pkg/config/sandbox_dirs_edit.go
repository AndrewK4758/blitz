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
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// AddExternalDir validates rawPath and adds it under mode to workspace's .env.toml.
func AddExternalDir(prefixDir, workspace, rawPath string, mode ExternalDirMode) (path, canonical string, err error) {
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
	var wantAllowed, wantRO []string
	path, err = editConfigFile(wsDir,
		func(doc string) string {
			allowed, ro := decodeDocSandboxPaths(doc)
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
			wantAllowed, wantRO = allowed, ro
			return applySandboxListsTOML(doc, allowed, ro)
		},
		func(check map[string]any) error {
			if opErr != nil {
				return opErr
			}
			return verifySandboxLists(check, wantAllowed, wantRO)
		})
	if err != nil {
		return path, "", err
	}
	return path, canonical, nil
}

// UpdateExternalDir moves an existing workspace-scoped directory between
// ModeReadOnly and ModeReadWrite. Global-only entries are rejected.
func UpdateExternalDir(prefixDir, workspace, rawPath string, mode ExternalDirMode) (path, canonical string, err error) {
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
	globalROKeys := sandboxKeySet(workspace, gRO)

	wsDir := WorkspaceSettingsDir(prefixDir, workspace)
	var opErr error
	var wantAllowed, wantRO []string
	path, err = editConfigFile(wsDir,
		func(doc string) string {
			allowed, ro := decodeDocSandboxPaths(doc)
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
			if mode == ModeReadWrite && globalROKeys[k] {
				opErr = fmt.Errorf("%w: %s", ErrExternalDirGlobalReadOnly, canonical)
				return doc
			}
			allowed = filterSandboxKey(workspace, allowed, k)
			ro = filterSandboxKey(workspace, ro, k)
			if mode == ModeReadWrite {
				allowed = append(allowed, canonical)
			} else {
				ro = append(ro, canonical)
			}
			wantAllowed, wantRO = allowed, ro
			return applySandboxListsTOML(doc, allowed, ro)
		},
		func(check map[string]any) error {
			if opErr != nil {
				return opErr
			}
			return verifySandboxLists(check, wantAllowed, wantRO)
		})
	if err != nil {
		return path, "", err
	}
	return path, canonical, nil
}

// RemoveExternalDir removes rawPath (even if the folder no longer exists on
// disk) from workspace's .env.toml. Global-only entries are rejected.
func RemoveExternalDir(prefixDir, workspace, rawPath string) (path, canonical string, err error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", "", fmt.Errorf("%w: path is empty", ErrInvalidExternalDir)
	}
	if strings.TrimSpace(workspace) == "" || !filepath.IsAbs(ExpandHome(workspace)) {
		return "", "", fmt.Errorf("%w: workspace path must be absolute", ErrInvalidExternalDir)
	}
	canonical = CanonicalSandboxPath(workspace, trimmed)
	gAllowed, gRO, _, err := ScopeSandboxPaths(prefixDir, "")
	if err != nil {
		return "", "", err
	}
	globalKeys := sandboxKeySet(workspace, gAllowed, gRO)

	wsDir := WorkspaceSettingsDir(prefixDir, workspace)
	var opErr error
	var wantAllowed, wantRO []string
	path, err = editConfigFile(wsDir,
		func(doc string) string {
			allowed, ro := decodeDocSandboxPaths(doc)
			k := CanonicalSandboxKey(workspace, trimmed)
			newAllowed := filterSandboxEntry(workspace, allowed, trimmed, k)
			newRO := filterSandboxEntry(workspace, ro, trimmed, k)
			if len(newAllowed) == len(allowed) && len(newRO) == len(ro) {
				if globalKeys[k] {
					opErr = fmt.Errorf("%w: %s", ErrExternalDirGlobalReadOnly, canonical)
				} else {
					opErr = fmt.Errorf("%w: %s", ErrExternalDirNotFound, canonical)
				}
				return doc
			}
			wantAllowed, wantRO = newAllowed, newRO
			return applySandboxListsTOML(doc, newAllowed, newRO)
		},
		func(check map[string]any) error {
			if opErr != nil {
				return opErr
			}
			return verifySandboxLists(check, wantAllowed, wantRO)
		})
	if err != nil {
		return path, "", err
	}
	return path, canonical, nil
}

func decodeDocSandboxPaths(doc string) (allowed, ro []string) {
	var f struct {
		Sandbox struct {
			AllowedPaths  []string `toml:"allowed_paths"`
			ReadOnlyPaths []string `toml:"read_only_paths"`
		} `toml:"sandbox"`
	}
	_, _ = toml.Decode(doc, &f)
	return f.Sandbox.AllowedPaths, f.Sandbox.ReadOnlyPaths
}

func sandboxKeySet(workspace string, lists ...[]string) map[string]bool {
	out := map[string]bool{}
	for _, list := range lists {
		for _, raw := range list {
			if k := CanonicalSandboxKey(workspace, raw); k != "" {
				out[k] = true
			}
		}
	}
	return out
}

func filterSandboxKey(workspace string, list []string, key string) []string {
	var kept []string
	for _, item := range list {
		if CanonicalSandboxKey(workspace, item) != key {
			kept = append(kept, item)
		}
	}
	return kept
}

func filterSandboxEntry(workspace string, list []string, raw, key string) []string {
	var kept []string
	for _, item := range list {
		if CanonicalSandboxKey(workspace, item) == key || strings.TrimSpace(item) == raw {
			continue
		}
		kept = append(kept, item)
	}
	return kept
}

func applySandboxListsTOML(doc string, allowed, ro []string) string {
	if len(allowed) == 0 {
		doc = removeTOMLKey(doc, "sandbox", "allowed_paths")
	} else {
		doc = setTOMLKey(doc, "sandbox", "allowed_paths", tomlList(allowed))
	}
	if len(ro) == 0 {
		doc = removeTOMLKey(doc, "sandbox", "read_only_paths")
	} else {
		doc = setTOMLKey(doc, "sandbox", "read_only_paths", tomlList(ro))
	}
	return doc
}

func verifySandboxLists(check map[string]any, wantAllowed, wantRO []string) error {
	sb, _ := check["sandbox"].(map[string]any)
	gotAllowed := strs(sb["allowed_paths"])
	gotRO := strs(sb["read_only_paths"])
	if !slices.Equal(gotAllowed, wantAllowed) || !slices.Equal(gotRO, wantRO) {
		return errors.New("could not update [sandbox] external directories")
	}
	return nil
}
