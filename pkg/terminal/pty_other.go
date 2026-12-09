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

//go:build !unix && !windows

package terminal

// startPTY: this system has no pseudo-terminals Blitz can use.
func startPTY(string, []string, string, []string, uint16, uint16) (process, error) {
	return nil, ErrUnsupported
}

// windowsShell is Windows' default shell: not used here.
func windowsShell() string { return "" }
