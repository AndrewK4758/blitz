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
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// This file splits a PowerShell script into the simple commands the command
// policy checks, as extractCommands does for bash. PowerShell has no parser
// in Go, so this is a small recursive-descent scanner over the subset of the
// language scripts use. It is a guardrail: whatever it can't split with
// confidence is a parse error (Evaluate then asks or refuses) or an
// unverified command, never a guess.

// psAliases lists the common built-in aliases of PowerShell cmdlets. A
// command written under any of these names matches rules written under the
// cmdlet's name or any of its aliases.
var psAliases = map[string][]string{
	"Remove-Item":       {"rm", "ri", "del", "erase", "rd", "rmdir"},
	"Get-ChildItem":     {"ls", "dir", "gci"},
	"Get-Content":       {"cat", "gc", "type"},
	"Set-Content":       {"sc"},
	"Add-Content":       {"ac"},
	"Copy-Item":         {"cp", "copy", "cpi"},
	"Move-Item":         {"mv", "move", "mi"},
	"Rename-Item":       {"ren", "rni"},
	"Set-Location":      {"cd", "chdir", "sl"},
	"Get-Location":      {"pwd", "gl"},
	"Push-Location":     {"pushd"},
	"Pop-Location":      {"popd"},
	"Invoke-WebRequest": {"iwr", "curl", "wget"},
	"Invoke-RestMethod": {"irm"},
	"Invoke-Expression": {"iex"},
	"Invoke-Command":    {"icm"},
	"Invoke-Item":       {"ii"},
	"Start-Process":     {"start", "saps"},
	"Stop-Process":      {"kill", "spps"},
	"Get-Process":       {"ps", "gps"},
	"ForEach-Object":    {"foreach", "%"},
	"Where-Object":      {"where", "?"},
	"Write-Output":      {"echo", "write"},
	"New-Item":          {"ni"},
	"Get-Item":          {"gi"},
	"Set-Item":          {"si"},
	"Clear-Content":     {"clc"},
	"Get-Command":       {"gcm"},
	"Select-String":     {"sls"},
	"Select-Object":     {"select"},
	"Sort-Object":       {"sort"},
	"Measure-Object":    {"measure"},
	"Tee-Object":        {"tee"},
	"Set-Alias":         {"sal"},
	"New-Alias":         {"nal"},
	"Set-Variable":      {"set", "sv"},
	"Start-Sleep":       {"sleep"},
	"Start-Job":         {"sajb"},
	"Import-Module":     {"ipmo"},
	"Clear-Host":        {"cls", "clear"},
}

// psAliasCanon maps a lowercased cmdlet name or alias to the cmdlet's name.
var psAliasCanon = func() map[string]string {
	m := map[string]string{}
	for canon, aliases := range psAliases {
		m[strings.ToLower(canon)] = canon
		for _, a := range aliases {
			m[a] = canon
		}
	}
	return m
}()

// psExeExts are the executable extensions a command name matches without.
var psExeExts = []string{".exe", ".cmd", ".bat", ".com", ".ps1"}

// psBaseName returns a command name's last path element, after `\` or `/`,
// without an executable extension.
func psBaseName(name string) string {
	if i := strings.LastIndexAny(name, `\/`); i >= 0 {
		name = name[i+1:]
	}
	lower := strings.ToLower(name)
	for _, ext := range psExeExts {
		if strings.HasSuffix(lower, ext) && len(name) > len(ext) {
			return name[:len(name)-len(ext)]
		}
	}
	return name
}

// psCommandKey returns the lookup key for a command name: its base name,
// lowercased, with typographic dashes (which PowerShell reads as '-') made
// plain.
func psCommandKey(name string) string {
	return strings.ToLower(normalizeDashes(psBaseName(name)))
}

// normalizeDashes replaces the en dash, em dash and horizontal bar, which
// PowerShell accepts as '-', with '-'.
func normalizeDashes(s string) string {
	return strings.Map(func(r rune) rune {
		if isDash(r) {
			return '-'
		}
		return r
	}, s)
}

