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

//go:build windows

package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

// outsideDir is a directory the sandbox doesn't let commands write in:
// in the home folder, not the temporary one (which is writable).
func outsideDir(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	d, err := os.MkdirTemp(home, "blitz-sandbox-test-")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// The sandbox lets commands write in the workspace and nowhere else, not
// even in its read-only folders; deleting counts as writing; reading
// anywhere still works.
func TestWindowsSandboxConfinesWrites(t *testing.T) {
	ws, outside := t.TempDir(), outsideDir(t)
	ro := filepath.Join(ws, "ro")
	require.NoError(t, os.Mkdir(ro, 0o755))
	keep := filepath.Join(outside, "keep.txt")
	require.NoError(t, os.WriteFile(keep, []byte("kept"), 0o644))

	osb, err := NewOSSandbox(OSSandboxSpec{Mode: SandboxRequired, WritableDirs: []string{ws}, ReadOnlyDirs: []string{ro}})
	require.NoError(t, err)
	require.True(t, osb.Active(), osb.Status())
	assert.Contains(t, osb.Status(), sandboxLimits)
	ps := realPowerShell(t)
	env := &ExecEnv{Sandbox: osb, Dir: ws, Shell: ps}
	run := func(command string) (string, int) {
		t.Helper()
		cmd, err := env.shellCommand(t.Context(), command)
		require.NoError(t, err)
		cmd.Dir = ws
		out, _ := cmd.CombinedOutput()
		return string(out), cmd.ProcessState.ExitCode()
	}
	q := func(p string) string { return "'" + strings.ReplaceAll(p, "'", "''") + "'" }

	out, code := run("Set-Content -Path " + q(filepath.Join(ws, "a.txt")) + " -Value hi; New-Item -ItemType Directory " + q(filepath.Join(ws, "sub")) + " | Out-Null; Set-Content -Path " + q(filepath.Join(ws, "sub", "b.txt")) + " -Value hi")
	require.Equal(t, 0, code, out)
	assert.FileExists(t, filepath.Join(ws, "sub", "b.txt"))

	out, code = run("cmd /c \"echo native> " + filepath.Join(ws, "c.txt") + "\"")
	assert.Equal(t, 0, code, out)
	assert.FileExists(t, filepath.Join(ws, "c.txt"), "native programs write in the workspace too")

	out, code = run("Set-Content -Path " + q(filepath.Join(outside, "x.txt")) + " -Value no")
	assert.NotEqual(t, 0, code, out)
	assert.NoFileExists(t, filepath.Join(outside, "x.txt"), "written outside the workspace")

	out, code = run("Remove-Item -Force " + q(keep))
	assert.NotEqual(t, 0, code, out)
	assert.FileExists(t, keep, "deleted outside the workspace")

	out, code = run("Set-Content -Path " + q(filepath.Join(ro, "y.txt")) + " -Value no")
	assert.NotEqual(t, 0, code, out)
	assert.NoFileExists(t, filepath.Join(ro, "y.txt"), "written in a read-only folder")

	out, code = run("Get-Content " + q(keep))
	assert.Equal(t, 0, code, out)
	assert.Contains(t, out, "kept", "reading is not limited")
}

// The sandbox's ACL entries are made once: opening it again finds them.
func TestWindowsSandboxACEsAreKept(t *testing.T) {
	ws := t.TempDir()
	sid, err := sandboxSID()
	require.NoError(t, err)
	_, err = NewOSSandbox(OSSandboxSpec{Mode: SandboxRequired, WritableDirs: []string{ws}})
	require.NoError(t, err)
	again, err := sandboxSID()
	require.NoError(t, err)
	assert.True(t, sid.Equals(again), "the same SID")
	require.NoError(t, ensureACE(ws, sid, windows.GRANT_ACCESS))
}

// Windows' writable folders outside the workspace are the temporary one
// and the tools' caches, which exist once asked for.
func TestWindowsWritableDirs(t *testing.T) {
	dirs := DefaultShellWritableDirs()
	require.NotEmpty(t, dirs)
	local := os.Getenv("LOCALAPPDATA")
	for _, d := range dirs {
		assert.NotEqual(t, strings.ToLower(filepath.Clean(local)), strings.ToLower(filepath.Clean(d)), "not all of LOCALAPPDATA")
	}
	assert.DirExists(t, filepath.Join(local, "go-build"))
}

// Commands run in PowerShell by default here.
func TestWindowsDefaultShellIsPowerShell(t *testing.T) {
	sh, err := ResolveCommandShell("")
	require.NoError(t, err)
	assert.Equal(t, ShellPowerShell, sh.Kind)
}
