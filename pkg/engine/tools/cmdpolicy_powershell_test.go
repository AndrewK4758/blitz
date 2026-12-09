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
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// renderPS renders a simple command compactly for table tests: its words,
// then the indexes of dynamic words and its flags.
func renderPS(c simpleCommand) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%q", c.words)
	for i, d := range c.dyn {
		if d {
			fmt.Fprintf(&sb, " dyn=%d", i)
		}
	}
	if c.transparent {
		sb.WriteString(" transparent")
	}
	if c.redirect != "" {
		fmt.Fprintf(&sb, " redirect=%s", c.redirect)
	}
	if c.unverified != "" {
		fmt.Fprintf(&sb, " unverified=%q", c.unverified)
	}
	return sb.String()
}

// psExtract splits a script and renders its commands.
func psExtract(t *testing.T, script string) ([]string, error) {
	t.Helper()
	cmds, err := extractPowerShellCommands(script, 0)
	out := []string{}
	for _, c := range cmds {
		out = append(out, renderPS(c))
	}
	return out, err
}

// TestPowerShellExtractCommands checks the simple commands found in
// PowerShell scripts.
func TestPowerShellExtractCommands(t *testing.T) {
	const (
		method  = ` unverified="a .NET method call can't be checked"`
		iex     = ` unverified="Invoke-Expression runs dynamically built code"`
		dynName = ` unverified="the command name is computed at runtime"`
	)
	for _, tc := range []struct {
		name, script string
		want         []string
	}{
		// Separators, pipelines and chains.
		{"simple", "git status", []string{`["git" "status"]`}},
		{"empty", "  \n; # nothing\n", []string{}},
		{"semicolon", "git status; go build ./...", []string{`["git" "status"]`, `["go" "build" "./..."]`}},
		{"newline", "git status\r\ngo build", []string{`["git" "status"]`, `["go" "build"]`}},
		{"pipeline", "Get-ChildItem | Sort-Object Name", []string{`["Get-ChildItem"]`, `["Sort-Object" "Name"]`}},
		{"pipe continues", "ls |\n  sort", []string{`["ls"]`, `["sort"]`}},
		{"chain", "go build && go test || echo failed", []string{`["go" "build"]`, `["go" "test"]`, `["echo" "failed"]`}},
		{"background", "Start-Sleep 5 & git status", []string{`["Start-Sleep" "5"]`, `["git" "status"]`}},
		{"continuation", "git `\n  status", []string{`["git" "status"]`}},
		{"crlf continuation", "git `\r\n  status", []string{`["git" "status"]`}},
		{"word continuation", "git status`\n--short", []string{`["git" "status" "--short"]`}},
		{"expression continuation", "$x = 1 +`\n 2", []string{}},
		{"here-string trailing space", "Write-Output @\"  \ncost $ 5\n\"@", []string{`["Write-Output" "cost $ 5"]`}},
		{"wsl dynamic dash", `wsl -$x ls`, []string{`["wsl" "-$x" "ls"] dyn=1 unverified="a wsl option is computed at runtime"`}},
		{"start prefix", `Start-Process -File git -Arg status`, []string{`["Start-Process" "-File" "git" "-Arg" "status"] transparent`, `["git" "status"]`}},
		{"label", ":outer foreach ($a in $b) { break outer }", []string{}},

		// Quoting.
		{"single quotes", `Write-Output 'it''s $x'`, []string{`["Write-Output" "it's $x"]`}},
		{"smart quotes", "Write-Output \u2018a\u2019 \u201cb\u201d", []string{`["Write-Output" "a" "b"]`}},
		{"double quotes", "Write-Output \"a `\"b`\" `$x \"\"q\"\"\"", []string{`["Write-Output" "a \"b\" $x \"q\""]`}},
		{"escapes", "Write-Output \"`t`n`0`a`b`e`f`r`v`u{41}`u`q\"", []string{`["Write-Output" "\t\n\x00\a\b\x1b\f\r\vAuq"]`}},
		{"bare escape", "r`m x", []string{`["rm" "x"]`}},
		{"variable in string", `Write-Output "hi $name"`, []string{`["Write-Output" "\"hi $name\""] dyn=1`}},
		{"env in string", `Write-Output "$env:PATH;${x}"`, []string{`["Write-Output" "\"$env:PATH;${x}\""] dyn=1`}},
		{"literal dollar", `Write-Output "cost: $ 5" $`, []string{`["Write-Output" "cost: $ 5" "$"]`}},
		{"special variables", `Write-Output $? $$ $^ $_`, []string{`["Write-Output" "$?" "$$" "$^" "$_"] dyn=1 dyn=2 dyn=3 dyn=4`}},
		{"subexpression in string", `Write-Output "x $(Remove-Item x) y"`, []string{`["Write-Output" "\"x $(Remove-Item x) y\""] dyn=1`, `["Remove-Item" "x"]`}},
		{"concatenated", `Write-Output a'b'"c"`, []string{`["Write-Output" "abc"]`}},
		{"here-string literal", "Write-Output @'\n$(rm x) 'q'\n'@\ngit status", []string{"[\"Write-Output\" \"$(rm x) 'q'\"]", `["git" "status"]`}},
		{"here-string expanding", "$s = @\"\nhi $(Remove-Item x) `$y\n  \"@", []string{`["Remove-Item" "x"]`}},
		{"here-string argument", "Set-Content f @\"\nplain\n\"@", []string{`["Set-Content" "f" "plain"]`}},
		{"here-string dynamic argument", "Set-Content f @\"\n$x\n\"@", []string{"[\"Set-Content\" \"f\" \"@\\\"\\n$x\\n\\\"@\"] dyn=2"}},

		// Subexpressions, groups, arrays and script blocks.
		{"subexpression", `$(rm x)`, []string{`["rm" "x"]`}},
		{"subexpression argument", `Write-Output $(Get-Date) after`, []string{`["Write-Output" "$(Get-Date)" "after"] dyn=1`, `["Get-Date"]`}},
		{"group argument", `Write-Output (Get-Date).Year`, []string{`["Write-Output" "(Get-Date).Year"] dyn=1`, `["Get-Date"]`}},
		{"array argument", `Write-Output @(ls; pwd)`, []string{`["Write-Output" "@(ls; pwd)"] dyn=1`, `["ls"]`, `["pwd"]`}},
		{"group statement", `(Get-Item x).Length`, []string{`["Get-Item" "x"]`}},
		{"array statement", `@(rm x)`, []string{`["rm" "x"]`}},
		{"script block", `ls | ForEach-Object { Remove-Item $_ }`, []string{`["ls"]`, `["ForEach-Object" "{ Remove-Item $_ }"]`, `["Remove-Item" "$_"] dyn=1`}},
		{"alias block", `ls | % { ri $_ }`, []string{`["ls"]`, `["%" "{ ri $_ }"]`, `["ri" "$_"] dyn=1`}},
		{"where block", `ls | ? { $_.Length -gt 5 }`, []string{`["ls"]`, `["?" "{ $_.Length -gt 5 }"]`}},
		{"call block", `& { del x }`, []string{`["del" "x"]`}},
		{"dot block", `. { del x }`, []string{`["del" "x"]`}},
		{"invoke-command", `Invoke-Command -ScriptBlock { rm x } -ArgumentList 1`, []string{`["Invoke-Command" "-ScriptBlock" "{ rm x }" "-ArgumentList" "1"]`, `["rm" "x"]`}},
		{"block statement", `{ rm x }`, []string{`["rm" "x"]`}},
		{"param block value", `ls -Filter:{ rm x }`, []string{`["ls" "-Filter:{ rm x }"] dyn=1`, `["rm" "x"]`}},
		{"block then text", `Write-Output {a}b`, []string{`["Write-Output" "{a}b"] dyn=1`, `["a"]`}},
		{"hashtable", `Select-Object @{ n = 'x'; e = { Get-Date } }`, []string{`["Select-Object" "@{ n = 'x'; e = { Get-Date } }"] dyn=1`, `["Get-Date"]`}},
		{"hashtable keys", "$h = @{\n 'a' = 1\n \"b\" = rm x\n ($k) = 2; $v = 3\n}", []string{`["rm" "x"]`}},
		{"ordered hashtable", `$h = [ordered]@{ a = (rm x) }`, []string{`["rm" "x"]`}},
		{"splat", `Copy-Item @params`, []string{`["Copy-Item" "@params"] dyn=1`}},
		{"splat in expression", `$x = @params`, []string{}},
		{"index", `Write-Output $a[0] $h['k'] $a[(rm x)]`, []string{`["Write-Output" "$a[0]" "$h['k']" "$a[(rm x)]"] dyn=1 dyn=2 dyn=3`, `["rm" "x"]`}},
		{"wildcard", `Remove-Item *.tmp`, []string{`["Remove-Item" "*.tmp"] dyn=1`}},
		{"escaped wildcard", "Write-Output `*", []string{`["Write-Output" "*"]`}},
		{"array literal", `Write-Output a,b, c`, []string{`["Write-Output" "a,b," "c"]`}},
		{"name ends at paren", `Remove-Item("x")`, []string{`["Remove-Item" "(\"x\")"] dyn=1`}},
		{"name ends at brace", `ForEach-Object{ rm x }`, []string{`["ForEach-Object" "{ rm x }"]`, `["rm" "x"]`}},
		{"mid-word at", `git show HEAD@{1}`, []string{`["git" "show" "HEAD@{1}"] dyn=2`}},

		// .NET method calls.
		{"static method", `[IO.File]::Delete('x')`, []string{`["[IO.File]::Delete('x')"]` + method}},
		{"safe static method", `$p = [IO.Path]::Combine($a, 'b')`, []string{}},
		{"instance method", `$sb.Invoke()`, []string{`["$sb.Invoke()"]` + method}},
		{"safe instance method", `"abc".ToUpper().Trim()`, []string{}},
		{"block invoke", `{ rm x }.Invoke()`, []string{`["rm" "x"]`, `["{ rm x }.Invoke()"]` + method}},
		{"dynamic method", `$x.$m()`, []string{`["$x.$m()"]` + method}},
		{"quoted method", `$x.'Delete'()`, []string{`["$x.'Delete'()"]` + method}},
		{"expanding method name", `$x."Del$y"()`, []string{`["$x.\"Del$y\"()"]` + method}},
		{"method in argument", `Write-Output $f.Delete()`, []string{`["Write-Output" "$f.Delete()"] dyn=1`, `["$f.Delete()"]` + method}},
		{"method args", `$s.Split(',', [StringSplitOptions]::None)`, []string{}},
		{"method args command", `$list.Add((Get-Item x))`, []string{`["Get-Item" "x"]`}},
		{"property", `$x = $a.b.c; $d::e`, []string{}},
		{"type literal", `[System.Diagnostics.Process]::Start('rm')`, []string{`["[System.Diagnostics.Process]::Start('rm')"]` + method}},

		// Call operators and dot-sourcing.
		{"call path", `& 'C:\Program Files\Git\bin\git.exe' status`, []string{`["C:\\Program Files\\Git\\bin\\git.exe" "status"]`}},
		{"call variable", `& $cmd args`, []string{`["$cmd" "args"] dyn=0` + dynName}},
		{"call expression", `& (Get-Command rm) x`, []string{`["(Get-Command rm)" "x"] dyn=0` + dynName, `["Get-Command" "rm"]`}},
		{"call string", `&"$env:ProgramFiles\x.exe"`, []string{`["\"$env:ProgramFiles\\x.exe\""] dyn=0` + dynName}},
		{"dot source", `. .\setup.ps1`, []string{`["." ".\\setup.ps1"] unverified="dot-sourcing runs a script in the current scope"`}},
		{"relative script", `.\build.ps1 -Release`, []string{`[".\\build.ps1" "-Release"]`}},
		{"parent script", `..\tools\x.cmd`, []string{`["..\\tools\\x.cmd"]`}},
		{"dynamic name", `foo$x bar`, nil}, // error, below

		// Invoke-Expression and aliases.
		{"iex", `iex 'rm x'`, []string{`["iex" "rm x"]` + iex}},
		{"invoke-expression", `Get-Content x | Invoke-Expression`, []string{`["Get-Content" "x"]`, `["Invoke-Expression"]` + iex}},
		{"set-alias", `Set-Alias x Remove-Item; x y`, []string{`["Set-Alias" "x" "Remove-Item"] unverified="an alias changes what a command name runs"`, `["x" "y"]`}},

		// Nested shells.
		{"pwsh -c", `pwsh -c "rm x"`, []string{`["pwsh" "-c" "rm x"] transparent`, `["rm" "x"]`}},
		{"pwsh -command rest", `pwsh -NoProfile -NonInteractive -ExecutionPolicy Bypass -Com Remove-Item x`, []string{`["pwsh" "-NoProfile" "-NonInteractive" "-ExecutionPolicy" "Bypass" "-Com" "Remove-Item" "x"] transparent`, `["Remove-Item" "x"]`}},
		{"pwsh inline value", `pwsh -ep:Bypass -nop -Command:"rm x"`, []string{`["pwsh" "-ep:Bypass" "-nop" "-Command:rm x"] transparent`, `["rm" "x"]`}},
		{"powershell path", `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe -Command "rm x"`, []string{`["C:\\Windows\\System32\\WindowsPowerShell\\v1.0\\powershell.exe" "-Command" "rm x"] transparent`, `["rm" "x"]`}},
		{"powershell positional", `powershell "rm x; ls"`, []string{`["powershell" "rm x; ls"] transparent`, `["rm" "x"]`, `["ls"]`}},
		{"powershell slash", `powershell /c "rm x"`, []string{`["powershell" "/c" "rm x"] transparent`, `["rm" "x"]`}},
		{"pwsh en dash", "pwsh \u2013c 'rm x'", []string{"[\"pwsh\" \"\u2013c\" \"rm x\"] transparent", `["rm" "x"]`}},
		{"pwsh block", `pwsh -Command { rm x }`, []string{`["pwsh" "-Command" "{ rm x }"] transparent`, `["rm" "x"]`, `["rm" "x"]`}},
		{"pwsh file", `pwsh -File build.ps1 -x`, []string{`["pwsh" "-File" "build.ps1" "-x"]`}},
		{"pwsh positional file", `pwsh build.ps1`, []string{`["pwsh" "build.ps1"]`}},
		{"pwsh interactive", `pwsh -NoLogo`, []string{`["pwsh" "-NoLogo"]`}},
		{"pwsh -c nothing", `pwsh -c`, []string{`["pwsh" "-c"]`}},
		{"pwsh encoded", `pwsh -enc ZQBjAGgAbwA=`, []string{`["pwsh" "-enc" "ZQBjAGgAbwA="] unverified="an encoded command can't be checked"`}},
		{"pwsh -e", `powershell -e ZQBjAGgAbwA=`, []string{`["powershell" "-e" "ZQBjAGgAbwA="] unverified="an encoded command can't be checked"`}},
		{"pwsh -ec", `pwsh -EC ZQBjAGgAbwA=`, []string{`["pwsh" "-EC" "ZQBjAGgAbwA="] unverified="an encoded command can't be checked"`}},
		{"pwsh stdin", `Get-Content x | pwsh -Command -`, []string{`["Get-Content" "x"]`, `["pwsh" "-Command" "-"] unverified="PowerShell reads its script from standard input"`}},
		{"pwsh stdin positional", `pwsh -`, []string{`["pwsh" "-"] unverified="PowerShell reads its script from standard input"`}},
		{"pwsh dynamic", `pwsh -c $script`, []string{`["pwsh" "-c" "$script"] dyn=2 unverified="the -Command script is computed at runtime"`}},
		{"pwsh dynamic option", `pwsh $opt`, []string{`["pwsh" "$opt"] dyn=1 unverified="a PowerShell option is computed at runtime"`}},
		{"pwsh unknown option", `pwsh -Bogus x`, []string{`["pwsh" "-Bogus" "x"] unverified="unrecognized PowerShell option \"-Bogus\""`}},
		{"pwsh bad script", `pwsh -c "rm 'x"`, nil}, // error, below
		{"bash -c", `bash -c 'rm -rf x && ls'`, []string{`["bash" "-c" "rm -rf x && ls"] transparent`, `["rm" "-rf" "x"]`, `["ls"]`}},
		{"sh path", `C:\tools\sh.exe -c 'sudo ls'`, []string{`["C:\\tools\\sh.exe" "-c" "sudo ls"] transparent`, `["sudo" "ls"] transparent`, `["ls"]`}},
		{"bash dynamic", `bash -c $s`, []string{`["bash" "-c" "$s"] dyn=2 unverified="the -c script is computed at runtime"`}},
		{"wsl", `wsl rm -rf x`, []string{`["wsl" "rm" "-rf" "x"] transparent`, `["rm" "-rf" "x"]`}},
		{"wsl options", `wsl -d Ubuntu -u root --cd ~ --system -- ls -la`, []string{`["wsl" "-d" "Ubuntu" "-u" "root" "--cd" "~" "--system" "--" "ls" "-la"] transparent`, `["ls" "-la"]`}},
		{"wsl exec", `wsl.exe -e sudo rm x`, []string{`["wsl.exe" "-e" "sudo" "rm" "x"] transparent`, `["sudo" "rm" "x"] transparent`, `["rm" "x"]`}},
		{"wsl exec nothing", `wsl --exec`, []string{`["wsl" "--exec"]`}},
		{"wsl management", `wsl --shutdown`, []string{`["wsl" "--shutdown"]`}},
		{"wsl alone", `wsl -d Ubuntu`, []string{`["wsl" "-d" "Ubuntu"]`}},
		{"wsl unknown", `wsl --bogus rm x`, []string{`["wsl" "--bogus" "rm" "x"] unverified="unrecognized wsl option \"--bogus\""`}},
		{"wsl dynamic", `wsl ls $x`, []string{`["wsl" "ls" "$x"] dyn=2 unverified="the wsl command is computed at runtime"`}},
		{"wsl dynamic option", `wsl $opt ls`, []string{`["wsl" "$opt" "ls"] dyn=1 unverified="the wsl command is computed at runtime"`}},
		{"cmd /c", `cmd /c del x`, []string{`["cmd" "/c" "del" "x"] unverified="cmd.exe scripts can't be checked"`}},
		{"cmd.exe /S /C", `cmd.exe /S /C "del x"`, []string{`["cmd.exe" "/S" "/C" "del x"] unverified="cmd.exe scripts can't be checked"`}},
		{"cmd interactive", `cmd`, []string{`["cmd"]`}},

		// Start-Process.
		{"start-process", `Start-Process rm -ArgumentList x`, []string{`["Start-Process" "rm" "-ArgumentList" "x"] transparent`, `["rm" "x"]`}},
		{"saps named", `saps -FilePath git -ArgumentList 'log','-n 5' -Wait -NoNewWindow`, []string{`["saps" "-FilePath" "git" "-ArgumentList" "log,-n 5" "-Wait" "-NoNewWindow"] transparent`, `["git" "log" "-n" "5"]`}},
		{"start positional", `start notepad "a b.txt"`, []string{`["start" "notepad" "a b.txt"] transparent`, `["notepad" "a" "b.txt"]`}},
		{"start quoted args", `Start-Process git -ArgumentList '-c "x y" "a\"b"'`, []string{"[\"Start-Process\" \"git\" \"-ArgumentList\" \"-c \\\"x y\\\" \\\"a\\\\\\\"b\\\"\"] transparent", "[\"git\" \"-c\" \"x y\" \"a\\\"b\"]"}},
		{"start nested shell", `Start-Process pwsh -ArgumentList '-c','rm x'`, []string{`["Start-Process" "pwsh" "-ArgumentList" "-c,rm x"] transparent`, `["pwsh" "-c" "rm" "x"] transparent`, `["rm" "x"]`}},
		{"start inline", `Start-Process -FilePath:cmd -Args:'/c del x' -RedirectStandardOutput out.txt`, []string{`["Start-Process" "-FilePath:cmd" "-Args:/c del x" "-RedirectStandardOutput" "out.txt"] transparent`, `["cmd" "/c" "del" "x"] unverified="cmd.exe scripts can't be checked"`, `[">" "out.txt"] redirect=out.txt`}},
		{"start dynamic file", `Start-Process $exe`, []string{`["Start-Process" "$exe"] dyn=1 transparent`, `["$exe"] dyn=0` + dynName}},
		{"start dynamic args", `Start-Process git $a`, []string{`["Start-Process" "git" "$a"] dyn=2 transparent`, `["git" "$a"] dyn=1`}},
		{"start no file", `Start-Process -RSE err.txt`, []string{`["Start-Process" "-RSE" "err.txt"]`, `[">" "err.txt"] redirect=err.txt`}},
		{"start ambiguous", `Start-Process -W x`, []string{`["Start-Process" "-W" "x"] unverified="unrecognized Start-Process parameter \"-W\""`}},
		{"start missing value", `Start-Process -FilePath`, []string{`["Start-Process" "-FilePath"] unverified="Start-Process parameter \"-FilePath\" has no value"`}},
		{"start extra", `Start-Process a b c`, []string{`["Start-Process" "a" "b" "c"] unverified="unexpected Start-Process argument \"c\""`}},

		// Assignments.
		{"assign command", `$x = git status`, []string{`["git" "status"]`}},
		{"assign number", `$x = 5`, []string{}},
		{"assign string", `$x = "a"`, []string{}},
		{"assign env", `$env:FOO = 'x'`, []string{}},
		{"assign typed", `[int]$n = (Get-Random)`, []string{`["Get-Random"]`}},
		{"compound assign", "$n += 1\n$n -= 2", []string{}},
		{"assign pipeline", `$files = Get-ChildItem | Where-Object Name -like '*.go'`, []string{`["Get-ChildItem"]`, `["Where-Object" "Name" "-like" "*.go"]`}},
		{"assign keyword", `$x = if ($a) { rm x } else { 2 }`, []string{`["rm" "x"]`}},
		{"assign null", `$null = New-Item -ItemType Directory x`, []string{`["New-Item" "-ItemType" "Directory" "x"]`}},
		{"assign newline", "$x =\n  git status", []string{`["git" "status"]`}},
		{"expressions", "$a -eq $b -and -not $c\n1..10\n0x1F + 5kb\n-not(Test-Path x)\n!$x\n.5", []string{`["Test-Path" "x"]`}},
		{"number command", `7z x a.zip`, []string{`["7z" "x" "a.zip"]`}},

		// Keywords.
		{"if", `if ($true) { rm x }`, []string{`["rm" "x"]`}},
		{"if chain", "if (Test-Path a) { rm a }\nelseif ((Get-Item b).Length) { rm b }\nelse { rm c }", []string{`["Test-Path" "a"]`, `["rm" "a"]`, `["Get-Item" "b"]`, `["rm" "b"]`, `["rm" "c"]`}},
		{"if then command", "if ($a) { }\ngit status", []string{`["git" "status"]`}},
		{"foreach", `foreach ($f in Get-ChildItem *.log) { Remove-Item $f }`, []string{`["Get-ChildItem" "*.log"] dyn=1`, `["Remove-Item" "$f"] dyn=1`}},
		{"foreach expression", `foreach ($i in 1..3) { echo $i }`, []string{`["echo" "$i"] dyn=1`}},
		{"for", `for ($i = 0; $i -lt 3; $i++) { echo $i }`, []string{`["echo" "$i"] dyn=1`}},
		{"while", `while ((Get-Job).Count) { Start-Sleep 1 }`, []string{`["Get-Job"]`, `["Start-Sleep" "1"]`}},
		{"do while", `do { rm x } while ($false)`, []string{`["rm" "x"]`}},
		{"do until", "do {\n  git pull\n}\nuntil ($?)", []string{`["git" "pull"]`}},
		{"switch", "switch ($x) {\n  'a' { rm a }\n  { $_ -gt (Get-Limit) } { rm b }\n  (Get-Value) { rm c }\n  default { rm d }\n}", []string{`["rm" "a"]`, `["Get-Limit"]`, `["rm" "b"]`, `["Get-Value"]`, `["rm" "c"]`, `["rm" "d"]`}},
		{"switch options", `switch -Regex -CaseSensitive (Get-Content x) { '^a' { rm a }; default {} }`, []string{`["Get-Content" "x"]`, `["rm" "a"]`}},
		{"switch file", `switch -File list.txt { default { rm $_ } }`, []string{`["rm" "$_"] dyn=1`}},
		{"try", "try { rm x }\ncatch [System.IO.IOException], [System.Exception] { Write-Warning $_ }\nfinally { ls }", []string{`["rm" "x"]`, `["Write-Warning" "$_"] dyn=1`, `["ls"]`}},
		{"try finally", `try { rm x } finally { ls }`, []string{`["rm" "x"]`, `["ls"]`}},
		{"trap", `trap [Exception] { rm x; continue }`, []string{`["rm" "x"]`}},
		{"function", "function Clean-Up([string]$Path = (Get-Location)) {\n  Remove-Item -Recurse $Path\n}\nClean-Up", []string{`["Get-Location"]`, `["Remove-Item" "-Recurse" "$Path"] dyn=2`, `["Clean-Up"]`}},
		{"function named blocks", "function f {\n [CmdletBinding()]\n param([Parameter(Mandatory = $true, Position = 0)][ValidateScript({ Test-Path $_ })][string]$p)\n begin { a }\n process { b }\n end { c }\n}", []string{`["Test-Path" "$_"] dyn=1`, `["a"]`, `["b"]`, `["c"]`}},
		{"filter", `filter Big { if ($_.Length -gt 1kb) { $_ } }`, []string{}},
		{"end command", `end now`, []string{`["end" "now"]`}},
		{"return", `return Get-Item x`, []string{`["Get-Item" "x"]`}},
		{"return nothing", `if ($a) { return }`, []string{}},
		{"throw", `throw "failed: $(Get-Date)"`, []string{`["Get-Date"]`}},
		{"exit", "exit 1", []string{}},
		{"break label", "while (1) { break outer; continue }", []string{}},
		{"keyword case", `IF ($true) { RM x }`, []string{`["RM" "x"]`}},
		{"keyword prefix command", `iffy x; if.exe y`, []string{`["iffy" "x"]`, `["if.exe" "y"]`}},

		// Redirections.
		{"redirect", `git log > log.txt`, []string{`["git" "log"]`, `[">" "log.txt"] redirect=log.txt`}},
		{"append", `git log >> log.txt 2>> err.txt`, []string{`["git" "log"]`, `[">" "log.txt"] redirect=log.txt`, `[">" "err.txt"] redirect=err.txt`}},
		{"all streams", `build *> all.log`, []string{`["build"]`, `[">" "all.log"] redirect=all.log`}},
		{"stream 3", `build 3>warn.log`, []string{`["build"]`, `[">" "warn.log"] redirect=warn.log`}},
		{"attached", `echo hi>out.txt`, []string{`["echo" "hi"]`, `[">" "out.txt"] redirect=out.txt`}},
		{"null", `build > $null 2>&1; build *>&1 | Out-Null; build 2>$NULL`, []string{`["build"]`, `["build"]`, `["Out-Null"]`, `["build"]`}},
		{"dynamic target", `build > "$env:TEMP\x.log"`, []string{`["build"]`, `[">" "\"$env:TEMP\\x.log\""] redirect="$env:TEMP\x.log"`}},
		{"expression redirect", `"x" > f.txt`, []string{`[">" "f.txt"] redirect=f.txt`}},
		{"expression stream redirect", `$x 2> f.txt`, []string{`[">" "f.txt"] redirect=f.txt`}},
		{"file cmdlets", `Out-File -FilePath x; Set-Content x y; Tee-Object -FilePath z`, []string{`["Out-File" "-FilePath" "x"]`, `["Set-Content" "x" "y"]`, `["Tee-Object" "-FilePath" "z"]`}},

		// Comments and parameters.
		{"comments", "git status # rm x\n<# rm y\n #> ls <# z #> -la", []string{`["git" "status"]`, `["ls" "-la"]`}},
		{"hash in word", `git log a#b`, []string{`["git" "log" "a#b"]`}},
		{"parameters", `Remove-Item -Path:C:\x -Recurse -Force`, []string{`["Remove-Item" "-Path:C:\\x" "-Recurse" "-Force"]`}},
		{"variable argument", `Remove-Item $x -Path:$y`, []string{`["Remove-Item" "$x" "-Path:$y"] dyn=1 dyn=2`}},
		{"variable path", `Copy-Item $env:USERPROFILE\a.txt .`, []string{`["Copy-Item" "$env:USERPROFILE\\a.txt" "."] dyn=1`}},
		{"braced variable", `Write-Output ${env:ProgramFiles(x86)} ${a` + "`" + `}b}`, []string{"[\"Write-Output\" \"${env:ProgramFiles(x86)}\" \"${a`}b}\"] dyn=1 dyn=2"}},
	} {
		if tc.want == nil {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			got, err := psExtract(t, tc.script)
			require.NoError(t, err, tc.script)
			assert.Equal(t, tc.want, got, tc.script)
		})
	}
}