// psNameForms returns the names a PowerShell command name matches rules
// under: as written, by base name without an executable extension,
// lowercased, and, for a known cmdlet or alias, the cmdlet's name and every
// alias of it.
func psNameForms(w string) []string {
	out := []string{w}
	add := func(s string) {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	base := psBaseName(w)
	add(base)
	add(strings.ToLower(w))
	add(strings.ToLower(base))
	if canon, ok := psAliasCanon[psCommandKey(w)]; ok {
		add(canon)
		add(strings.ToLower(canon))
		for _, a := range psAliases[canon] {
			add(a)
		}
	}
	return out
}

// psCommand returns a PowerShell simple command (see newSimpleCommand).
func psCommand(words []string, dyn []bool) simpleCommand {
	c := newSimpleCommand(words, dyn)
	c.ps = true
	return c
}

// psSafeMethods are .NET methods a script may call without the call making
// the script unverified: they compute values and touch nothing outside it.
// Any other method call (such as [IO.File]::Delete or $sb.Invoke) can do
// anything, and no command rule can see it.
var psSafeMethods = map[string]bool{
	"tostring": true, "tolower": true, "toupper": true, "tolowerinvariant": true, "toupperinvariant": true,
	"trim": true, "trimstart": true, "trimend": true, "split": true, "replace": true, "contains": true,
	"startswith": true, "endswith": true, "substring": true, "indexof": true, "lastindexof": true,
	"padleft": true, "padright": true, "equals": true, "gettype": true, "compareto": true, "gethashcode": true,
	"join": true, "format": true, "isnullorempty": true, "isnullorwhitespace": true, "containskey": true,
	"containsvalue": true, "add": true, "toarray": true, "combine": true, "getfilename": true,
	"getextension": true, "getdirectoryname": true, "getfilenamewithoutextension": true,
	"round": true, "floor": true, "ceiling": true, "abs": true, "max": true, "min": true, "pow": true,
	"sqrt": true, "parse": true, "tryparse": true, "ismatch": true, "match": true, "matches": true,
	"escape": true, "unescape": true,
}

// psKeywords are the PowerShell keywords recognised at the start of a
// statement.
var psKeywords = map[string]bool{
	"if": true, "elseif": true, "else": true, "switch": true, "foreach": true, "for": true, "while": true,
	"do": true, "until": true, "try": true, "catch": true, "finally": true, "trap": true, "function": true,
	"filter": true, "param": true, "begin": true, "process": true, "end": true, "clean": true,
	"dynamicparam": true, "return": true, "throw": true, "exit": true, "break": true, "continue": true,
	"class": true, "enum": true, "using": true, "data": true, "workflow": true, "configuration": true,
	"in": true,
}

// psMaxNesting bounds how deeply brackets, blocks and subexpressions may
// nest in one script; deeper is a parse error.
const psMaxNesting = 100

// psEOF is what psParser.peek returns at the end of the script.
const psEOF rune = -1

// Expression contexts for psParser.scanExpr.
const (
	exprStatement = iota // a statement or pipeline element
	exprArgs             // method arguments or a parameter list: (...)
	exprIndex            // an index: [...] after a value
	exprType             // a type literal or attribute: [...]
	exprAttr             // an attribute's arguments: [Name(...)]
)

// psParseError carries a syntax error out of the parser (by panic, which
// extractPowerShellCommands recovers).
type psParseError struct{ err error }

// psParser scans one PowerShell script, collecting its simple commands.
type psParser struct {
	src  []rune
	pos  int
	nest int // current syntactic nesting
	// depth is the nested-shell depth (pwsh -c, bash -c) of this script.
	depth int
	cmds  []simpleCommand
	// nestedErr is the first error from a nested shell's script, which
	// doesn't stop this one being split.
	nestedErr error
}

// psWord is one command argument as scanned.
type psWord struct {
	text  string // its value, or its source text if dynamic or a block
	dyn   bool   // depends on runtime expansion
	block bool   // a script block { ... }, whose commands were extracted
}

// extractPowerShellCommands is extractCommands for a PowerShell script.
func extractPowerShellCommands(script string, depth int) (cmds []simpleCommand, err error) {
	if depth > maxNestedShellDepth {
		return []simpleCommand{{words: []string{"<nested shell>"}, unverified: "shell nesting too deep"}}, nil
	}
	p := &psParser{src: []rune(script), depth: depth}
	defer func() {
		if r := recover(); r != nil {
			pe, ok := r.(psParseError)
			if !ok {
				panic(r)
			}
			// What parsed before the error is still checked.
			cmds, err = p.cmds, pe.err
		}
	}()
	p.parseStatements(0)
	return p.cmds, p.nestedErr
}

// fail stops the parse with a syntax error at the current position.
func (p *psParser) fail(format string, args ...any) {
	line, col := 1, 1
	for _, r := range p.src[:min(p.pos, len(p.src))] {
		if r == '\n' {
			line, col = line+1, 1
		} else {
			col++
		}
	}
	panic(psParseError{fmt.Errorf("%d:%d: %s", line, col, fmt.Sprintf(format, args...))})
}

func (p *psParser) enter() {
	p.nest++
	if p.nest > psMaxNesting {
		p.fail("the script nests too deeply")
	}
}

func (p *psParser) leave() { p.nest-- }

func (p *psParser) peek() rune { return p.peekAt(0) }

func (p *psParser) peekAt(n int) rune {
	if i := p.pos + n; i >= 0 && i < len(p.src) {
		return p.src[i]
	}
	return psEOF
}

func isNewline(r rune) bool { return r == '\n' || r == '\r' }

// isPSSpace reports inline whitespace (not a newline).
func isPSSpace(r rune) bool { return r >= 0 && !isNewline(r) && unicode.IsSpace(r) }

func isDash(r rune) bool { return r == '-' || r == '–' || r == '—' || r == '―' }

// PowerShell reads typographic quotes as plain ones.
func isSingleQuote(r rune) bool {
	return r == '\'' || r == '‘' || r == '’' || r == '‚' || r == '‛'
}

func isDoubleQuote(r rune) bool { return r == '"' || r == '“' || r == '”' || r == '„' }

func isQuote(r rune) bool { return isSingleQuote(r) || isDoubleQuote(r) }

func isIdentStart(r rune) bool { return r == '_' || r >= 0 && unicode.IsLetter(r) }

func isIdentChar(r rune) bool { return isIdentStart(r) || r >= 0 && unicode.IsDigit(r) }

// atStatementEnd reports whether the next character ends a statement.
func (p *psParser) atStatementEnd() bool {
	r := p.peek()
	return r == psEOF || isNewline(r) || r == ';' || r == ')' || r == '}'
}

// atWordEnd reports whether the next character ends a command's words.
func (p *psParser) atWordEnd() bool {
	r := p.peek()
	return p.atStatementEnd() || r == '|' || r == '&'
}

// skipNewline consumes one line break (\n, \r or \r\n).
func (p *psParser) skipNewline() {
	if p.peek() == '\r' {
		p.pos++
	}
	if p.peek() == '\n' {
		p.pos++
	}
}

// skipComment consumes a comment if one starts here.
func (p *psParser) skipComment() bool {
	switch {
	case p.peek() == '<' && p.peekAt(1) == '#':
		for p.pos += 2; !(p.peek() == '#' && p.peekAt(1) == '>'); p.pos++ {
			if p.peek() == psEOF {
				p.fail("missing the end of a <# #> comment")
			}
		}
		p.pos += 2
	case p.peek() == '#':
		for !isNewline(p.peek()) && p.peek() != psEOF {
			p.pos++
		}
	default:
		return false
	}
	return true
}

// skipInline skips spaces, line continuations and comments, stopping at a
// line break.
func (p *psParser) skipInline() {
	for {
		switch r := p.peek(); {
		case isPSSpace(r):
			p.pos++
		case r == '`' && isNewline(p.peekAt(1)):
			p.pos++
			p.skipNewline()
		case p.skipComment():
		default:
			return
		}
	}
}

// skipAll skips whitespace, line breaks and comments.
func (p *psParser) skipAll() {
	for {
		p.skipInline()
		if !isNewline(p.peek()) {
			return
		}
		p.pos++
	}
}

// parseStatements parses statements up to close (consumed), or to the end
// of the script when close is 0.
func (p *psParser) parseStatements(close rune) {
	p.enter()
	defer p.leave()
	for {
		p.skipAll()
		switch r := p.peek(); {
		case r == psEOF:
			if close != 0 {
				p.fail("missing closing %q", string(close))
			}
			return
		case r == close:
			p.pos++
			return
		case r == ';':
			p.pos++
			continue
		}
		p.parseStatement()
		p.skipInline()
		switch r := p.peek(); {
		case r == psEOF, r == close, isNewline(r), r == ';':
		case r == '&' && p.peekAt(1) != '&':
			p.pos++ // a background job: ends the statement
		default:
			p.fail("unexpected %q", string(r))
		}
	}
}

// keyword returns the keyword starting here, lowercased, and its length.
func (p *psParser) keyword() (string, int) {
	n := 0
	for isIdentChar(p.peekAt(n)) {
		n++
	}
	if n == 0 {
		return "", 0
	}
	switch next := p.peekAt(n); {
	case next == psEOF, isPSSpace(next), isNewline(next), strings.ContainsRune("({;)}|&", next):
	default:
		return "", 0
	}
	kw := strings.ToLower(string(p.src[p.pos : p.pos+n]))
	if !psKeywords[kw] {
		return "", 0
	}
	return kw, n
}

// parseStatement parses one statement: a keyword statement or a pipeline
// chain.
func (p *psParser) parseStatement() {
	if p.peek() == ':' && isIdentStart(p.peekAt(1)) { // a loop label
		for p.pos++; isIdentChar(p.peek()); p.pos++ {
		}
		p.skipInline()
	}
	kw, n := p.keyword()
	if kw == "" {
		p.parseChain()
		return
	}
	start := p.pos
	p.pos += n
	switch kw {
	case "if":
		p.parseCondition()
		p.parseBlock()
		for {
			save := p.pos
			p.skipAll()
			switch next, m := p.keyword(); next {
			case "elseif":
				p.pos += m
				p.parseCondition()
				p.parseBlock()
				continue
			case "else":
				p.pos += m
				p.parseBlock()
			default:
				p.pos = save
			}
			return
		}
	case "while":
		p.parseCondition()
		p.parseBlock()
	case "for":
		p.parseCondition() // (init; condition; step)
		p.parseBlock()
	case "foreach":
		p.parseForeachHeader()
		p.parseBlock()
	case "do":
		p.parseBlock()
		p.skipAll()
		next, m := p.keyword()
		if next != "while" && next != "until" {
			p.fail("missing while or until after a do block")
		}
		p.pos += m
		p.parseCondition()
	case "switch":
		p.parseSwitch()
	case "try":
		p.parseTry()
	case "trap":
		p.skipInline()
		if p.peek() == '[' {
			p.pos++
			p.scanExpr(exprType, ']', false)
		}
		p.parseBlock()
	case "function", "filter":
		p.skipInline()
		n := 0
		for r := p.peek(); r != psEOF && !isPSSpace(r) && !isNewline(r) && r != '(' && r != '{'; r = p.peek() {
			p.pos++
			n++
		}
		if n == 0 {
			p.fail("missing the %s name", kw)
		}
		p.skipAll()
		if p.peek() == '(' {
			p.pos++
			p.scanExpr(exprArgs, ')', false)
		}
		p.parseBlock()
	case "param":
		p.skipInline()
		if p.peek() != '(' {
			p.fail("missing ( after param")
		}
		p.pos++
		p.scanExpr(exprArgs, ')', false)
	case "begin", "process", "end", "clean", "dynamicparam":
		// Named blocks of a function body; otherwise an ordinary command.
		p.skipAll()
		if p.peek() != '{' {
			p.pos = start
			p.parseChain()
			return
		}
		p.parseBlock()
	case "return", "throw", "exit":
		p.skipInline()
		if !p.atWordEnd() {
			p.parseChain()
		}
	case "break", "continue":
		p.skipInline()
		for isIdentChar(p.peek()) || p.peek() == ':' {
			p.pos++
		}
	case "elseif", "else", "catch", "finally", "until", "in":
		p.pos = start
		p.fail("unexpected %q", kw)
	default: // class, enum, using, data, workflow, configuration, ...
		p.pos = start
		p.fail("PowerShell %q statements aren't supported", kw)
	}
}

// parseCondition parses a parenthesized condition: ( statements ).
func (p *psParser) parseCondition() {
	p.skipAll()
	if p.peek() != '(' {
		p.fail("missing (")
	}
	p.pos++
	p.parseStatements(')')
}

// parseBlock parses a statement block: { statements }.
func (p *psParser) parseBlock() {
	p.skipAll()
	if p.peek() != '{' {
		p.fail("missing {")
	}
	p.pos++
	p.parseStatements('}')
}

// parseForeachHeader parses foreach's ($var in pipeline).
func (p *psParser) parseForeachHeader() {
	p.skipInline()
	if p.peek() != '(' {
		p.fail("missing ( after foreach")
	}
	p.pos++
	p.skipAll()
	if p.peek() != '$' || !p.scanDollar() {
		p.fail("missing the foreach variable")
	}
	p.skipAll()
	if kw, n := p.keyword(); kw == "in" {
		p.pos += n
	} else {
		p.fail("missing in")
	}
	p.skipAll()
	p.parseStatement()
	p.skipAll()
	if p.peek() != ')' {
		p.fail("missing ) after the foreach collection")
	}
	p.pos++
}

// parseSwitch parses switch [-options] (value) | -file path { clauses }.
func (p *psParser) parseSwitch() {
	file := false
	for {
		p.skipInline()
		if !isDash(p.peek()) {
			break
		}
		w := p.scanWord(false)
		opt := strings.ToLower(strings.TrimLeftFunc(w.text, isDash))
		switch {
		case opt != "" && strings.HasPrefix("file", opt):
			p.skipInline()
			if p.atWordEnd() {
				p.fail("missing the switch -file path")
			}
			p.scanWord(false)
			file = true
		case opt != "" && (strings.HasPrefix("regex", opt) || strings.HasPrefix("wildcard", opt) ||
			strings.HasPrefix("exact", opt) || strings.HasPrefix("casesensitive", opt)):
		default:
			p.fail("unknown switch option %q", w.text)
		}
	}
	if !file {
		p.parseCondition()
	}
	p.skipAll()
	if p.peek() != '{' {
		p.fail("missing { after switch")
	}
	p.pos++
	p.enter()
	defer p.leave()
	for {
		p.skipAll()
		switch r := p.peek(); {
		case r == psEOF:
			p.fail("missing closing \"}\"")
		case r == '}':
			p.pos++
			return
		case r == ';':
			p.pos++
			continue
		case r == '{':
			p.pos++
			p.parseStatements('}')
		case r == '(':
			p.pos++
			p.parseStatements(')')
		default:
			p.scanWord(false) // a value, string, variable or default
		}
		p.parseBlock()
	}
}

// parseTry parses try { } catch [types] { } ... finally { }.
func (p *psParser) parseTry() {
	p.parseBlock()
	clauses := 0
	for {
		save := p.pos
		p.skipAll()
		kw, n := p.keyword()
		switch kw {
		case "catch":
			p.pos += n
			for {
				p.skipInline()
				if p.peek() != '[' {
					break
				}
				p.pos++
				p.scanExpr(exprType, ']', false)
				p.skipInline()
				if p.peek() == ',' {
					p.pos++
					p.skipAll()
				}
			}
			p.parseBlock()
			clauses++
			continue
		case "finally":
			p.pos += n
			p.parseBlock()
			clauses++
		default:
			p.pos = save
		}
		if clauses == 0 {
			p.fail("try needs a catch or finally block")
		}
		return
	}
}

// parseChain parses pipelines joined by && and ||.
func (p *psParser) parseChain() {
	p.parsePipeline(true)
	for {
		p.skipInline()
		if r := p.peek(); (r == '&' || r == '|') && p.peekAt(1) == r {
			p.pos += 2
			p.skipAll()
			p.parsePipeline(false)
			continue
		}
		return
	}
}

// parsePipeline parses elements joined by |. Only a statement's first
// element may be an assignment.
func (p *psParser) parsePipeline(first bool) {
	p.parseElement(first)
	for {
		p.skipInline()
		if p.peek() == '|' && p.peekAt(1) != '|' {
			p.pos++
			p.skipAll()
			p.parseElement(false)
			continue
		}
		return
	}
}

// psNumberRe matches a PowerShell number literal's start.
var psNumberRe = regexp.MustCompile(`^(?i:0x[0-9a-f]+|0b[01]+|[0-9]+(?:\.[0-9]+)?(?:e[+-]?[0-9]+)?)(?i:ul|us|uy|l|d|u|y|s|n)?(?i:kb|mb|gb|tb|pb)?`)

// atNumber reports whether a number literal (not a command such as 7z)
// starts here.
func (p *psParser) atNumber() bool {
	end := min(p.pos+64, len(p.src))
	m := psNumberRe.FindString(string(p.src[p.pos:end]))
	if m == "" {
		return false
	}
	next := p.peekAt(len(m))
	return !isIdentChar(next) && next != '\\' && next != '/' && next != ':' && !(next == '.' && isIdentStart(p.peekAt(len(m)+1)))
}

// startsExpression reports whether a pipeline element starting here is an
// expression rather than a command.
func (p *psParser) startsExpression() bool {
	switch r := p.peek(); {
	case r == '$', isQuote(r), isDash(r), strings.ContainsRune("(@[!,+{", r):
		return true
	case r == '.':
		return unicode.IsDigit(p.peekAt(1))
	case r >= '0' && r <= '9':
		return p.atNumber()
	}
	return false
}

// atRedirect reports whether a redirection operator starts here.
func (p *psParser) atRedirect() bool {
	r := p.peek()
	return r == '>' || (r == '*' || r >= '1' && r <= '6') && p.peekAt(1) == '>'
}

// parseElement parses one pipeline element: a command or an expression.
func (p *psParser) parseElement(first bool) {
	p.skipInline()
	switch r := p.peek(); {
	case p.atWordEnd() && !(r == '&' && p.peekAt(1) != '&'):
		p.fail("missing a command")
	case r == '&':
		p.pos++
		p.parseCommand('&')
	case r == '.' && p.dotIsCall():
		p.pos++
		p.parseCommand('.')
	case p.startsExpression():
		p.scanExpr(exprStatement, 0, first)
	case p.atRedirect():
		p.fail("missing a command before the redirection")
	default:
		p.parseCommand(0)
	}
}

// dotIsCall reports whether the '.' here dot-sources what follows (". x"),
// rather than starting a path (".\x.ps1").
func (p *psParser) dotIsCall() bool {
	n := p.peekAt(1)
	if n == psEOF || isNewline(n) {
		p.fail("missing what to dot-source")
	}
	return isPSSpace(n) || isQuote(n) || n == '{' || n == '$' || n == '('
}

// parseCommand parses a command's words and redirections. call is '&' or
// '.' after a call operator, or 0.
func (p *psParser) parseCommand(call rune) {
	start := len(p.cmds)
	var words []psWord
	for {
		p.skipInline()
		if p.atWordEnd() {
			break
		}
		if p.atRedirect() {
			p.parseRedirect()
			continue
		}
		if p.peek() == '<' {
			p.fail("the '<' operator isn't supported")
		}
		if p.peek() == '-' && p.peekAt(1) == '-' && p.peekAt(2) == '%' {
			p.fail("the stop-parsing token --%% isn't supported")
		}
		words = append(words, p.scanWord(len(words) == 0))
	}
	if len(words) == 0 {
		p.fail("missing a command after %q", string(call))
	}
	if words[0].block {
		return // & { ... }: the block's commands are already extracted
	}
	texts := make([]string, len(words))
	dyn := make([]bool, len(words))
	for i, w := range words {
		texts[i], dyn[i] = w.text, w.dyn
	}
	var c simpleCommand
	if call == '.' {
		c = psCommand(append([]string{"."}, texts...), append([]bool{false}, dyn...))
		c.unverified = "dot-sourcing runs a script in the current scope"
	} else {
		c = psCommand(texts, dyn)
	}
	inner, err := expandPowerShell(&c, p.depth)
	if err != nil {
		// A nested script that doesn't parse: what parsed of it is checked,
		// and the error says the rest couldn't be.
		if p.nestedErr == nil {
			p.nestedErr = err
		}
		c.unverified = "its script can't be parsed"
	}
	p.cmds = slices.Insert(p.cmds, start, append([]simpleCommand{c}, inner...)...)
}

// parseRedirect parses a redirection, recording a file it writes.
func (p *psParser) parseRedirect() {
	if p.peek() != '>' {
		p.pos++ // the stream: 2> *>
	}
	p.pos++
	if p.peek() == '>' {
		p.pos++
	}
	if p.peek() == '&' { // 2>&1: merges streams
		p.pos++
		if r := p.peek(); r < '1' || r > '6' {
			p.fail("bad stream redirection")
		}
		p.pos++
		return
	}
	p.skipInline()
	if p.atWordEnd() || p.atRedirect() || p.peek() == '<' {
		p.fail("missing the file to redirect to")
	}
	target := p.scanWord(false).text
	switch strings.ToLower(target) {
	case "$null", "${null}", "nul", "/dev/null":
		return
	}
	p.cmds = append(p.cmds, simpleCommand{words: []string{">", target}, redirect: target})
}

// scanWord scans one command argument (or, with name, a command name).
func (p *psParser) scanWord(name bool) psWord {
	start := p.pos
	var sb strings.Builder
	dyn, blockAt, blockEnd := false, -1, -1
	bare := false // unquoted text seen
	for {
		r := p.peek()
		if r == psEOF || isPSSpace(r) || isNewline(r) || strings.ContainsRune(";|&)}>", r) {
			break
		}
		if name && bare && (isQuote(r) || r == '$' || r == '(' || r == '{') {
			if r == '(' || r == '{' {
				break // Remove-Item(x): the name ends at the bracket
			}
			p.fail("a command name mixing bare and quoted or variable text isn't supported")
		}
		switch {
		case r == '<':
			p.fail("the '<' operator isn't supported")
		case isSingleQuote(r):
			sb.WriteString(p.scanSingleQuoted())
		case isDoubleQuote(r):
			s, d := p.scanDoubleQuoted()
			sb.WriteString(s)
			dyn = dyn || d
		case r == '`':
			if isNewline(p.peekAt(1)) {
				goto done // a line continuation ends the word
			}
			p.pos++
			sb.WriteString(p.escape())
			bare = true
		case r == '$':
			s := p.pos
			if p.scanDollar() {
				dyn = true
				p.memberChain(s)
			} else {
				sb.WriteRune('$')
				bare = true
			}
		case r == '@' && p.pos == start && p.peekAt(1) == '(':
			p.pos += 2
			p.parseStatements(')')
			p.memberChain(start)
			dyn = true
		case r == '@' && p.pos == start && p.peekAt(1) == '{':
			p.pos += 2
			p.parseHashtable()
			dyn = true
		case r == '@' && p.pos == start && isQuote(p.peekAt(1)):
			s, d := p.scanHereString()
			sb.WriteString(s)
			dyn = dyn || d
		case r == '@' && p.pos == start && isIdentStart(p.peekAt(1)): // @splat
			for p.pos++; isIdentChar(p.peek()); p.pos++ {
			}
			dyn = true
		case r == '(':
			s := p.pos
			p.pos++
			p.parseStatements(')')
			p.memberChain(s)
			dyn = true
		case r == '{':
			if p.pos == start {
				blockAt = p.pos
			} else {
				dyn = true
			}
			p.pos++
			p.parseStatements('}')
			blockEnd = p.pos
		default:
			if r == '*' || r == '[' || r == '?' && !(p.pos == start && p.atWordEndAt(1)) {
				dyn = true // a wildcard, which native commands expand
			}
			sb.WriteRune(r)
			p.pos++
			bare = true
		}
	}
done:
	raw := string(p.src[start:p.pos])
	switch {
	case blockAt == start && blockEnd == p.pos:
		return psWord{text: raw, block: true}
	case blockAt == start || dyn:
		return psWord{text: raw, dyn: true}
	}
	return psWord{text: sb.String()}
}

// atWordEndAt reports whether a word ends n characters ahead.
func (p *psParser) atWordEndAt(n int) bool {
	r := p.peekAt(n)
	return r == psEOF || isPSSpace(r) || isNewline(r) || strings.ContainsRune(";|&)}>", r)
}

// escape decodes the backtick escape whose character is next.
func (p *psParser) escape() string {
	r := p.peek()
	if r == psEOF {
		p.fail("a backtick ends the script")
	}
	p.pos++
	switch r {
	case '0':
		return "\x00"
	case 'a':
		return "\a"
	case 'b':
		return "\b"
	case 'e':
		return "\x1b"
	case 'f':
		return "\f"
	case 'n':
		return "\n"
	case 'r':
		return "\r"
	case 't':
		return "\t"
	case 'v':
		return "\v"
	case 'u':
		if p.peek() != '{' {
			return "u"
		}
		var v rune
		for p.pos++; p.peek() != '}'; p.pos++ {
			d := p.peek()
			switch {
			case d >= '0' && d <= '9':
				v = v*16 + d - '0'
			case d >= 'a' && d <= 'f', d >= 'A' && d <= 'F':
				v = v*16 + unicode.ToLower(d) - 'a' + 10
			default:
				p.fail("bad `u{} escape")
			}
			if v > unicode.MaxRune {
				p.fail("bad `u{} escape")
			}
		}
		p.pos++
		return string(v)
	}
	return string(r)
}

// scanSingleQuoted scans a '...' string (” is a quote) and returns its
// value.
func (p *psParser) scanSingleQuoted() string {
	var sb strings.Builder
	for p.pos++; ; p.pos++ {
		r := p.peek()
		switch {
		case r == psEOF:
			p.fail("missing the closing quote of a string")
		case isSingleQuote(r):
			if !isSingleQuote(p.peekAt(1)) {
				p.pos++
				return sb.String()
			}
			p.pos++
			sb.WriteRune('\'')
		default:
			sb.WriteRune(r)
		}
	}
}

// scanDoubleQuoted scans a "..." string and returns its value and whether
// it expands variables or subexpressions (whose commands are extracted).
func (p *psParser) scanDoubleQuoted() (string, bool) {
	var sb strings.Builder
	dyn := false
	p.pos++
	for {
		switch r := p.peek(); {
		case r == psEOF:
			p.fail("missing the closing quote of a string")
		case isDoubleQuote(r):
			p.pos++
			if !isDoubleQuote(p.peek()) {
				return sb.String(), dyn
			}
			p.pos++
			sb.WriteRune('"')
		case r == '`':
			p.pos++
			sb.WriteString(p.escape())
		case r == '$':
			if p.scanDollar() {
				dyn = true
			} else {
				sb.WriteRune('$')
			}
		default:
			sb.WriteRune(r)
			p.pos++
		}
	}
}

// scanHereString scans a here-string, @'...'@ or @"..."@, and returns its
// value and whether it expands.
func (p *psParser) scanHereString() (string, bool) {
	expand := isDoubleQuote(p.peekAt(1))
	closing := isSingleQuote
	if expand {
		closing = isDoubleQuote
	}
	p.pos += 2
	for isPSSpace(p.peek()) {
		p.pos++
	}
	if !isNewline(p.peek()) {
		p.fail("a here-string's opening quote must end its line")
	}
	p.skipNewline()
	var sb strings.Builder
	dyn, lineStart := false, true
	for {
		r := p.peek()
		if lineStart {
			// The closing quote starts a line; indentation is allowed, as
			// reading too little as text is the safe mistake.
			n := 0
			for isPSSpace(p.peekAt(n)) {
				n++
			}
			if closing(p.peekAt(n)) && p.peekAt(n+1) == '@' {
				p.pos += n + 2
				return strings.TrimRight(sb.String(), "\r\n"), dyn
			}
		}
		lineStart = false
		switch {
		case r == psEOF:
			p.fail("missing the end of a here-string")
		case isNewline(r):
			sb.WriteRune(r)
			p.pos++
			lineStart = true
		case expand && r == '`':
			p.pos++
			sb.WriteString(p.escape())
		case expand && r == '$':
			if p.scanDollar() {
				dyn = true
			} else {
				sb.WriteRune('$')
			}
		default:
			sb.WriteRune(r)
			p.pos++
		}
	}
}

// scanDollar scans what follows a '$': a variable, ${...} or a $(...)
// subexpression (whose commands are extracted). It returns false, having
// consumed only the '$', when the '$' is literal.
func (p *psParser) scanDollar() bool {
	switch n := p.peekAt(1); {
	case n == '(':
		p.pos += 2
		p.parseStatements(')')
	case n == '{':
		for p.pos += 2; p.peek() != '}'; p.pos++ {
			switch p.peek() {
			case psEOF:
				p.fail("missing the closing } of a ${} variable")
			case '`':
				p.pos++
			}
		}
		p.pos++
	case n == '$' || n == '?' || n == '^':
		p.pos += 2
	case isIdentChar(n):
		for p.pos++; ; {
			for isIdentChar(p.peek()) {
				p.pos++
			}
			if p.peek() != ':' || !isIdentChar(p.peekAt(1)) {
				break
			}
			p.pos++ // $env:X, $script:x
		}
	default:
		p.pos++
		return false
	}
	return true
}

// memberChain scans member accesses, method calls and indexes after a
// value that started at start. A method call that isn't known to be
// harmless is recorded as an unverified command.
func (p *psParser) memberChain(start int) { p.members(start, true) }

// members is memberChain; without index, a '[' isn't an index (after a type
// literal it starts another one: [Parameter()][string]).
func (p *psParser) members(start int, index bool) {
	for {
		var skip int
		switch r := p.peek(); {
		case r == '[' && index:
			p.pos++
			p.scanExpr(exprIndex, ']', false)
			continue
		case r == '.':
			skip = 1
		case r == ':' && p.peekAt(1) == ':':
			skip = 2
		default:
			return
		}
		m := p.peekAt(skip)
		if !isIdentStart(m) && m != '$' && !isQuote(m) {
			return
		}
		p.pos += skip
		var name string
		dynName := false
		switch {
		case isIdentStart(m):
			s := p.pos
			for isIdentChar(p.peek()) {
				p.pos++
			}
			name = string(p.src[s:p.pos])
		case m == '$':
			p.scanDollar()
			dynName = true
		case isSingleQuote(m):
			name = p.scanSingleQuoted()
		default:
			name, dynName = p.scanDoubleQuoted()
		}
		if p.peek() != '(' {
			continue // a property
		}
		p.pos++
		p.scanExpr(exprArgs, ')', false)
		if dynName || !psSafeMethods[strings.ToLower(name)] {
			p.cmds = append(p.cmds, simpleCommand{words: []string{string(p.src[start:p.pos])}, dyn: []bool{false},
				unverified: "a .NET method call can't be checked", ps: true})
		}
	}
}

// parseHashtable parses a hashtable's entries, key = statement, after @{.
func (p *psParser) parseHashtable() {
	p.enter()
	defer p.leave()
	for {
		p.skipAll()
		switch r := p.peek(); {
		case r == psEOF:
			p.fail("missing the closing } of a hashtable")
		case r == '}':
			p.pos++
			return
		case r == ';':
			p.pos++
			continue
		case isSingleQuote(r):
			p.scanSingleQuoted()
		case isDoubleQuote(r):
			p.scanDoubleQuoted()
		case r == '(':
			p.pos++
			p.parseStatements(')')
		case r == '$':
			p.scanDollar()
		default:
			for r := p.peek(); r != psEOF && !isPSSpace(r) && !isNewline(r) && !strings.ContainsRune("=;}", r); r = p.peek() {
				p.pos++
			}
		}
		p.skipInline()
		if p.peek() != '=' {
			p.fail("missing = in a hashtable entry")
		}
		p.pos++
		p.skipAll()
		p.parseStatement()
		p.skipInline()
		if r := p.peek(); r != ';' && r != '}' && r != psEOF && !isNewline(r) {
			p.fail("unexpected %q in a hashtable", string(r))
		}
	}
}

// scanExpr scans an expression in context ctx up to close (consumed), or,
// at statement level (close 0), up to the end of the pipeline element. It
// extracts the commands of subexpressions, groups and script blocks, and
// with allowAssign an assignment's right-hand statement.
func (p *psParser) scanExpr(ctx int, close rune, allowAssign bool) {
	if close != 0 {
		p.enter()
		defer p.leave()
	}
	for {
		r := p.peek()
		switch {
		case r == psEOF:
			if close != 0 {
				p.fail("missing closing %q", string(close))
			}
			return
		case close != 0 && r == close:
			p.pos++
			return
		case close == 0 && (isNewline(r) || strings.ContainsRune(";|&)}", r)):
			return
		case strings.ContainsRune(")}]", r):
			p.fail("unexpected %q", string(r))
		case isNewline(r):
			p.pos++
		case strings.ContainsRune(";|&", r):
			p.fail("unexpected %q", string(r))
		case isPSSpace(r):
			p.pos++
		case r == '`':
			if !isNewline(p.peekAt(1)) {
				p.fail("unexpected backtick")
			}
			p.pos++
			p.skipNewline()
		case p.skipComment():
		case r == '<':
			p.fail("the '<' operator isn't supported")
		case p.atRedirect() && (r == '>' || r == '*' || p.pos == 0 || isPSSpace(p.peekAt(-1))):
			if close != 0 {
				p.fail("unexpected redirection")
			}
			p.parseRedirect()
		case r == '=' && close == 0:
			if !allowAssign {
				p.fail("unexpected =")
			}
			p.pos++
			p.skipAll()
			p.parseStatement()
			return
		case isSingleQuote(r):
			s := p.pos
			p.scanSingleQuoted()
			p.memberChain(s)
		case isDoubleQuote(r):
			s := p.pos
			p.scanDoubleQuoted()
			p.memberChain(s)
		case r == '$':
			if s := p.pos; p.scanDollar() {
				p.memberChain(s)
			}
		case r == '@':
			s := p.pos
			switch n := p.peekAt(1); {
			case n == '(':
				p.pos += 2
				p.parseStatements(')')
			case n == '{':
				p.pos += 2
				p.parseHashtable()
			case isQuote(n):
				p.scanHereString()
			case isIdentStart(n): // @splat
				for p.pos++; isIdentChar(p.peek()); p.pos++ {
				}
			default:
				p.fail("unexpected @")
			}
			p.memberChain(s)
		case r == '(':
			s := p.pos
			p.pos++
			if ctx == exprType && s > 0 && isIdentChar(p.peekAt(-2)) {
				p.scanExpr(exprAttr, ')', false) // [Parameter(Mandatory)]
			} else {
				p.parseStatements(')')
			}
			p.memberChain(s)
		case r == '{':
			s := p.pos
			p.pos++
			p.parseStatements('}')
			p.memberChain(s)
		case r == '[':
			s := p.pos
			p.pos++
			p.scanExpr(exprType, ']', false)
			p.members(s, false)
		case r >= '0' && r <= '9':
			for isIdentChar(p.peek()) || p.peek() == '.' {
				p.pos++
			}
		case isIdentStart(r):
			s := p.pos
			for isIdentChar(p.peek()) {
				p.pos++
			}
			// Bare words are type names, attribute arguments or operators
			// (-eq); anywhere else they'd be a command PowerShell wouldn't
			// run, which isn't worth guessing at.
			if ctx != exprType && ctx != exprAttr && (s == 0 || !isDash(p.src[s-1])) {
				word := string(p.src[s:p.pos])
				p.pos = s
				p.fail("unexpected %q in an expression", word)
			}
		case (r == '.' || r == ':') && ctx != exprType:
			before := p.pos
			p.memberChain(p.pos)
			if p.pos == before {
				p.pos++
			}
		default:
			p.pos++ // an operator
		}
	}
}

// expandPowerShell handles the commands that run others, as expandCommand
// does for bash: it marks wrappers transparent or unverified and returns
// the commands they run.
func expandPowerShell(c *simpleCommand, depth int) ([]simpleCommand, error) {
	if c.unverified != "" || len(c.words) == 0 {
		return nil, nil
	}
	name := psCommandKey(c.words[0])
	canon := psAliasCanon[name]
	args, argDyn := c.words[1:], c.dyn[1:]
	switch {
	case canon == "Invoke-Expression":
		c.unverified = "Invoke-Expression runs dynamically built code"
	case canon == "Set-Alias", canon == "New-Alias":
		c.unverified = "an alias changes what a command name runs"
	case canon == "Start-Process":
		return startProcess(c, args, argDyn, depth)
	case name == "powershell", name == "pwsh", name == "powershell_ise":
		return nestedPowerShell(c, name, args, argDyn, depth)
	case name == "cmd":
		for _, a := range args {
			if l := strings.ToLower(a); strings.HasPrefix(l, "/") && (strings.Contains(l, "/c") || strings.Contains(l, "/k") || strings.Contains(l, "/r")) {
				c.unverified = "cmd.exe scripts can't be checked"
				break
			}
		}
	case shells[name]:
		bash := simpleCommand{words: append([]string{name}, args...), dyn: c.dyn}
		inner, err := expandCommand(&bash, depth)
		c.unverified, c.transparent = bash.unverified, bash.transparent
		return inner, err
	case name == "wsl":
		return wslCommand(c, args, argDyn, depth)
	}
	return nil, nil
}

// psParam is a parameter of a command whose arguments are interpreted.
type psParam struct {
	name  string // lowercased
	value bool   // takes a value
}

// resolveParam resolves a parameter name (lowercased, without its dash),
// which may be an alias or a unique prefix, against params.
func resolveParam(name string, params []psParam, aliases map[string]string) (psParam, bool) {
	if full, ok := aliases[name]; ok {
		name = full
	}
	var match []psParam
	for _, q := range params {
		if q.name == name {
			return q, true
		}
		if strings.HasPrefix(q.name, name) {
			match = append(match, q)
		}
	}
	if len(match) != 1 || name == "" {
		return psParam{}, false
	}
	return match[0], true
}

// isPSParam reports whether a literal argument is a -Parameter.
func isPSParam(a string) bool {
	r := []rune(a)
	return len(r) > 1 && isDash(r[0])
}

// splitParam splits -Name:value into the lowercased name and the value.
func splitParam(a string) (name, value string, inline bool) {
	a = strings.ToLower(strings.TrimLeftFunc(a, isDash))
	return strings.Cut(a, ":")
}

// pwshParams are powershell.exe's and pwsh's parameters, in the order a
// prefix is resolved.
var pwshParams = []psParam{
	{"command", true}, {"encodedcommand", true}, {"file", true}, {"commandwithargs", true},
	{"configurationname", true}, {"configurationfile", true}, {"custompipename", true},
	{"encodedarguments", true}, {"executionpolicy", true}, {"help", false}, {"inputformat", true},
	{"interactive", false}, {"login", false}, {"mta", false}, {"namedpipeservermode", false},
	{"noexit", false}, {"nologo", false}, {"noninteractive", false}, {"noprofile", false},
	{"noprofileloadtime", false}, {"outputformat", true}, {"psconsolefile", true}, {"settingsfile", true},
	{"servermode", false}, {"socketservermode", false}, {"sshservermode", false}, {"sta", false},
	{"version", true}, {"windowstyle", true}, {"workingdirectory", true},
}

// pwshAliases are the short forms of pwshParams that aren't unique prefixes.
var pwshAliases = map[string]string{
	"ep": "executionpolicy", "ex": "executionpolicy", "ec": "encodedcommand", "e": "encodedcommand",
	"cwa": "commandwithargs", "ea": "encodedarguments", "wd": "workingdirectory", "w": "windowstyle",
	"nop": "noprofile", "noni": "noninteractive", "of": "outputformat", "if": "inputformat",
	"o": "outputformat", "i": "inputformat", "v": "version", "l": "login", "h": "help", "?": "help",
}

// nestedPowerShell handles powershell / pwsh: a -Command script is split
// recursively, an encoded command can't be checked.
func nestedPowerShell(c *simpleCommand, name string, args []string, argDyn []bool, depth int) ([]simpleCommand, error) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		var script []string
		var scriptDyn []bool
		switch {
		case argDyn[i]:
			c.unverified = "a PowerShell option is computed at runtime"
			return nil, nil
		case a == "-":
			c.unverified = "PowerShell reads its script from standard input"
			return nil, nil
		case isPSParam(a) || strings.HasPrefix(a, "/"):
			opt, value, inline := splitParam(strings.TrimLeft(a, "/"))
			var q psParam
			var ok bool
			switch {
			case opt != "" && strings.HasPrefix("command", opt):
				q, ok = pwshParams[0], true // -c is -Command, whatever else starts with c
			case opt != "" && strings.HasPrefix("encodedcommand", opt):
				q, ok = pwshParams[1], true // -e, -en, -enc
			default:
				q, ok = resolveParam(opt, pwshParams, pwshAliases)
			}
			if !ok {
				c.unverified = fmt.Sprintf("unrecognized PowerShell option %q", a)
				return nil, nil
			}
			switch q.name {
			case "command", "commandwithargs":
				script, scriptDyn = args[i+1:], argDyn[i+1:]
				if inline {
					script, scriptDyn = append([]string{value}, script...), append([]bool{false}, scriptDyn...)
				}
			case "encodedcommand":
				c.unverified = "an encoded command can't be checked"
				return nil, nil
			case "file":
				return nil, nil // runs a script file, like bash script.sh
			default:
				if q.value && !inline {
					i++
				}
				continue
			}
		case name == "pwsh":
			return nil, nil // pwsh's first positional argument is -File
		default:
			script, scriptDyn = args[i:], argDyn[i:] // powershell.exe: -Command
		}
		if len(script) == 0 {
			return nil, nil
		}
		if script[0] == "-" {
			c.unverified = "PowerShell reads its script from standard input"
			return nil, nil
		}
		if slices.Contains(scriptDyn, true) {
			c.unverified = "the -Command script is computed at runtime"
			return nil, nil
		}
		c.transparent = true
		return extractPowerShellCommands(strings.Join(script, " "), depth+1)
	}
	return nil, nil
}

