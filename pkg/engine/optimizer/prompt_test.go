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
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestStripFiller(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Please fix the build", "fix the build"},
		{"Hi, could you please fix the test", "fix the test"},
		{"Hey there! can you add a flag", "add a flag"},
		{"  Would you rename it", "  rename it"},
		{"Kindly review", "review"},
		{"Good morning! I was wondering if you could look at the logs", "look at the logs"},
		{"I'd like you to refactor the parser", "refactor the parser"},
		{"Would you mind running the tests", "running the tests"},
		{"If possible, keep the API stable", "keep the API stable"},
		{"Do me a favour and bump the version", "bump the version"},
		// Openers at every sentence, not just the first.
		{"Fix the race. Could you also add a test? Please keep it short.", "Fix the race. also add a test? keep it short."},
		{"first line\nI need you to check the second", "first line\ncheck the second"},
		{"Hi there!\nCould you please fix the bug?", "fix the bug?"},
		{"Good morning,\r\nPlease check main.go:12. Thanks!", "check main.go:12."},
		// Sign-offs ending a line, and a closing ", please".
		{"Fix it. Thanks!", "Fix it."},
		{"Fix it.\nThanks so much in advance!\nMore", "Fix it.\n\nMore"},
		{"Run the tests, please.", "Run the tests."},
		{"Update the docs. Let me know if you have any questions.", "Update the docs."},
		{"Fix the flake. Hope this makes sense!", "Fix the flake."},
		// Not filler.
		{"hello world program in Go", "hello world program in Go"},
		{"hide the panel", "hide the panel"},
		{"Thanks to the cache, reads are fast", "Thanks to the cache, reads are fast"},
		{`the dialog says "Please wait" for now`, `the dialog says "Please wait" for now`},
		{"Can you?", "Can you?"},
		{"a pleased user", "a pleased user"},
		{"please ", ""},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, stripFiller(c.in, true), "stripFiller(%q)", c.in)
	}
	assert.Equal(t, " please run it", stripFiller(" please run it", false), "after inline code there is no sentence start")
	assert.Equal(t, " fix it.\nrun it", stripFiller(" fix it.\nPlease run it", false), "but the next line has one")
}

func TestKeepIfEmpty(t *testing.T) {
	assert.Equal(t, "Thanks!", OptimizeCoding("Thanks!", true), "a prompt that is only a pleasantry is kept")
	assert.Equal(t, "Thanks!  ", OptimizeGeneral("Thanks!  ", true))
}

// A long prompt sheds filler throughout, not only at its start.
func TestLongPromptFiller(t *testing.T) {
	in := "Hi there! I was hoping you could help with the retry logic.\n" +
		"Could you please make the backoff exponential? Also, please add jitter.\n" +
		"```go\nfunc Please() {} // Thanks!\n```\n" +
		"I'd like you to keep `Retry` exported, please.\n" +
		"Thanks so much in advance!"
	want := "help with the retry logic.\n" +
		"make the backoff exponential? Also, please add jitter.\n" +
		"```go\nfunc Please() {} // Thanks!\n```\n" +
		"keep `Retry` exported.\n"
	assert.Equal(t, want, OptimizeCoding(in, true))
}

const codingPrompt = "Please fix the failing test   \n" +
	"Only change `retry.go` unless the   \n" +
	"\tindented note stays indented\t\n" +
	"```go\n" +
	"func main() {   \n" +
	"\tif x  ==  y {\n" +
	"\t}\n" +
	"}\n" +
	"```\n" +
	"panic: runtime error: index out of range   \n" +
	"goroutine 1 [running]:\n" +
	"\tmain.go:12 +0x1d   \n" +
	"pkg/engine/runtime/origin.go   \n" +
	"thanks   "

func TestOptimizeCoding(t *testing.T) {
	got := OptimizeCoding(codingPrompt, true)
	want := "fix the failing test\n" +
		"Only change `retry.go` unless the\n" +
		"\tindented note stays indented\n" +
		"```go\n" +
		"func main() {   \n" +
		"\tif x  ==  y {\n" +
		"\t}\n" +
		"}\n" +
		"```\n" +
		"panic: runtime error: index out of range   \n" +
		"goroutine 1 [running]:\n" +
		"\tmain.go:12 +0x1d   \n" +
		"pkg/engine/runtime/origin.go   \n"
	assert.Equal(t, want, got, "only prose line ends and filler change")
	assert.Equal(t, strings.Replace(want, "fix the", "Please fix the", 1)+"thanks", OptimizeCoding(codingPrompt, false), "filler stays when stripping is off")
}