// TestPowerShellExtractErrors checks scripts that can't be split
// confidently are errors, with what parsed before the error still returned.
func TestPowerShellExtractErrors(t *testing.T) {
	for _, tc := range []struct {
		script, err string
		partial     []string
	}{
		{`rm 'x`, "missing the closing quote", nil},
		{`rm "x`, "missing the closing quote", nil},
		{"ls; rm \"x `", "a backtick ends the script", []string{`["ls"]`}},
		{"rm x`", "a backtick ends the script", nil},
		{`if ($true) { rm x`, `missing closing "}"`, []string{`["rm" "x"]`}},
		{`$(rm x`, `missing closing ")"`, []string{`["rm" "x"]`}},
		{`ls }`, `unexpected "}"`, []string{`["ls"]`}},
		{`ls )`, `unexpected ")"`, []string{`["ls"]`}},
		{`$a[0`, `missing closing "]"`, nil},
		{`$a]`, `unexpected "]"`, nil},
		{`ls |`, "missing a command", []string{`["ls"]`}},
		{`ls && `, "missing a command", []string{`["ls"]`}},
		{`&`, `missing a command after "&"`, nil},
		{`& ;`, `missing a command after "&"`, nil},
		{`.`, "missing what to dot-source", nil},
		{`ls < in.txt`, "'<' operator", nil},
		{`ls a<b`, "'<' operator", nil},
		{`$x < 5`, "'<' operator", nil},
		{`ls > `, "missing the file to redirect to", nil},
		{`ls 2>&x`, "bad stream redirection", nil},
		{`> f.txt`, "missing a command before the redirection", nil},
		{`$a.Foo(1 > 2)`, "unexpected redirection", nil},
		{`git --% status`, "stop-parsing token", nil},
		{`foo$x bar`, "command name mixing", nil},
		{`Remove-Item"x"`, "command name mixing", nil},
		{`'rm' x`, `unexpected "x" in an expression`, nil},
		{`$x = 5 rm`, `unexpected "rm" in an expression`, nil},
		{`ls | $x = 1`, "unexpected =", []string{`["ls"]`}},
		{"$x = 1 `q", "unexpected backtick", nil},
		{`@ x`, "unexpected @", nil},
		{`$a.Foo(1; 2)`, `unexpected ";"`, nil},
		{"$a.Foo(1\n)", "", nil}, // newlines are fine inside brackets
		{`$a.Foo(1}`, `unexpected "}"`, nil},
		{`<# open`, "missing the end of a <# #> comment", nil},
		{"Write-Output @'x'@", "must end its line", nil},
		{"Write-Output @'\nx", "missing the end of a here-string", nil},
		{"Write-Output \"`u{zz}\"", "bad `u{} escape", nil},
		{"Write-Output \"`u{FFFFFFF}\"", "bad `u{} escape", nil},
		{`Write-Output ${x`, "missing the closing } of a ${} variable", nil},
		{`$h = @{ a = 1`, "missing the closing } of a hashtable", nil},
		{`$h = @{ a 1 }`, "missing = in a hashtable entry", nil},
		{`$h = @{ a = 1 b }`, `unexpected "b" in an expression`, nil},
		{`$h = @{ a = ls )}`, `unexpected ")" in a hashtable`, []string{`["ls"]`}},
		{`if $x { }`, "missing (", nil},
		{`if ($x) rm`, "missing {", nil},
		{`else { }`, `unexpected "else"`, nil},
		{`do { } foo`, "missing while or until", nil},
		{`foreach { $_ }`, "missing ( after foreach", nil},
		{`foreach (x in $y) { }`, "missing the foreach variable", nil},
		{`foreach ($x of $y) { }`, "missing in", nil},
		{`foreach ($x in $y; { }`, "missing ) after the foreach collection", nil},
		{`switch -Bogus ($x) { }`, "unknown switch option", nil},
		{`switch -File`, "missing the switch -file path", nil},
		{`switch ($x) ls`, "missing { after switch", nil},
		{`switch ($x) { 'a' { }`, `missing closing "}"`, nil},
		{`try { ls }`, "try needs a catch or finally", []string{`["ls"]`}},
		{`function { }`, "missing the function name", nil},
		{`param $x`, "missing ( after param", nil},
		{`class Foo { }`, `"class" statements aren't supported`, nil},
		{`using module x`, `"using" statements aren't supported`, nil},
		{strings.Repeat("(", 200) + strings.Repeat(")", 200), "nests too deeply", nil},
	} {
		t.Run(tc.script, func(t *testing.T) {
			got, err := psExtract(t, tc.script)
			if tc.err == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.err)
			if tc.partial != nil {
				assert.Equal(t, tc.partial, got)
			}
		})
	}
}

