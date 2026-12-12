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

// Package bridge implements the protocol-agnostic Blitz daemon bridge core and
// ACP v1 wire adapter for serving Blitz over Agent Client Protocol stdio
// connections (Implements: ACP-01, ACP-02, ACP-08).
package bridge

import (
	"log/slog"
	"runtime/debug"
	"sync"
)

// workGroup wraps sync.WaitGroup so every background goroutine is tracked,
// waited on cleanly during shutdown, and protected by recover() so a panic is
// logged with its stack trace rather than crashing the bridge or deadlocking
// Wait (Implements: ACP-08).
type workGroup struct {
	wg     sync.WaitGroup
	logger *slog.Logger
}

// newWorkGroup creates a workGroup that routes panic logs to logger (falling
// back to a discard logger so diagnostics never leak to stdout).
func newWorkGroup(logger *slog.Logger) workGroup {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return workGroup{logger: logger}
}

// Go starts fn in a tracked goroutine named name, recovering and logging any
// panic with its stack trace via slog (Implements: ACP-08).
func (g *workGroup) Go(name string, fn func()) {
	if fn == nil {
		return
	}
	logger := g.logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				logger.Error("acp bridge goroutine panicked",
					"goroutine", name,
					"panic", r,
					"stack", string(debug.Stack()),
				)
			}
		}()
		fn()
	}()
}

// Wait blocks until every goroutine started with Go has returned.
func (g *workGroup) Wait() {
	g.wg.Wait()
}