// startProcessParams are Start-Process's parameters (with the common ones).
var startProcessParams = []psParam{
	{"filepath", true}, {"argumentlist", true}, {"credential", true}, {"workingdirectory", true},
	{"loaduserprofile", false}, {"nonewwindow", false}, {"passthru", false},
	{"redirectstandarderror", true}, {"redirectstandardinput", true}, {"redirectstandardoutput", true},
	{"verb", true}, {"windowstyle", true}, {"wait", false}, {"usenewenvironment", false},
	{"environment", true}, {"whatif", false}, {"confirm", false}, {"verbose", false}, {"debug", false},
	{"erroraction", true}, {"warningaction", true}, {"informationaction", true}, {"progressaction", true},
	{"errorvariable", true}, {"warningvariable", true}, {"informationvariable", true},
	{"outvariable", true}, {"outbuffer", true}, {"pipelinevariable", true},
}

// startProcessAliases are Start-Process's parameter aliases.
var startProcessAliases = map[string]string{
	"path": "filepath", "pspath": "filepath", "lp": "filepath", "args": "argumentlist",
	"rso": "redirectstandardoutput", "rse": "redirectstandarderror", "rsi": "redirectstandardinput",
	"ea": "erroraction", "wa": "warningaction", "infa": "informationaction", "ev": "errorvariable",
	"wv": "warningvariable", "iv": "informationvariable", "ov": "outvariable", "ob": "outbuffer",
	"pv": "pipelinevariable", "vb": "verbose", "db": "debug", "wi": "whatif", "cf": "confirm",
}

