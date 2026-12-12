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
	"log/slog"
	"runtime/debug"
	"sync"
)

// WorkGroup wraps sync.WaitGroup so background goroutines are tracked,
// waited on cleanly, and protected by recover() so a panic is logged rather
// than crashing the process or deadlocking Wait.
type WorkGroup struct {
	wg sync.WaitGroup
}

// Go starts fn in a tracked goroutine named name, recovering and logging any
// panic with its stack trace.
func (g *WorkGroup) Go(name string, fn func()) {
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				slog.Error("background goroutine panicked", "goroutine", name, "panic", r, "stack", string(debug.Stack()))
			}
		}()
		fn()
	}()
}

// Wait blocks until every goroutine started with Go has returned.
func (g *WorkGroup) Wait() {
	g.wg.Wait()
}
