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
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countedProcess is a pipe process that counts its stops.
type countedProcess struct {
	in    *io.PipeWriter
	out   *io.PipeReader
	stops *atomic.Int32
	once  sync.Once
}

func (p *countedProcess) Stdin() io.WriteCloser { return p.in }
func (p *countedProcess) Stdout() io.ReadCloser { return p.out }
func (p *countedProcess) Stop() {
	p.once.Do(func() { p.stops.Add(1) })
	p.in.Close()
	p.out.Close()
}

// A server that answers initialize framed as json.Encoder frames it (a
// newline after the body, uncounted), then writes what isn't LSP: it
// starts, is then a failure that says why, and its process is stopped
// (not left running) and not started again at once.
func TestServerThatGoesAway(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	src := filepath.Join(dir, "a.argot")
	require.NoError(t, os.WriteFile(src, []byte("workflow x\n"), 0o644))
	var launches, stops atomic.Int32
	launch := func(context.Context, string, []string, []string) (Process, error) {
		launches.Add(1)
		serverIn, clientOut := io.Pipe()
		clientIn, serverOut := io.Pipe()
		go func() {
			r := bufio.NewReader(serverIn)
			for {
				body, err := readMessage(r)
				if err != nil {
					return
				}
				var m rpcMessage
				_ = json.Unmarshal(body, &m)
				switch m.Method {
				case "initialize":
					reply, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"capabilities": map[string]any{}}})
					fmt.Fprintf(serverOut, "Content-Length: %d\r\n\r\n%s\n", len(reply), reply)
				case "workspace/didChangeConfiguration":
					fmt.Fprint(serverOut, "Content-Length: nope\r\n\r\n")
				}
			}
		}()
		return &countedProcess{in: clientOut, out: clientIn, stops: &stops}, nil
	}
	m := NewManager(dir, []Server{{Language: "argot", Command: []string{"crucible", "lsp"}, Extensions: []string{".argot"}}}, launch)
	t.Cleanup(m.Close)

	_, err = m.For(context.Background(), src)
	require.NoError(t, err, "initialize's answer, newline and all, is read")
	require.Eventually(t, func() bool { s, _ := m.stateOf("argot"); return s == StateFailed }, 5*time.Second, 5*time.Millisecond)
	require.Eventually(t, func() bool { return stops.Load() == 1 }, 5*time.Second, 5*time.Millisecond, "its process stopped")
	status := m.Status()
	require.Len(t, status, 1)
	assert.Contains(t, status[0].Err, "bad Content-Length")
	assert.False(t, m.Running(src))

	_, err = m.For(context.Background(), src)
	assert.ErrorContains(t, err, "argot: the language server stopped: bad Content-Length")
	assert.EqualValues(t, 1, launches.Load(), "not started again within failedRetry")

	require.NoError(t, m.Restart("argot"))
	_, err = m.For(context.Background(), src)
	require.NoError(t, err)
	assert.EqualValues(t, 2, launches.Load(), "a restart tries again")
}

// A request that finds its server gone before the watch noticed records
// the failure and stops the process itself.
func TestForFindsServerGone(t *testing.T) {
	m, _, src := newFakeManager(t, nil)
	var stops atomic.Int32
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	defer serverIn.Close()
	s := &server{lang: "go", root: m.root, c: newConn(&countedProcess{in: clientOut, out: clientIn, stops: &stops}, nil, nil)}
	serverOut.Close()
	<-s.c.done
	key := serverKey{"go", m.projectRoot("go", src)}
	m.mu.Lock()
	m.running[key] = s
	m.since[key] = time.Now()
	m.mu.Unlock()

	_, err := m.For(context.Background(), src)
	assert.ErrorContains(t, err, "go: the language server stopped: EOF")
	require.Eventually(t, func() bool { return stops.Load() == 1 }, 5*time.Second, 5*time.Millisecond)
	m.mu.Lock()
	assert.False(t, m.diedLocked(key, s), "recorded once")
	m.mu.Unlock()
}

// SetServers stops the servers whose configuration changed or went, and
// leaves the others running.
func TestSetServers(t *testing.T) {
	m, f, ts, src := newDocManager(t, nil)
	openReady(t, m, ts, src, "package main\n", 1)
	goSrv := Server{Language: "go", Command: []string{"fake"}, Extensions: []string{".go"}}
	zig := Server{Language: "zig", Command: []string{"zls"}, Extensions: []string{".zig"}}

	m.SetServers([]Server{goSrv, zig})
	assert.True(t, m.Running(src), "unchanged: still running")
	assert.Len(t, m.Status(), 2, "the new language is listed")

	m.mu.Lock()
	m.failed[serverKey{"zig", m.root}] = failure{err: fmt.Errorf("no zls"), at: time.Now()}
	m.mu.Unlock()
	goSrv.Command = []string{"fake", "--new"}
	zig.Extensions = []string{".zig", ".zon"}
	m.SetServers([]Server{goSrv, zig})
	assert.False(t, m.Running(src), "changed: stopped")
	s, err := m.stateOf("zig")
	assert.Equal(t, StateIdle, s, "its failure forgotten")
	assert.NoError(t, err)
	_, err = m.For(context.Background(), src)
	require.NoError(t, err)
	assert.Equal(t, 2, f.launched(), "started as now configured")

	m.SetServers(nil)
	assert.False(t, m.Running(src))
	_, err = m.For(context.Background(), src)
	assert.ErrorIs(t, err, ErrNoServer)
	assert.Empty(t, m.Status())
}
