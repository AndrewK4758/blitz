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
	"context"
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
