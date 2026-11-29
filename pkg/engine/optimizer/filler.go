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
		`(?:hi|hello|hey|greetings)(?:\s+(?:there|team|all|everyone|folks))?[,!.]+` +
		`|good\s+(?:morning|afternoon|evening)[,!.]+` +
		`|(?:could|would)\s+you\s+(?:please\s+)?(?:kindly\s+)?(?:be\s+so\s+kind\s+as\s+to|mind)` +
		`|i\s+was\s+(?:wondering|hoping)\s+(?:(?:if|whether)\s+)?you\s+(?:could|can|would|might)(?:\s+please)?` +
		`|i(?:'d|\s+would)\s+(?:like|love)\s+(?:for\s+)?you\s+to` +
		`|i\s+(?:want|need)\s+you\s+to` +
		`|(?:could|can|would|will)\s+you(?:\s+please)?(?:\s+kindly)?` +
		`|(?:if\s+you\s+could|if\s+possible|when\s+you\s+get\s+a\s+chance)[,]?` +
		`|do\s+me\s+a\s+favou?r\s+and` +
		`|please[,]?|kindly` +
		`)[ \t]+`)
	// signoffRE is a closing pleasantry that ends its line (group 1, the
	// sentence end before it, is kept).
	signoffRE = regexp.MustCompile(`(?im)(^[ \t]*|[.!?])[ \t]*(?:` +
		`thanks|thank\s+you|many\s+thanks|cheers|much\s+appreciated|appreciate\s+it|i\s+appreciate\s+(?:it|your\s+help)` +
		`|let\s+me\s+know\s+if\s+you\s+(?:have|need)\s+(?:any\s+)?(?:questions|more\s+(?:info|information|context))` +
		`|hope\s+(?:this|that)\s+(?:makes\s+sense|helps)` +
		`)(?:\s+(?:again|a\s+lot|a\s+bunch|so\s+much|very\s+much|in\s+advance|for\s+(?:your|the)\s+help))*[ \t]*[.!]*[ \t]*$`)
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