// startProcess handles Start-Process: its -FilePath and -ArgumentList are
// the command it runs, and its output redirections write files.
func startProcess(c *simpleCommand, args []string, argDyn []bool, depth int) ([]simpleCommand, error) {
	var file, list string
	var fileDyn, listDyn, haveFile, haveList bool
	var redirects []simpleCommand
	for i := 0; i < len(args); i++ {
		a, v, vDyn := args[i], args[i], argDyn[i]
		param := ""
		if !argDyn[i] && isPSParam(a) {
			opt, value, inline := splitParam(a)
			q, ok := resolveParam(opt, startProcessParams, startProcessAliases)
			if !ok {
				c.unverified = fmt.Sprintf("unrecognized Start-Process parameter %q", a)
				return nil, nil
			}
			if !q.value {
				continue
			}
			if !inline {
				if i+1 >= len(args) {
					c.unverified = fmt.Sprintf("Start-Process parameter %q has no value", a)
					return nil, nil
				}
				i++
				value, vDyn = args[i], argDyn[i]
			}
			param, v = q.name, value
		} else {
			switch {
			case !haveFile:
				param = "filepath"
			case !haveList:
				param = "argumentlist"
			default:
				c.unverified = fmt.Sprintf("unexpected Start-Process argument %q", a)
				return nil, nil
			}
		}
		switch param {
		case "filepath":
			file, fileDyn, haveFile = v, vDyn, true
		case "argumentlist":
			list, listDyn, haveList = v, vDyn, true
		case "redirectstandardoutput", "redirectstandarderror":
			redirects = append(redirects, simpleCommand{words: []string{">", v}, redirect: v})
		}
	}
	if !haveFile {
		return redirects, nil
	}
	words, dyn := []string{file}, []bool{fileDyn}
	switch {
	case haveList && listDyn:
		words, dyn = append(words, list), append(dyn, true)
	case haveList:
		for _, w := range splitArgList(list) {
			words, dyn = append(words, w), append(dyn, false)
		}
	}
	inner := psCommand(words, dyn)
	nested, err := expandPowerShell(&inner, depth)
	c.transparent = true
	return append(append([]simpleCommand{inner}, nested...), redirects...), err
}