func TestOptimizeCodingProtects(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"unclosed fence protects the rest", "look:   \n```\ncode   \nmore   ", "look:\n```\ncode   \nmore   "},
		{"tilde fence", "~~~\n  a   \n~~~", "~~~\n  a   \n~~~"},
		{"longer closing fence", "````\nx   \n`````\nafter   ", "````\nx   \n`````\nafter"},
		{"tag block", "<added-content kind=\"file\">\nkeep   \n</added-content>", "<added-content kind=\"file\">\nkeep   \n</added-content>"},
		{"nested tag block", "<div>\n<div>\nkeep   \n</div>\nstill inside   \n</div>\nafter   ", "<div>\n<div>\nkeep   \n</div>\nstill inside   \n</div>\nafter"},
		{"unclosed tag is text", "<b>   \nnot closed   ", "<b>\nnot closed"},
		{"unclosed backtick protects its line", "run `go test   ", "run `go test   "},
		{"span closes on the same run length", "a ``x ` y`` b   ", "a ``x ` y`` b"},
		{"space before a span stays", "keep `a` space", "keep `a` space"},
		{"java trace", "    at com.x.Main(Main.java:3)   ", "    at com.x.Main(Main.java:3)   "},
		{"indented at prose is not a trace", "  at the top of the file   ", "  at the top of the file"},
		{"prose mentioning file:line strips filler", "Please check main.go:12 and fix it. Thanks!   ", "check main.go:12 and fix it."},
		{"python trace", "Traceback (most recent call last):   ", "Traceback (most recent call last):   "},
		{"carriage returns stay", "line  \r\nnext", "line\r\nnext"},
		{"filler after a block", "```\nPlease\n```\nPlease keep", "```\nPlease\n```\nkeep"},
		{"filler after blank lines", "\n\nPlease run it", "\n\nrun it"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, OptimizeCoding(c.in, true), c.name)
	}
}

func TestOptimizeGeneral(t *testing.T) {
	in := "Hello, could you   summarise\n\nthis   for me?\n" +
		"```\nkeep   this\n  indented\n```\n" +
		"and   `a  b`   too.\n" +
		"  {\"a\": 1,\n  \"b\": [1, 2]}  \n" +
		"/etc/hosts\n" +
		"end   "
	want := "summarise this for me?\n" +
		"```\nkeep   this\n  indented\n```\n" +
		"and `a  b` too. {\"a\":1,\"b\":[1,2]}\n" +
		"/etc/hosts\n" +
		"end"
	assert.Equal(t, want, OptimizeGeneral(in, true))
	assert.Equal(t, "`a` `b`", OptimizeGeneral("`a`   `b`", true), "space between spans collapses to one")
	assert.Equal(t, "`a`\n```\nx\n```\n", OptimizeGeneral("`a`  \n```\nx\n```\n", true), "a block still starts its line after an inline span")
	assert.Equal(t, "```\nx\n```\n```\ny\n```", OptimizeGeneral("```\nx\n```\n\n\n```\ny\n```", true), "blank prose between blocks goes")
	assert.Equal(t, "x `a`", OptimizeGeneral("x `a`   ", true), "trailing space at the end goes")
	assert.Equal(t, "Hi, there friend", OptimizeGeneral("Hi,   there friend", false))
	assert.Equal(t, "{not json", OptimizeGeneral("{not   json", true), "prose that is not JSON is only collapsed")
}

func TestGeneralJSON(t *testing.T) {
	assert.Equal(t, `see [1,2]`, OptimizeGeneral("see\n[1, 2]", true))
	assert.Equal(t, `{"k":"a  b"}`, OptimizeGeneral("{\"k\":  \"a  b\"}", true), "spaces inside JSON strings stay")
	assert.Equal(t, "x {\"a\":1} y", OptimizeGeneral("x\n  {\"a\":\n 1}  \ny", true), "multi-line JSON is found")
	assert.Equal(t, "[not json] here", OptimizeGeneral("[not   json]\nhere", true), "bracketed prose is only collapsed")
	assert.Equal(t, "{ open", OptimizeGeneral("{   open", true))

	many := strings.Repeat("[x]\n", jsonTries+2)
	assert.Equal(t, strings.TrimSpace(strings.Repeat("[x] ", jsonTries+2)), OptimizeGeneral("[\n"+many, true)[2:], "the search for an end gives up")
	huge := "[\n" + strings.Repeat("a", jsonMaxBytes) + "\n]"
	assert.True(t, strings.HasPrefix(OptimizeGeneral(huge, true), "[ a"), "and stops at its size bound")
}
