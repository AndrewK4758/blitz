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

package bridge

import (
	"context"
	"fmt"
	"io"
	"log/slog"

	acp "github.com/coder/acp-go-sdk"
)

// Serve runs the ACP v1 agent server over in/out (typically os.Stdin and
// os.Stdout) backed by blitzd Connect clients until the peer disconnects or
// ctx is cancelled. Diagnostic logs are routed exclusively to opts.Logger (or
// discarded when nil) so stdout remains strictly reserved for JSON-RPC frames
// (Implements: ACP-01, ACP-02, ACP-08).
func Serve(ctx context.Context, in io.Reader, out io.Writer, clients DaemonClients, opts Options) error {
	if in == nil {
		return fmt.Errorf("%w: input reader is required", ErrInvalidParams)
	}
	if out == nil {
		return fmt.Errorf("%w: output writer is required", ErrInvalidParams)
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
		opts.Logger = logger
	}

	core, err := NewCore(clients, opts)
	if err != nil {
		return err
	}
	defer core.Close()

	agent := newV1Agent(core, logger)
	conn := acp.NewAgentSideConnection(agent, out, in)
	conn.SetLogger(logger)
	agent.setConn(conn)

	select {
	case <-conn.Done():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
