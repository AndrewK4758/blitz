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
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/breaker"
	"github.com/retail-cortex/blitz/pkg/i18n"
	"github.com/retail-cortex/blitz/pkg/mcpauth"
	"github.com/retail-cortex/blitz/pkg/netutil"
	"github.com/retail-cortex/blitz/pkg/secrets"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/mcptoolset"
	"google.golang.org/adk/v2/tool/toolutils"
	"google.golang.org/genai"
)

// MCPManager owns the configured MCP servers and knows which tool names each
// one serves, so tool calls can be approved per server.
type MCPManager struct {
	mu sync.Mutex
	// srvMu guards servers, which Update and Restart replace while turns
	// read them (list).
	srvMu    sync.RWMutex
	servers  []*mcpServer
	env      *ExecEnv              // what stdio servers run through, for servers added later
	shared   *sharedMCPEnv         // how global servers are shared; nil: not shared
	owner    map[string]*mcpServer // tool name -> server
	reserved map[string]bool       // built-in tool names MCP tools may not shadow
	Warn     func(string)
	// Ask puts a server's elicitation to whoever the tool call's run asks.
	Ask func(ctx context.Context, question string, options []string) (string, error)
}

type mcpServer struct {
	cfg       config.MCPServerConfig
	toolset   tool.Toolset
	allowed   map[string]bool   // optional allow-list
	readOnly  map[string]bool   // tools that run unasked (ReadOnlyTools)
	conns     *closingTransport // nil for toolsets built by the caller
	transport *stdioTransport   // stdio servers only
	health    *breaker.Breaker

	sessionMu sync.Mutex
	session   *mcp.ClientSession // the live session, as the client last used it
	callMu    sync.Mutex
	calls     map[int]mcpCall // the tool calls in progress, for elicitation
	callSeq   int

	stateMu sync.Mutex
	listed  bool   // its tools were listed at least once
	tools   int    // how many it offered, the last time
	lastErr string // why the last listing failed ("" when it didn't)

	// sharedKey is the shared server's key (sharedMCP); "" when the
	// manager that made it owns it alone.
	sharedKey string

	idleMu    sync.Mutex
	idleAfter time.Duration // mcpIdleTimeout when it was made
	lastUse   time.Time     // when it was last listed or called
	inFlight  int           // active tool listings (never idle-stopped mid-connect)
	idleTimer *time.Timer   // stops its process once idle (stdio only)
	shut      bool          // shut down for good
}

const (
	// mcpFailThreshold failures in a row pause a server.
	mcpFailThreshold = 2
	// mcpListTimeout bounds connecting to a server and listing its tools,
	// which happens before every model call.
	mcpListTimeout = 30 * time.Second
	// defaultMCPCallTimeout bounds one tool call unless timeout_seconds is set.
	defaultMCPCallTimeout = 5 * time.Minute
)

func (s *mcpServer) callTimeout() time.Duration {
	if s.cfg.TimeoutSeconds > 0 {
		return time.Duration(s.cfg.TimeoutSeconds) * time.Second
	}
	return defaultMCPCallTimeout
}

// stdioTransport starts a new server process on every Connect. The SDK's
// CommandTransport wraps a single exec.Cmd, which can only be started once,
// so after a server crash the ADK's automatic reconnect could never succeed.
// Each process is guarded (dies with Blitz) and reaped as soon as it ends
// (mcpProc); the previous one is killed when a new one starts.
type stdioTransport struct {
	build func() (*guardedCmd, error)

	mu     sync.Mutex
	cur    *mcpProc
	closed bool
}

func (t *stdioTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	t.mu.Lock()
	prev := t.cur
	t.cur = nil
	t.mu.Unlock()
	prev.kill()

	p, err := startMCPProc(t.build)
	if err != nil {
		return nil, err
	}
	conn, err := (&mcp.IOTransport{Reader: p.stdout, Writer: p}).Connect(ctx)
	if err != nil {
		p.kill()
		return nil, err
	}
	t.mu.Lock()
	if t.closed { // closed while it started
		t.mu.Unlock()
		p.kill()
		conn.Close()
		return nil, errMCPClosed
	}
	t.cur = p
	t.mu.Unlock()
	return conn, nil
}

// stopCurrent ends the current server process, as its exit would: the
// next Connect starts another.
func (t *stdioTransport) stopCurrent() {
	t.mu.Lock()
	cur := t.cur
	t.cur = nil
	t.mu.Unlock()
	if cur != nil {
		_ = cur.Close()
	}
}

