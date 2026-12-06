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

package optimizer

import (
	"regexp"
	"strings"
)

// kind is what a piece of prompt text is, and so what may change in it.
type kind int

const (
	// prose may be rewritten by the profile.
	prose kind = iota
	// inline is an inline code span: never changed.
	inline
	// block is whole protected lines (fences, tag blocks, traces, paths),
	// newline included: never changed, and kept at the start of a line.
	block
)

// piece is a run of text of one kind.
type piece struct {
	kind kind
	text string
}

var (
	fenceRE = regexp.MustCompile("^[ \t]*(`{3,}|~{3,})")
	// tagOpenRE is a line that opens a tag block, such as the
	// <added-content …> Blitz wraps pasted content in.
	tagOpenRE = regexp.MustCompile(`^[ \t]*<([a-zA-Z][a-zA-Z0-9_-]*)(?:\s[^>]*)?>[ \t]*$`)
	// traceRE is a stack-trace or compiler-location line.
	traceRE = regexp.MustCompile(`^\s*(?:goroutine \d+|panic:|Traceback \(most recent call last\)|File ".*", line \d+|\S+\.[A-Za-z]{1,5}:\d+)|^\s+at\s+\S+.*[(:]\d+`)
	// pathRE is a line that is only a file path.
	pathRE = regexp.MustCompile(`^\s*[~.]?[\w.@+-]*[/\\][\w.@+/\\-]*\s*$`)
)

// segment splits text into pieces: fenced blocks (closed or not), tag
// blocks, trace and path lines are block pieces; inline code spans are
// inline pieces; the rest is prose. Concatenating the pieces gives text.
func segment(text string) []piece {
	var out []piece
	add := func(k kind, s string) {
		if s == "" {
			return
		}
		if n := len(out); n > 0 && out[n-1].kind == k {
			out[n-1].text += s
			return
		}
		out = append(out, piece{k, s})
	}
	lines := strings.SplitAfter(text, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		bare := strings.TrimRight(line, "\r\n")
		if m := fenceRE.FindStringSubmatch(bare); m != nil {
			end := closeFence(lines, i, m[1])
			add(block, strings.Join(lines[i:end], ""))
			i = end - 1
			continue
		}
		if m := tagOpenRE.FindStringSubmatch(bare); m != nil {
			if end := closeTag(lines, i, m[1]); end > 0 {
				add(block, strings.Join(lines[i:end], ""))
				i = end - 1
				continue
			}
		}
		if strings.TrimSpace(bare) != "" && (traceRE.MatchString(bare) || pathRE.MatchString(bare)) {
			add(block, line)
			continue
		}
		inlineSpans(line, add)
	}
	return out
}

// closeFence is the index after the line closing the fence opened at
// lines[i] (len(lines) when it never closes: the rest is code).
func closeFence(lines []string, i int, open string) int {
	for j := i + 1; j < len(lines); j++ {
		t := strings.TrimSpace(lines[j])
		if len(t) >= len(open) && t[0] == open[0] && strings.Trim(t, open[:1]) == "" {
			return j + 1
		}
	}
	return len(lines)
}

// closeTag is the index after the line closing the tag opened at lines[i],
// or 0 when none does (then the opening line is ordinary text).
func closeTag(lines []string, i int, name string) int {
	closing := "</" + name + ">"
	depth := 1
	for j := i + 1; j < len(lines); j++ {
		if strings.TrimSpace(lines[j]) == closing {
			depth--
			if depth == 0 {
				return j + 1
			}
			continue
		}
		if m := tagOpenRE.FindStringSubmatch(strings.TrimRight(lines[j], "\r\n")); m != nil && m[1] == name {
			depth++
		}
	}
	return 0
}

// inlineSpans adds line as prose and inline pieces. A backtick run opens a
// span closed by a run of the same length; one never closed protects the
// rest of the line.
func inlineSpans(line string, add func(kind, string)) {
	for {
		start := strings.IndexByte(line, '`')
		if start < 0 {
			add(prose, line)
			return
		}
		n := start
		for n < len(line) && line[n] == '`' {
			n++
		}
		ticks := line[start:n]
		end := -1
		for k := n; k < len(line); {
			if line[k] != '`' {
				k++
				continue
			}
			e := k
			for e < len(line) && line[e] == '`' {
				e++
			}
			if e-k == len(ticks) {
				end = e
				break
			}
			k = e
		}
		add(prose, line[:start])
		if end < 0 {
			body := strings.TrimRight(line[start:], "\n")
			add(inline, body)
			add(prose, line[start+len(body):])
			return
		}
		add(inline, line[start:end])
		line = line[end:]
	}
}
