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

package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
)

// Server is how to run a language's server, and which files it's for.
type Server struct {
	Language   string
	Command    []string
	Extensions []string // with the dot: .go
}

// ErrNoServer means no language server is configured for the file.
var ErrNoServer = errors.New("no language server for this kind of file")

// Manager starts language servers as files need them, one per language
// and project root (FS-61a), and keeps the files it asks about in sync
// with the disk.
type Manager struct {
	root   string
	launch Launcher
	// servers are the configured servers (SetServers replaces them).
	servers atomic.Pointer[[]Server]

	// life ends the servers' starts when the manager closes.
	life    context.Context
	end     context.CancelFunc
	mu      sync.Mutex
	running map[serverKey]*server
	start   map[serverKey]*starting // starts under way
	failed  map[serverKey]failure   // why a server couldn't start
	since   map[serverKey]time.Time // when each server started, or failed to
	closed  bool
	scratch string // code blocks' folders outside the workspace (snippet.go)

	bazelOnce sync.Once
	bazelWS   bazelWorkspace // the workspace's Bazel setup (bazel.go)

	docs documents // the editor's (documents.go)

	// repoCode reports whether servers may run code the workspace itself
	// supplies (RepoCode): nil, or false, and they start without it
	// (spec_037 VE-43a; security review tools#1, #2).
	repoCode func() bool
}

// TrustRepoCode sets what says whether the servers may run code the
// workspace supplies: its tools/gopackagesdriver.sh, Bazel on its
// files, its .venv's Python. Servers already running keep what they
// started with; Restart picks the answer up.
func (m *Manager) TrustRepoCode(f func() bool) {
	m.mu.Lock()
	m.repoCode = f
	m.mu.Unlock()
}

// repoCodeTrusted reports whether a server starting now may run code the
// workspace supplies.
func (m *Manager) repoCodeTrusted() bool {
	m.mu.Lock()
	f := m.repoCode
	m.mu.Unlock()
	return f != nil && f()
}

// RepoCode is the code of the workspace's own its servers would run, for
// the person to trust or not: "" each when there's none.
func (m *Manager) RepoCode() []string {
	var out []string
	for _, s := range m.configs() {
		switch s.Language {
		case "go":
			if b := m.bazel(); b.rulesGo != "" && runtime.GOOS != "windows" && !hasAny(m.root, rootMarkers["go"]) {
				if own := filepath.Join(m.root, "tools", "gopackagesdriver.sh"); isFile(own) {
					out = append(out, "tools/gopackagesdriver.sh")
				} else {
					out = append(out, "bazel (its BUILD and MODULE files)")
				}
			}
		case "python":
			if py := m.pythonPath(m.root); py != "" {
				if rel, err := filepath.Rel(m.root, py); err == nil {
					out = append(out, filepath.ToSlash(rel))
				}
			}
		}
	}
	return out
}

// serverKey is a server's language and the project root it runs in.
type serverKey struct{ lang, root string }

// starting is a server's start, which every caller for its language and
// root waits on: s or err once done is closed.
type starting struct {
	done chan struct{}
	s    *server
	err  error
}

// failure is a start that failed, and when: it's tried again after
// failedRetry.
type failure struct {
	err error
	at  time.Time
}

// failedRetry is how long a server that couldn't start isn't tried again
// (a fixed install or a flaky start recovers without reopening).
var failedRetry = time.Minute

// NewManager is a manager for the workspace root.
func NewManager(root string, servers []Server, launch Launcher) *Manager {
	life, end := context.WithCancel(context.Background())
	m := &Manager{root: root, launch: launch, life: life, end: end,
		running: map[serverKey]*server{}, start: map[serverKey]*starting{}, failed: map[serverKey]failure{}, since: map[serverKey]time.Time{}}
	m.servers.Store(&servers)
	return m
}

// configs are the configured servers now.
func (m *Manager) configs() []Server { return *m.servers.Load() }

