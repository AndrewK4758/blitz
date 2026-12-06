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

package textutil

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// ansiRE matches terminal escape sequences: CSI (colours, cursor moves,
// erase), OSC (window titles, hyperlinks, clipboard) ended by BEL or ST, and
// two-byte ESC sequences.
var ansiRE = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]`)

// StripANSI removes terminal escape sequences from s, keeping the text they
// decorate. Unlike SanitizeTerminal it drops the whole sequence, not just
// the ESC byte, so no "[31m" is left behind.
func StripANSI(s string) string {
	if !strings.Contains(s, "\x1b") {
		return s
	}
	return ansiRE.ReplaceAllString(s, "")
}

// CollapseNewlines squeezes runs of more than max consecutive newlines in s
// down to max. Lines themselves are left as they are.
func CollapseNewlines(s string, max int) string {
	if max < 1 || !strings.Contains(s, strings.Repeat("\n", max+1)) {
		return s
	}
	var sb strings.Builder
	sb.Grow(len(s))
	run := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			run++
			if run > max {
				continue
			}
		} else {
			run = 0
		}
		sb.WriteByte(s[i])
	}
	return sb.String()
}

// HeadTail splits a long s into its first head and last tail bytes, each cut
// on a rune boundary. When s fits in head+tail it is returned whole as head
// with an empty tail. len(s)-len(h)-len(t) is how much was left out.
func HeadTail(s string, head, tail int) (h, t string) {
	if head < 0 {
		head = 0
	}
	if tail < 0 {
		tail = 0
	}
	if len(s) <= head+tail {
		return s, ""
	}
	h = TruncateUTF8(s, head)
	i := len(s) - tail
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return h, s[i:]
}

// EstimateTokens is about how many tokens text is (four characters each),
// the estimate used wherever no tokenizer is at hand.
func EstimateTokens(text string) int { return EstimateTokensN(len(text)) }

// EstimateTokensN is about how many tokens a string of chars bytes is
// (four characters each, rounded up).
func EstimateTokensN(chars int) int {
	if chars <= 0 {
		return 0
	}
	return (chars + 3) / 4
}
