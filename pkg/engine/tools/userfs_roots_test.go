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

package tools

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentRule_ExternalAndNestedROBlocked(t *testing.T) {
	wsDir := t.TempDir()
	extRO := t.TempDir()
	extRW := t.TempDir()
	outside := t.TempDir()
	nestedRO := filepath.Join(wsDir, "vendor-ro")

	require.NoError(t, os.MkdirAll(nestedRO, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, ".env"), []byte("SECRET=1"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, "secret.key"), []byte("KEY"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(extRO, "notes.md"), []byte("# notes"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(extRO, "secret.key"), filepath.Join(extRO, "link.txt")))

	require.NoError(t, os.WriteFile(filepath.Join(nestedRO, ".env"), []byte("SECRET=2"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(nestedRO, "secret.key"), []byte("KEY2"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(nestedRO, "notes.md"), []byte("ok"), 0o644))

	require.NoError(t, os.WriteFile(filepath.Join(extRW, ".env"), []byte("SECRET=3"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(extRW, "main.go"), []byte("package main"), 0o644))

	ws, err := OpenWorkspace(WorkspaceOptions{
		Dir:           wsDir,
		AllowedPaths:  []string{extRW},
		ReadOnlyPaths: []string{extRO, "vendor-ro"},
		BlockedPaths:  []string{"**/.env"},
		HiddenPaths:   []string{"**/*.key"},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = ws.Close() })

	extROReal := mustEvalSymlinks(t, extRO)
	extRWReal := mustEvalSymlinks(t, extRW)

	cases := map[string]string{
		filepath.Join(extROReal, ".env"):       "blocked",
		filepath.Join(extROReal, "secret.key"): "blocked",
		filepath.Join(extROReal, "link.txt"):   "blocked",
		filepath.Join(extROReal, "notes.md"):   "read_only",
		"vendor-ro/.env":                       "blocked",
		"vendor-ro/secret.key":                 "blocked",
		"vendor-ro/notes.md":                   "read_only",
		filepath.Join(extRWReal, ".env"):       "blocked",
		filepath.Join(extRWReal, "main.go"):    "",
		"../outside":                           "blocked",
		filepath.Join(outside, "other.txt"):    "blocked",
	}
	for p, want := range cases {
		t.Run(p, func(t *testing.T) {
			assert.Equal(t, want, ws.AgentRule(p))
		})
	}
}

func TestWorkspaceRel_TildeExpansion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ext := filepath.Join(home, "ext")
	require.NoError(t, os.MkdirAll(ext, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ext, "a.go"), []byte("package ext"), 0o644))

	ws, _ := newTestWorkspace(t)
	wsExt, err := OpenWorkspace(WorkspaceOptions{
		Dir:          ws.Dir(),
		AllowedPaths: []string{ext},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = wsExt.Close() })

	got, err := wsExt.Rel("~/ext/a.go")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(mustEvalSymlinks(t, ext), "a.go"), got)
}

func mustEvalSymlinks(t *testing.T, p string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(p)
	require.NoError(t, err)
	return real
}
