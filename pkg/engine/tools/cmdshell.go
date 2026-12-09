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
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"unicode/utf16"
)

// Shell kinds: how a command line is handed to the shell, and which
// syntax the command policy reads it in.
const (
	ShellBash       = "bash"
	ShellPowerShell = "powershell"
	ShellCmd        = "cmd"
)

// CommandShell is the shell the agent's commands, background processes
// and hooks run in: bash on macOS and Linux, PowerShell on Windows, unless
// tools.command_shell says otherwise.
type CommandShell struct {
	// Kind is ShellBash, ShellPowerShell or ShellCmd.
	Kind string
	// Path is the executable, as found on the PATH or set.
	Path string
	// Name is the shell as the model is told it.
	Name string
}

// bashShell is the shell where none is chosen: bash, by name.
var bashShell = CommandShell{Kind: ShellBash, Path: "bash", Name: "bash"}

// lookPath finds an executable; replaced in tests.
var lookPath = exec.LookPath

// shellGOOS is the OS the shell is chosen for; replaced in tests.
var shellGOOS = goruntime.GOOS

// ResolveCommandShell is the shell setting names (tools.command_shell):
// "" for the platform's (bash; on Windows pwsh, else Windows PowerShell),
// "bash", "sh", "pwsh", "powershell", "cmd", or an executable's path,
// whose name says which of them it is.
func ResolveCommandShell(setting string) (CommandShell, error) {
	setting = strings.TrimSpace(setting)
	if setting == "" {
		if shellGOOS != "windows" {
			return bashShell, nil
		}
		if p, err := lookPath("pwsh"); err == nil {
			return CommandShell{Kind: ShellPowerShell, Path: p, Name: "PowerShell 7 (pwsh)"}, nil
		}
		if p, err := lookPath("powershell"); err == nil {
			return CommandShell{Kind: ShellPowerShell, Path: p, Name: "Windows PowerShell"}, nil
		}
		return CommandShell{}, fmt.Errorf("neither pwsh nor powershell is on the PATH: install PowerShell 7, or set tools.command_shell")
	}
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(setting, `\`, "/")))
	base = strings.TrimSuffix(base, ".exe")
	var sh CommandShell
	switch base {
	case "bash", "sh", "zsh":
		sh = CommandShell{Kind: ShellBash, Name: base}
	case "pwsh":
		sh = CommandShell{Kind: ShellPowerShell, Name: "PowerShell 7 (pwsh)"}
	case "powershell":
		sh = CommandShell{Kind: ShellPowerShell, Name: "Windows PowerShell"}
	case "cmd":
		sh = CommandShell{Kind: ShellCmd, Name: "cmd"}
	default:
		return CommandShell{}, fmt.Errorf("tools.command_shell %q: use bash, sh, pwsh, powershell or cmd, or the path of one", setting)
	}
	p, err := lookPath(setting)
	if err != nil {
		return CommandShell{}, fmt.Errorf("tools.command_shell %q: %w", setting, err)
	}
	sh.Path = p
	return sh, nil
}

// orDefault is s, or bash when none was chosen (an ExecEnv made without
// one).
func (s CommandShell) orDefault() CommandShell {
	if s.Kind == "" {
		return bashShell
	}
	return s
}

// powerShellPrelude makes PowerShell's output UTF-8 and quiet, and its exit
// code the command's: Windows PowerShell exits 1 for any failure, and
// neither says a native command's own code unless told. The encoding is
// set only in FullLanguage mode: PowerShell under the sandbox's restricted
// token runs in ConstrainedLanguage mode, which refuses it.
const (
	powerShellPrelude  = "$ProgressPreference = 'SilentlyContinue'\nif ($ExecutionContext.SessionState.LanguageMode -eq 'FullLanguage') { [Console]::OutputEncoding = [System.Text.Encoding]::UTF8; $OutputEncoding = [System.Text.Encoding]::UTF8 }\n"
	powerShellPostlude = "\n$blitzOK = $?\nif ($LASTEXITCODE) { exit $LASTEXITCODE }\nif (-not $blitzOK) { exit 1 }\n"
)

// argv is the command line running command in s. PowerShell gets it
// encoded, so no quoting of Windows' command line can change it.
func (s CommandShell) argv(command string) []string {
	s = s.orDefault()
	switch s.Kind {
	case ShellPowerShell:
		args := []string{s.Path, "-NoLogo", "-NoProfile", "-NonInteractive"}
		if shellGOOS == "windows" {
			args = append(args, "-ExecutionPolicy", "Bypass")
		}
		return append(args, "-EncodedCommand", encodePowerShell(powerShellPrelude+command+powerShellPostlude))
	case ShellCmd:
		return []string{s.Path, "/d", "/s", "/c", command}
	default:
		return []string{s.Path, "-c", command}
	}
}

// cmdLine is cmd's whole command line for command: cmd reads its own
// command line rather than its arguments, so it's given as typed.
func (s CommandShell) cmdLine(command string) string {
	return `"` + s.Path + `" /d /s /c "` + command + `"`
}

// encodePowerShell is script as -EncodedCommand takes it: base64 of its
// UTF-16LE bytes.
func encodePowerShell(script string) string {
	units := utf16.Encode([]rune(script))
	b := make([]byte, 2*len(units))
	for i, u := range units {
		binary.LittleEndian.PutUint16(b[2*i:], u)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// Describe is what the model is told about the shell its commands run in.
func (s CommandShell) Describe() string {
	switch s = s.orDefault(); s.Kind {
	case ShellPowerShell:
		return "Commands run in " + s.Name + " on Windows: use PowerShell syntax (`;` or a new line between commands, `$env:NAME` for environment variables, `Get-Command <name>` to find an executable, `Get-ChildItem` to list files). Native tools (git, go, python, node, npm) run as usual."
	case ShellCmd:
		return "Commands run in cmd.exe on Windows: use cmd syntax (`&&` between commands, `%NAME%` for environment variables, `where <name>` to find an executable)."
	default:
		return "To find an executable use `command -v <name>` or `which <name>`, never `find`: a search of / or the home folder is refused."
	}
}

// shellOf is the shell env runs commands in.
func shellOf(env *ExecEnv) CommandShell {
	if env == nil {
		return bashShell
	}
	return env.Shell.orDefault()
}

// shellCommand prepares command to run in the environment's shell under
// ctx, as command prepares an argv.
func (e *ExecEnv) shellCommand(ctx context.Context, command string) (*guardedCmd, error) {
	var sh CommandShell
	if e != nil {
		sh = e.Shell
	}
	sh = sh.orDefault()
	cmd, err := e.command(ctx, sh.argv(command))
	if err != nil {
		return nil, err
	}
	if sh.Kind == ShellCmd {
		setCmdLine(cmd.Cmd, sh.cmdLine(command))
	}
	return cmd, nil
}
