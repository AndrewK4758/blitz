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

// Package ignore defines canonical workspace exclusion rules for caches,
// dependencies, build outputs, traces, logs, data files, and generated or
// lock artifacts.
package ignore

import (
	"path"
	"strings"
)

var cacheOrClutterDirs = map[string]bool{
	// VCS / Blitz dirs
	".git":   true,
	".hg":    true,
	".svn":   true,
	".blitz": true,

	// Dependencies / virtualenvs
	"node_modules":     true,
	".pnpm-store":      true,
	".yarn":            true,
	".npm":             true,
	"bower_components": true,
	"vendor":           true,
	"Pods":             true,
	".venv":            true,
	"venv":             true,
	"env":              true,
	".virtualenv":      true,
	".conda":           true,
	".tox":             true,
	".nox":             true,
	".eggs":            true,
	".bundle":          true,

	// Build & Bazel outputs
	"target":           true,
	"dist":             true,
	"build":            true,
	"out":              true,
	"zig-out":          true,
	".zig-cache":       true,
	"DerivedData":      true,
	"CMakeFiles":       true,
	"_build":           true,
	".build":           true,
	"coverage":         true,
	"htmlcov":          true,
	"storybook-static": true,

	// Language/bundler/tool caches & runtime output dirs
	"__pycache__":        true,
	".cache":             true,
	".pytest_cache":      true,
	".mypy_cache":        true,
	".ruff_cache":        true,
	".hypothesis":        true,
	".ipynb_checkpoints": true,
	".gradle":            true,
	".next":              true,
	".nuxt":              true,
	".svelte-kit":        true,
	".angular":           true,
	".vite":              true,
	".turbo":             true,
	".parcel-cache":      true,
	".nx":                true,
	".eslintcache":       true,
	".rollup.cache":      true,
	".webpack":           true,
	".terraform":         true,
	".terragrunt-cache":  true,
	".direnv":            true,
	".devenv":            true,
	".sass-cache":        true,
	"logs":               true,
	"traces":             true,
	"test-results":       true,
	"playwright-report":  true,
	"blob-report":        true,
}

// IsCacheOrClutterDir reports whether name is a VCS, dependency, build output,
// cache, or runtime output directory.
func IsCacheOrClutterDir(name string) bool {
	if cacheOrClutterDirs[name] {
		return true
	}
	return strings.HasPrefix(name, "bazel-") ||
		strings.HasPrefix(name, ".bazel") ||
		strings.HasPrefix(name, ".cache") ||
		strings.HasSuffix(name, ".egg-info")
}

// IsCacheOrClutterPath reports whether relSlashPath contains any cache or
// clutter directory segment, or is under .agents/scratch.
func IsCacheOrClutterPath(relSlashPath string) bool {
	p := strings.ReplaceAll(relSlashPath, "\\", "/")
	p = strings.TrimPrefix(p, "./")
	if p == ".agents/scratch" || strings.HasPrefix(p, ".agents/scratch/") {
		return true
	}
	for _, seg := range strings.Split(p, "/") {
		if IsCacheOrClutterDir(seg) {
			return true
		}
	}
	return false
}

var traceOrLogExts = map[string]bool{
	".log":          true,
	".out":          true,
	".trace":        true,
	".pprof":        true,
	".prof":         true,
	".cpuprofile":   true,
	".memprofile":   true,
	".har":          true,
	".pcap":         true,
	".pcapng":       true,
	".perf":         true,
	".heapsnapshot": true,
	".lcov":         true,
	".coverage":     true,
}

// IsTraceOrLogFile reports whether relSlashPath is a log, trace, profile,
// packet capture, or coverage artifact.
func IsTraceOrLogFile(relSlashPath string) bool {
	p := strings.ReplaceAll(relSlashPath, "\\", "/")
	base := strings.ToLower(path.Base(p))
	if base == "coverage.dat" || base == "lcov.info" {
		return true
	}
	if strings.Contains(base, ".log.") {
		return true
	}
	return traceOrLogExts[path.Ext(base)]
}

var dataExts = map[string]bool{
	".csv":     true,
	".tsv":     true,
	".tab":     true,
	".parquet": true,
	".arrow":   true,
	".feather": true,
	".jsonl":   true,
	".ndjson":  true,
	".sqlite":  true,
	".sqlite3": true,
	".db":      true,
	".db-wal":  true,
	".db-shm":  true,
	".avro":    true,
	".orc":     true,
	".h5":      true,
	".hdf5":    true,
	".npy":     true,
	".npz":     true,
	".pkl":     true,
	".pickle":  true,
	".xlsx":    true,
	".xls":     true,
	".ods":     true,
	".dump":    true,
	".bin":     true,
	".dat":     true,
	".gz":      true,
	".zip":     true,
	".tar":     true,
	".tgz":     true,
	".zst":     true,
	".7z":      true,
	".bz2":     true,
	".xz":      true,
}

// IsDataFile reports whether relSlashPath has a raw data, dump, or archive
// file extension.
func IsDataFile(relSlashPath string) bool {
	p := strings.ReplaceAll(relSlashPath, "\\", "/")
	ext := strings.ToLower(path.Ext(p))
	return dataExts[ext]
}

var generatedOrLockSuffixes = []string{
	".pb.go",
	"_pb.go",
	".pb.ts",
	"_pb.ts",
	".min.js",
	".min.css",
	".js.map",
	".css.map",
	".map",
	".lock",
	"-lock.json",
}

// IsGeneratedOrLockFile reports whether relSlashPath is a generated or lock
// file, or whether the first line of head contains both "Code generated" and
// "DO NOT EDIT".
func IsGeneratedOrLockFile(relSlashPath, head string) bool {
	p := strings.ReplaceAll(relSlashPath, "\\", "/")
	base := path.Base(p)
	if base == "pnpm-lock.yaml" || base == "go.sum" || base == "MODULE.bazel.lock" || base == "THIRD_PARTY_NOTICES" {
		return true
	}
	for _, s := range generatedOrLockSuffixes {
		if strings.HasSuffix(base, s) {
			return true
		}
	}
	first, _, _ := strings.Cut(head, "\n")
	return strings.Contains(first, "Code generated") && strings.Contains(first, "DO NOT EDIT")
}

// SkipForGraph reports whether relSlashPath (with optional file head) should be
// excluded from workspace graph indexing.
func SkipForGraph(relSlashPath, head string) bool {
	return IsCacheOrClutterPath(relSlashPath) ||
		IsTraceOrLogFile(relSlashPath) ||
		IsDataFile(relSlashPath) ||
		IsGeneratedOrLockFile(relSlashPath, head)
}