// SetServers replaces the configured servers (the settings changed): a
// language whose command or extensions changed, or that's gone, has its
// servers stopped and its failures forgotten, so its next request starts
// it as now configured; the others run on.
func (m *Manager) SetServers(servers []Server) {
	servers = slices.Clone(servers)
	now := map[string]Server{}
	for _, s := range servers {
		now[s.Language] = s
	}
	changed := map[string]bool{}
	for _, old := range m.configs() {
		s, ok := now[old.Language]
		if !ok || !slices.Equal(s.Command, old.Command) || !slices.Equal(s.Extensions, old.Extensions) {
			changed[old.Language] = true
		}
	}
	m.servers.Store(&servers)
	m.mu.Lock()
	var stop []*server
	for k, s := range m.running {
		if changed[k.lang] {
			stop = append(stop, s)
		}
	}
	for k := range m.failed {
		if changed[k.lang] {
			delete(m.failed, k)
		}
	}
	m.mu.Unlock()
	for _, s := range stop {
		m.stop(s)
	}
}

type server struct {
	lang string
	root string // the project root it runs in
	c    *conn

	mu      sync.Mutex
	text    map[string]string // what was sent, by URI: the open documents
	version map[string]int
	opened  []string                  // the agent's open documents' URIs, least recently synced first
	held    map[string]int            // the editor's documents, by URI: how many hold each
	diags   map[string]publishedDiags // for open documents only
	// changed is closed, and replaced, when a diagnostics notification
	// comes, so every waiter wakes, whichever file it waits for.
	changed chan struct{}
	// onDiags is told of each URI whose diagnostics came (the editor's
	// watchers); nil for none.
	onDiags func(uri string)
	// timeouts counts the editor's requests in a row the server didn't
	// answer in time (VE-45).
	timeouts int
	// legend is the server's semantic token legend; nil when it doesn't
	// offer semantic tokens (whole documents).
	legend *tokenLegend
}

type publishedDiags struct {
	at      time.Time
	version int // the document's version they're about (0: unsaid)
	items   []wireDiagnostic
}

// startTimeout bounds starting a server (initialize).
const startTimeout = 60 * time.Second

