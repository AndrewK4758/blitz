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

package acp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"sync"
)

// Transport sends and receives raw protocol messages.
type Transport interface {
	Send(ctx context.Context, msg []byte) error
	Receive(ctx context.Context) ([]byte, error)
	Close() error
}

// StdioTransport executes a sub-process and communicates over its stdin and stdout.
type StdioTransport struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	reader *bufio.Reader
	closer io.Closer
	mu     sync.Mutex
	closed bool
}

// NewStdioTransport starts command with args and wraps its standard input/output streams.
func NewStdioTransport(ctx context.Context, command string, args []string, dir string) (*StdioTransport, error) {
	cmd := exec.CommandContext(ctx, command, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("acp stdio stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("acp stdio stdout pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("acp start %s: %w", command, err)
	}

	return &StdioTransport{
		cmd:    cmd,
		stdin:  stdin,
		reader: bufio.NewReader(stdout),
		closer: stdout,
	}, nil
}

// Send sends msg terminated by a newline.
func (t *StdioTransport) Send(_ context.Context, msg []byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return errors.New("acp transport closed")
	}
	if _, err := t.stdin.Write(msg); err != nil {
		return err
	}
	if len(msg) == 0 || msg[len(msg)-1] != '\n' {
		if _, err := t.stdin.Write([]byte{'\n'}); err != nil {
			return err
		}
	}
	return nil
}

// Receive reads the next newline-delimited message.
func (t *StdioTransport) Receive(_ context.Context) ([]byte, error) {
	line, err := t.reader.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	return line, nil
}

// Close terminates the transport and child process.
func (t *StdioTransport) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil
	}
	t.closed = true
	_ = t.stdin.Close()
	_ = t.closer.Close()
	if t.cmd != nil && t.cmd.Process != nil {
		_ = t.cmd.Process.Kill()
		_ = t.cmd.Wait()
	}
	return nil
}

// SocketTransport communicates over a local Unix domain socket or TCP connection.
type SocketTransport struct {
	conn   net.Conn
	reader *bufio.Reader
	mu     sync.Mutex
	closed bool
}

// NewSocketTransport dials network ("unix" or "tcp") at address.
func NewSocketTransport(ctx context.Context, network, address string) (*SocketTransport, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, network, address)
	if err != nil {
		return nil, fmt.Errorf("acp dial %s %s: %w", network, address, err)
	}
	return &SocketTransport{
		conn:   conn,
		reader: bufio.NewReader(conn),
	}, nil
}

// Send sends msg over the socket connection.
func (s *SocketTransport) Send(_ context.Context, msg []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("acp transport closed")
	}
	if _, err := s.conn.Write(msg); err != nil {
		return err
	}
	if len(msg) == 0 || msg[len(msg)-1] != '\n' {
		if _, err := s.conn.Write([]byte{'\n'}); err != nil {
			return err
		}
	}
	return nil
}

// Receive reads the next message from the socket.
func (s *SocketTransport) Receive(_ context.Context) ([]byte, error) {
	line, err := s.reader.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	return line, nil
}

// Close closes the underlying socket.
func (s *SocketTransport) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.conn.Close()
}

// PipeTransport connects two in-memory pipe endpoints for testing.
type PipeTransport struct {
	r      io.ReadCloser
	w      io.WriteCloser
	reader *bufio.Reader
	mu     sync.Mutex
	closed bool
}

// NewPipePair creates a linked pair of PipeTransports for in-memory testing.
func NewPipePair() (*PipeTransport, *PipeTransport) {
	r1, w1 := io.Pipe()
	r2, w2 := io.Pipe()
	a := &PipeTransport{r: r1, w: w2, reader: bufio.NewReader(r1)}
	b := &PipeTransport{r: r2, w: w1, reader: bufio.NewReader(r2)}
	return a, b
}

// Send writes msg to the pipe.
func (p *PipeTransport) Send(_ context.Context, msg []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("acp transport closed")
	}
	if _, err := p.w.Write(msg); err != nil {
		return err
	}
	if len(msg) == 0 || msg[len(msg)-1] != '\n' {
		if _, err := p.w.Write([]byte{'\n'}); err != nil {
			return err
		}
	}
	return nil
}

// Receive reads the next message from the pipe.
func (p *PipeTransport) Receive(_ context.Context) ([]byte, error) {
	return p.reader.ReadBytes('\n')
}

// Close closes both pipe ends.
func (p *PipeTransport) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	_ = p.r.Close()
	_ = p.w.Close()
	return nil
}
