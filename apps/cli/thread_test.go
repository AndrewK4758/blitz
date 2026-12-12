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
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Implements: SRV-08

func TestThreadCLIStartSendShowList(t *testing.T) {
	newControlledModel(t, isolate(t))
	startService(t)
	ws := t.TempDir()

	// 1. Start a new thread with a title and --json.
	out, err := runCLI(t, "-d", ws, "thread", "start", "--title", "CLI Thread", "--json")
	require.NoError(t, err, out)
	var started threadRecord
	require.NoError(t, json.Unmarshal([]byte(out), &started))
	require.NotEmpty(t, started.ID)
	assert.Equal(t, "CLI Thread", started.Title)

	// 2. Send a prompt with --wait and --json.
	out, err = runCLI(t, "-d", ws, "thread", "send", "--wait", "--json", started.ID, "say", "hi")
	require.NoError(t, err, out)
	var sent threadSendResult
	require.NoError(t, json.Unmarshal([]byte(out), &sent))
	assert.Equal(t, started.ID, sent.SessionID)
	assert.Equal(t, "done", sent.Status)
	assert.Equal(t, "done", sent.Output)

	// 3. Send a prompt with --wait (plain text output).
	out, err = runCLI(t, "-d", ws, "thread", "send", "--wait", started.ID, "again")
	require.NoError(t, err, out)
	assert.Contains(t, out, "done")

	// 4. Send a prompt without --wait (background run).
	out, err = runCLI(t, "-d", ws, "thread", "send", "--json", started.ID, "async", "task")
	require.NoError(t, err, out)
	var bg threadSendResult
	require.NoError(t, json.Unmarshal([]byte(out), &bg))
	assert.Equal(t, started.ID, bg.SessionID)
	assert.NotEmpty(t, bg.RunID)

	// Wait for the background run to settle so subsequent show sees clean state.
	_, _ = runCLI(t, "runs", "logs", "-f", bg.RunID)

	// 5. Show the thread (text and JSON).
	out, err = runCLI(t, "-d", ws, "thread", "show", started.ID)
	require.NoError(t, err, out)
	assert.Contains(t, out, started.ID)
	assert.Contains(t, out, "CLI Thread")
	assert.Contains(t, out, "say hi")

	out, err = runCLI(t, "-d", ws, "thread", "show", "--limit", "2", "--json", started.ID)
	require.NoError(t, err, out)
	var shown threadRecord
	require.NoError(t, json.Unmarshal([]byte(out), &shown))
	assert.Equal(t, started.ID, shown.ID)
	assert.Len(t, shown.Messages, 2)

	// 6. List threads (text and JSON).
	out, err = runCLI(t, "-d", ws, "thread", "list")
	require.NoError(t, err, out)
	assert.Contains(t, out, started.ID)
	assert.Contains(t, out, "CLI Thread")

	out, err = runCLI(t, "-d", ws, "thread", "list", "--json")
	require.NoError(t, err, out)
	var listed []threadRecord
	require.NoError(t, json.Unmarshal([]byte(out), &listed))
	require.NotEmpty(t, listed)
	assert.Equal(t, started.ID, listed[0].ID)

	// 7. Unknown thread fails with exitUsage.
	_, err = runCLI(t, "-d", ws, "thread", "show", "nonexistent-thread")
	assert.Equal(t, exitUsage, exitCodeFor(err))
}

func TestThreadRecordOfNil(t *testing.T) {
	assert.Equal(t, threadRecord{}, threadRecordOf(nil, true))
}