// Close kills the current server process and refuses new ones.
func (t *stdioTransport) Close() {
	t.mu.Lock()
	cur := t.cur
	t.cur, t.closed = nil, true
	t.mu.Unlock()
	cur.kill()
}

// mcpTerminateWait is how long closing a server waits for it to exit,
// after closing its input and again after SIGTERM, before killing it (the
// SDK's CommandTransport waits as long).
var mcpTerminateWait = 5 * time.Second

// mcpProc is a stdio server process that Blitz owns: it's waited for from
// the start, so it's reaped whenever it ends, whether or not its
// connection is ever closed. The SDK talks to it over its pipes; closing
// the connection closes its input, then signals, then kills it.
type mcpProc struct {
	cmd        *guardedCmd
	stdin      *os.File      // our end of its input
	stdout     *os.File      // our end of its output
	done       chan struct{} // closed once it's reaped
	stdinOnce  sync.Once
	stdoutOnce sync.Once
}

// startMCPProc builds and starts a server. Its pipes are plain os.Pipes,
// not exec's, so Wait doesn't close the output while the SDK reads it.
func startMCPProc(build func() (*guardedCmd, error)) (*mcpProc, error) {
	cmd, err := build()
	if err != nil {
		return nil, err
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		cmd.abandon()
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		cmd.abandon()
		return nil, err
	}
	cmd.Stdin, cmd.Stdout = inR, outW
	err = cmd.Start() // releases its guard if it fails
	inR.Close()       // the child holds its ends
	outW.Close()
	if err != nil {
		inW.Close()
		outR.Close()
		return nil, err
	}
	p := &mcpProc{cmd: cmd, stdin: inW, stdout: outR, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait() // and releases the guard, killing what it left
		close(p.done)
	}()
	return p, nil
}

// Write sends to the server's input.
func (p *mcpProc) Write(b []byte) (int, error) { return p.stdin.Write(b) }

func (p *mcpProc) closeStdin() {
	p.stdinOnce.Do(func() {
		if p.stdin != nil {
			_ = p.stdin.Close()
		}
	})
}

func (p *mcpProc) closeStdout() {
	p.stdoutOnce.Do(func() {
		if p.stdout != nil {
			_ = p.stdout.Close()
		}
	})
}

// Close ends the server as the MCP spec asks: its input closed, then
// SIGTERM, then SIGKILL to its process group, waiting a while after each.
func (p *mcpProc) Close() error {
	defer p.closeStdout()
	p.closeStdin()
	if p.waitDone() {
		return nil
	}
	if p.cmd.Process.Signal(syscall.SIGTERM) == nil && p.waitDone() {
		return nil
	}
	p.kill()
	if p.waitDone() {
		return nil
	}
	return errors.New("the mcp server didn't exit")
}

// waitDone reports whether the server ended within mcpTerminateWait.
func (p *mcpProc) waitDone() bool {
	select {
	case <-p.done:
		return true
	case <-time.After(mcpTerminateWait):
		return false
	}
}

// kill kills the server's process group, unless it's reaped already (its
// pid may be someone else's by then). Safe on nil.
func (p *mcpProc) kill() {
	if p == nil {
		return
	}
	select {
	case <-p.done:
	default:
		_ = killProcessGroup(p.cmd.Cmd)
	}
	p.closeStdin()
	p.closeStdout()
}

// closingTransport remembers the connections it makes, so closing it ends
// the sessions over them, whichever of the toolset's sessions they were:
// without this, every HTTP server connected by a workspace would keep its
// session's goroutines after the workspace closed.
type closingTransport struct {
	inner mcp.Transport

	mu     sync.Mutex
	conns  map[*closingConn]bool
	closed bool
}

var errMCPClosed = errors.New("mcp server closed")

func (t *closingTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		conn.Close()
		return nil, errMCPClosed
	}
	c := &closingConn{Connection: conn, owner: t}
	if t.conns == nil {
		t.conns = map[*closingConn]bool{}
	}
	t.conns[c] = true
	return c, nil
}

// Close closes every open connection and refuses new ones.
func (t *closingTransport) Close() {
	t.mu.Lock()
	t.closed = true
	conns := t.conns
	t.conns = nil
	t.mu.Unlock()
	for c := range conns {
		c.Connection.Close()
	}
}

type closingConn struct {
	mcp.Connection
	owner *closingTransport
}

func (c *closingConn) Close() error {
	c.owner.mu.Lock()
	delete(c.owner.conns, c)
	c.owner.mu.Unlock()
	return c.Connection.Close()
}

