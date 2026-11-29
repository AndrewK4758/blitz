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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
)

const (
	globDefaultResults = 200
	globMaxResults     = 1000
	// globMaxAlternatives bounds brace expansion ({a,b}{c,d}...).
	globMaxAlternatives = 64
)

// GlobInput defines arguments for glob.
type GlobInput struct {
	Pattern    string `json:"pattern" jsonschema:"Glob relative to path, e.g. **/*.go or src/**/*.{ts,tsx}. * and ? stay within one path segment; ** crosses segments"`
	Path       string `json:"path,omitempty" jsonschema:"Directory to search from (default: the workspace)"`
	MaxResults int    `json:"max_results,omitempty" jsonschema:"Maximum files to return (default 200, max 1000)"`
	Force      bool   `json:"force,omitempty" jsonschema:"Return the matching files even when this conversation already shows them unchanged"`
}

// GlobOutput holds the matching files, newest first.
type GlobOutput struct {
	Files     []string `json:"files"`
	Count     int      `json:"count"`
	Truncated bool     `json:"truncated,omitempty"`
	Digest    string   `json:"digest,omitempty"` // the glob's version (FS-83a)
	Unchanged bool     `json:"unchanged,omitempty"`
	Note      string   `json:"note,omitempty"`
	Error     string   `json:"error,omitempty"`
}

// NewGlobTool creates glob: find files by name pattern (Implements: FS-83a).
func NewGlobTool(ws *Workspace) (tool.Tool, error) {
	return functiontool.New(
		functiontool.Config{
			Name:        "glob",
			Description: "Find files whose paths match a glob pattern (supports **, *, ?, {a,b}), newest first",
		},
		func(ctx agent.Context, input GlobInput) (GlobOutput, error) {
			out, err := globWorkspace(ctx, ws, input)
			if err != nil {
				return GlobOutput{Files: []string{}, Error: err.Error()}, nil
			}
			if out.Truncated {
				return out, nil
			}
			if key, ok := ReadKey(ctx); ok && !input.Force && out.Digest != "" {
				if _, ok := ws.reads.covering(key, out.Digest, 0, 0); ok {
					return GlobOutput{
						Count:     out.Count,
						Unchanged: true,
						Note:      "Unchanged since your earlier glob with this pattern in this conversation: use that result, it's still there. Pass force: true only if you can't find it.",
					}, nil
				}
			}
			return out, nil
		},
	)
}

type globHit struct {
	path string
	mod  time.Time
}

func globWorkspace(ctx interface{ Err() error }, ws *Workspace, in GlobInput) (GlobOutput, error) {
	pattern := strings.TrimSpace(strings.ReplaceAll(in.Pattern, `\`, "/"))
	if pattern == "" {
		return GlobOutput{}, errors.New("pattern must not be empty")
	}
	if strings.HasPrefix(pattern, "/") || strings.HasPrefix(pattern, "~") {
		return GlobOutput{}, errors.New("pattern is relative to path; pass the directory as path")
	}
	pattern = strings.TrimPrefix(pattern, "./")
	if pattern == ".." || strings.HasPrefix(pattern, "../") || strings.Contains(pattern, "/../") {
		return GlobOutput{}, errors.New(`pattern can't contain ".."; pass the directory as path`)
	}
	max := in.MaxResults
	if max <= 0 {
		max = globDefaultResults
	}
	max = min(max, globMaxResults)

	alts, err := expandBraces(pattern)
	if err != nil {
		return GlobOutput{}, err
	}
	var res []*regexp.Regexp
	for _, a := range alts {
		expr := "^" + globToRegex(a) + "$"
		if caseInsensitiveFS {
			expr = "(?i)" + expr
		}
		re, err := regexp.Compile(expr)
		if err != nil {
			return GlobOutput{}, fmt.Errorf("invalid pattern: %v", err)
		}
		res = append(res, re)
	}
	matches := func(rel string) bool {
		for _, re := range res {
			if re.MatchString(rel) {
				return true
			}
		}
		return false
	}

	start := in.Path
	if start == "" {
		start = "."
	}
	base, err := ws.Rel(start)
	if err != nil {
		return GlobOutput{}, err
	}
	var hits []globHit
	walkErr := ws.Walk(base, func(e WalkEntry) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e.IsRoot {
			return nil
		}
		rel := relTo(base, e.Path)
		d := e.Entry
		if d.IsDir() {
			// Dot and dependency directories are skipped, as grep does,
			// unless the pattern names them.
			name := d.Name()
			if (strings.HasPrefix(name, ".") || isGrepSkip(name)) && !patternNames(alts, name) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !matches(rel) {
			return nil
		}
		var mod time.Time
		if info, err := d.Info(); err == nil {
			mod = info.ModTime()
		}
		hits = append(hits, globHit{path: e.Path, mod: mod})
		return nil
	})
	if walkErr != nil {
		return GlobOutput{}, fmt.Errorf("search error: %v", walkErr)
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if !hits[i].mod.Equal(hits[j].mod) {
			return hits[i].mod.After(hits[j].mod)
		}
		return hits[i].path < hits[j].path
	})
	out := GlobOutput{Files: []string{}}
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00", base, pattern)
	for i, hit := range hits {
		if i == max {
			out.Truncated = true
			break
		}
		out.Files = append(out.Files, hit.path)
		fmt.Fprintf(h, "%s\x00%d\n", hit.path, hit.mod.UnixNano())
	}
	out.Count = len(out.Files)
	if !out.Truncated {
		out.Digest = "glob:" + hex.EncodeToString(h.Sum(nil)[:8])
	}
	return out, nil
}

// relTo returns p (a display path) relative to base (another display
// path), slash-separated, for matching.
func relTo(base, p string) string {
	p = strings.ReplaceAll(p, `\`, "/")
	base = strings.ReplaceAll(base, `\`, "/")
	if base == "." || base == "" {
		return p
	}
	return strings.TrimPrefix(strings.TrimPrefix(p, base), "/")
}

// patternNames reports whether a pattern names dir as a path segment:
// literally (".github/**"), or with a wildcard segment that itself starts
// with a dot (".git*"). "*" and "**" never name a dot or dependency
// directory.
func patternNames(alts []string, dir string) bool {
	for _, a := range alts {
		for seg := range strings.SplitSeq(a, "/") {
			if seg == dir {
				return true
			}
			if strings.HasPrefix(seg, ".") && strings.ContainsAny(seg, "*?[") {
				if ok, _ := path.Match(seg, dir); ok {
					return true
				}
			}
		}
	}
	return false
}

// expandBraces expands {a,b} alternatives (nested allowed) into plain
// patterns.
func expandBraces(p string) ([]string, error) {
	open := strings.IndexByte(p, '{')
	if open < 0 {
		return []string{p}, nil
	}
	depth, end := 0, -1
	for i := open; i < len(p) && end < 0; i++ {
		switch p[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				end = i
			}
		}
	}
	if end < 0 {
		return nil, errors.New("invalid pattern: unmatched {")
	}
	var parts []string
	depth, last := 0, open+1
	for i := open + 1; i < end; i++ {
		switch p[i] {
		case '{':
			depth++
		case '}':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, p[last:i])
				last = i + 1
			}
		}
	}
	parts = append(parts, p[last:end])
	var out []string
	for _, part := range parts {
		rest, err := expandBraces(p[:open] + part + p[end+1:])
		if err != nil {
			return nil, err
		}
		out = append(out, rest...)
		if len(out) > globMaxAlternatives {
			return nil, fmt.Errorf("invalid pattern: more than %d alternatives", globMaxAlternatives)
		}
	}
	return out, nil
}
