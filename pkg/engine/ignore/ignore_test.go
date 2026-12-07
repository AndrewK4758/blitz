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

package ignore

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsCacheOrClutterDir(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{".git", true},
		{".hg", true},
		{".svn", true},
		{".blitz", true},
		{"node_modules", true},
		{".pnpm-store", true},
		{".yarn", true},
		{".npm", true},
		{"bower_components", true},
		{"vendor", true},
		{"Pods", true},
		{".venv", true},
		{"venv", true},
		{"env", true},
		{".virtualenv", true},
		{".conda", true},
		{".tox", true},
		{".nox", true},
		{".eggs", true},
		{".bundle", true},
		{"mypkg.egg-info", true},
		{"bazel-blitz", true},
		{"bazel-out", true},
		{".bazelbsp", true},
		{"target", true},
		{"dist", true},
		{"build", true},
		{"out", true},
		{"zig-out", true},
		{".zig-cache", true},
		{"DerivedData", true},
		{"CMakeFiles", true},
		{"_build", true},
		{".build", true},
		{"coverage", true},
		{"htmlcov", true},
		{"storybook-static", true},
		{"__pycache__", true},
		{".cache", true},
		{".cache-loader", true},
		{".pytest_cache", true},
		{".mypy_cache", true},
		{".ruff_cache", true},
		{".hypothesis", true},
		{".ipynb_checkpoints", true},
		{".gradle", true},
		{".next", true},
		{".nuxt", true},
		{".svelte-kit", true},
		{".angular", true},
		{".vite", true},
		{".turbo", true},
		{".parcel-cache", true},
		{".nx", true},
		{".eslintcache", true},
		{".rollup.cache", true},
		{".webpack", true},
		{".terraform", true},
		{".terragrunt-cache", true},
		{".direnv", true},
		{".devenv", true},
		{".sass-cache", true},
		{"logs", true},
		{"traces", true},
		{"test-results", true},
		{"playwright-report", true},
		{"blob-report", true},
		{"src", false},
		{"pkg", false},
		{"apps", false},
		{".agents", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, IsCacheOrClutterDir(tc.name))
		})
	}
}

func TestIsCacheOrClutterPath(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{".pnpm-store/v3/files/00/abc", true},
		{"bazel-blitz/external/rules_go/BUILD.bazel", true},
		{".agents/scratch", true},
		{".agents/scratch/tmp.go", true},
		{"./.agents/scratch/notes.md", true},
		{`.agents\scratch\tmp.go`, true},
		{"apps/web/node_modules/react/index.js", true},
		{"pkg/engine/ignore/ignore.go", false},
		{".agents/specs/spec_001.md", false},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			assert.Equal(t, tc.want, IsCacheOrClutterPath(tc.path))
		})
	}
}

func TestIsTraceOrLogFile(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{"app.log", true},
		{"APP.LOG", true},
		{"var/log/app.log.1", true},
		{"var/log/app.log.gz", true},
		{"nohup.out", true},
		{"cpu.pprof", true},
		{"mem.memprofile", true},
		{"run.trace", true},
		{"net.har", true},
		{"capture.pcap", true},
		{"capture.pcapng", true},
		{"perf.perf", true},
		{"heap.heapsnapshot", true},
		{"coverage.dat", true},
		{"lcov.info", true},
		{"app.lcov", true},
		{".coverage", true},
		{"pkg/engine/files.go", false},
		{"README.md", false},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			assert.Equal(t, tc.want, IsTraceOrLogFile(tc.path))
		})
	}
}

func TestIsDataFile(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{"events.jsonl", true},
		{"data.parquet", true},
		{"users.sqlite", true},
		{"users.sqlite3", true},
		{"app.db", true},
		{"app.db-wal", true},
		{"metrics.csv", true},
		{"METRICS.CSV", true},
		{"archive.tar", true},
		{"bundle.zip", true},
		{"weights.npy", true},
		{"report.xlsx", true},
		{"pkg/engine/files.go", false},
		{"config.json", false},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			assert.Equal(t, tc.want, IsDataFile(tc.path))
		})
	}
}

func TestIsGeneratedOrLockFile(t *testing.T) {
	tests := []struct {
		name string
		path string
		head string
		want bool
	}{
		{"pb.go", "proto/api.pb.go", "", true},
		{"_pb.go", "proto/api_pb.go", "", true},
		{"pb.ts", "proto/api.pb.ts", "", true},
		{"_pb.ts", "proto/api_pb.ts", "", true},
		{"min.js", "web/app.min.js", "", true},
		{"min.css", "web/app.min.css", "", true},
		{"js.map", "web/app.js.map", "", true},
		{"css.map", "web/app.css.map", "", true},
		{"lock", "Cargo.lock", "", true},
		{"package-lock", "package-lock.json", "", true},
		{"pnpm-lock", "pnpm-lock.yaml", "", true},
		{"go.sum", "go.sum", "", true},
		{"module.bazel.lock", "MODULE.bazel.lock", "", true},
		{"notices", "THIRD_PARTY_NOTICES", "", true},
		{"code generated header", "pkg/gen/foo.go", "// Code generated by protoc-gen-go. DO NOT EDIT.\npackage gen", true},
		{"hand-written comment", "pkg/foo/bar.go", "// Package foo handles requests.\npackage foo", false},
		{"normal source", "pkg/engine/ignore/ignore.go", "package ignore", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, IsGeneratedOrLockFile(tc.path, tc.head))
		})
	}
}

func TestSkipForGraph(t *testing.T) {
	assert.True(t, SkipForGraph("node_modules/a/b.js", ""))
	assert.True(t, SkipForGraph("logs/app.log", ""))
	assert.True(t, SkipForGraph("data/events.jsonl", ""))
	assert.True(t, SkipForGraph("pkg/gen.go", "// Code generated by tool. DO NOT EDIT.\n"))
	assert.False(t, SkipForGraph("pkg/engine/ignore/ignore.go", "package ignore\n"))
}
