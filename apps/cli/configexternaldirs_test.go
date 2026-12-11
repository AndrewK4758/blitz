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

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/retail-cortex/blitz/pkg/client"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/service/servicetest"
	"github.com/retail-cortex/blitz/pkg/socket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCLIExternalDirsOffline(t *testing.T) {
	cfgDir := t.TempDir()
	ws := t.TempDir()
	extA := t.TempDir()
	extB := t.TempDir()

	out, err := runBlitz(t, "-c", cfgDir, "-d", ws, "config", "external-dirs", "list")
	require.NoError(t, err, out)
	assert.Contains(t, out, "No external")

	out, err = runBlitz(t, "-c", cfgDir, "-d", ws, "config", "external-dirs", "add", extA)
	require.NoError(t, err, out)
	assert.Contains(t, out, extA)
	assert.Contains(t, out, "ro")

	out, err = runBlitz(t, "-c", cfgDir, "-d", ws, "config", "external-dirs", "add", "--mode", "rw", "--files-only", extB)
	require.NoError(t, err, out)
	assert.Contains(t, out, "rw")
	assert.Contains(t, out, "files-only")

	out, err = runBlitz(t, "-c", cfgDir, "-d", ws, "config", "external-dirs", "list", "--json")
	require.NoError(t, err, out)
	var listed client.ExternalDirsList
	require.NoError(t, json.Unmarshal([]byte(out), &listed))
	require.Len(t, listed.Dirs, 2)
	byPath := map[string]client.ExternalDir{}
	for _, d := range listed.Dirs {
		byPath[d.Path] = d
	}
	assert.True(t, byPath[config.CanonicalSandboxPath(ws, extA)].IncludeContext)
	assert.False(t, byPath[config.CanonicalSandboxPath(ws, extB)].IncludeContext)

	out, err = runBlitz(t, "-c", cfgDir, "-d", ws, "config", "external-dirs", "set-context", extB, "true")
	require.NoError(t, err, out)
	assert.Contains(t, out, "context")

	out, err = runBlitz(t, "-c", cfgDir, "-d", ws, "config", "external-dirs", "set-context", extB, "false")
	require.NoError(t, err, out)
	assert.Contains(t, out, "files-only")

	out, err = runBlitz(t, "-c", cfgDir, "-d", ws, "config", "external-dirs", "list")
	require.NoError(t, err, out)
	assert.Contains(t, out, "files-only")

	_, err = runBlitz(t, "-c", cfgDir, "-d", ws, "config", "external-dirs", "set-context", extA, "maybe")
	require.Error(t, err)
	assert.Equal(t, exitUsage, exitCodeFor(err))

	out, err = runBlitz(t, "-c", cfgDir, "-d", ws, "config", "external-dirs", "set-mode", extA, "rw")
	require.NoError(t, err, out)
	assert.Contains(t, out, "rw")

	out, err = runBlitz(t, "-c", cfgDir, "-d", ws, "config", "external-dirs", "remove", extB)
	require.NoError(t, err, out)
	assert.Contains(t, out, extB)

	wcfg, err := config.LoadWorkspace(cfgDir, ws)
	require.NoError(t, err)
	assert.Equal(t, []string{config.CanonicalSandboxPath(ws, extA)}, wcfg.Sandbox.AllowedPaths)
	assert.Empty(t, wcfg.Sandbox.ReadOnlyPaths)

	_, err = runBlitz(t, "-c", cfgDir, "-d", ws, "config", "external-dirs", "add", "--mode", "bad", extB)
	require.Error(t, err)
	assert.Equal(t, exitUsage, exitCodeFor(err))

	_, err = runBlitz(t, "-c", cfgDir, "-d", ws, "config", "external-dirs", "set-mode", extA, "bogus")
	require.Error(t, err)
	assert.Equal(t, exitUsage, exitCodeFor(err))

	wsToml := filepath.Join(config.WorkspaceSettingsDir(cfgDir, ws), ".env.toml")
	require.NoError(t, os.WriteFile(wsToml, []byte("[sandbox\nbad"), 0o600))
	for _, args := range [][]string{
		{"list"},
		{"add", extB},
		{"set-mode", extA, "ro"},
		{"remove", extA},
	} {
		_, err = runBlitz(t, append([]string{"-c", cfgDir, "-d", ws, "config", "external-dirs"}, args...)...)
		require.Error(t, err)
	}
}

