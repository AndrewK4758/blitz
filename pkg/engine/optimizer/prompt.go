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
	"bytes"
	"encoding/json"
	"strings"
)

// OptimizeCoding is text with only what cannot change meaning trimmed
// (OPT-04): trailing spaces and tabs on prose lines and, with filler,
// pleasantries (see stripFiller). Fences, tag blocks, inline code, trace
// and path lines stay byte-for-byte.
func OptimizeCoding(text string, filler bool) string {
	pieces := segment(text)
	var b strings.Builder
	b.Grow(len(text))
	for i, p := range pieces {
		if p.kind != prose {
			b.WriteString(p.text)
			continue
		}
		t := p.text
		if filler {
			t = stripFiller(t, startsLine(pieces, i))
		}
		b.WriteString(trimLineEnds(t, i+1 == len(pieces) || pieces[i+1].kind == block))
	}
	return keepIfEmpty(b.String(), text)
}

// keepIfEmpty is out, or text when out says nothing: a prompt that is only
// "Thanks!" is still the user's message.
func keepIfEmpty(out, text string) string {
	if strings.TrimSpace(out) == "" {
		return text
	}
	return out
}

// trimLineEnds trims spaces and tabs before each newline in s (a carriage
// return stays), and at the very end when atEnd: text running into an
// inline span keeps its space.
func trimLineEnds(s string, atEnd bool) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if i == len(lines)-1 && !atEnd {
			break
		}
		cr := strings.HasSuffix(l, "\r")
		l = strings.TrimRight(strings.TrimSuffix(l, "\r"), " \t")
		if cr {
			l += "\r"
		}
		lines[i] = l
	}
	return strings.Join(lines, "\n")
}

// OptimizeGeneral is text with its prose compressed (OPT-05): runs of
// whitespace become one space, prose that is JSON is minified and, with
// filler, pleasantries go (see stripFiller). Code and other protected pieces stay
// byte-for-byte, and each block still starts a line.
func OptimizeGeneral(text string, filler bool) string {
	pieces := withJSON(segment(text))
	var b strings.Builder
	b.Grow(len(text))
	for i, p := range pieces {
		if p.kind != prose {
			b.WriteString(p.text)
			continue
		}
		t := p.text
		if filler {
			t = stripFiller(t, startsLine(pieces, i))
		}
		prevBlock := i == 0 || pieces[i-1].kind == block
		nextBlock := i+1 < len(pieces) && pieces[i+1].kind == block
		last := i+1 == len(pieces)
		core := strings.Join(strings.Fields(t), " ")
		lead, trail := t != "" && isSpace(t[0]), t != "" && isSpace(t[len(t)-1])
		switch {
		case core == "" && nextBlock:
			if !prevBlock {
				b.WriteString("\n")
			}
		case core == "":
			if !prevBlock && !last && lead {
				b.WriteString(" ")
			}
		default:
			if lead && !prevBlock {
				b.WriteString(" ")
			}
			b.WriteString(core)
			if nextBlock {
				b.WriteString("\n")
			} else if trail && !last {
				b.WriteString(" ")
			}
		}
	}
	return keepIfEmpty(b.String(), text)
}

// withJSON is pieces with each run of prose lines that is a JSON object or
// array minified into an inline piece, so collapsing whitespace around it
// never reaches inside its strings.
func withJSON(pieces []piece) []piece {
	out := make([]piece, 0, len(pieces))
	for _, p := range pieces {
		if p.kind != prose || !strings.ContainsAny(p.text, "{[") {
			out = append(out, p)
			continue
		}
		lines := strings.SplitAfter(p.text, "\n")
		var text strings.Builder
		for i := 0; i < len(lines); i++ {
			if end, js := jsonRun(lines, i); end > 0 {
				lead := lines[i][:len(lines[i])-len(strings.TrimLeft(lines[i], " \t"))]
				text.WriteString(lead)
				out = appendPiece(out, piece{prose, text.String()})
				out = appendPiece(out, piece{inline, js})
				text.Reset()
				last := lines[end-1]
				text.WriteString(last[len(strings.TrimRight(last, " \t\r\n")):])
				i = end - 1
				continue
			}
			text.WriteString(lines[i])
		}
		out = appendPiece(out, piece{prose, text.String()})
	}
	return out
}

// appendPiece adds p to pieces, dropping it when empty.
func appendPiece(pieces []piece, p piece) []piece {
	if p.text == "" {
		return pieces
	}
	return append(pieces, p)
}

// Bounds on looking for the end of a JSON run.
const (
	jsonTries    = 16
	jsonMaxBytes = 64 << 10
)

// jsonRun is where the JSON object or array starting at lines[i] ends (the
// index after its last line) and its minified text, or 0 when none starts
// there. Only lines ending in a closing bracket are tried as its end, at
// most jsonTries of them within jsonMaxBytes, so bracket-heavy logs stay
// cheap on every call.
func jsonRun(lines []string, i int) (int, string) {
	first := strings.TrimSpace(lines[i])
	if first == "" || (first[0] != '{' && first[0] != '[') {
		return 0, ""
	}
	tries, size := 0, 0
	for j := i; j < len(lines) && tries < jsonTries; j++ {
		if size += len(lines[j]); size > jsonMaxBytes {
			break
		}
		t := strings.TrimSpace(lines[j])
		if t == "" || (t[len(t)-1] != '}' && t[len(t)-1] != ']') {
			continue
		}
		tries++
		var out bytes.Buffer
		if json.Compact(&out, []byte(strings.Join(lines[i:j+1], ""))) == nil {
			return j + 1, out.String()
		}
	}
	return 0, ""
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
