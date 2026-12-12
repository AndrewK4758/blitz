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
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHomeWorkspace(t *testing.T) {
	prefix := t.TempDir()
	assert.Equal(t, filepath.Join(prefix, "home"), HomeWorkspace(prefix))
	assert.Equal(t, filepath.Join(prefix, "workers"), UserWorkersDir(prefix))
	assert.Equal(t, filepath.Join(prefix, "evals"), UserEvalsDir(prefix))
	assert.False(t, IsHomeWorkspace(prefix, HomeWorkspace(prefix)+"-not"))

	home, err := EnsureHomeWorkspace(prefix)
	require.NoError(t, err)
	info, err := os.Stat(home)
	require.NoError(t, err)
	assert.True(t, info.IsDir())

	tests := []struct {
		name string
		dir  string
		want bool
	}{
		{"as made", home, true},
		{"as named", HomeWorkspace(prefix), true},
		{"with a trailing separator", HomeWorkspace(prefix) + string(filepath.Separator), true},
		{"another folder", t.TempDir(), false},
		{"empty", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsHomeWorkspace(prefix, tt.dir))
		})
	}
}

// Implements: DESK-10, DSK-124
func TestScratchWorkspace(t *testing.T) {
	prefix := t.TempDir()
	want := filepath.Join(prefix, "scratch-workspace")
	assert.Equal(t, want, ScratchWorkspace(prefix))
	assert.True(t, IsScratchWorkspace(prefix, want))
	assert.False(t, IsScratchWorkspace(prefix, "relative/scratch-workspace"))
	assert.False(t, IsScratchWorkspace(prefix, t.TempDir()))

	dir, err := EnsureScratchWorkspace(prefix)
	require.NoError(t, err)
	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.True(t, info.IsDir())
	assert.True(t, IsScratchWorkspace(prefix, dir))

	// Error and fallback branches in home.go.
	blocker := filepath.Join(t.TempDir(), "blocker")
	require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))
	_, err = EnsureScratchWorkspace(blocker)
	assert.Error(t, err)
	assert.False(t, sameDir("", dir))
	assert.False(t, sameDir(dir, ""))
	assert.True(t, sameDir("/nonexistent-parent-a/b/c", "/nonexistent-parent-a/b/c"))
	assert.False(t, sameDir("/nonexistent-parent-a/b/c", "/nonexistent-parent-a/b/d"))
}
