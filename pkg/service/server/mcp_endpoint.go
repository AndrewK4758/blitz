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

package server

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Implements: SRV-08

// WithMCPToken configures the bearer token required by the /mcp endpoint.
// When empty or unset, Server.New generates a cryptographically random token.
func WithMCPToken(token string) Option {
	return func(s *Server) {
		if t := strings.TrimSpace(token); t != "" {
			s.mcpToken = t
		}
	}
}

// MCPToken returns the bearer token guarding the server's /mcp endpoint.
func (s *Server) MCPToken() string {
	return s.mcpToken
}

func newMCPToken() string {
	var buf [32]byte
	_, _ = rand.Read(buf[:])
	return hex.EncodeToString(buf[:])
}

// closeMCP shuts down any active MCP sessions when Server.Close runs.
func (s *Server) closeMCP() {
	s.mu.Lock()
	srv := s.mcpSrv
	s.mcpSrv = nil
	s.mu.Unlock()
	if srv == nil {
		return
	}
	for ss := range srv.Sessions() {
		_ = ss.Close()
	}
}

// mcpServer returns the shared MCP server instance, creating it on first use.
func (s *Server) mcpServer() *mcp.Server {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mcpSrv == nil {
		s.mcpSrv = s.newMCPServer()
	}
	return s.mcpSrv
}

// mcpHandler mounts the authenticated Streamable-HTTP MCP endpoint at /mcp
// (Implements: SRV-08).
func (s *Server) mcpHandler() http.Handler {
	streamable := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return s.mcpServer()
	}, nil)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.authorizeMCP(r) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="blitzd-mcp"`)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
			return
		}
		streamable.ServeHTTP(w, r)
	})
}

func (s *Server) authorizeMCP(r *http.Request) bool {
	// Enterprise Network.guard already authenticated remote callers via WithCaller.
	if callerFromContext(r.Context()) != "local" {
		return true
	}
	expected := s.mcpToken
	if expected == "" {
		return false
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) < 7 || !strings.EqualFold(auth[:7], "Bearer ") {
		return false
	}
	got := strings.TrimSpace(auth[7:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}