func TestThreadCLIEdgeCases(t *testing.T) {
	model := newControlledModel(t, isolate(t))
	startService(t)
	ws := t.TempDir()

	// Empty workspace: list prints none, show without args returns exitUsage.
	out, err := runCLI(t, "-d", ws, "thread", "list")
	require.NoError(t, err, out)
	assert.NotEmpty(t, out)

	_, err = runCLI(t, "-d", ws, "thread", "show")
	assert.Equal(t, exitUsage, exitCodeFor(err))

	// Start a thread without --json (plain text output).
	out, err = runCLI(t, "-d", ws, "thread", "start")
	require.NoError(t, err, out)
	assert.NotEmpty(t, out)

	// Show active session (no args) when it has 0 messages.
	out, err = runCLI(t, "-d", ws, "thread", "show")
	require.NoError(t, err, out)
	assert.NotEmpty(t, out)

	// Get active session ID via --json.
	out, err = runCLI(t, "-d", ws, "thread", "show", "--json")
	require.NoError(t, err, out)
	var active threadRecord
	require.NoError(t, json.Unmarshal([]byte(out), &active))
	require.NotEmpty(t, active.ID)
	sid := active.ID

	// Table-driven error and edge cases for thread commands.
	badDir := filepath.Join(t.TempDir(), "missing")
	cases := []struct {
		name     string
		args     []string
		stdin    string
		fail     bool
		wantCode int
		wantErr  bool
	}{
		{
			name:     "empty prompt",
			args:     []string{"-d", ws, "thread", "send", sid, "   "},
			wantCode: exitUsage,
			wantErr:  true,
		},
		{
			name:     "empty stdin prompt",
			args:     []string{"-d", ws, "thread", "send", sid, "-"},
			stdin:    "   \n",
			wantCode: exitUsage,
			wantErr:  true,
		},
		{
			name:    "stdin prompt background plain text",
			args:    []string{"-d", ws, "thread", "send", sid, "-"},
			stdin:   "hello from stdin",
			wantErr: false,
		},
		{
			name:    "wait model failure plain text",
			args:    []string{"-d", ws, "thread", "send", "--wait", sid, "fail", "plain"},
			fail:    true,
			wantErr: true,
		},
		{
			name:    "wait model failure json",
			args:    []string{"-d", ws, "thread", "send", "--wait", "--json", sid, "fail", "json"},
			fail:    true,
			wantErr: true,
		},
		{
			name:     "thread start bad dir",
			args:     []string{"-d", badDir, "thread", "start"},
			wantCode: exitUsage,
			wantErr:  true,
		},
		{
			name:     "thread send bad dir",
			args:     []string{"-d", badDir, "thread", "send", sid, "hi"},
			wantCode: exitUsage,
			wantErr:  true,
		},
		{
			name:     "thread show bad dir",
			args:     []string{"-d", badDir, "thread", "show"},
			wantCode: exitUsage,
			wantErr:  true,
		},
		{
			name:     "thread list bad dir",
			args:     []string{"-d", badDir, "thread", "list"},
			wantCode: exitUsage,
			wantErr:  true,
		},
		{
			name:    "thread start worktree non-git fails",
			args:    []string{"-d", ws, "thread", "start", "--worktree"},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			model.fail.Store(tc.fail)
			root := newRootCommand()
			var stdout, stderr bytes.Buffer
			root.SetOut(&stdout)
			root.SetErr(&stderr)
			if tc.stdin != "" {
				root.SetIn(strings.NewReader(tc.stdin))
			}
			root.SetArgs(tc.args)
			err := root.Execute()
			if tc.wantErr {
				require.Error(t, err)
				if tc.wantCode != 0 {
					assert.Equal(t, tc.wantCode, exitCodeFor(err))
				}
			} else {
				require.NoError(t, err, stdout.String()+stderr.String())
			}
		})
	}
	model.fail.Store(false)

	// Send one synchronous turn so the thread is persisted and listed.
	out, err = runCLI(t, "-d", ws, "thread", "send", "--wait", sid, "persist", "me")
	require.NoError(t, err, out)

	// List --all --json returns the thread now that it has messages.
	out, err = runCLI(t, "-d", ws, "thread", "list", "--all", "--json")
	require.NoError(t, err, out)
	var allListed []threadRecord
	require.NoError(t, json.Unmarshal([]byte(out), &allListed))
	require.NotEmpty(t, allListed)

	// Worktree thread start & show in a git repo.
	gitWS := t.TempDir()
	for _, argv := range [][]string{
		{"init"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Test"},
	} {
		cmd := exec.Command("git", argv...)
		cmd.Dir = gitWS
		require.NoError(t, cmd.Run())
	}
	require.NoError(t, os.WriteFile(filepath.Join(gitWS, "README.md"), []byte("hi\n"), 0o644))
	for _, argv := range [][]string{
		{"add", "README.md"},
		{"commit", "-m", "init"},
	} {
		cmd := exec.Command("git", argv...)
		cmd.Dir = gitWS
		require.NoError(t, cmd.Run())
	}
	out, err = runCLI(t, "-d", gitWS, "thread", "start", "--worktree")
	require.NoError(t, err, out)
	assert.NotEmpty(t, out)

	out, err = runCLI(t, "-d", gitWS, "thread", "start", "--worktree", "--json")
	require.NoError(t, err, out)
	var wt threadRecord
	require.NoError(t, json.Unmarshal([]byte(out), &wt))
	require.NotEmpty(t, wt.WorktreePath)
	out, err = runCLI(t, "-d", wt.WorktreePath, "thread", "show")
	require.NoError(t, err, out)
	assert.NotEmpty(t, out)
}
