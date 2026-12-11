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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/retail-cortex/blitz/pkg/config"
)

// mcpIdleTimeout is how long a stdio server goes unused (no listing of
// its tools, no call in progress) before it's stopped; its next use
// starts it again.
var mcpIdleTimeout = 10 * time.Minute

// sharedMCPEnv is how the global servers a manager runs are shared: one
// process (or HTTP session) for every workspace in this Blitz process
// whose settings for the server, and for running it, are the same.
type sharedMCPEnv struct {
	// key is what running a shared server depends on (the sandbox's
	// settings): servers are shared only between managers with the same.
	key string
	// build is the environment a shared stdio server runs in: outside any
	// workspace, sandboxed with no workspace's write access.
	build func() (*ExecEnv, error)
}

// sharedMCP is the shared servers, by sharedKey.
var sharedMCP = struct {
	mu      sync.Mutex
	servers map[string]*sharedServer
}{servers: map[string]*sharedServer{}}

type sharedServer struct {
	srv  *mcpServer
	refs int // the managers running it
}

// sharedKey identifies a global server's process: its whole configuration
// (secrets put in, so a workspace whose own secrets differ runs its own)
// and how it runs. "" when c isn't shared: a workspace's or project's own
// server, a connector's, one Blitz runs in-process, or a global one set
// shared = false.
func (e *sharedMCPEnv) sharedKey(c config.MCPServerConfig) string {
	if e == nil || c.Scope != config.MCPScopeGlobal || c.InProcess != "" || (c.Shared != nil && !*c.Shared) {
		return ""
	}
	b, err := json.Marshal(struct {
		Env    string
		Server config.MCPServerConfig
	}{e.key, c})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// acquireShared is the shared server for c, started (lazily) by build on
// first use and counted as used by one more manager.
func acquireShared(key string, build func() (*mcpServer, error)) (*mcpServer, error) {
	sharedMCP.mu.Lock()
	if sh := sharedMCP.servers[key]; sh != nil {
		sh.refs++
		sharedMCP.mu.Unlock()
		return sh.srv, nil
	}
	sharedMCP.mu.Unlock()
	srv, err := build() // no process yet: that starts on first listing
	if err != nil {
		return nil, err
	}
	srv.sharedKey = key
	sharedMCP.mu.Lock()
	defer sharedMCP.mu.Unlock()
	if sh := sharedMCP.servers[key]; sh != nil { // another manager built it meanwhile
		sh.refs++
		go srv.shutdown()
		return sh.srv, nil
	}
	sharedMCP.servers[key] = &sharedServer{srv: srv, refs: 1}
	return srv, nil
}

// releaseShared counts a manager done with the shared server s, reporting
// whether it was the last (and s is to be shut down).
func releaseShared(s *mcpServer) bool {
	sharedMCP.mu.Lock()
	defer sharedMCP.mu.Unlock()
	sh := sharedMCP.servers[s.sharedKey]
	if sh == nil || sh.srv != s {
		return true
	}
	sh.refs--
	if sh.refs > 0 {
		return false
	}
	delete(sharedMCP.servers, s.sharedKey)
	return true
}

// newSharedMCPEnv is how a registry's global stdio servers run when shared:
// from the home directory, sandboxed (as sandbox sets the shell's) with
// only the shell's scratch directories writable, blocked paths blocked,
// and sb's scrubbed environment.
func newSharedMCPEnv(sb config.SandboxConfig, blocked []string, credentials []Credential) *sharedMCPEnv {
	blocked = slices.Clone(blocked)
	slices.Sort(blocked)
	shared := make([]string, 0, len(credentials))
	for _, c := range credentials {
		shared = append(shared, c.Env)
	}
	key, _ := json.Marshal(struct {
		Shell        string
		AllowNetwork bool
		ScrubEnv     []string
		Blocked      []string
		Credentials  []string
	}{sb.Shell, sb.AllowNetwork, sb.ScrubEnv, blocked, shared})
	return &sharedMCPEnv{
		key: string(key),
		build: func() (*ExecEnv, error) {
			matcher, err := NewPathMatcher(blocked, nil)
			if err != nil {
				return nil, err
			}
			osb, err := NewOSSandbox(OSSandboxSpec{
				Mode:         ShellSandboxMode(sb.Shell),
				WritableDirs: DefaultShellWritableDirs(),
				ScanDirs:     []string{}, // no workspace to walk
				Blocked:      matcher,
				AllowNetwork: sb.AllowNetwork,
			})
			if err != nil {
				return nil, err
			}
			home, _ := os.UserHomeDir()
			return &ExecEnv{Sandbox: osb, ScrubEnv: sb.ScrubEnv, Dir: home, Credentials: credentials}, nil
		},
	}
}

// touch notes that s is in use, so its process isn't stopped for being
// idle: listing its tools, or a call starting or ending.
func (s *mcpServer) touch() {
	if s.transport == nil { // no process: HTTP, in-process, a caller's toolset
		return
	}
	s.idleMu.Lock()
	defer s.idleMu.Unlock()
	s.lastUse = time.Now()
	if s.idleTimer == nil && !s.shut {
		s.idleTimer = time.AfterFunc(s.idleAfter, s.idleCheck)
	}
}

// startList marks a tool listing or session connect in progress so idleCheck
// will not stop the process before it completes.
func (s *mcpServer) startList() func() {
	if s.transport == nil {
		return func() {}
	}
	s.idleMu.Lock()
	s.inFlight++
	s.lastUse = time.Now()
	if s.idleTimer == nil && !s.shut {
		s.idleTimer = time.AfterFunc(s.idleAfter, s.idleCheck)
	}
	s.idleMu.Unlock()
	return func() {
		s.idleMu.Lock()
		s.inFlight--
		s.lastUse = time.Now()
		if s.idleTimer == nil && !s.shut {
			s.idleTimer = time.AfterFunc(s.idleAfter, s.idleCheck)
		}
		s.idleMu.Unlock()
	}
}

// idleCheck stops s's process when it has gone unused for mcpIdleTimeout,
// else looks again when it next could have.
func (s *mcpServer) idleCheck() {
	s.idleMu.Lock()
	if s.shut {
		s.idleMu.Unlock()
		return
	}
	wait := s.idleAfter - time.Since(s.lastUse)
	if s.inFlight > 0 || s.busy() {
		wait = s.idleAfter
	}
	if wait > 0 {
		s.idleTimer.Reset(wait)
		s.idleMu.Unlock()
		return
	}
	s.idleTimer = nil
	s.idleMu.Unlock()
	slog.Info("mcp server stopped: idle", "server", s.cfg.Name, "after", s.idleAfter)
	s.stopProcess()
}

// busy reports whether a call of s's is in progress.
func (s *mcpServer) busy() bool {
	s.callMu.Lock()
	defer s.callMu.Unlock()
	return len(s.calls) > 0
}

// stopProcess ends s's process, as if it had exited: its next listing or
// call starts it again (stdioTransport), and its status says idle.
func (s *mcpServer) stopProcess() {
	if s.transport == nil {
		return
	}
	s.sessionMu.Lock()
	s.session = nil
	s.sessionMu.Unlock()
	s.stateMu.Lock()
	s.listed, s.tools, s.lastErr = false, 0, ""
	s.stateMu.Unlock()
	s.transport.stopCurrent()
}

// restartShared starts the shared server s afresh for every workspace
// using it: its process stops and its failures are forgotten.
func (s *mcpServer) restartShared() {
	s.stopProcess()
	s.health.Reset()
}