// splitArgList splits a Start-Process argument list (an array, which reads
// here as comma-separated text, joined into a Windows command line) into
// arguments: commas and whitespace separate, double quotes group.
func splitArgList(s string) []string {
	var out []string
	var cur strings.Builder
	quoted, have := false, false
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		switch r := rs[i]; {
		case r == '\\' && i+1 < len(rs) && rs[i+1] == '"':
			cur.WriteRune('"')
			i++
			have = true
		case r == '"':
			quoted, have = !quoted, true
		case !quoted && (unicode.IsSpace(r) || r == ','):
			if have {
				out = append(out, cur.String())
				cur.Reset()
				have = false
			}
		default:
			cur.WriteRune(r)
			have = true
		}
	}
	if have {
		out = append(out, cur.String())
	}
	return out
}

// wslManagement are wsl options that manage distributions instead of
// running a command.
var wslManagement = map[string]bool{
	"--install": true, "--list": true, "-l": true, "--shutdown": true, "--status": true, "--update": true,
	"--terminate": true, "-t": true, "--unregister": true, "--set-default": true, "-s": true,
	"--set-version": true, "--set-default-version": true, "--export": true, "--import": true,
	"--import-in-place": true, "--mount": true, "--unmount": true, "--help": true, "--version": true,
	"-v": true, "--manage": true, "--debug-shell": true,
}