// NewMCPManager validates configs and prepares toolsets. Servers connect
// lazily when their tools are first listed. Stdio servers run through env
// (process guard, scrubbed environment and, unless disabled per server, the
// OS sandbox).
func NewMCPManager(cfgs []config.MCPServerConfig, env *ExecEnv, reserved []string) (*MCPManager, error) {
	return newMCPManager(cfgs, env, nil, reserved)
}

// newMCPManager is NewMCPManager whose global servers are shared, as
// shared says, with every other manager in the process sharing them.
func newMCPManager(cfgs []config.MCPServerConfig, env *ExecEnv, shared *sharedMCPEnv, reserved []string) (*MCPManager, error) {
	m := &MCPManager{owner: map[string]*mcpServer{}, reserved: map[string]bool{}, env: env, shared: shared, Warn: func(string) {}}
	for _, r := range reserved {
		m.reserved[r] = true
	}
	if err := checkMCPConfigs(cfgs); err != nil {
		return nil, err
	}
	for _, c := range cfgs {
		if c.Disabled { // blitz mcp disable
			continue
		}
		srv, err := m.newServer(c)
		if err != nil {
			m.Close()
			return nil, err
		}
		m.servers = append(m.servers, srv)
	}
	return m, nil
}

// checkMCPConfigs refuses servers without a name, with a name taken, or
// without exactly one of a command and a URL.
func checkMCPConfigs(cfgs []config.MCPServerConfig) error {
	names := map[string]bool{}
	for _, c := range cfgs {
		if c.Name == "" {
			return fmt.Errorf("mcp server needs a name")
		}
		if names[c.Name] {
			return fmt.Errorf("duplicate mcp server name %q", c.Name)
		}
		names[c.Name] = true
		if c.InProcess != "" {
			if inProcess(c.InProcess) == nil {
				return fmt.Errorf("mcp server %q: no in-process server %q", c.Name, c.InProcess)
			}
			continue
		}
		if (c.Command == "") == (c.URL == "") {
			return fmt.Errorf("mcp server %q: set exactly one of command or url", c.Name)
		}
	}
	return nil
}

// newServer prepares the server c (enabled, checked): its transport and
// toolset, connecting when its tools are first listed. A global server is
// the one every workspace's manager shares, when the manager shares them.
func (m *MCPManager) newServer(c config.MCPServerConfig) (*mcpServer, error) {
	key := m.shared.sharedKey(c)
	if key == "" {
		return m.buildServer(c, m.env)
	}
	return acquireShared(key, func() (*mcpServer, error) {
		var env *ExecEnv
		if c.Command != "" {
			var err error
			if env, err = m.shared.build(); err != nil {
				return nil, fmt.Errorf("mcp server %q: %w", c.Name, err)
			}
		}
		return m.buildServer(c, env)
	})
}

// buildServer is newServer's server c, its stdio process run through env.
func (m *MCPManager) buildServer(c config.MCPServerConfig, env *ExecEnv) (*mcpServer, error) {
	srv := &mcpServer{cfg: c, health: breaker.New(mcpFailThreshold)}
	if len(c.Tools) > 0 {
		srv.allowed = map[string]bool{}
		for _, t := range c.Tools {
			srv.allowed[t] = true
		}
	}

	tsCfg := mcptoolset.Config{}
	if len(c.ReadOnlyTools) > 0 {
		srv.readOnly = map[string]bool{}
		for _, t := range c.ReadOnlyTools {
			srv.readOnly[t] = true
		}
	}
	if c.InProcess != "" {
		srv.conns = &closingTransport{inner: inProcess(c.InProcess)(c)}
	} else if c.Command != "" {
		serverEnv := env
		if c.Sandbox != nil && !*c.Sandbox && env != nil {
			serverEnv = &ExecEnv{ScrubEnv: env.ScrubEnv, Dir: env.Dir}
		}
		argv := append([]string{c.Command}, c.Args...)
		build := func() (*guardedCmd, error) {
			// Not tied to a request context: the server outlives the call
			// that started it.
			cmd, err := serverEnv.command(context.Background(), argv)
			if err != nil {
				return nil, err
			}
			base := cmd.Env
			if base == nil {
				base = os.Environ()
			}
			for k, v := range c.Env {
				base = append(base, k+"="+v)
			}
			cmd.Env = base
			return cmd, nil
		}
		probe, err := build() // validate the sandbox wrapping up front
		if err != nil {
			return nil, fmt.Errorf("mcp server %q: %w", c.Name, err)
		}
		probe.abandon() // never started: drop its guard pipe (and any credential copies)
		srv.transport = &stdioTransport{build: build}
		srv.idleAfter = mcpIdleTimeout
		srv.conns = &closingTransport{inner: srv.transport}
	} else {
		// Signed in with blitz mcp login: its token, refreshed as it
		// expires; otherwise a server that asks is told to sign in.
		oauth := mcpauth.NeedsLogin(c.Name)
		store := secrets.Default(config.ConfigDir(""))
		if rec, err := mcpauth.Load(store, c.Name); err == nil {
			oauth = mcpauth.Handler(store, c.Name, rec)
		}
		srv.conns = &closingTransport{inner: &mcp.StreamableClientTransport{Endpoint: c.URL, HTTPClient: withHeaders(c.Headers), OAuthHandler: oauth}}
	}
	tsCfg.Transport = srv.conns
	tsCfg.Client = m.mcpClient(srv)
	ts, err := mcptoolset.New(tsCfg)
	if err != nil {
		return nil, fmt.Errorf("mcp server %q: %w", c.Name, err)
	}
	srv.toolset = ts
	return srv, nil
}

