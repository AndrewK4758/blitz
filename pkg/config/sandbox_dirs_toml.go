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
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// FormatExternalDirsSummary renders the concise workspace summary XML block
// describing mounted external directories and their active Tier A imports.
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
