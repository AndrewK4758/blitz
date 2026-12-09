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

//go:build !windows

package tools

import "os/exec"

// nativePrepare has nothing to do to a command: the sandbox wraps its argv
// (nativeSandbox).
func nativePrepare(OSSandboxSpec) func(*exec.Cmd) (func(), error) { return nil }

// platformWritableDirs is nil: DefaultShellWritableDirs' list holds here.
func platformWritableDirs() []string { return nil }

// sandboxLimits says what the sandbox doesn't confine here: nothing it
// says it does.
const sandboxLimits = ""
