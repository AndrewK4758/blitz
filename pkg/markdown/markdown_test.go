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

package markdown

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/yuin/goldmark/ast"
)

func TestParse(t *testing.T) {
	doc, src := Parse([]byte("---\ntitle: x\n---\n# A *b* &amp; \\*c\\* `d`\n\ntext <b>raw</b> https://example.com\nline\n\n```go\nx := 1\ny := 2\n```\n"))
	assert.Equal(t, "A b & *c* d", FirstHeading(doc, src))
	para := doc.FirstChild().NextSibling()
	assert.Equal(t, "text raw https://example.com line", PlainText(para, src))
	code := para.NextSibling()
	assert.Equal(t, []string{"x := 1", "y := 2"}, Lines(code, src))
	assert.Equal(t, ast.KindFencedCodeBlock, code.Kind())
	empty, src := Parse([]byte("no heading"))
	assert.Empty(t, FirstHeading(empty, src))
}

func TestMath(t *testing.T) {
	src := "Inline $\\beta_1 = 0.5$, prices $5 and $10, \\$x\\$, $$x^2$$ shown, and $ not $.\n\n$$\n\\sum_{i=1}^n x_i\n$$\n\n$$E = mc^2$$\n\n# On $x$\n"
	doc, s := Parse([]byte(src))
	var inline []string
	var display []bool
	var blocks []string
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *Math:
			inline, display = append(inline, n.Source), append(display, n.Display)
		case *MathBlock:
			blocks = append(blocks, n.Source)
		}
		return ast.WalkContinue, nil
	})
	assert.Equal(t, []string{`\beta_1 = 0.5`, "x^2", "x"}, inline)
	assert.Equal(t, []bool{false, true, false}, display)
	assert.Equal(t, []string{`\sum_{i=1}^n x_i`, "E = mc^2"}, blocks)
	para := doc.FirstChild()
	assert.Contains(t, PlainText(para, s), "prices $5 and $10")
	assert.Contains(t, PlainText(para, s), "$ not $")
	assert.Equal(t, "On x", FirstHeading(doc, s))
}

func TestLocalPath(t *testing.T) {
	for _, tt := range []struct {
		dest, doc, want string
		ok              bool
	}{
		{"figs/plot.png", "notes/week1.md", "notes/figs/plot.png", true},
		{"./figs/plot.png", "notes/week1.md", "notes/figs/plot.png", true},
		{"my%20figs/plot%20two.png", "a.md", "my figs/plot two.png", true},
		{"/figs/plot.png", "notes/week1.md", "figs/plot.png", true},
		{"../img/a.png?raw=1#x", "notes/week1.md", "img/a.png", true},
		{"a.png", "", "a.png", true},
		{"../../out.png", "notes/w.md", "", false},
		{"https://example.com/a.png", "a.md", "", false},
		{"data:image/png;base64,xx", "a.md", "", false},
		{"#top", "a.md", "", false},
		{"", "a.md", "", false},
	} {
		got, ok := LocalPath(tt.dest, tt.doc)
		assert.Equal(t, tt.ok, ok, tt.dest)
		assert.Equal(t, tt.want, got, tt.dest)
	}
}

func TestLocalPathInRoot(t *testing.T) {
	for _, tt := range []struct {
		dest, doc, root, want string
		ok                    bool
	}{
		{"figs/a.png", "/ext/repo/docs/guide.md", "/ext/repo", "/ext/repo/docs/figs/a.png", true},
		{"/images/logo.png", "/ext/repo/docs/guide.md", "/ext/repo", "/ext/repo/images/logo.png", true},
		{"/ext/repo/images/logo.png", "/ext/repo/docs/guide.md", "/ext/repo", "/ext/repo/images/logo.png", true},
		{"../../other-ext/secret.png", "/ext/repo/docs/guide.md", "/ext/repo", "", false},
		{"figs/a.png", "C:/ext/repo/docs/guide.md", "C:/ext/repo", "C:/ext/repo/docs/figs/a.png", true},
		{"C:/ext/repo/img/a.png", "C:/ext/repo/docs/guide.md", "C:/ext/repo", "C:/ext/repo/img/a.png", true},
		{"D:/other/secret.png", "C:/ext/repo/docs/guide.md", "C:/ext/repo", "", false},
		{`C:\ext\repo\img\b.png`, "C:/ext/repo/docs/guide.md", "C:/ext/repo", "C:/ext/repo/img/b.png", true},
		{"figs/a.png", "/other/guide.md", "/ext/repo", "", false},
		{`C:\ext\img.png`, "docs/a.md", "", "", false},
		{`c:/ext/assets/logo.png`, "C:/Ext/docs/a.md", "C:/Ext", "C:/Ext/assets/logo.png", true},
		{"C:/Ext", "C:/Ext/docs/a.md", "C:/Ext", "", false},
		{"/ext/ro", "/ext/ro/docs/a.md", "/ext/ro", "", false},
		{"/ext/ro/img.png", "/ext/ro/docs/a.md", "/ext/ro", "/ext/ro/img.png", true},
		{".", "/ext/ro/a.md", "/ext/ro", "", false},
		{"img.png", "/other/a.md", "/ext/ro", "", false},
	} {
		got, ok := LocalPathInRoot(tt.dest, tt.doc, tt.root)
		assert.Equal(t, tt.ok, ok, "%s in %s", tt.dest, tt.root)
		assert.Equal(t, tt.want, got, "%s in %s", tt.dest, tt.root)
	}
}

