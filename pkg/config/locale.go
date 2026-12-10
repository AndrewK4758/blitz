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
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/retail-cortex/blitz/pkg/atomicfile"
)

var tableRE = regexp.MustCompile(`^\s*\[\[?\s*([^\]]+?)\s*\]\]?\s*(#.*)?$`)

// SaveUILocale records locale as [ui] locale in dir/.env.toml, editing only
// that line so comments, ordering and encrypted values are kept. The file is
// created (mode 600) if missing. It returns the file written.
func SaveUILocale(dir, locale string) (string, error) {
	return editConfigFile(dir,
		func(doc string) string { return setTOMLKey(doc, "ui", "locale", strconv.Quote(locale)) },
		func(check map[string]any) error {
			if ui, _ := check["ui"].(map[string]any); ui == nil || ui["locale"] != locale {
				return errors.New("could not set [ui] locale")
			}
			return nil
		})
}

// editConfigFile applies edit to dir/.env.toml (created mode 600 if
// missing), refuses results that aren't valid TOML or fail verify, and
// replaces the file atomically with its permissions kept.
func editConfigFile(dir string, edit func(doc string) string, verify func(map[string]any) error) (string, error) {
	if dir == "" {
		return "", errors.New("no configuration directory")
	}
	path := filepath.Join(dir, ".env.toml")
	// One edit at a time across processes (the service, the CLI, the
	// tray): each reads what the last wrote, so none is lost (N26
	// api-client-config#20).
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if err := lockFile(lock); err != nil {
		return "", err
	}
	defer unlockFile(lock)
	orig, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	perm := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		perm = info.Mode().Perm()
	}

	updated := edit(string(orig))
	var check map[string]any
	if _, err := toml.Decode(updated, &check); err != nil {
		return "", fmt.Errorf("%s would not be valid TOML after the change: %w", path, err)
	}
	if err := verify(check); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return path, atomicfile.MkdirWrite(path, []byte(updated), 0o700, perm)
}

// setTOMLKey sets key = value in [table], replacing an existing assignment,
// inserting one at the end of the table, or appending the table.
func setTOMLKey(doc, table, key, value string) string {
	lines := strings.Split(doc, "\n")
	line := key + " = " + value
	start, end := -1, len(lines)
	for i, l := range lines {
		m := tableRE.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		if start >= 0 {
			end = i
			break
		}
		if m[1] == table && !strings.HasPrefix(strings.TrimSpace(l), "[[") {
			start = i
		}
	}
	if start < 0 {
		doc = strings.TrimRight(doc, "\n")
		if doc != "" {
			doc += "\n\n"
		}
		return doc + "[" + table + "]\n" + line + "\n"
	}
	keyRE := regexp.MustCompile(`^(\s*)` + regexp.QuoteMeta(key) + `\s*=`)
	for i := start + 1; i < end; i++ {
		if m := keyRE.FindStringSubmatch(lines[i]); m != nil {
			endLine := tomlValueEndLine(lines, i)
			comment := ""
			if endLine == i {
				if j := commentStart(lines[i]); j >= 0 {
					comment = "   " + lines[i][j:]
				}
			}
			lines = slices.Replace(lines, i, endLine+1, m[1]+line+comment)
			return strings.Join(lines, "\n")
		}
	}
	// Insert after the table's last non-blank line.
	at := end
	for at > start+1 && strings.TrimSpace(lines[at-1]) == "" {
		at--
	}
	lines = append(lines[:at], append([]string{line}, lines[at:]...)...)
	return strings.Join(lines, "\n")
}

// tomlValueEndLine returns the 0-based index of the closing line for the TOML
// assignment starting at lines[start]. It scans from after '=' tracking bracket
// and brace depth across lines while ignoring # comments and TOML string
// literals (basic, literal, and multi-line).
func tomlValueEndLine(lines []string, start int) int {
	if start < 0 || start >= len(lines) {
		return start
	}
	eq := tomlAssignIndex(lines[start])
	if eq < 0 {
		return start
	}
	depth := 0
	quote := ""
	for li := start; li < len(lines); li++ {
		i := 0
		if li == start {
			i = eq + 1
		}
		quote, depth = scanTOMLLine(lines[li], i, quote, depth)
		if quote == "" && depth == 0 {
			return li
		}
	}
	return start
}

func scanTOMLLine(line string, i int, quote string, depth int) (string, int) {
	for i < len(line) {
		if quote != "" {
			i, quote = consumeQuotedTOML(line, i, quote)
			continue
		}
		switch {
		case line[i] == '#':
			return "", depth
		case strings.HasPrefix(line[i:], `"""`):
			quote = `"""`
			i += 3
		case strings.HasPrefix(line[i:], `'''`):
			quote = `'''`
			i += 3
		case line[i] == '"' || line[i] == '\'':
			quote = line[i : i+1]
			i++
		case line[i] == '[' || line[i] == '{':
			depth++
			i++
		case line[i] == ']' || line[i] == '}':
			if depth > 0 {
				depth--
			}
			i++
		default:
			i++
		}
	}
	return quote, depth
}

func consumeQuotedTOML(line string, i int, quote string) (int, string) {
	delim := quote[0]
	escaped := delim == '"'
	for i < len(line) {
		if escaped && line[i] == '\\' {
			i += 2
			continue
		}
		if strings.HasPrefix(line[i:], quote) {
			if len(quote) == 3 {
				for extra := 0; extra < 2 && i+3 < len(line) && line[i+3] == delim; extra++ {
					i++
				}
			}
			return i + len(quote), ""
		}
		i++
	}
	if len(quote) == 1 {
		return i, ""
	}
	return i, quote
}

func tomlAssignIndex(line string) int {
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote != 0 && c == '\\' && quote == '"':
			i++
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		case quote == 0 && c == '=':
			return i
		}
	}
	return -1
}

// commentStart returns the index of a trailing # comment outside strings, or -1.
func commentStart(line string) int {
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote != 0 && c == '\\' && quote == '"':
			i++
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		case quote == 0 && c == '#':
			return i
		}
	}
	return -1
}