// TestPowerShellNestedErrors checks a nested script that doesn't parse
// makes its shell unverified and the whole an error, like bash -c.
func TestPowerShellNestedErrors(t *testing.T) {
	for _, script := range []string{`pwsh -c "rm 'x"`, `bash -c "rm 'x"`, `Start-Process pwsh -ArgumentList '-c','ls; rm ''x'`} {
		t.Run(script, func(t *testing.T) {
			cmds, err := extractPowerShellCommands(script, 0)
			require.Error(t, err)
			var unverified []string
			for _, c := range cmds {
				if c.unverified != "" {
					unverified = append(unverified, c.unverified)
				}
			}
			assert.Contains(t, unverified, "its script can't be parsed")
		})
	}
}

// TestPowerShellNestingDepth checks nested shells stop at
// maxNestedShellDepth, like the bash path.
func TestPowerShellNestingDepth(t *testing.T) {
	cmds, err := extractPowerShellCommands("rm x", maxNestedShellDepth+1)
	require.NoError(t, err)
	require.Len(t, cmds, 1)
	assert.Equal(t, "shell nesting too deep", cmds[0].unverified)

	script := "rm x"
	for range maxNestedShellDepth + 1 {
		script = "pwsh -c '" + strings.ReplaceAll(script, "'", "''") + "'"
	}
	cmds, err = extractPowerShellCommands(script, 0)
	require.NoError(t, err)
	assert.Equal(t, "shell nesting too deep", cmds[len(cmds)-1].unverified)

	// Subexpressions and blocks aren't nested shells: depth doesn't hide them.
	cmds, err = extractPowerShellCommands("$($($($($(& { & { rm x } })))))", 0)
	require.NoError(t, err)
	require.Len(t, cmds, 1)
	assert.Equal(t, []string{"rm", "x"}, cmds[0].words)
}

