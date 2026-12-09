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
	"context"
	"os/exec"
	goruntime "runtime"
)

// UserCommand is a command the user typed after "!", as their own shell
// would run it (bash, else sh; PowerShell on Windows) in dir: not an
// agent action, so neither the sandbox nor the command policy applies. It
// runs in its own process group, which ctx's end kills whole.
func UserCommand(ctx context.Context, dir, command string) *exec.Cmd {
	var sh CommandShell
	if goruntime.GOOS == "windows" {
		sh, _ = ResolveCommandShell("")
	}
	return UserCommandIn(ctx, sh, dir, command)
}

// UserCommandIn is UserCommand in the shell sh (the workspace's command
// shell); with none, UserCommand's.
func UserCommandIn(ctx context.Context, sh CommandShell, dir, command string) *exec.Cmd {
	var cmd *exec.Cmd
	switch {
	case sh.Kind != "" && sh != bashShell: // chosen: bash by name keeps the fallback to sh
		argv := sh.argv(command)
		cmd = exec.CommandContext(ctx, argv[0], argv[1:]...)
		if sh.Kind == ShellCmd {
			setCmdLine(cmd, sh.cmdLine(command))
		}
	default:
		sh := "sh"
		if _, err := exec.LookPath("bash"); err == nil {
			sh = "bash"
		}
		cmd = exec.CommandContext(ctx, sh, "-c", command)
	}
	cmd.Dir = dir
	configureProcessGroup(cmd)
	return cmd
}
