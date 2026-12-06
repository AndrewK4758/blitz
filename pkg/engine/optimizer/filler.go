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

// Filler is politeness that carries no instruction (OPT-04, OPT-05). It is
// only matched where a sentence starts or ends, and as whole words, so a
// quoted "Please wait" or "thanks to the cache" is left alone.
var (
	// leadRE is one opening pleasantry at a sentence start (group 1 is
	// that start, with a line's indentation, kept). Longer phrases come first: alternation takes the
	// first that matches.
	leadRE = regexp.MustCompile(`(?im)(^[ \t]*|[.!?][ \t]+)(?:` +
		`(?:(?:hi|hello|hey|greetings)(?:[ \t]+(?:there|team|all|everyone|folks))?[,!.]+|good[ \t]+(?:morning|afternoon|evening)[,!.]+)(?:[ \t]*\r?\n|[ \t]+)` +
		`|(?i:` +
		`(?:could|would)[ \t]+you[ \t]+(?:please[ \t]+)?(?:kindly[ \t]+)?(?:be[ \t]+so[ \t]+kind[ \t]+as[ \t]+to|mind)` +
		`|i[ \t]+was[ \t]+(?:wondering|hoping)[ \t]+(?:(?:if|whether)[ \t]+)?you[ \t]+(?:could|can|would|might)(?:[ \t]+please)?` +
		`|i(?:'d|[ \t]+would)[ \t]+(?:like|love)[ \t]+(?:for[ \t]+)?you[ \t]+to` +
		`|i[ \t]+(?:want|need)[ \t]+you[ \t]+to` +
		`|(?:could|can|would|will)[ \t]+you(?:[ \t]+please)?(?:[ \t]+kindly)?` +
		`|(?:if[ \t]+you[ \t]+could|if[ \t]+possible|when[ \t]+you[ \t]+get[ \t]+a[ \t]+chance)[,]?` +
		`|do[ \t]+me[ \t]+a[ \t]+favou?r[ \t]+and` +
		`|please[,]?|kindly` +
		`)[ \t]+)`)
	// signoffRE is a closing pleasantry that ends its line (group 1, the
	// sentence end before it, is kept).
	signoffRE = regexp.MustCompile(`(?im)(^[ \t]*|[.!?])[ \t]*(?:` +
		`thanks|thank[ \t]+you|many[ \t]+thanks|cheers|much[ \t]+appreciated|appreciate[ \t]+it|i[ \t]+appreciate[ \t]+(?:it|your[ \t]+help)` +
		`|let[ \t]+me[ \t]+know[ \t]+if[ \t]+you[ \t]+(?:have|need)[ \t]+(?:any[ \t]+)?(?:questions|more[ \t]+(?:info|information|context))` +
		`|hope[ \t]+(?:this|that)[ \t]+(?:makes[ \t]+sense|helps)` +
		`)(?:[ \t]+(?:again|a[ \t]+lot|a[ \t]+bunch|so[ \t]+much|very[ \t]+much|in[ \t]+advance|for[ \t]+(?:your|the)[ \t]+help))*[ \t]*[.!]*[ \t]*$`)
	// tailPleaseRE is ", please" closing a sentence.
	tailPleaseRE = regexp.MustCompile(`(?i),[ \t]*please\b[ \t]*([.!?]|$)`)
)

// fillerRounds bounds how many stacked openers ("Hi, could you please…")
// are taken off one sentence.
const fillerRounds = 4

// stripFiller is prose s without its filler: openers at each sentence
// start, sign-offs ending a line, and a closing ", please". lineStart says
// whether s starts a line (prose after inline code does not, so its start
// is no sentence start). Newlines and indentation stay.
func stripFiller(s string, lineStart bool) string {
	if !lineStart {
		// A non-newline mark keeps ^ from matching where s starts.
		s = "\x00" + s
	}
	for range fillerRounds {
		next := leadRE.ReplaceAllString(s, "${1}")
		if next == s {
			break
		}
		s = next
	}
	s = signoffRE.ReplaceAllString(s, "${1}")
	s = tailPleaseRE.ReplaceAllString(s, "${1}")
	if !lineStart {
		s = strings.TrimPrefix(s, "\x00")
	}
	return s
}

// startsLine reports whether pieces[i] starts a line.
func startsLine(pieces []piece, i int) bool {
	return i == 0 || pieces[i-1].kind == block || strings.HasSuffix(pieces[i-1].text, "\n")
}