// TestPowerShellForms checks the forms a PowerShell command matches rules
// under, and that bash commands keep theirs.
func TestPowerShellForms(t *testing.T) {
	assert.Equal(t, []string{`C:\Go\bin\go.exe build`, "go build", `c:\go\bin\go.exe build`},
		psCommand([]string{`C:\Go\bin\go.exe`, "build"}, []bool{false, false}).forms())
	assert.Equal(t, []string{"RI x", "ri x", "Remove-Item x", "remove-item x", "rm x", "del x", "erase x", "rd x", "rmdir x"},
		psCommand([]string{"RI", "x"}, []bool{false, false}).forms())
	assert.Equal(t, []string{`.\node_modules\.bin\tsc.cmd`, "tsc"},
		psCommand([]string{`.\node_modules\.bin\tsc.cmd`}, []bool{false}).forms())
	assert.Equal(t, []string{".exe"}, psCommand([]string{".exe"}, []bool{false}).forms())
	assert.Equal(t, []string{"/bin/rm -rf x", "rm -rf x"}, simpleCommand{words: []string{"/bin/rm", "-rf", "x"}}.forms())
	assert.Equal(t, []string{"rm.exe x"}, simpleCommand{words: []string{"rm.exe", "x"}}.forms())
	assert.Equal(t, []string{""}, psCommand(nil, nil).forms())
}

