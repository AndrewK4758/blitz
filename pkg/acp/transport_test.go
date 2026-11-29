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
	"io"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStdioTransport(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Invalid command
	_, err := NewStdioTransport(ctx, "non_existent_command_123456", nil, "")
	assert.Error(t, err)

	// Closed transport
	tr := &StdioTransport{closed: true}
	assert.Error(t, tr.Send(ctx, []byte("test")))
	assert.NoError(t, tr.Close())

	// Real execution with cat in a temp directory
	dir := t.TempDir()
	catTr, err := NewStdioTransport(ctx, "cat", nil, dir)
	require.NoError(t, err)
	defer func() { _ = catTr.Close() }()

	require.NoError(t, catTr.Send(ctx, []byte("echo line\n")))
	msg, err := catTr.Receive(ctx)
	require.NoError(t, err)
	assert.Equal(t, "echo line\n", string(msg))

	// Send without trailing newline
	require.NoError(t, catTr.Send(ctx, []byte("no newline")))
	msg, err = catTr.Receive(ctx)
	require.NoError(t, err)
	assert.Equal(t, "no newline\n", string(msg))

	// Close
	require.NoError(t, catTr.Close())
	assert.NoError(t, catTr.Close()) // idempotent
	assert.Error(t, catTr.Send(ctx, []byte("after close")))
}

func TestSocketTransport(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()

	go func() {
		conn, aErr := l.Accept()
		if aErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		buf := make([]byte, 1024)
		for {
			n, rErr := conn.Read(buf)
			if n > 0 {
				_, _ = conn.Write(buf[:n])
			}
			if rErr != nil {
				return
			}
		}
	}()

	tr, err := NewSocketTransport(ctx, "tcp", l.Addr().String())
	require.NoError(t, err)
	defer func() { _ = tr.Close() }()

	require.NoError(t, tr.Send(ctx, []byte("socket ping\n")))
	msg, err := tr.Receive(ctx)
	require.NoError(t, err)
	assert.Equal(t, "socket ping\n", string(msg))

	// Send without trailing newline
	require.NoError(t, tr.Send(ctx, []byte("raw line")))
	msg, err = tr.Receive(ctx)
	require.NoError(t, err)
	assert.Equal(t, "raw line\n", string(msg))

	require.NoError(t, tr.Close())
	assert.NoError(t, tr.Close()) // idempotence
	assert.Error(t, tr.Send(ctx, []byte("after close\n")))

	// Dial invalid address
	_, err = NewSocketTransport(ctx, "tcp", "127.0.0.1:1")
	assert.Error(t, err)
}

func TestPipeTransport(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	p1, p2 := NewPipePair()
	defer func() {
		_ = p1.Close()
		_ = p2.Close()
	}()

	errCh := make(chan error, 1)
	msgCh := make(chan []byte, 1)

	// p1 sends, p2 receives
	go func() {
		msg, err := p2.Receive(ctx)
		msgCh <- msg
		errCh <- err
	}()

	require.NoError(t, p1.Send(ctx, []byte("hello pipe\n")))
	require.NoError(t, <-errCh)
	assert.Equal(t, "hello pipe\n", string(<-msgCh))

	// Send without newline appends newline
	go func() {
		msg, err := p1.Receive(ctx)
		msgCh <- msg
		errCh <- err
	}()
	require.NoError(t, p2.Send(ctx, []byte("reply")))
	require.NoError(t, <-errCh)
	assert.Equal(t, "reply\n", string(<-msgCh))

	// Close p1
	require.NoError(t, p1.Close())
	assert.NoError(t, p1.Close())
	assert.Error(t, p1.Send(ctx, []byte("closed\n")))
}

func TestTransportErrorBranches(t *testing.T) {
	ctx := context.Background()

	// StdioTransport write error
	r1, w1 := io.Pipe()
	_ = r1.Close()
	stdioTr := &StdioTransport{stdin: w1}
	assert.Error(t, stdioTr.Send(ctx, []byte("msg\n")))
	assert.Error(t, stdioTr.Send(ctx, []byte("msg")))

	// StdioTransport receive error on EOF
	r2, w2 := io.Pipe()
	_ = w2.Close()
	stdioTr2 := &StdioTransport{reader: bufio.NewReader(r2), closer: r2}
	_, err := stdioTr2.Receive(ctx)
	assert.Error(t, err)

	// PipeTransport send error
	r3, w3 := io.Pipe()
	_ = r3.Close()
	pipeTr := &PipeTransport{w: w3}
	assert.Error(t, pipeTr.Send(ctx, []byte("msg\n")))
	assert.Error(t, pipeTr.Send(ctx, []byte("msg")))

	// SocketTransport receive error after remote close
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()

	done := make(chan struct{})
	go func() {
		conn, aErr := l.Accept()
		if aErr == nil {
			_ = conn.Close()
		}
		close(done)
	}()

	sockTr, err := NewSocketTransport(ctx, "tcp", l.Addr().String())
	require.NoError(t, err)
	defer func() { _ = sockTr.Close() }()
	<-done

	_, err = sockTr.Receive(ctx)
	assert.Error(t, err)
}