func TestLocalPathInRootsCrossRoot(t *testing.T) {
	extRoots := []string{"/ext/repo", "C:/ext/win"}
	for _, tt := range []struct {
		name, dest, doc, own, primary, want string
		ok                                  bool
	}{
		{"ext doc to primary file", "/ws/app/images/logo.png", "/ext/repo/guide.md", "/ext/repo", "/ws/app", "images/logo.png", true},
		{"ext doc root-relative stays in ext", "/images/logo.png", "/ext/repo/guide.md", "/ext/repo", "/ws/app", "/ext/repo/images/logo.png", true},
		{"primary doc to ext file", "/ext/repo/docs/diagram.png", "guide.md", "", "/ws/app", "/ext/repo/docs/diagram.png", true},
		{"ext doc to win primary file", `C:\ws\app\img\pic.png`, "/ext/repo/guide.md", "/ext/repo", "C:/ws/app", "img/pic.png", true},
		{"escape primary rejected", "/ws/app/../secret.png", "/ext/repo/guide.md", "/ext/repo", "/ws/app", "", false},
		{"unmounted drive rejected", "D:/secret/a.png", "/ext/repo/guide.md", "/ext/repo", "/ws/app", "", false},
		{"win drive root external", "C:/img/a.png", "/ext/repo/guide.md", "/ext/repo", "/ws/app", "C:/img/a.png", true},
		{"empty dest rejected", "   ", "/ext/repo/guide.md", "/ext/repo", "/ws/app", "", false},
		{"url dest rejected", "https://example.com/a.png", "/ext/repo/guide.md", "/ext/repo", "/ws/app", "", false},
		{"fragment dest rejected", "#top", "/ext/repo/guide.md", "/ext/repo", "/ws/app", "", false},
		{"nested ext inside primary wins longest match", "/ws/app/vendor-ro/pic.png", "guide.md", "", "/ws/app", "/ws/app/vendor-ro/pic.png", true},
		{"bare root path rejected", "/ws/app", "/ext/repo/guide.md", "/ext/repo", "/ws/app", "", false},
	} {
		roots := append([]string{"", "/"}, extRoots...)
		roots = append(roots, "C:/", "/ws/app/vendor-ro")
		got, ok := LocalPathInRoots(tt.dest, tt.doc, tt.own, tt.primary, roots)
		assert.Equal(t, tt.ok, ok, tt.name)
		assert.Equal(t, tt.want, got, tt.name)
	}
}

func TestHTMLPicture(t *testing.T) {
	p, ok := HTMLPicture(`<img src="figs/plot.png" width="300" alt="A &amp; B">`)
	assert.True(t, ok)
	assert.Equal(t, Picture{Src: "figs/plot.png", Alt: "A & B", Width: 300}, p)
	p, ok = HTMLPicture("<IMG SRC='x.png' width=40px />\n")
	assert.True(t, ok)
	assert.Equal(t, 40, p.Width)
	for _, h := range []string{`<img alt="no src">`, `<p><img src="a.png"></p>`, `<b>x</b>`} {
		_, ok := HTMLPicture(h)
		assert.False(t, ok, h)
	}
}

// Displayed maths' edges: $$ that doesn't close on its line, an unclosed
// block, and the nodes' kinds and dumps.
func TestMathEdges(t *testing.T) {
	doc, src := Parse([]byte("$$x$ and more\n\n$$\nnever closed"))
	var kinds []ast.NodeKind
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering && (n.Kind() == KindMath || n.Kind() == KindMathBlock) {
			kinds = append(kinds, n.Kind())
			n.Dump(src, 0)
		}
		return ast.WalkContinue, nil
	})
	assert.Equal(t, []ast.NodeKind{KindMathBlock}, kinds, "only the unclosed block, to the end")
	inline, src := Parse([]byte("$a$"))
	inline.FirstChild().FirstChild().Dump(src, 0)
	assert.Equal(t, KindMath, inline.FirstChild().FirstChild().Kind())
}

// A $ looks only so far along its line for its close: a formula longer
// than maxInlineMath stays text, and a long line of $ that never close
// parses without scanning the rest of the line from each. A long
// displayed block keeps every line.
func TestMathLongLines(t *testing.T) {
	inline := func(src string) []string {
		doc, _ := Parse([]byte(src))
		var got []string
		_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
			if m, ok := n.(*Math); ok && entering {
				got = append(got, m.Source)
			}
			return ast.WalkContinue, nil
		})
		return got
	}
	cases := []struct {
		name string
		src  string
		want int // formulas found
	}{
		{"a formula within the bound", "$" + strings.Repeat("x", maxInlineMath-10) + "$", 1},
		{"a formula past it", "$" + strings.Repeat("x", maxInlineMath+10) + "$", 0},
		{"a long line that never closes", strings.Repeat("$a ", 50_000), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Len(t, inline(tc.src), tc.want)
		})
	}
	lines := make([]string, 2000)
	for i := range lines {
		lines[i] = fmt.Sprintf("x_{%d}", i)
	}
	doc, _ := Parse([]byte("$$\n" + strings.Join(lines, "\n") + "\n$$\n"))
	block, ok := doc.FirstChild().(*MathBlock)
	require.True(t, ok)
	assert.Equal(t, strings.Join(lines, "\n"), block.Source)
}
