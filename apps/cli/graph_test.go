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
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseGraphArgs(t *testing.T) {
	cases := []struct {
		name    string
		opts    graphOptions
		args    []string
		want    api.GraphQuery
		wantErr bool
	}{
		{
			name: "default overview",
			args: nil,
			want: api.GraphQuery{Operation: "overview"},
		},
		{
			name: "explicit overview",
			args: []string{"overview"},
			want: api.GraphQuery{Operation: "overview"},
		},
		{
			name: "explicit query",
			opts: graphOptions{mode: "dfs", depth: 3, budget: 1500},
			args: []string{"query", "auth", "token"},
			want: api.GraphQuery{Operation: "query", Query: "auth token", Mode: "dfs", Depth: 3, TokenBudget: 1500},
		},
		{
			name: "shorthand query",
			args: []string{"HandleLogin"},
			want: api.GraphQuery{Operation: "query", Query: "HandleLogin"},
		},
		{
			name: "neighbors with relation",
			opts: graphOptions{relation: "calls"},
			args: []string{"neighbors", "Open"},
			want: api.GraphQuery{Operation: "neighbors", Query: "Open", Relation: "calls"},
		},
		{
			name: "path with positional target",
			args: []string{"path", "SourceFn", "TargetFn"},
			want: api.GraphQuery{Operation: "path", Query: "SourceFn", Target: "TargetFn"},
		},
		{
			name: "path with --target flag",
			opts: graphOptions{target: "TargetFn"},
			args: []string{"path", "SourceFn"},
			want: api.GraphQuery{Operation: "path", Query: "SourceFn", Target: "TargetFn"},
		},
		{
			name: "community id",
			args: []string{"community", "2"},
			want: api.GraphQuery{Operation: "community", CommunityID: 2},
		},
		{
			name:    "invalid community id",
			args:    []string{"community", "abc"},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseGraphArgs(tc.opts, tc.args)
			if tc.wantErr {
				assert.Equal(t, exitUsage, exitCodeFor(err))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestGraphCommand(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "auth.go"), []byte("package auth\nfunc HandleZeppelin() {}\n"), 0o644))

	out, err := runCLI(t, "-d", dir, "graph", "--json", "overview")
	require.NoError(t, err, out)
	var res api.GraphResult
	require.NoError(t, json.Unmarshal([]byte(out), &res), out)
	assert.Equal(t, "overview", res.Operation)
	assert.NotNil(t, res.Stats)
	assert.Greater(t, res.Stats.Nodes, 0)

	out, err = runCLI(t, "-d", dir, "graph", "query", "HandleZeppelin")
	require.NoError(t, err, out)
	assert.Contains(t, out, "HandleZeppelin")
}

func TestGraphCommandOff(t *testing.T) {
	home := isolate(t)
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".blitz"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".blitz", ".env.toml"), []byte("[search]\ngraph = false\n"), 0o600))
	dir := t.TempDir()
	_, err := runCLI(t, "-d", dir, "graph", "overview")
	assert.ErrorIs(t, err, api.ErrGraphDisabled)
}