func testOSRoot(p string) string {
	for {
		parent := filepath.Dir(p)
		if parent == p {
			return p
		}
		p = parent
	}
}

func TestCLIExternalDirsOnlineService(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir, err := os.MkdirTemp("", "ced")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { servicetest.Run(ctx, sock); close(done) }()
	t.Cleanup(func() { cancel(); servicetest.Stopped(t, done, 20*time.Second) })
	for deadline := time.Now().Add(10 * time.Second); !socket.Running(sock); time.Sleep(20 * time.Millisecond) {
		require.False(t, time.Now().After(deadline), "service didn't start")
	}

	orig := externalDirsSocket
	externalDirsSocket = func(_ *globalFlags) (string, bool) { return sock, true }
	t.Cleanup(func() { externalDirsSocket = orig })

	ws := t.TempDir()
	ext := t.TempDir()

	// Add while workspace is closed -> succeeds and leaves closed.
	out, err := runBlitz(t, "-d", ws, "config", "external-dirs", "add", ext)
	require.NoError(t, err, out)

	// Open workspace via Attach, then mutate -> CLI prints reopened notice.
	_, err = client.Attach(ctx, sock, ws, nil)
	require.NoError(t, err)
	out, err = runBlitz(t, "-d", ws, "config", "external-dirs", "set-mode", ext, "rw")
	require.NoError(t, err, out)
	assert.Contains(t, out, "closed so the next turn")

	out, err = runBlitz(t, "-d", ws, "config", "external-dirs", "set-context", ext, "false")
	require.NoError(t, err, out)
	assert.NotContains(t, out, "closed so the next turn")

	out, err = runBlitz(t, "-d", ws, "config", "external-dirs", "list")
	require.NoError(t, err, out)
	assert.Contains(t, out, config.CanonicalSandboxPath(ws, ext))
	assert.Contains(t, out, "files-only")

	out, err = runBlitz(t, "-d", ws, "config", "external-dirs", "remove", ext)
	require.NoError(t, err, out)
	assert.Contains(t, out, ext)

	for _, args := range [][]string{
		{"add", testOSRoot(ws)},
		{"set-mode", ext, "ro"},
		{"remove", ext},
		{"list"},
	} {
		out, err = runBlitz(t, append([]string{"-d", ws, "config", "external-dirs"}, args...)...)
		if args[0] == "list" {
			require.NoError(t, err, out)
			assert.Contains(t, out, "No external")
		} else {
			require.Error(t, err)
		}
	}

	// Online add --mode rw --files-only and JSON output paths.
	out, err = runBlitz(t, "-d", ws, "config", "external-dirs", "add", "--mode", "rw", "--files-only", ext)
	require.NoError(t, err, out)
	assert.Contains(t, out, "files-only")
	out, err = runBlitz(t, "-d", ws, "config", "external-dirs", "list", "--json")
	require.NoError(t, err, out)
	assert.Contains(t, out, `"include_context": false`)

	_, err = runBlitz(t, "-d", ws, "config", "external-dirs", "set-context", filepath.Join(t.TempDir(), "unknown"), "false")
	require.Error(t, err)

	// Dead socket errors propagate cleanly across all online external-dirs subcommands.
	deadSock := filepath.Join(t.TempDir(), "dead.sock")
	externalDirsSocket = func(_ *globalFlags) (string, bool) { return deadSock, true }
	for _, args := range [][]string{
		{"list"},
		{"add", ext},
		{"set-mode", ext, "ro"},
		{"set-context", ext, "false"},
		{"remove", ext},
	} {
		_, err = runBlitz(t, append([]string{"-d", ws, "config", "external-dirs"}, args...)...)
		require.Error(t, err)
	}
}
