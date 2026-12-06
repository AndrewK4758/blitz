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
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
)

func TestStripANSI(t *testing.T) {
	assert.Equal(t, "plain", StripANSI("plain"), "text without ESC is returned as is")
	assert.Equal(t, "FAIL ok", StripANSI("\x1b[31;1mFAIL\x1b[0m \x1b[32mok\x1b[m"), "SGR colours go")
	assert.Equal(t, "ab", StripANSI("a\x1b[2K\x1b[1Gb"), "erase and cursor moves go")
	assert.Equal(t, "title gone", StripANSI("\x1b]0;my title\x07title gone"), "OSC ended by BEL goes")
	assert.Equal(t, "link", StripANSI("\x1b]8;;https://x\x1b\\link\x1b]8;;\x1b\\"), "OSC ended by ST goes")
	assert.Equal(t, "xy", StripANSI("x\x1bMy"), "two-byte ESC sequences go")
}

func TestCollapseNewlines(t *testing.T) {
	assert.Equal(t, "a\n\nb", CollapseNewlines("a\n\n\n\n\nb", 2), "a long run is cut to two")
	assert.Equal(t, "a\n\nb\nc", CollapseNewlines("a\n\nb\nc", 2), "short runs stay")
	assert.Equal(t, "  a\n\n  b", CollapseNewlines("  a\n\n\n  b", 2), "indentation stays")
	assert.Equal(t, "a\n\n\nb", CollapseNewlines("a\n\n\nb", 0), "max below one leaves s alone")
}

func TestHeadTail(t *testing.T) {
	h, tl := HeadTail("short", 3, 3)
	assert.Equal(t, "short", h, "a string that fits comes back whole")
	assert.Empty(t, tl)

	h, tl = HeadTail("0123456789", 3, 4)
	assert.Equal(t, "012", h)
	assert.Equal(t, "6789", tl)

	s := strings.Repeat("🐶", 10) // 40 bytes
	h, tl = HeadTail(s, 5, 5)
	assert.True(t, utf8.ValidString(h) && utf8.ValidString(tl), "cuts land on rune boundaries")
	assert.Equal(t, "🐶", h)
	assert.Equal(t, "🐶", tl)

	h, tl = HeadTail("abcdef", -1, -1)
	assert.Equal(t, "", h, "negative sizes count as zero")
	assert.Equal(t, "", tl)
}

func TestEstimateTokens(t *testing.T) {
	assert.Equal(t, 0, EstimateTokens(""))
	assert.Equal(t, 1, EstimateTokens("abc"))
	assert.Equal(t, 2, EstimateTokens("abcdefgh"))
	assert.Equal(t, 0, EstimateTokensN(-4))
	assert.Equal(t, 0, EstimateTokensN(0))
	assert.Equal(t, 3, EstimateTokensN(10))
}
