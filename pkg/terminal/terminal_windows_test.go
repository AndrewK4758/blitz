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

package terminal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// winOpen opens a terminal running shell (the default when "").
func winOpen(t *testing.T, m *Manager, shell string) *Terminal {
	t.Helper()
	term, err := m.Open(Options{Dir: t.TempDir(), Shell: shell, Cols: 100, Rows: 30, Version: "test"})
	require.NoError(t, err)
	return term
}

// cmdExe is cmd's path.
func cmdExe() string { return filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe") }

// A Windows terminal runs its shell in a pseudo console: what's typed
// runs, its output comes back, and the shell's exit code is kept (TRM-50).
func TestWindowsTerminalRunsAShell(t *testing.T) {
	m := NewManager(0, 0)
	defer m.CloseAll()
	term := winOpen(t, m, cmdExe())
	assert.Equal(t, cmdExe(), term.Info().Shell)
	require.NoError(t, term.Write([]byte("echo blitz-%TERM_PROGRAM%\r")))
	until(t, term, "blitz-Blitz")
	require.NoError(t, term.Resize(120, 40))
	require.NoError(t, term.Write([]byte("exit 7\r")))
	select {
	case <-term.Done():
	case <-time.After(30 * time.Second):
		t.Fatal("the shell didn't exit")
	}
	assert.True(t, term.Info().Exited)
	assert.Equal(t, 7, term.Info().ExitCode)
}

// The default shell is PowerShell, and it takes commands.
func TestWindowsTerminalDefaultsToPowerShell(t *testing.T) {
	shell := LoginShell()
	base := strings.ToLower(filepath.Base(shell))
	require.Contains(t, []string{"pwsh.exe", "powershell.exe"}, base, shell)
	assert.Equal(t, []string{"-NoLogo"}, defaultArgs(shell))
	m := NewManager(0, 0)
	defer m.CloseAll()
	term := winOpen(t, m, "")
	assert.Equal(t, shell, term.Info().Shell)
	require.NoError(t, term.Write([]byte("Write-Output ('ps-' + (6*7))\r")))
	until(t, term, "ps-42")
}

// Closing a terminal ends its shell and what the shell started, promptly.
func TestWindowsTerminalCloseEndsTheShell(t *testing.T) {
	m := NewManager(0, 0)
	term := winOpen(t, m, cmdExe())
	// A child that would outlive the shell, were it not in its job.
	require.NoError(t, term.Write([]byte("start /b ping -n 600 127.0.0.1 > nul\r")))
	require.NoError(t, term.Write([]byte("echo started\r")))
	until(t, term, "started")
	began := time.Now()
	require.NoError(t, m.Close(term.Info().ID))
	assert.Less(t, time.Since(began), 15*time.Second)
	select {
	case <-term.Done():
	default:
		t.Fatal("closed, but not done")
	}
	assert.Equal(t, 0, m.Running())
}

// The environment block is sorted by name and keeps a name's last value.
func TestWindowsEnvBlock(t *testing.T) {
	b, err := envBlock([]string{"b=2", "A=1", "B=3", "=C:=C:\\x"})
	require.NoError(t, err)
	var parts []string
	for _, s := range strings.Split(string(utf16Decode(b)), "\x00") {
		if s != "" {
			parts = append(parts, s)
		}
	}
	assert.Equal(t, []string{"=C:=C:\\x", "A=1", "B=3"}, parts)
	assert.Equal(t, []uint16{0, 0}, b[len(b)-2:])
	empty, err := envBlock(nil)
	require.NoError(t, err)
	assert.Equal(t, []uint16{0, 0}, empty)
}

func utf16Decode(b []uint16) []rune {
	out := make([]rune, len(b))
	for i, c := range b {
		out[i] = rune(c)
	}
	return out
}