// wslCommand handles wsl: the command line it runs in Linux is split as
// bash, and wsl --exec's command as words.
func wslCommand(c *simpleCommand, args []string, argDyn []bool, depth int) ([]simpleCommand, error) {
	i := 0
loop:
	for ; i < len(args); i++ {
		switch a := args[i]; {
		case argDyn[i] && strings.HasPrefix(a, "-"):
			c.unverified = "a wsl option is computed at runtime"
			return nil, nil
		case a == "-d", a == "--distribution", a == "-u", a == "--user", a == "--cd", a == "--shell-type":
			i++
		case a == "--system":
		case a == "-e", a == "--exec":
			rest, restDyn := args[i+1:], argDyn[i+1:]
			if len(rest) == 0 {
				return nil, nil
			}
			c.transparent = true
			inner := newSimpleCommand(rest, restDyn)
			nested, err := expandCommand(&inner, depth)
			return append([]simpleCommand{inner}, nested...), err
		case a == "--":
			i++
			break loop
		case wslManagement[a]:
			return nil, nil
		case strings.HasPrefix(a, "-"):
			c.unverified = fmt.Sprintf("unrecognized wsl option %q", a)
			return nil, nil
		default:
			break loop
		}
	}
	if i >= len(args) {
		return nil, nil
	}
	if slices.Contains(argDyn[i:], true) {
		c.unverified = "the wsl command is computed at runtime"
		return nil, nil
	}
	c.transparent = true
	return extractCommands(strings.Join(args[i:], " "), depth+1)
}
