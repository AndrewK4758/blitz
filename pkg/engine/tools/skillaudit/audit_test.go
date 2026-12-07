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

package skillaudit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type memWorkspace struct {
	files map[string][]byte
}

func (m memWorkspace) Walk(root string, fn func(relPath string, isDir bool) error) error {
	root = path.Clean(root)
	dirs := map[string]bool{".": true}
	var paths []string
	for p := range m.files {
		clean := path.Clean(p)
		if root != "." && clean != root && !strings.HasPrefix(clean, root+"/") {
			continue
		}
		paths = append(paths, clean)
		for dir := path.Dir(clean); dir != "." && dir != "/"; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	var dirList []string
	for d := range dirs {
		if root != "." && d != root && !strings.HasPrefix(d, root+"/") {
			continue
		}
		dirList = append(dirList, d)
	}
	sort.Strings(dirList)
	sort.Strings(paths)

	skipped := make(map[string]bool)
	for _, d := range dirList {
		if isUnderSkipped(d, skipped) {
			continue
		}
		if err := fn(d, true); err != nil {
			if err == fs.SkipDir {
				skipped[d] = true
				continue
			}
			return err
		}
	}
	for _, p := range paths {
		if isUnderSkipped(path.Dir(p), skipped) {
			continue
		}
		if err := fn(p, false); err != nil {
			return err
		}
	}
	return nil
}

func isUnderSkipped(d string, skipped map[string]bool) bool {
	for s := range skipped {
		if d == s || strings.HasPrefix(d, s+"/") {
			return true
		}
	}
	return false
}

func (m memWorkspace) ReadFileLimit(relPath string, limit int64) ([]byte, error) {
	b, ok := m.files[path.Clean(relPath)]
	if !ok {
		return nil, fs.ErrNotExist
	}
	if int64(len(b)) > limit {
		return b[:limit], nil
	}
	return b, nil
}

func runReport(t *testing.T, ws WorkspaceReader, entryPoint string, args ...string) Report {
	t.Helper()
	stdout, code, err := Run(context.Background(), ws, entryPoint, args)
	require.NoError(t, err)
	require.Equal(t, 0, code)
	var rep Report
	require.NoError(t, json.Unmarshal([]byte(stdout), &rep))
	return rep
}

func hasRule(rep Report, rule string) bool {
	for _, f := range rep.Findings {
		if f.Rule == rule {
			return true
		}
	}
	return false
}

func TestRunDispatchAndErrors(t *testing.T) {
	ws := memWorkspace{files: map[string][]byte{
		"main.go":               []byte("package main\nfunc main() {}\n"),
		"node_modules/a.ts":     []byte("const x: any = 1;\n"),
		".git/hooks/a.py":       []byte("except:\n  pass\n"),
		"bazel-bin/gen.go":      []byte("package gen\n"),
		"huge.go":               []byte(strings.Repeat("a", maxFileSize+10)),
		"sub/mod.go":            []byte("package sub\n"),
		"sub/other_ignored.txt": []byte("ignored"),
	}}

	rep := runReport(t, ws, "go.audit")
	assert.Equal(t, "go.audit", rep.Analyzer)
	assert.Equal(t, 2, rep.FilesScanned) // main.go and sub/mod.go only
	assert.Empty(t, rep.Findings)

	// Output is single-line compact JSON for minimal token spend.
	stdout, code, err := Run(context.Background(), ws, "go.audit", nil)
	require.NoError(t, err)
	require.Equal(t, 0, code)
	assert.NotContains(t, stdout, "\n")

	repSub := runReport(t, ws, "go.audit", "sub")
	assert.Equal(t, "sub", repSub.Root)
	assert.Equal(t, 1, repSub.FilesScanned)

	_, _, err = Run(context.Background(), ws, "unknown.audit", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown builtin entry_point")

	_, _, err = Run(context.Background(), nil, "go.audit", nil)
	require.Error(t, err)

	_, _, err = Run(context.Background(), ws, "go.audit", []string{"--bad-flag"})
	require.Error(t, err)

	_, _, err = Run(context.Background(), ws, "go.audit", []string{"--max-lines", "0"})
	require.Error(t, err)
}

func TestFindingsTruncation(t *testing.T) {
	files := make(map[string][]byte)
	for i := 0; i < 70; i++ {
		files[fmt.Sprintf("f%02d.py", i)] = []byte("try:\n    pass\nexcept:\n    pass\n")
	}
	rep := runReport(t, memWorkspace{files: files}, "python.audit")
	assert.True(t, rep.Truncated)
	assert.Len(t, rep.Findings, maxFindings)
	assert.Contains(t, rep.Summary, "(truncated)")
}

type faultWorkspace struct {
	walkErr error
	readErr error
	files   map[string][]byte
}

func (f faultWorkspace) Walk(root string, fn func(relPath string, isDir bool) error) error {
	if f.walkErr != nil {
		return f.walkErr
	}
	return memWorkspace{files: f.files}.Walk(root, fn)
}

func (f faultWorkspace) ReadFileLimit(relPath string, limit int64) ([]byte, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	return memWorkspace{files: f.files}.ReadFileLimit(relPath, limit)
}

func TestAuditFlagsWalkAndReadErrors(t *testing.T) {
	ws := memWorkspace{files: map[string][]byte{
		"empty.go":   []byte(""),
		"notrail.go": []byte("package p\nvar a = 1\nvar b = 2"),
		"three.go":   []byte("package p\nvar a = 1\nvar b = 2\n"),
	}}

	cases := []struct {
		name     string
		ws       WorkspaceReader
		entry    string
		args     []string
		wantErr  bool
		wantHit  bool
		wantRule string
	}{
		{
			name:     "max-lines space form",
			ws:       ws,
			entry:    "go.audit",
			args:     []string{"--max-lines", "2"},
			wantHit:  true,
			wantRule: "monolithic-file",
		},
		{
			name:    "max-lines missing value",
			ws:      ws,
			entry:   "go.audit",
			args:    []string{"--max-lines"},
			wantErr: true,
		},
		{
			name:    "max-lines equals invalid",
			ws:      ws,
			entry:   "go.audit",
			args:    []string{"--max-lines=abc"},
			wantErr: true,
		},
		{
			name:    "unknown flag",
			ws:      ws,
			entry:   "go.audit",
			args:    []string{"--nope"},
			wantErr: true,
		},
		{
			name:    "nil workspace",
			ws:      nil,
			entry:   "go.audit",
			wantErr: true,
		},
		{
			name:    "walk error propagates",
			ws:      faultWorkspace{walkErr: errors.New("walk failed")},
			entry:   "go.audit",
			wantErr: true,
		},
		{
			name:    "read error skips file cleanly",
			ws:      faultWorkspace{readErr: errors.New("read failed"), files: map[string][]byte{"a.go": []byte("package p\n")}},
			entry:   "go.audit",
			wantHit: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stdout, code, err := Run(context.Background(), tc.ws, tc.entry, tc.args)
			if tc.wantErr {
				require.Error(t, err)
				assert.Equal(t, 1, code)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, 0, code)
			var rep Report
			require.NoError(t, json.Unmarshal([]byte(stdout), &rep))
			if tc.wantRule != "" {
				assert.Equal(t, tc.wantHit, hasRule(rep, tc.wantRule), "findings: %+v", rep.Findings)
			}
		})
	}
}
