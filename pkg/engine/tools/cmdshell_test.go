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
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"os/exec"
	goruntime "runtime"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// onOS makes the shell be chosen as on goos, with only found on the PATH.
func onOS(t *testing.T, goos string, found ...string) {
	t.Helper()
	wasOS, wasLook := shellGOOS, lookPath
	t.Cleanup(func() { shellGOOS, lookPath = wasOS, wasLook })
	shellGOOS = goos
	lookPath = func(name string) (string, error) {
		for _, f := range found {
			if f == name {
				return `C:\bin\` + name + ".exe", nil
			}
		}
		return "", exec.ErrNotFound
	}
}

func TestResolveCommandShell(t *testing.T) {
	t.Run("macOS and Linux: bash", func(t *testing.T) {
		onOS(t, "linux")
		sh, err := ResolveCommandShell("")
		require.NoError(t, err)
		assert.Equal(t, bashShell, sh)
	})
	t.Run("Windows: pwsh first", func(t *testing.T) {
		onOS(t, "windows", "pwsh", "powershell")
		sh, err := ResolveCommandShell("")
		require.NoError(t, err)
		assert.Equal(t, CommandShell{Kind: ShellPowerShell, Path: `C:\bin\pwsh.exe`, Name: "PowerShell 7 (pwsh)"}, sh)
	})
	t.Run("Windows: else Windows PowerShell", func(t *testing.T) {
		onOS(t, "windows", "powershell")
		sh, err := ResolveCommandShell("")
		require.NoError(t, err)
		assert.Equal(t, CommandShell{Kind: ShellPowerShell, Path: `C:\bin\powershell.exe`, Name: "Windows PowerShell"}, sh)
	})
	t.Run("Windows: neither", func(t *testing.T) {
		onOS(t, "windows")
		_, err := ResolveCommandShell("")
		assert.ErrorContains(t, err, "neither pwsh nor powershell")
	})
	t.Run("chosen", func(t *testing.T) {
		for setting, want := range map[string]string{
			"cmd": ShellCmd, "pwsh": ShellPowerShell, "powershell": ShellPowerShell, "bash": ShellBash, "sh": ShellBash,
			`C:\Program Files\PowerShell\7\pwsh.exe`: ShellPowerShell, "/usr/local/bin/pwsh": ShellPowerShell, `C:\Windows\System32\cmd.exe`: ShellCmd,
		} {
			onOS(t, "windows", setting)
			sh, err := ResolveCommandShell(" " + setting + " ")
			require.NoError(t, err, setting)
			assert.Equal(t, want, sh.Kind, setting)
			assert.Equal(t, `C:\bin\`+setting+".exe", sh.Path, setting)
		}
	})
	t.Run("unknown or missing", func(t *testing.T) {
		onOS(t, "windows")
		_, err := ResolveCommandShell("fish")
		assert.ErrorContains(t, err, "use bash, sh, pwsh")
		_, err = ResolveCommandShell("pwsh")
		assert.ErrorIs(t, err, exec.ErrNotFound)
	})
}

// decodePowerShell undoes encodePowerShell.
func decodePowerShell(t *testing.T, enc string) string {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(enc)
	require.NoError(t, err)
	units := make([]uint16, len(b)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	return string(utf16.Decode(units))
}

func TestCommandShellArgv(t *testing.T) {
	onOS(t, "windows")
	assert.Equal(t, []string{"bash", "-c", "ls"}, CommandShell{}.argv("ls"), "unset: bash")

	ps := CommandShell{Kind: ShellPowerShell, Path: "pwsh.exe"}
	argv := ps.argv(`Write-Output "héllo"; git status`)
	require.Equal(t, []string{"pwsh.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand"}, argv[:7])
	script := decodePowerShell(t, argv[7])
	assert.True(t, strings.HasPrefix(script, powerShellPrelude))
	assert.Contains(t, script, `Write-Output "héllo"; git status`)
	assert.True(t, strings.HasSuffix(script, powerShellPostlude))

	shellGOOS = "linux"
	assert.NotContains(t, ps.argv("x"), "-ExecutionPolicy", "only Windows has execution policies")

	cmd := CommandShell{Kind: ShellCmd, Path: `C:\Windows\System32\cmd.exe`}
	assert.Equal(t, []string{cmd.Path, "/d", "/s", "/c", "dir && echo hi"}, cmd.argv("dir && echo hi"))
	assert.Equal(t, `"C:\Windows\System32\cmd.exe" /d /s /c "dir && echo "a b""`, cmd.cmdLine(`dir && echo "a b"`))
}

func TestCommandShellDescribe(t *testing.T) {
	assert.Contains(t, CommandShell{}.Describe(), "command -v")
	assert.Contains(t, CommandShell{Kind: ShellPowerShell, Name: "PowerShell 7 (pwsh)"}.Describe(), "Get-Command")
	assert.Contains(t, CommandShell{Kind: ShellPowerShell, Name: "PowerShell 7 (pwsh)"}.Describe(), "PowerShell 7 (pwsh)")
	assert.Contains(t, CommandShell{Kind: ShellCmd}.Describe(), "where <name>")
	assert.Equal(t, bashShell, shellOf(nil))
	assert.Equal(t, ShellCmd, shellOf(&ExecEnv{Shell: CommandShell{Kind: ShellCmd}}).Kind)
}

// realPowerShell is pwsh on this machine, or the test is skipped.
func realPowerShell(t *testing.T) CommandShell {
	t.Helper()
	p, err := exec.LookPath("pwsh")
	if err != nil {
		if p, err = exec.LookPath("powershell"); err != nil {
			t.Skip("no PowerShell here")
		}
	}
	return CommandShell{Kind: ShellPowerShell, Path: p, Name: "PowerShell"}
}

// runIn runs command in sh as the shell tool does, giving its output and
// exit code.
func runIn(t *testing.T, sh CommandShell, command string) (string, int) {
	t.Helper()
	env := &ExecEnv{Dir: t.TempDir(), Shell: sh}
	cmd, err := env.shellCommand(context.Background(), command)
	require.NoError(t, err)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return out.String(), exit.ExitCode()
	}
	require.NoError(t, err)
	return out.String(), 0
}

// PowerShell runs the command as written, its exit code a failed native
// command's own, 1 for a failed last cmdlet, else 0.
func TestPowerShellRunsCommands(t *testing.T) {
	ps := realPowerShell(t)
	out, code := runIn(t, ps, `Write-Output "héllo ""quoted"" 'single' $(1+1)"`)
	assert.Equal(t, 0, code)
	assert.Equal(t, `héllo "quoted" 'single' 2`, strings.TrimSpace(out))

	_, code = runIn(t, ps, "exit 7")
	assert.Equal(t, 7, code)

	native := "sh -c 'exit 3'"
	if goruntime.GOOS == "windows" {
		native = "cmd.exe /c exit 3"
	}
	out, code = runIn(t, ps, native)
	if !assert.Equal(t, 3, code, "a native command's exit code: %s", out) {
		seen, _ := runIn(t, ps, native+"\n\"ok=[$?] lastexitcode=[$LASTEXITCODE] version=[$($PSVersionTable.PSVersion)]\"")
		t.Logf("PowerShell saw: %s", seen)
	}

	_, code = runIn(t, ps, "Get-Item ./does-not-exist")
	assert.Equal(t, 1, code, "a failed cmdlet")

	_, code = runIn(t, ps, "Get-Item ./does-not-exist; Write-Output fine")
	assert.Equal(t, 0, code, "the last command decides, as in bash")
}

// The user's ! commands run in the workspace's shell; bash by default,
// falling back to sh.
func TestUserCommandIn(t *testing.T) {
	cmd := UserCommandIn(context.Background(), bashShell, t.TempDir(), "echo hi")
	assert.Contains(t, []string{"bash", "sh"}, cmd.Args[0], "the fallback stays")
	assert.Equal(t, []string{"-c", "echo hi"}, cmd.Args[1:])

	ps := CommandShell{Kind: ShellPowerShell, Path: "pwsh"}
	cmd = UserCommandIn(context.Background(), ps, "/w", "Get-ChildItem")
	assert.Equal(t, "/w", cmd.Dir)
	assert.Contains(t, decodePowerShell(t, cmd.Args[len(cmd.Args)-1]), "Get-ChildItem")

	cmd = UserCommandIn(context.Background(), CommandShell{Kind: ShellCmd, Path: "cmd.exe"}, "/w", "dir")
	assert.Equal(t, []string{"cmd.exe", "/d", "/s", "/c", "dir"}, cmd.Args)
}

// A sandbox whose platform readies each process (Windows' token) does so
// for every command, and releases it once the command ends.
func TestSandboxPreparesEachCommand(t *testing.T) {
	wasWrap, wasPrep := platformSandbox, platformPrepare
	t.Cleanup(func() { platformSandbox, platformPrepare = wasWrap, wasPrep })
	platformSandbox = func(OSSandboxSpec) (sandboxWrapper, error) { return prefixWrapper(), nil }
	var prepared, released int
	platformPrepare = func(OSSandboxSpec) func(*exec.Cmd) (func(), error) {
		return func(*exec.Cmd) (func(), error) {
			prepared++
			return func() { released++ }, nil
		}
	}
	osb, err := NewOSSandbox(OSSandboxSpec{Mode: SandboxRequired})
	require.NoError(t, err)
	env := &ExecEnv{Sandbox: osb}
	if goruntime.GOOS == "windows" {
		env.Shell = CommandShell{Kind: ShellCmd, Path: "cmd.exe"}
	}
	cmd, err := env.shellCommand(context.Background(), "exit 0")
	require.NoError(t, err)
	require.NoError(t, cmd.Run())
	assert.Equal(t, 1, prepared)
	assert.Equal(t, 1, released, "released when it ended")

	unsandboxed := *env
	unsandboxed.Sandbox = nil
	_, err = unsandboxed.shellCommand(context.Background(), "exit 0")
	require.NoError(t, err)
	assert.Equal(t, 1, prepared, "not without the sandbox")

	platformPrepare = func(OSSandboxSpec) func(*exec.Cmd) (func(), error) {
		return func(*exec.Cmd) (func(), error) { return nil, errors.New("no token") }
	}
	osb, err = NewOSSandbox(OSSandboxSpec{Mode: SandboxRequired})
	require.NoError(t, err)
	_, err = (&ExecEnv{Sandbox: osb}).shellCommand(context.Background(), "exit 0")
	assert.ErrorContains(t, err, "sandboxing the command: no token")
}

// The policy reads commands in its shell's syntax: PowerShell's aliases
// and blocks for PowerShell; cmd's not at all, so its commands always ask.
func TestCommandPolicyFollowsTheShell(t *testing.T) {
	ps, err := NewCommandPolicy(CommandPolicyConfig{Deny: []string{"Remove-Item"}, AutoApprove: []string{"git status"}, Shell: ShellPowerShell})
	require.NoError(t, err)
	assert.Equal(t, VerdictDeny, ps.Evaluate("Get-ChildItem | ForEach-Object { del $_ }").Verdict)
	assert.Equal(t, VerdictAutoApprove, ps.Evaluate("git status").Verdict)
	d := ps.Evaluate(`Write-Output 'unterminated`)
	assert.Equal(t, VerdictDeny, d.Verdict, "a deny rule can't be checked")
	assert.Contains(t, d.Reason, "Invoke-Expression", "PowerShell's hint")

	bash, err := NewCommandPolicy(CommandPolicyConfig{Deny: []string{"rm"}})
	require.NoError(t, err)
	assert.Equal(t, VerdictDeny, bash.Evaluate("ls | xargs rm").Verdict)
	assert.Contains(t, bash.Evaluate(`echo "unterminated`).Reason, "heredoc", "bash's hint")

	cmd, err := NewCommandPolicy(CommandPolicyConfig{AutoApprove: []string{"dir"}, Shell: ShellCmd})
	require.NoError(t, err)
	d = cmd.Evaluate("dir")
	assert.Equal(t, VerdictNeedsApproval, d.Verdict)
	assert.True(t, d.MustAsk)
	assert.Contains(t, d.Reason, "cmd's syntax isn't checked")
}

// Implements: DESK-07, SRV-06
func TestRegistryRunSandboxed(t *testing.T) {
	dir := t.TempDir()
	r := &Registry{exec: &ExecEnv{Dir: dir}}

	out, err := r.RunSandboxed(context.Background(), "", "   ")
	require.NoError(t, err)
	assert.Empty(t, out)

	out, err = r.RunSandboxed(context.Background(), dir, "echo hello-sandbox")
	require.NoError(t, err)
	assert.Equal(t, "hello-sandbox", strings.TrimSpace(out))

	out, err = r.RunSandboxed(context.Background(), dir, "echo boom >&2; exit 2")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "boom")
	assert.Contains(t, out, "boom")

	out, err = r.RunSandboxed(context.Background(), dir, "exit 3")
	require.Error(t, err)
	assert.Empty(t, out)

	// Sandbox prep failure propagates cleanly.
	wasWrap, wasPrep := platformSandbox, platformPrepare
	t.Cleanup(func() { platformSandbox, platformPrepare = wasWrap, wasPrep })
	platformSandbox = func(OSSandboxSpec) (sandboxWrapper, error) { return prefixWrapper(), nil }
	platformPrepare = func(OSSandboxSpec) func(*exec.Cmd) (func(), error) {
		return func(*exec.Cmd) (func(), error) { return nil, errors.New("prep-fail") }
	}
	osb, err := NewOSSandbox(OSSandboxSpec{Mode: SandboxRequired})
	require.NoError(t, err)
	rFail := &Registry{exec: &ExecEnv{Dir: dir, Sandbox: osb}}
	_, err = rFail.RunSandboxed(context.Background(), dir, "echo hi")
	assert.ErrorContains(t, err, "prep-fail")
}