// TestPowerShellDenyRules checks deny rules catch PowerShell commands
// under aliases, any case, paths and every way of running them.
func TestPowerShellDenyRules(t *testing.T) {
	for _, rules := range [][]string{{"Remove-Item"}, {"rm"}, {"remove-item"}, {"del *"}, {"re:Remove-Item( .*)?"}} {
		deny, err := compileCmdPatterns(rules)
		require.NoError(t, err)
		for _, script := range []string{
			"rm x", "ri x", "del x", "erase x", "rd x", "rmdir x", "remove-item x", "REMOVE-ITEM x", "Remove-Item x",
			"Remove\u2013Item x",
			`C:\Windows\System32\rm.exe x`,
			`Microsoft.PowerShell.Management\Remove-Item x`,
			`ls | % { ri $_ }`,
			`& { del x }`,
			`$(rm x)`,
			`"$(Remove-Item x)"`,
			`pwsh -c "rm x"`,
			`Start-Process rm -ArgumentList x`,
			`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe -Command "rm x"`,
			`if ($true) { rm x }`,
			`Remove-Item("x")`,
			`$x = Remove-Item x`,
			`Get-ChildItem | ForEach-Object { Remove-Item $_ }`,
			`Invoke-Command -ScriptBlock { rm x }`,
			`try { } finally { rm x }`,
			`function f { rm x }`,
			`r` + "`" + `m x`,
		} {
			t.Run(rules[0]+"/"+script, func(t *testing.T) {
				cmds, err := extractPowerShellCommands(script, 0)
				require.NoError(t, err)
				hit := false
				for _, c := range cmds {
					if _, ok := matchAny(deny, c); ok && c.redirect == "" {
						hit = true
					}
				}
				assert.True(t, hit, "%q not denied by %q: %q", script, rules, cmds)
			})
		}
	}

	// Unverified rather than matched: the policy can't see the command.
	for _, script := range []string{`iex 'rm x'`, `cmd /c del x`, `& $cmd x`, `pwsh -enc ZQBjAGgAbwA=`, `. .\x.ps1`, `[IO.File]::Delete('x')`} {
		t.Run("unverified/"+script, func(t *testing.T) {
			cmds, err := extractPowerShellCommands(script, 0)
			require.NoError(t, err)
			unverified := false
			for _, c := range cmds {
				unverified = unverified || c.unverified != "" && !c.transparent
			}
			assert.True(t, unverified, "%q: %q", script, cmds)
		})
	}

	// And not over-matched.
	deny, err := compileCmdPatterns([]string{"Remove-Item", "rm"})
	require.NoError(t, err)
	for _, script := range []string{`Write-Output rm`, `git rm x`, `rmx`, `"rm x"`, `Get-Item rm`} {
		cmds, err := extractPowerShellCommands(script, 0)
		require.NoError(t, err)
		for _, c := range cmds {
			_, ok := matchAny(deny, c)
			assert.False(t, ok, "%q matched in %q", c.String(), script)
		}
	}
}