// MCPToolset pairs a server configuration with an already-connected toolset,
// for embedding applications (and tests) that manage transports themselves.
// Command and URL in Config are ignored.
type MCPToolset struct {
	Config  config.MCPServerConfig
	Toolset tool.Toolset
}

// NewMCPManagerFromToolsets builds a manager over existing toolsets.
func NewMCPManagerFromToolsets(servers []MCPToolset, reserved []string) *MCPManager {
	m := &MCPManager{owner: map[string]*mcpServer{}, reserved: map[string]bool{}, Warn: func(string) {}}
	for _, r := range reserved {
		m.reserved[r] = true
	}
	for _, s := range servers {
		srv := &mcpServer{cfg: s.Config, toolset: s.Toolset, health: breaker.New(mcpFailThreshold)}
		if len(s.Config.Tools) > 0 {
			srv.allowed = map[string]bool{}
			for _, t := range s.Config.Tools {
				srv.allowed[t] = true
			}
		}
		m.servers = append(m.servers, srv)
	}
	return m
}

// newMCPManagerWithToolsets is a test shorthand keyed by server name.
func newMCPManagerWithToolsets(servers map[string]tool.Toolset, autoApprove map[string]bool, reserved []string) *MCPManager {
	names := make([]string, 0, len(servers))
	for n := range servers {
		names = append(names, n)
	}
	sort.Strings(names)
	var specs []MCPToolset
	for _, n := range names {
		specs = append(specs, MCPToolset{Config: config.MCPServerConfig{Name: n, AutoApprove: autoApprove[n]}, Toolset: servers[n]})
	}
	return NewMCPManagerFromToolsets(specs, reserved)
}

// Toolsets returns one toolset per server for the primary agent.
func (m *MCPManager) Toolsets() []tool.Toolset { return m.ToolsetsFor("", true) }

// ToolsetsFor returns the toolsets offered to agent. Servers without an
// agents list go to the primary agent only; "*" matches every agent.
func (m *MCPManager) ToolsetsFor(agent string, primary bool) []tool.Toolset {
	if m == nil {
		return nil
	}
	var out []tool.Toolset
	for _, s := range m.list() {
		if s.offeredTo(agent, primary) {
			out = append(out, &recordingToolset{m: m, srv: s})
		}
	}
	return out
}

func (s *mcpServer) offeredTo(agent string, primary bool) bool {
	if len(s.cfg.Agents) == 0 {
		return primary
	}
	for _, a := range s.cfg.Agents {
		if a == "*" || a == agent {
			return true
		}
	}
	return false
}

// Servers returns configured server names.
func (m *MCPManager) Servers() []string {
	if m == nil {
		return nil
	}
	var out []string
	for _, s := range m.list() {
		out = append(out, s.cfg.Name)
	}
	return out
}