// For finds the server for path, starting it if need be: its language's,
// in path's project root. A start runs on its own (startTimeout, or until
// Close), not on ctx: callers wait for it, each giving up with its own
// ctx, and other servers go on meanwhile.
func (m *Manager) For(ctx context.Context, path string) (*server, error) {
	cfg := m.config(path)
	if cfg == nil {
		return nil, fmt.Errorf("%w (%s)", ErrNoServer, strings.ToLower(filepath.Ext(path)))
	}
	key := serverKey{cfg.Language, m.projectRoot(cfg.Language, path)}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, errClosed
	}
	if s := m.running[key]; s != nil {
		select {
		case <-s.c.done: // it went away: a failure, as watch records it
			if m.diedLocked(key, s) {
				go m.reap(s)
			}
		default:
			m.mu.Unlock()
			return s, nil
		}
	}
	if f, ok := m.failed[key]; ok {
		if time.Since(f.at) < failedRetry {
			m.mu.Unlock()
			return nil, f.err
		}
		delete(m.failed, key)
	}
	st := m.start[key]
	if st == nil {
		st = &starting{done: make(chan struct{})}
		m.start[key] = st
		go m.startFor(*cfg, key.root, st)
	}
	m.mu.Unlock()
	select {
	case <-st.done:
		return st.s, st.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// startFor starts cfg's server in root for st and records how it went. A
// server that started after Close is shut down at once.
func (m *Manager) startFor(cfg Server, root string, st *starting) {
	key := serverKey{cfg.Language, root}
	s, err := m.startServer(m.life, cfg, root)
	if err != nil {
		in := ""
		if root != m.root {
			in = " in " + m.shown(root)
		}
		err = fmt.Errorf("starting the %s language server (%s)%s: %w", cfg.Language, strings.Join(cfg.Command, " "), in, err)
	}
	m.mu.Lock()
	delete(m.start, key)
	m.since[key] = time.Now()
	switch {
	case m.closed:
		if s != nil {
			defer s.shutdown()
		}
		s, err = nil, errClosed
	case err != nil:
		m.failed[key] = failure{err: err, at: time.Now()}
		slog.Warn("a language server couldn't start", "language", cfg.Language, "error", err)
	default:
		m.running[key] = s
		go m.watch(key, s)
	}
	st.s, st.err = s, err
	close(st.done)
	m.mu.Unlock()
}

// watch waits for s's connection to end. One that ends while s is still
// running (the server exited, or wrote what isn't LSP) is forgotten and
// its process stopped; if it hadn't run for failedRetry, that's a
// failure, kept so the status says why and it isn't started again at
// once (no start, die, start loop); else the next request starts it.
func (m *Manager) watch(key serverKey, s *server) {
	<-s.c.done
	m.mu.Lock()
	died := m.diedLocked(key, s)
	m.mu.Unlock()
	if died {
		m.reap(s)
	}
}

// diedLocked records that s, running for key, went away, reporting
// whether it was still running (else it was stopped on purpose, or
// already recorded); m.mu must be held.
func (m *Manager) diedLocked(key serverKey, s *server) bool {
	if m.running[key] != s {
		return false
	}
	delete(m.running, key)
	if time.Since(m.since[key]) >= failedRetry {
		return true // it ran a while: started again when next needed
	}
	cause := errClosed
	s.c.mu.Lock()
	if s.c.closed != nil {
		cause = s.c.closed
	}
	s.c.mu.Unlock()
	in := ""
	if key.root != m.root {
		in = " in " + m.shown(key.root)
	}
	m.failed[key] = failure{err: fmt.Errorf("%s%s: %w", key.lang, in, cause), at: time.Now()}
	m.since[key] = time.Now()
	return true
}

// reap stops a server that went away on its own, and says so.
func (m *Manager) reap(s *server) {
	s.c.proc.Stop()
	s.c.mu.Lock()
	cause := s.c.closed
	s.c.mu.Unlock()
	slog.Warn("a language server stopped", "language", s.lang, "root", s.root, "error", cause)
}

func (m *Manager) startServer(ctx context.Context, cfg Server, root string) (*server, error) {
	if len(cfg.Command) == 0 {
		return nil, errors.New("no command")
	}
	var env []string
	trusted := m.repoCodeTrusted()
	if cfg.Language == "go" && trusted {
		env = m.goDriverEnv(root)
	}
	proc, err := m.launch(context.Background(), root, cfg.Command, env) // lives past ctx
	if err != nil {
		return nil, err
	}
	s := &server{lang: cfg.Language, root: root, text: map[string]string{}, version: map[string]int{}, held: map[string]int{}, diags: map[string]publishedDiags{}, changed: make(chan struct{}), onDiags: m.diagnosed}
	var settings map[string]any
	if cfg.Language == "python" {
		python := map[string]any{}
		if py := m.pythonPath(root); py != "" && trusted {
			python["pythonPath"] = py
		}
		if extra := m.sitePackages(); len(extra) > 0 {
			python["analysis"] = map[string]any{"extraPaths": extra}
		}
		if len(python) > 0 {
			settings = map[string]any{"python": python}
		}
	}
	s.c = newConn(proc, s.notified, settings)
	ictx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	uri := fileURI(root)
	params := map[string]any{
		"processId":        os.Getpid(),
		"rootUri":          uri,
		"workspaceFolders": []any{map[string]any{"uri": uri, "name": filepath.Base(root)}},
		"capabilities": map[string]any{
			"textDocument": map[string]any{
				"synchronization": map[string]any{"didSave": false},
				// The editor's completion (spec_037_visual_editor VE-32).
				"completion": map[string]any{
					"contextSupport": true,
					"completionItem": map[string]any{
						"snippetSupport":          true,
						"documentationFormat":     []string{"markdown", "plaintext"},
						"insertReplaceSupport":    true,
						"labelDetailsSupport":     true,
						"deprecatedSupport":       true,
						"preselectSupport":        false,
						"insertTextModeSupport":   map[string]any{"valueSet": []int{1}},
						"commitCharactersSupport": false,
					},
				},
				"hover":              map[string]any{"contentFormat": []string{"markdown", "plaintext"}},
				"definition":         map[string]any{"linkSupport": true},
				"references":         map[string]any{},
				"documentSymbol":     map[string]any{"hierarchicalDocumentSymbolSupport": true},
				"publishDiagnostics": map[string]any{"relatedInformation": false, "versionSupport": true},
				// The editor's coloring of files it has no grammar for.
				"semanticTokens": map[string]any{
					"requests":                map[string]any{"full": true},
					"tokenTypes":              semanticTokenTypes,
					"tokenModifiers":          semanticTokenModifiers,
					"formats":                 []string{"relative"},
					"overlappingTokenSupport": false,
					"multilineTokenSupport":   false,
				},
			},
			"workspace": map[string]any{"symbol": map[string]any{}, "configuration": true, "workspaceFolders": true},
		},
	}
	// gopls never looks in Bazel's output, which is much of the disk.
	if cfg.Language == "go" && m.bazel().ok {
		var filters []string
		for _, d := range m.bazelOutputs() {
			filters = append(filters, "-"+d)
		}
		params["initializationOptions"] = map[string]any{"directoryFilters": filters}
	}
	if cfg.Language == "typescript" {
		if lib := m.tsserverLib(root, cfg.Command[0]); lib != "" {
			params["initializationOptions"] = map[string]any{"tsserver": map[string]any{"path": lib}}
		}
	}
	var init initializeResult
	err = s.c.call(ictx, "initialize", params, &init)
	if err != nil {
		proc.Stop()
		return nil, err
	}
	s.legend = init.Capabilities.semanticLegend()
	if err := s.c.send("initialized", map[string]any{}); err != nil {
		proc.Stop()
		return nil, err
	}
	// pyright waits for this before it asks for its settings and answers
	// anything (a client with workspace folders and configuration, as
	// ours, is expected to send it, as VS Code does).
	if err := s.c.send("workspace/didChangeConfiguration", map[string]any{"settings": map[string]any{}}); err != nil {
		proc.Stop()
		return nil, err
	}
	return s, nil
}

func (s *server) notified(method string, params json.RawMessage) {
	if method != "textDocument/publishDiagnostics" {
		return
	}
	var p struct {
		URI         string           `json:"uri"`
		Version     int              `json:"version"`
		Diagnostics []wireDiagnostic `json:"diagnostics"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	uri := normalURI(p.URI)
	s.mu.Lock()
	// Servers report on files nobody opened (gopls, a whole package's):
	// only open documents' are asked for, so only theirs are kept.
	_, open := s.text[uri]
	if open {
		s.diags[uri] = publishedDiags{at: time.Now(), version: p.Version, items: p.Diagnostics}
	}
	held, onDiags := s.held[uri] > 0, s.onDiags
	close(s.changed)
	s.changed = make(chan struct{})
	s.mu.Unlock()
	if open && held && onDiags != nil {
		onDiags(uri)
	}
}

// waitDiagnostics is what the server published for uri about the text it
// has now, waiting up to wait for it: diagnostics about an earlier version
// (a server answering an edit before last) are about code that's gone,
// so they're waited past (N26 engine-sub-2#22).
func (s *server) waitDiagnostics(ctx context.Context, uri string, wait time.Duration) (publishedDiags, bool, error) {
	deadline := time.After(wait)
	for {
		s.mu.Lock()
		d, ok := s.diags[uri]
		ok = ok && (d.version == 0 || d.version == s.version[uri])
		changed := s.changed
		s.mu.Unlock()
		if ok {
			return d, true, nil
		}
		select {
		case <-changed:
		case <-deadline:
			return publishedDiags{}, false, nil // nothing reported in time
		case <-ctx.Done():
			return publishedDiags{}, false, ctx.Err()
		}
	}
}

// maxOpen is how many documents a server has open at once.
var maxOpen = 32

// sync sends path's content as it is on disk: opened the first time,
// changed after, nothing when it's the same. It returns the content.
func (s *server) sync(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	text := string(data)
	uri := fileURI(path)
	s.mu.Lock()
	if s.held[uri] > 0 { // the editor's text, unsaved edits included (VE-41)
		held := s.text[uri]
		s.mu.Unlock()
		return held, nil
	}
	prev, open := s.text[uri]
	if open && prev == text {
		s.mu.Unlock()
		return text, nil
	}
	s.version[uri]++
	v := s.version[uri]
	s.text[uri] = text
	delete(s.diags, uri) // stale
	s.opened = slices.DeleteFunc(s.opened, func(u string) bool { return u == uri })
	s.opened = append(s.opened, uri)
	// The least recently synced documents beyond maxOpen are closed: their
	// text isn't kept here, nor by the server.
	var closing []string
	for len(s.opened) > maxOpen {
		old := s.opened[0]
		s.opened = s.opened[1:]
		delete(s.text, old)
		delete(s.version, old)
		delete(s.diags, old)
		closing = append(closing, old)
	}
	s.mu.Unlock()
	for _, old := range closing {
		if err := s.c.send("textDocument/didClose", map[string]any{"textDocument": map[string]any{"uri": old}}); err != nil {
			return "", err
		}
	}
	if !open {
		return text, s.c.send("textDocument/didOpen", map[string]any{"textDocument": map[string]any{
			"uri": uri, "languageId": languageID(s.lang, path), "version": v, "text": text,
		}})
	}
	return text, s.c.send("textDocument/didChange", map[string]any{
		"textDocument":   map[string]any{"uri": uri, "version": v},
		"contentChanges": []any{map[string]any{"text": text}},
	})
}

// Location is a place in a file, for people: the path (relative to the
// workspace when inside it), 1-based line and column, and the line.
type Location struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
	Text   string `json:"text,omitempty"`
}

// Diagnostic is a problem a server reports.
type Diagnostic struct {
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Source   string `json:"source,omitempty"`
}

// Symbol is a workspace symbol.
type Symbol struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Container string   `json:"container,omitempty"`
	Location  Location `json:"location"`
}

type wirePosition struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type wireRange struct {
	Start wirePosition `json:"start"`
	End   wirePosition `json:"end"`
}

type wireLocation struct {
	URI         string     `json:"uri"`
	Range       wireRange  `json:"range"`
	TargetURI   string     `json:"targetUri"`
	TargetRange *wireRange `json:"targetSelectionRange"`
}

type wireDiagnostic struct {
	Range    wireRange `json:"range"`
	Severity int       `json:"severity"`
	Message  string    `json:"message"`
	Source   string    `json:"source"`
	// Code is a number or a string.
	Code json.RawMessage `json:"code,omitempty"`
}

// position is (1-based line, 1-based column in characters) in text as
// LSP's (0-based line, UTF-16 offset).
func position(text string, line, col int) (wirePosition, error) {
	lines := strings.Split(text, "\n")
	if line < 1 || line > len(lines) {
		return wirePosition{}, fmt.Errorf("line %d: the file has %d", line, len(lines))
	}
	runes := []rune(strings.TrimSuffix(lines[line-1], "\r"))
	if col < 1 {
		col = 1
	}
	if col > len(runes)+1 {
		col = len(runes) + 1
	}
	return wirePosition{Line: line - 1, Character: len(utf16.Encode(runes[:col-1]))}, nil
}

// readable turns a wire location into one for people.
func (m *Manager) readable(uri string, pos wirePosition) Location {
	path := uriPath(uri)
	loc := Location{Path: path, Line: pos.Line + 1, Column: pos.Character + 1}
	if rel, err := filepath.Rel(m.root, path); err == nil && !strings.HasPrefix(rel, "..") {
		loc.Path = filepath.ToSlash(rel)
	}
	if data, err := os.ReadFile(path); err == nil {
		lines := strings.Split(string(data), "\n")
		if pos.Line < len(lines) {
			line := strings.TrimSuffix(lines[pos.Line], "\r")
			units := utf16.Encode([]rune(line))
			if pos.Character <= len(units) {
				loc.Column = len(utf16.Decode(units[:pos.Character])) + 1
			}
			loc.Text = strings.TrimSpace(line)
			if len(loc.Text) > 200 {
				loc.Text = loc.Text[:200] + "…"
			}
		}
	}
	return loc
}

// at prepares a request about path at (line, col).
func (m *Manager) at(ctx context.Context, path string, line, col int) (*server, map[string]any, error) {
	s, err := m.For(ctx, path)
	if err != nil {
		return nil, nil, err
	}
	text, err := s.sync(path)
	if err != nil {
		return nil, nil, err
	}
	pos, err := position(text, line, col)
	if err != nil {
		return nil, nil, err
	}
	return s, map[string]any{"textDocument": map[string]any{"uri": fileURI(path)}, "position": pos}, nil
}

// maxResults bounds the locations and symbols returned.
const maxResults = 100

// Definition is where the symbol at (line, col) of path is defined.
func (m *Manager) Definition(ctx context.Context, path string, line, col int) ([]Location, error) {
	s, params, err := m.at(ctx, path, line, col)
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage
	if err := s.c.call(ctx, "textDocument/definition", params, &raw); err != nil {
		return nil, err
	}
	return m.locations(raw), nil
}

// References are where the symbol at (line, col) of path is used.
func (m *Manager) References(ctx context.Context, path string, line, col int) ([]Location, error) {
	s, params, err := m.at(ctx, path, line, col)
	if err != nil {
		return nil, err
	}
	params["context"] = map[string]any{"includeDeclaration": true}
	var raw json.RawMessage
	if err := s.c.call(ctx, "textDocument/references", params, &raw); err != nil {
		return nil, err
	}
	return m.locations(raw), nil
}

func (m *Manager) locations(raw json.RawMessage) []Location {
	var many []wireLocation
	if json.Unmarshal(raw, &many) != nil {
		var one wireLocation
		if json.Unmarshal(raw, &one) != nil || (one.URI == "" && one.TargetURI == "") {
			return nil
		}
		many = []wireLocation{one}
	}
	var out []Location
	for _, l := range many {
		uri, r := l.URI, l.Range
		if l.TargetURI != "" { // a LocationLink
			uri = l.TargetURI
			if l.TargetRange != nil {
				r = *l.TargetRange
			}
		}
		out = append(out, m.readable(uri, r.Start))
		if len(out) == maxResults {
			break
		}
	}
	return out
}

// Hover is what the server says about the symbol at (line, col).
func (m *Manager) Hover(ctx context.Context, path string, line, col int) (string, error) {
	s, params, err := m.at(ctx, path, line, col)
	if err != nil {
		return "", err
	}
	var h struct {
		Contents json.RawMessage `json:"contents"`
	}
	if err := s.c.call(ctx, "textDocument/hover", params, &h); err != nil {
		return "", err
	}
	return hoverText(h.Contents), nil
}

// hoverText reads MarkupContent, a MarkedString, or a list of them.
func hoverText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var mc struct {
		Value string `json:"value"`
	}
	if json.Unmarshal(raw, &mc) == nil && mc.Value != "" {
		return mc.Value
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil {
		var parts []string
		for _, item := range list {
			if t := hoverText(item); t != "" {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, "\n\n")
	}
	return ""
}

var symbolKinds = []string{"", "file", "module", "namespace", "package", "class", "method", "property", "field", "constructor",
	"enum", "interface", "function", "variable", "constant", "string", "number", "boolean", "array", "object", "key",
	"null", "enum member", "struct", "event", "operator", "type parameter"}

// Symbols are the workspace's symbols matching query, from the server for
// files like path.
func (m *Manager) Symbols(ctx context.Context, path, query string) ([]Symbol, error) {
	s, err := m.For(ctx, path)
	if err != nil {
		return nil, err
	}
	var raw []struct {
		Name      string       `json:"name"`
		Kind      int          `json:"kind"`
		Container string       `json:"containerName"`
		Location  wireLocation `json:"location"`
	}
	if err := s.c.call(ctx, "workspace/symbol", map[string]any{"query": query}, &raw); err != nil {
		return nil, err
	}
	var out []Symbol
	for _, r := range raw {
		kind := ""
		if r.Kind > 0 && r.Kind < len(symbolKinds) {
			kind = symbolKinds[r.Kind]
		}
		out = append(out, Symbol{Name: r.Name, Kind: kind, Container: r.Container, Location: m.readable(r.Location.URI, r.Location.Range.Start)})
		if len(out) == maxResults {
			break
		}
	}
	return out, nil
}

var severities = []string{"", "error", "warning", "information", "hint"}

// Diagnostics are the problems the server reports for path as it is on
// disk, waiting up to wait for them.
func (m *Manager) Diagnostics(ctx context.Context, path string, wait time.Duration) ([]Diagnostic, error) {
	s, err := m.For(ctx, path)
	if err != nil {
		return nil, err
	}
	if _, err := s.sync(path); err != nil {
		return nil, err
	}
	uri := fileURI(path)
	d, ok, err := s.waitDiagnostics(ctx, uri, wait)
	if !ok {
		return nil, err
	}
	out := make([]Diagnostic, 0, len(d.items))
	for _, w := range d.items {
		sev := "error"
		if w.Severity > 0 && w.Severity < len(severities) {
			sev = severities[w.Severity]
		}
		loc := m.readable(uri, w.Range.Start)
		out = append(out, Diagnostic{Line: loc.Line, Column: loc.Column, Severity: sev, Message: w.Message, Source: w.Source})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	return out, nil
}

// Running reports whether a server runs for files like path (edits then
// report diagnostics without starting one).
func (m *Manager) Running(path string) bool {
	cfg := m.config(path)
	if cfg == nil {
		return false
	}
	key := serverKey{cfg.Language, m.projectRoot(cfg.Language, path)}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running[key] != nil
}

// Close shuts the servers down, and ends the starts under way, waiting
// for them.
func (m *Manager) Close() {
	m.mu.Lock()
	servers := m.running
	m.running = map[serverKey]*server{}
	m.closed = true
	scratch := m.scratch
	m.scratch = ""
	starts := make([]*starting, 0, len(m.start))
	for _, st := range m.start {
		starts = append(starts, st)
	}
	m.mu.Unlock()
	m.end()
	for _, st := range starts {
		<-st.done
	}
	for _, s := range servers {
		s.shutdown()
	}
	if scratch != "" {
		os.RemoveAll(scratch)
	}
}

// shutdown asks the server to exit, then stops its process.
func (s *server) shutdown() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	s.c.call(ctx, "shutdown", nil, nil)
	s.c.send("exit", nil)
	cancel()
	s.c.proc.Stop()
	select {
	case <-s.c.done:
	case <-time.After(2 * time.Second):
	}
}

func fileURI(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}).String()
}

func normalURI(uri string) string { return fileURI(uriPath(uri)) }

func uriPath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return uri
	}
	return filepath.FromSlash(u.Path)
}

// languageID is LSP's name for a file's language.
func languageID(lang, path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".ts":
		return "typescript"
	case ".tsx":
		return "typescriptreact"
	case ".js", ".mjs", ".cjs":
		return "javascript"
	case ".jsx":
		return "javascriptreact"
	case ".py":
		return "python"
	case ".rs":
		return "rust"
	case ".go":
		return "go"
	}
	return lang
}