// TestPowerShellAllowRules checks allow and auto-approve rules match
// PowerShell commands by path, base name and alias.
func TestPowerShellAllowRules(t *testing.T) {
	allow, err := compileCmdPatterns([]string{"go build", "git status", "Get-ChildItem", "tsc *"})
	require.NoError(t, err)
	for _, script := range []string{`C:\Go\bin\go.exe build`, `GIT status`, `gci -Force`, `dir`, `.\node_modules\.bin\tsc.cmd -p .`, `& 'C:\Program Files\Git\cmd\git.exe' status`} {
		cmds, err := extractPowerShellCommands(script, 0)
		require.NoError(t, err)
		require.Len(t, cmds, 1)
		_, ok := matchAny(allow, cmds[0])
		assert.True(t, ok, "%q not allowed", script)
	}
	for _, script := range []string{`go test`, `git push`, `Get-Content x`} {
		cmds, err := extractPowerShellCommands(script, 0)
		require.NoError(t, err)
		_, ok := matchAny(allow, cmds[0])
		assert.False(t, ok, "%q allowed", script)
	}
}

// TestSplitArgList checks Start-Process argument lists split like a
// Windows command line.
func TestSplitArgList(t *testing.T) {
	assert.Equal(t, []string{"a", "b c", `d"e`, "f", ""}, splitArgList(`a,"b c" "d\"e" f ""`))
	assert.Nil(t, splitArgList(" , "))
}
