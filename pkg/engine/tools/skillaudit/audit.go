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

// Package skillaudit implements compiled static analyzers invoked by built-in
// skills via language: builtin.
package skillaudit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/retail-cortex/blitz/pkg/engine/ignore"
)

const (
	maxFindings   = 60
	maxFileSize   = 1 << 20 // 1 MiB
	minLiteralLen = 40
)

// WorkspaceReader reads files from the workspace without touching the OS directly.
type WorkspaceReader interface {
	Walk(root string, fn func(relPath string, isDir bool) error) error
	ReadFileLimit(relPath string, limit int64) ([]byte, error)
}

// Finding is a single structural or quality issue reported by an analyzer.
type Finding struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Rule     string `json:"rule"`
	Severity string `json:"severity"` // "warn" or "info"
	Message  string `json:"message"`
}

// Report is the structured JSON output of an analyzer run.
type Report struct {
	Analyzer     string    `json:"analyzer"`
	Root         string    `json:"root"`
	FilesScanned int       `json:"files_scanned"`
	Summary      string    `json:"summary"`
	Findings     []Finding `json:"findings"`
	Truncated    bool      `json:"truncated,omitempty"`
}

type auditOptions struct {
	root     string
	maxLines int
}

func parseArgs(args []string) (auditOptions, error) {
	opts := auditOptions{root: "."}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--max-lines" {
			if i+1 >= len(args) {
				return opts, fmt.Errorf("--max-lines requires a value")
			}
			n, err := strconv.Atoi(args[i+1])
			if err != nil || n <= 0 {
				return opts, fmt.Errorf("invalid --max-lines %q", args[i+1])
			}
			opts.maxLines = n
			i++
			continue
		}
		if strings.HasPrefix(a, "--max-lines=") {
			v := strings.TrimPrefix(a, "--max-lines=")
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				return opts, fmt.Errorf("invalid --max-lines %q", v)
			}
			opts.maxLines = n
			continue
		}
		if strings.HasPrefix(a, "-") {
			return opts, fmt.Errorf("unknown flag %q", a)
		}
		if opts.root == "." {
			opts.root = a
		}
	}
	return opts, nil
}

// Run dispatches a compiled analyzer by entryPoint and returns its JSON report.
func Run(ctx context.Context, ws WorkspaceReader, entryPoint string, args []string) (stdout string, exitCode int, err error) {
	if ws == nil {
		return "", 1, fmt.Errorf("workspace reader is nil")
	}
	opts, err := parseArgs(args)
	if err != nil {
		return "", 1, err
	}

	var rep Report
	switch entryPoint {
	case "go.audit":
		rep, err = runGoAudit(ctx, ws, opts)
	case "python.audit":
		rep, err = runPythonAudit(ctx, ws, opts)
	case "typescript.audit":
		rep, err = runTSAudit(ctx, ws, opts, false)
	case "react.audit":
		rep, err = runTSAudit(ctx, ws, opts, true)
	case "sql.audit":
		rep, err = runSQLAudit(ctx, ws, opts)
	default:
		return "", 1, fmt.Errorf("unknown builtin entry_point %q", entryPoint)
	}
	if err != nil {
		return "", 1, err
	}
	if rep.Findings == nil {
		rep.Findings = []Finding{}
	}
	rep.Summary = fmt.Sprintf("%s: scanned %d file(s), %d finding(s)", rep.Analyzer, rep.FilesScanned, len(rep.Findings))
	if rep.Truncated {
		rep.Summary += " (truncated)"
	}
	data, err := json.Marshal(rep)
	if err != nil {
		return "", 1, fmt.Errorf("marshaling report: %w", err)
	}
	return string(data), 0, nil
}

func shouldSkipDir(relPath string) bool {
	if relPath == "." || relPath == "" {
		return false
	}
	base := path.Base(relPath)
	if strings.HasPrefix(base, ".") {
		return true
	}
	return ignore.IsCacheOrClutterDir(base) || ignore.IsCacheOrClutterPath(relPath)
}

func collectFiles(ctx context.Context, ws WorkspaceReader, root string, exts ...string) ([]string, error) {
	var files []string
	err := ws.Walk(root, func(relPath string, isDir bool) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if isDir {
			if shouldSkipDir(relPath) {
				return fs.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(path.Ext(relPath))
		for _, want := range exts {
			if ext == want {
				files = append(files, relPath)
				break
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

func readLimited(ws WorkspaceReader, relPath string) ([]byte, bool, error) {
	data, err := ws.ReadFileLimit(relPath, maxFileSize+1)
	if err != nil {
		return nil, false, err
	}
	if len(data) > maxFileSize {
		return nil, true, nil
	}
	return data, false, nil
}

func countLines(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	n := bytes.Count(b, []byte{'\n'})
	if b[len(b)-1] != '\n' {
		n++
	}
	return n
}

type findingCollector struct {
	findings  []Finding
	truncated bool
}

func (c *findingCollector) add(f Finding) {
	if len(c.findings) >= maxFindings {
		c.truncated = true
		return
	}
	c.findings = append(c.findings, f)
}

type literalLoc struct {
	file string
	line int
}

type literalTracker struct {
	locs map[string][]literalLoc
}

func newLiteralTracker() *literalTracker {
	return &literalTracker{locs: make(map[string][]literalLoc)}
}

func nonWhitespaceLen(s string) int {
	n := 0
	for _, r := range s {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

func (t *literalTracker) record(lit, file string, line int) {
	if nonWhitespaceLen(lit) < minLiteralLen {
		return
	}
	t.locs[lit] = append(t.locs[lit], literalLoc{file: file, line: line})
}

func (t *literalTracker) emit(c *findingCollector) {
	keys := make([]string, 0, len(t.locs))
	for lit, locs := range t.locs {
		if len(locs) >= 2 {
			keys = append(keys, lit)
		}
	}
	sort.Strings(keys)
	for _, lit := range keys {
		locs := t.locs[lit]
		preview := lit
		if len(preview) > 48 {
			preview = preview[:48] + "..."
		}
		first := locs[0]
		c.add(Finding{
			File:     first.file,
			Line:     first.line,
			Rule:     "dry-repeated-literal",
			Severity: "info",
			Message:  fmt.Sprintf("string literal %q appears %d times (e.g. %s:%d); consider extracting a constant", preview, len(locs), locs[1].file, locs[1].line),
		})
	}
}