// OriginalToolOf reports which configured MCP server serves exposed toolName
// and returns the tool's unprefixed name on that server.
func (m *MCPManager) OriginalToolOf(toolName string) (server, originalTool string, ok bool) {
	if m == nil {
		return "", "", false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.owner[toolName]
	if s == nil {
		return "", "", false
	}
	orig := toolName
	if p := s.cfg.Prefix; p != "" {
		orig = strings.TrimPrefix(orig, p+"__")
	}
	return s.cfg.Name, orig, true
}

// Lookup reports which server serves toolName.
func (m *MCPManager) Lookup(toolName string) (server string, autoApprove, ok bool) {
	if m == nil {
		return "", false, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.owner[toolName]
	if s == nil {
		return "", false, false
	}
	name := toolName
	if p := s.cfg.Prefix; p != "" {
		name = strings.TrimPrefix(name, p+"__")
	}
	return s.cfg.Name, s.cfg.AutoApprove || s.readOnly[name], true
}

var (
	inProcessMu      sync.RWMutex
	inProcessServers = map[string]func(config.MCPServerConfig) mcp.Transport{}
)

// RegisterInProcess makes name an in-process server
// (MCPServerConfig.InProcess): transport gives a server's configuration
// its connection to the server, which runs inside Blitz's process.
func RegisterInProcess(name string, transport func(config.MCPServerConfig) mcp.Transport) {
	inProcessMu.Lock()
	defer inProcessMu.Unlock()
	inProcessServers[name] = transport
}

// inProcess is the in-process server name's transport maker; nil when
// there's none.
func inProcess(name string) func(config.MCPServerConfig) mcp.Transport {
	inProcessMu.RLock()
	defer inProcessMu.RUnlock()
	return inProcessServers[name]
}

// Close ends every server session and stops stdio server processes.
func (m *MCPManager) Close() {
	if m == nil {
		return
	}
	for _, s := range m.list() {
		s.close()
	}
}

// close is the manager done with the server: it ends the server's
// sessions and stops its process, unless it's shared and another
// workspace's manager still runs it.
func (s *mcpServer) close() {
	if s.sharedKey != "" && !releaseShared(s) {
		return
	}
	s.shutdown()
}

// shutdown ends the server's sessions and stops its process for good.
func (s *mcpServer) shutdown() {
	s.idleMu.Lock()
	s.shut = true
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	s.idleMu.Unlock()
	if s.conns != nil {
		// The ADK's toolset is closed for good, so an agent built before
		// can't connect it again (a caller's own toolset is the caller's).
		if c, ok := s.toolset.(io.Closer); ok {
			_ = c.Close()
		}
		s.conns.Close()
	}
	if s.transport != nil {
		s.transport.Close()
	}
}

// list is the servers now (Update and Restart replace them).
func (m *MCPManager) list() []*mcpServer {
	m.srvMu.RLock()
	defer m.srvMu.RUnlock()
	return m.servers
}

// Update applies cfgs in place of the servers the manager runs: a server
// whose settings are unchanged keeps running, a changed one restarts, a
// removed or disabled one stops, and a new one starts when its tools are
// first listed. Agents built before take the new servers when they're
// built again (the engine's Rebuild); changed says whether there's
// anything new for them. Nothing changes if cfgs are wrong.
func (m *MCPManager) Update(cfgs []config.MCPServerConfig) (changed bool, err error) {
	if m == nil {
		return false, nil
	}
	if err := checkMCPConfigs(cfgs); err != nil {
		return false, err
	}
	old := map[string]*mcpServer{}
	for _, s := range m.list() {
		old[s.cfg.Name] = s
	}
	var next []*mcpServer
	keep := map[*mcpServer]bool{}
	for _, c := range cfgs {
		if c.Disabled {
			continue
		}
		if s := old[c.Name]; s != nil && reflect.DeepEqual(s.cfg, c) {
			next, keep[s] = append(next, s), true
			continue
		}
		srv, err := m.newServer(c)
		if err != nil {
			for _, n := range next {
				if !keep[n] {
					n.close()
				}
			}
			return false, err
		}
		next = append(next, srv)
	}
	if len(keep) == len(old) && len(next) == len(old) {
		return false, nil // the same servers, in whatever order
	}
	m.replace(next, keep)
	return true, nil
}

// Restart stops the server named name and starts it afresh when its tools
// are next listed (after Rebuild, as Update).
func (m *MCPManager) Restart(name string) error {
	if m == nil {
		return fmt.Errorf("no MCP server %q", name)
	}
	cur := m.list()
	next := make([]*mcpServer, len(cur))
	keep := map[*mcpServer]bool{}
	found := false
	for i, s := range cur {
		if s.cfg.Name != name || s.conns == nil { // a caller's toolset can't restart
			next[i], keep[s] = s, true
			continue
		}
		if s.sharedKey != "" { // every workspace's: it starts again in place
			s.restartShared()
			next[i], keep[s], found = s, true, true
			continue
		}
		srv, err := m.newServer(s.cfg)
		if err != nil {
			return err
		}
		next[i], found = srv, true
	}
	if !found {
		return fmt.Errorf("no MCP server %q running", name)
	}
	m.replace(next, keep)
	return nil
}

// replace puts next in place of the servers, closing the old ones not
// kept and forgetting the tools they owned.
func (m *MCPManager) replace(next []*mcpServer, keep map[*mcpServer]bool) {
	m.srvMu.Lock()
	cur := m.servers
	m.servers = next
	m.srvMu.Unlock()
	m.mu.Lock()
	for name, s := range m.owner {
		if !keep[s] {
			delete(m.owner, name)
		}
	}
	m.mu.Unlock()
	for _, s := range cur {
		if !keep[s] {
			s.close()
		}
	}
}

// MCPState is how one of the manager's servers is doing.
type MCPState struct {
	Name string
	// State is "idle" (its tools not listed yet), "connected" (listed) or
	// "failed" (the last listing failed, Error says why).
	State string
	Error string
	// Tools is how many tools it offered when last listed.
	Tools int
}

// States says how each running server is doing, in the configured order.
func (m *MCPManager) States() []MCPState {
	if m == nil {
		return nil
	}
	var out []MCPState
	for _, s := range m.list() {
		s.stateMu.Lock()
		st := MCPState{Name: s.cfg.Name, State: "idle", Tools: s.tools, Error: s.lastErr}
		switch {
		case s.lastErr != "":
			st.State = "failed"
		case s.listed:
			st.State = "connected"
		}
		s.stateMu.Unlock()
		out = append(out, st)
	}
	return out
}

type recordingToolset struct {
	m   *MCPManager
	srv *mcpServer
}

// setState records a listing of the server's tools: how many, or why it
// failed.
func (s *mcpServer) setState(tools int, err error) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if err != nil {
		s.lastErr = err.Error()
		return
	}
	s.listed, s.tools, s.lastErr = true, tools, ""
}

func (r *recordingToolset) Name() string { return "mcp:" + r.srv.cfg.Name }

// Tools lists the server's tools, dropping ones not allow-listed or that
// would shadow a built-in tool, and records ownership for approvals. It runs
// before every model call, so an unhealthy server is skipped (its tools are
// simply absent) until its circuit breaker lets a trial through.
func (r *recordingToolset) Tools(ctx agent.ReadonlyContext) ([]tool.Tool, error) {
	if ok, _ := r.srv.health.Allow(); !ok {
		return nil, nil
	}
	defer r.srv.startList()()
	lctx, cancel := context.WithTimeout(ctx, mcpListTimeout)
	defer cancel()
	tools, err := r.srv.toolset.Tools(readonlyWith{adkReadonly{ctx}, lctx})
	if err != nil {
		r.srv.setState(0, err)
		r.m.recordFailure(ctx, r.srv, err)
		return nil, nil // one broken server shouldn't break every turn
	}
	r.srv.setState(len(tools), nil)
	r.m.recordSuccess(ctx, r.srv)
	out := tools[:0:0]
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	for _, t := range tools {
		if r.srv.allowed != nil && !r.srv.allowed[t.Name()] {
			continue
		}
		if ft, ok := t.(functionTool); ok {
			name := t.Name()
			if p := r.srv.cfg.Prefix; p != "" {
				name = p + "__" + name
			}
			t = &managedTool{inner: ft, name: name, m: r.m, srv: r.srv}
		} else if r.srv.cfg.Prefix != "" {
			r.m.Warn(fmt.Sprintf("mcp server %q: tool %q can't be renamed and was skipped", r.srv.cfg.Name, t.Name()))
			continue
		}
		name := t.Name()
		if r.m.reserved[name] {
			r.m.Warn(fmt.Sprintf("mcp server %q: tool %q shadows a built-in tool and was skipped", r.srv.cfg.Name, name))
			continue
		}
		if other := r.m.owner[name]; other != nil && other != r.srv {
			r.m.Warn(fmt.Sprintf("mcp tool %q is served by both %q and %q; using %q", name, other.cfg.Name, r.srv.cfg.Name, other.cfg.Name))
			continue
		}
		r.m.owner[name] = r.srv
		out = append(out, t)
	}
	return out, nil
}

// functionTool is the shape ADK's tool executor calls (Declaration + Run).
type functionTool interface {
	tool.Tool
	Declaration() *genai.FunctionDeclaration
	Run(ctx agent.Context, args any) (map[string]any, error)
}

// managedTool wraps an MCP tool: it may expose it under a prefixed name
// (calls still reach the server under the original name), bounds each call
// with the server's timeout, and feeds the server's circuit breaker.
type managedTool struct {
	inner functionTool
	name  string
	m     *MCPManager
	srv   *mcpServer
}

func (p *managedTool) Name() string        { return p.name }
func (p *managedTool) Description() string { return p.inner.Description() }
func (p *managedTool) IsLongRunning() bool { return p.inner.IsLongRunning() }

// Declaration is the inner declaration under the exposed name.
func (p *managedTool) Declaration() *genai.FunctionDeclaration {
	d := p.inner.Declaration()
	if d == nil {
		return nil
	}
	c := *d
	c.Name = p.name
	return &c
}

func (p *managedTool) Run(ctx agent.Context, args any) (map[string]any, error) {
	// A tool its server no longer serves (the settings changed since it was
	// listed) was never approved as that server's: ApproveMCP didn't know
	// its name, so it doesn't run (N26 engine-tools-1#25).
	p.m.mu.Lock()
	owned := p.m.owner[p.name] == p.srv
	p.m.mu.Unlock()
	if !owned {
		return nil, fmt.Errorf("MCP tool %q is no longer served by %q: its settings changed; the next turn lists its tools again", p.name, p.srv.cfg.Name)
	}
	if ok, retryIn := p.srv.health.Allow(); !ok {
		return nil, fmt.Errorf("MCP server %q is unavailable after repeated failures; retrying in %s", p.srv.cfg.Name, retryIn.Round(time.Second))
	}
	cctx, cancel := context.WithTimeout(ctx, p.srv.callTimeout())
	defer cancel()
	defer p.srv.startCallFor(ctx, p.m.Ask)()
	res, err := p.inner.Run(toolWith{adkTool{ctx}, cctx}, args)
	switch {
	case err == nil:
		p.m.recordSuccess(ctx, p.srv)
	case cctx.Err() == context.DeadlineExceeded && ctx.Err() == nil:
		err = fmt.Errorf("MCP tool %q timed out after %s (the server's timeout_seconds in [[mcp.servers]] sets this)", p.name, p.srv.callTimeout())
		p.m.recordFailure(ctx, p.srv, err)
	case transportFailure(err):
		p.m.recordFailure(ctx, p.srv, err)
	default:
		// The server answered with a tool error: it is healthy.
		p.m.recordSuccess(ctx, p.srv)
	}
	return capMCPResult(res), err
}

// mcpOutputLimit caps an MCP tool's text result at 100 KiB, keeping the head
// and tail when longer (Implements: MCP-23).
const mcpOutputLimit = 100 * 1024

func capMCPResult(res map[string]any) map[string]any {
	if len(res) == 0 {
		return res
	}
	capped, _ := capMCPValue(res, mcpOutputLimit).(map[string]any)
	return capped
}

func capMCPValue(v any, limit int) any {
	switch x := v.(type) {
	case string:
		if len(x) <= limit {
			return x
		}
		buf := newHeadTailBuffer(limit)
		_, _ = buf.Write([]byte(x))
		return buf.String()
	case map[string]any:
		var out map[string]any
		for k, val := range x {
			c := capMCPValue(val, limit)
			if !reflect.DeepEqual(c, val) {
				if out == nil {
					out = make(map[string]any, len(x))
					for k2, v2 := range x {
						out[k2] = v2
					}
				}
				out[k] = c
			}
		}
		if out != nil {
			return out
		}
		return x
	case []any:
		var out []any
		for i, val := range x {
			c := capMCPValue(val, limit)
			if !reflect.DeepEqual(c, val) {
				if out == nil {
					out = make([]any, len(x))
					copy(out, x)
				}
				out[i] = c
			}
		}
		if out != nil {
			return out
		}
		return x
	default:
		return v
	}
}

// transportFailure reports whether a tool call failed to reach the server
// (as opposed to the server reporting a tool error). The ADK wraps
// connection errors this way; tool errors start "Tool execution failed".
func transportFailure(err error) bool {
	return strings.HasPrefix(err.Error(), "failed to call MCP tool")
}

// ProcessRequest registers the tool in the request under its exposed name.
func (p *managedTool) ProcessRequest(ctx agent.Context, req *model.LLMRequest) error {
	return toolutils.PackTool(req, p)
}

// recordFailure feeds the breaker. The user hears about the first failure
// of a streak and about the server being paused, not about every failed
// call (in the turn they happen in, and the service's log); the log gets
// each one.
func (m *MCPManager) recordFailure(ctx context.Context, s *mcpServer, err error) {
	slog.WarnContext(ctx, "mcp server call failed", "server", s.cfg.Name, "error", err)
	switch streak, opened, cooldown := s.health.Failure(); {
	case opened:
		m.tell(ctx, fmt.Sprintf("mcp server %q keeps failing; its tools are paused for %s", s.cfg.Name, cooldown),
			i18n.T("tools.mcp.paused", "server", s.cfg.Name, "wait", cooldown.String()))
	case streak == 1:
		m.tell(ctx, fmt.Sprintf("mcp server %q unavailable: %v", s.cfg.Name, err),
			i18n.T("tools.mcp.unavailable", "server", s.cfg.Name, "error", err.Error()))
	}
}

func (m *MCPManager) recordSuccess(ctx context.Context, s *mcpServer) {
	if s.health.Success() {
		slog.InfoContext(ctx, "mcp server recovered", "server", s.cfg.Name)
		m.tell(ctx, fmt.Sprintf("mcp server %q is available again", s.cfg.Name), i18n.T("tools.mcp.available", "server", s.cfg.Name))
	}
}

// tell says msg to the workspace's warnings (the service's log) and, in a
// turn, says shown (msg in the person's language) to the conversation, so
// the person using it sees why a tool went.
func (m *MCPManager) tell(ctx context.Context, msg, shown string) {
	m.Warn(msg)
	if f := turnNotices(ctx); f != nil {
		f(shown)
	}
}

type noticesKey struct{}

// WithNotices sends what the tools tell the user during work under ctx to
// f: the turn's notices (runtime.WithTurnNotices sets it).
func WithNotices(ctx context.Context, f func(string)) context.Context {
	return context.WithValue(ctx, noticesKey{}, f)
}

func turnNotices(ctx context.Context) func(string) {
	f, _ := ctx.Value(noticesKey{}).(func(string))
	return f
}

type adkReadonly struct{ agent.ReadonlyContext }
type adkTool struct{ agent.Context }

// readonlyWith and toolWith keep an ADK context's methods but take
// deadline, cancellation and values from a derived context (whose
// embedded context.Context sits shallower than the wrapped ADK context).
type readonlyWith struct {
	adkReadonly
	context.Context
}

type toolWith struct {
	adkTool
	context.Context
}

// mcpApproval builds the approval request for an MCP tool call.
func mcpApproval(server, toolName string, args map[string]any) api.ApprovalRequest {
	var parts []string
	for k, v := range args {
		parts = append(parts, fmt.Sprintf("%s=%v", k, v))
	}
	sort.Strings(parts)
	detail := fmt.Sprintf("%s (MCP server %q)", toolName, server)
	if len(parts) > 0 {
		detail += "\n" + strings.Join(parts, "\n")
	}
	return api.ApprovalRequest{
		Tool: toolName, Kind: api.ActionMCP, Detail: detail,
		Key: "mcp:" + server + ":" + toolName, KeyLabel: fmt.Sprintf("%s from %s", toolName, server),
		Targets: []string{server + ":" + toolName},
	}
}

// ApproveMCP gates an MCP tool call; it returns nil for non-MCP tools.
func (r *Registry) ApproveMCP(ctx context.Context, toolName string, args map[string]any) error {
	server, auto, ok := r.mcp.Lookup(toolName)
	if !ok {
		return nil
	}
	req := mcpApproval(server, toolName, args)
	if auto {
		// auto_approve skips the question, not deny and ask rules.
		if effect, _ := r.hooks.Rules().Decide(RuleMCP, req.Targets); effect != EffectDeny && effect != EffectAsk {
			return nil
		}
	}
	return r.hooks.Approve(ctx, req)
}

// withHeaders is an HTTP client that clones Go's default transport (picking
// up [network] ca_file) and sends headers with every request when non-empty.
func withHeaders(headers map[string]string) *http.Client {
	tr := netutil.CloneDefaultTransport()
	if len(headers) == 0 {
		return &http.Client{Transport: tr}
	}
	return &http.Client{Transport: headerTransport{headers: headers, base: tr}}
}

// headerTransport adds a server's configured headers to its requests.
type headerTransport struct {
	headers map[string]string
	base    http.RoundTripper
}

func (t headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for k, v := range t.headers {
		req.Header.Set(k, v)
	}
	return t.base.RoundTrip(req)
}
