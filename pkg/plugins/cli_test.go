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

package plugins

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	goBinaryCLITOML = `protocol = "blitz-plugin-cli/v1"
runtime = "go"
binary = "bin/{os}-{arch}/my-plugin"
[[commands]]
name = "init"
`
	minimalPythonCLITOML = `protocol = "blitz-plugin-cli/v1"
runtime = "python"
entrypoint = "main.py"
[[commands]]
name = "init"
`
)

type goCLICase struct {
	name        string
	tree        map[string]string
	wantSummary []string
	wantTimeout time.Duration
}

func runGoCLICases(t *testing.T, cases []goCLICase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := Read(files(t, t.TempDir(), tc.tree))
			require.NoError(t, err)
			require.NotNil(t, p.CLI)
			assert.True(t, p.RunsCode())
			assert.Equal(t, tc.wantTimeout, p.CLI.TimeoutDuration())
			assert.Equal(t, tc.wantSummary, p.Summary())
		})
	}
}

type cliErrorCase struct {
	name    string
	tree    map[string]string
	setup   func(t *testing.T, dir string)
	wantErr string
}

func runCLIErrorCases(t *testing.T, cases []cliErrorCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := files(t, t.TempDir(), tc.tree)
			if tc.setup != nil {
				tc.setup(t, dir)
			}
			_, err := Read(dir)
			require.Error(t, err)
			assert.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func cliTree(cliTOML string, extra map[string]string) map[string]string {
	tree := map[string]string{Manifest: "name = \"a\"\n", CLIFile: cliTOML}
	for k, v := range extra {
		tree[k] = v
	}
	return tree
}

func pyCLITOML(extraHeader, commands string) string {
	return "protocol = \"blitz-plugin-cli/v1\"\nruntime = \"python\"\n" + extraHeader + commands
}

func goCLITOML(extraHeader string) string {
	return "protocol = \"blitz-plugin-cli/v1\"\nruntime = \"go\"\n" + extraHeader + "[[commands]]\nname = \"init\"\n"
}

// Implements: PLG-50, PLG-51
func TestReadCLIPython(t *testing.T) {
	dir := files(t, t.TempDir(), map[string]string{
		Manifest: "name = \"py-kit\"\nversion = \"1.0.0\"\n",
		CLIFile: `protocol = "blitz-plugin-cli/v1"
runtime = "python"
entrypoint = "cli/main.py"
python = ">=3.11,<3.14"
dependencies = ["pyyaml>=6.0", "rich"]
timeout = "2m"

[[commands]]
name = "init"
summary = "Bootstrap workspace skills and helper scripts"
usage = "init [--stack go|py]"
writes_workspace = true
write_scope = [".agents/**", ".blitz/**"]
network = false
reload_workspace = true

[[commands]]
name = "sync"
summary = "Fetch latest templates"
network = true
`,
		"cli/main.py": "print('ok')\n",
	})

	p, err := Read(dir)
	require.NoError(t, err)
	require.NotNil(t, p.CLI)
	assert.True(t, p.RunsCode())
	assert.Equal(t, CLIProtocol, p.CLI.Protocol)
	assert.Equal(t, RuntimePython, p.CLI.Runtime)
	assert.Equal(t, "cli/main.py", p.CLI.Entrypoint)
	assert.Equal(t, ">=3.11,<3.14", p.CLI.Python)
	assert.Equal(t, []string{"pyyaml>=6.0", "rich"}, p.CLI.Dependencies)
	assert.Equal(t, 2*time.Minute, p.CLI.TimeoutDuration())

	cmd, ok := p.CLI.Command("init")
	require.True(t, ok)
	assert.True(t, cmd.WritesWorkspace)
	assert.Equal(t, []string{".agents/**", ".blitz/**"}, cmd.WriteScope)
	assert.False(t, cmd.Network)
	assert.True(t, cmd.ReloadWorkspace)
	_, ok = p.CLI.Command("missing")
	assert.False(t, ok)

	assert.Equal(t, []string{
		"runs code: CLI (python: cli/main.py; python >=3.11,<3.14; dependencies: pyyaml>=6.0, rich)",
		"runs code: CLI command init [writes_workspace]: Bootstrap workspace skills and helper scripts",
		"runs code: CLI command sync [network]: Fetch latest templates",
	}, p.Summary())
}

// Implements: PLG-50, PLG-51
func TestReadCLIGoBinary(t *testing.T) {
	platformBin := fmt.Sprintf("bin/%s-%s/my-plugin", runtime.GOOS, runtime.GOARCH)
	runGoCLICases(t, []goCLICase{
		{
			name: "pre-built binary only",
			tree: map[string]string{
				Manifest: "name = \"go-bin\"\n",
				CLIFile: `protocol = "blitz-plugin-cli/v1"
runtime = "go"
binary = "bin/{os}-{arch}/my-plugin"

[[commands]]
name = "check"
summary = "Run static checks"
`,
				platformBin: "#!/bin/sh\n",
			},
			wantSummary: []string{
				"runs code: CLI (go: bin/{os}-{arch}/my-plugin)",
				"runs code: CLI command check: Run static checks",
			},
			wantTimeout: DefaultCLITimeout,
		},
		{
			name: "binary template missing for platform falls back to existing source",
			tree: map[string]string{
				Manifest: "name = \"go-both\"\n",
				CLIFile: `protocol = "blitz-plugin-cli/v1"
runtime = "go"
binary = "bin/{os}-{arch}/my-plugin"
source = "./cmd/my-plugin"

[[commands]]
name = "run"
summary = "Execute workflow"
`,
				"bin/other-arch/my-plugin": "#!/bin/sh\n",
				"cmd/my-plugin/main.go":    "package main\nfunc main() {}\n",
			},
			wantSummary: []string{
				"runs code: CLI (go: bin/{os}-{arch}/my-plugin, source ./cmd/my-plugin)",
				"runs code: CLI command run: Execute workflow",
			},
			wantTimeout: DefaultCLITimeout,
		},
	})
}

// Implements: PLG-50, PLG-51
func TestReadCLIGoSource(t *testing.T) {
	runGoCLICases(t, []goCLICase{
		{
			name: "source only",
			tree: map[string]string{
				Manifest: "name = \"go-src\"\n",
				CLIFile: `protocol = "blitz-plugin-cli/v1"
runtime = "go"
source = "cmd/my-plugin"
timeout = "5m"

[[commands]]
name = "init"
writes_workspace = true
network = true
`,
				"cmd/my-plugin/main.go": "package main\nfunc main() {}\n",
			},
			wantSummary: []string{
				"runs code: CLI (go: source cmd/my-plugin)",
				"runs code: CLI command init [writes_workspace, network]",
			},
			wantTimeout: MaxCLITimeout,
		},
		{
			name: "source at plugin root",
			tree: map[string]string{
				Manifest: "name = \"go-root\"\n",
				CLIFile: `protocol = "blitz-plugin-cli/v1"
runtime = "go"
source = "."

[[commands]]
name = "hello"
`,
				"main.go": "package main\nfunc main() {}\n",
			},
			wantSummary: []string{
				"runs code: CLI (go: source .)",
				"runs code: CLI command hello",
			},
			wantTimeout: DefaultCLITimeout,
		},
	})
}

// Implements: PLG-50, PLG-51
func TestCLISpecHelpers(t *testing.T) {
	var nilSpec *CLISpec
	assert.Equal(t, DefaultCLITimeout, nilSpec.TimeoutDuration())
	_, ok := nilSpec.Command("init")
	assert.False(t, ok)
	assert.Empty(t, nilSpec.ResolvedBinary("linux", "amd64"))

	spec := &CLISpec{Binary: "bin/{os}-{arch}/tool", Timeout: "10m"}
	assert.Equal(t, "bin/linux-amd64/tool", spec.ResolvedBinary("linux", "amd64"))
	assert.Equal(t, MaxCLITimeout, spec.TimeoutDuration())

	empty := &CLISpec{}
	assert.Equal(t, DefaultCLITimeout, empty.TimeoutDuration())
}

// Implements: PLG-50, PLG-51, PLG-52
func TestReadCLISchemaErrors(t *testing.T) {
	initCmd := "[[commands]]\nname = \"init\"\n"
	mainPy := map[string]string{"main.py": ""}
	runCLIErrorCases(t, []cliErrorCase{
		{
			name:    "invalid toml syntax",
			tree:    cliTree("protocol = = bad\n", nil),
			wantErr: CLIFile,
		},
		{
			name:    "unknown key rejected (PLG-43)",
			tree:    cliTree(pyCLITOML("entrypoint = \"main.py\"\nextra_field = true\n", initCmd), mainPy),
			wantErr: "unknown keys extra_field",
		},
		{
			name:    "wrong protocol",
			tree:    cliTree("protocol = \"blitz-plugin-cli/v2\"\nruntime = \"python\"\nentrypoint = \"main.py\"\n"+initCmd, mainPy),
			wantErr: "protocol",
		},
		{
			name:    "unsupported runtime",
			tree:    cliTree("protocol = \"blitz-plugin-cli/v1\"\nruntime = \"ruby\"\n"+initCmd, nil),
			wantErr: "unsupported runtime",
		},
		{
			name:    "unparseable timeout",
			tree:    cliTree(pyCLITOML("entrypoint = \"main.py\"\ntimeout = \"forever\"\n", initCmd), mainPy),
			wantErr: "timeout",
		},
		{
			name:    "non-positive timeout",
			tree:    cliTree(pyCLITOML("entrypoint = \"main.py\"\ntimeout = \"0s\"\n", initCmd), mainPy),
			wantErr: "must be positive",
		},
		{
			name:    "timeout exceeds 5m cap",
			tree:    cliTree(pyCLITOML("entrypoint = \"main.py\"\ntimeout = \"5m1s\"\n", initCmd), mainPy),
			wantErr: "exceeds maximum",
		},
		{
			name: "cli.toml itself is a symlink",
			tree: map[string]string{
				Manifest:    "name = \"a\"\n",
				"real.toml": minimalPythonCLITOML,
				"main.py":   "",
			},
			setup: func(t *testing.T, dir string) {
				require.NoError(t, os.Symlink(filepath.Join(dir, "real.toml"), filepath.Join(dir, CLIFile)))
			},
			wantErr: "must be a regular file",
		},
	})
}

// Implements: PLG-50, PLG-51, PLG-52
func TestReadCLIPythonErrors(t *testing.T) {
	initCmd := "[[commands]]\nname = \"init\"\n"
	runCLIErrorCases(t, []cliErrorCase{
		{
			name:    "python missing entrypoint",
			tree:    cliTree(pyCLITOML("", initCmd), nil),
			wantErr: "requires entrypoint",
		},
		{
			name:    "python with go fields rejected",
			tree:    cliTree(pyCLITOML("entrypoint = \"main.py\"\nsource = \"cmd/p\"\n", initCmd), map[string]string{"main.py": ""}),
			wantErr: "only valid for runtime = \"go\"",
		},
		{
			name:    "python entrypoint dotdot traversal",
			tree:    cliTree(pyCLITOML("entrypoint = \"../escape.py\"\n", initCmd), nil),
			wantErr: "must not contain '..'",
		},
		{
			name:    "python entrypoint absolute path",
			tree:    cliTree(pyCLITOML("entrypoint = \"/etc/passwd\"\n", initCmd), nil),
			wantErr: "must be a relative path",
		},
		{
			name:    "python entrypoint missing file",
			tree:    cliTree(pyCLITOML("entrypoint = \"cli/missing.py\"\n", initCmd), nil),
			wantErr: "entrypoint",
		},
		{
			name:    "python entrypoint is directory",
			tree:    cliTree(pyCLITOML("entrypoint = \"cli\"\n", initCmd), map[string]string{"cli/main.py": ""}),
			wantErr: "must be a regular file",
		},
		{
			name: "python entrypoint is symlink",
			tree: cliTree(pyCLITOML("entrypoint = \"cli/link.py\"\n", initCmd), map[string]string{"cli/real.py": ""}),
			setup: func(t *testing.T, dir string) {
				require.NoError(t, os.Symlink(filepath.Join(dir, "cli/real.py"), filepath.Join(dir, "cli/link.py")))
			},
			wantErr: "must be a regular file",
		},
		{
			name: "python entrypoint escapes via symlink parent",
			tree: cliTree(pyCLITOML("entrypoint = \"linked/outside.py\"\n", initCmd), nil),
			setup: func(t *testing.T, dir string) {
				ext := files(t, t.TempDir(), map[string]string{"outside.py": "print(1)\n"})
				require.NoError(t, os.Symlink(ext, filepath.Join(dir, "linked")))
			},
			wantErr: "escapes plugin directory",
		},
	})
}

// Implements: PLG-50, PLG-51
func TestReadCLIPythonVersionAndDepErrors(t *testing.T) {
	initCmd := "[[commands]]\nname = \"init\"\n"
	mainPy := map[string]string{"main.py": ""}
	runCLIErrorCases(t, []cliErrorCase{
		{
			name:    "python bad PEP 440 specifier",
			tree:    cliTree(pyCLITOML("entrypoint = \"main.py\"\npython = \"not-a-version\"\n", initCmd), mainPy),
			wantErr: "invalid PEP 440",
		},
		{
			name:    "python compatible release without minor",
			tree:    cliTree(pyCLITOML("entrypoint = \"main.py\"\npython = \"~=3\"\n", initCmd), mainPy),
			wantErr: "major.minor",
		},
		{
			name:    "python empty PEP 440 clause",
			tree:    cliTree(pyCLITOML("entrypoint = \"main.py\"\npython = \">=3.11,\"\n", initCmd), mainPy),
			wantErr: "empty specifier clause",
		},
		{
			name:    "python dependency flag injection rejected",
			tree:    cliTree(pyCLITOML("entrypoint = \"main.py\"\ndependencies = [\"--index-url=https://evil.example\"]\n", initCmd), mainPy),
			wantErr: "invalid dependency",
		},
	})
}

// Implements: PLG-50, PLG-51
func TestReadCLIGoErrors(t *testing.T) {
	runCLIErrorCases(t, []cliErrorCase{
		{
			name:    "go with python fields rejected",
			tree:    cliTree(goCLITOML("source = \"cmd/p\"\nentrypoint = \"main.py\"\n"), map[string]string{"cmd/p/main.go": ""}),
			wantErr: "only valid for runtime = \"python\"",
		},
		{
			name:    "go missing both binary and source",
			tree:    cliTree(goCLITOML(""), nil),
			wantErr: "requires binary or source",
		},
		{
			name:    "go binary escapes dir",
			tree:    cliTree(goCLITOML("binary = \"../bin/{os}-{arch}/p\"\n"), nil),
			wantErr: "must not contain '..'",
		},
		{
			name:    "go source escapes dir",
			tree:    cliTree(goCLITOML("source = \"/tmp/cmd\"\n"), nil),
			wantErr: "must be a relative path",
		},
		{
			name:    "go neither binary nor source exists",
			tree:    cliTree(goCLITOML("binary = \"bin/{os}-{arch}/missing\"\nsource = \"cmd/missing\"\n"), nil),
			wantErr: "neither binary",
		},
	})
}

// Implements: PLG-50, PLG-51, PLG-52
func TestReadCLIGoSymlinkErrors(t *testing.T) {
	platformBin := fmt.Sprintf("bin/%s-%s/my-plugin", runtime.GOOS, runtime.GOARCH)
	runCLIErrorCases(t, []cliErrorCase{
		{
			name: "go binary is symlink",
			tree: cliTree(goBinaryCLITOML, map[string]string{"real-bin": "#!/bin/sh\n"}),
			setup: func(t *testing.T, dir string) {
				full := filepath.Join(dir, filepath.FromSlash(platformBin))
				require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
				require.NoError(t, os.Symlink(filepath.Join(dir, "real-bin"), full))
			},
			wantErr: "must be a regular file",
		},
		{
			name: "go binary escapes via symlink parent",
			tree: cliTree(goBinaryCLITOML, nil),
			setup: func(t *testing.T, dir string) {
				ext := files(t, t.TempDir(), map[string]string{"my-plugin": "#!/bin/sh\n"})
				parent := filepath.Dir(filepath.Join(dir, filepath.FromSlash(platformBin)))
				require.NoError(t, os.MkdirAll(filepath.Dir(parent), 0o755))
				require.NoError(t, os.Symlink(ext, parent))
			},
			wantErr: "escapes plugin directory",
		},
		{
			name: "go source is symlink",
			tree: cliTree(goCLITOML("source = \"cmd/link\"\n"), nil),
			setup: func(t *testing.T, dir string) {
				ext := t.TempDir()
				require.NoError(t, os.MkdirAll(filepath.Join(dir, "cmd"), 0o755))
				require.NoError(t, os.Symlink(ext, filepath.Join(dir, "cmd/link")))
			},
			wantErr: "must be a directory or regular file",
		},
		{
			name: "go source escapes via symlink parent",
			tree: cliTree(goCLITOML("source = \"cmd/pkg\"\n"), nil),
			setup: func(t *testing.T, dir string) {
				ext := files(t, t.TempDir(), map[string]string{"pkg/main.go": "package main\n"})
				require.NoError(t, os.Symlink(ext, filepath.Join(dir, "cmd")))
			},
			wantErr: "escapes plugin directory",
		},
	})
}

// Implements: PLG-50
func TestReadCLICommandErrors(t *testing.T) {
	mainPy := map[string]string{"main.py": ""}
	runCLIErrorCases(t, []cliErrorCase{
		{
			name:    "no commands declared",
			tree:    cliTree(pyCLITOML("entrypoint = \"main.py\"\n", ""), mainPy),
			wantErr: "at least one [[commands]]",
		},
		{
			name:    "invalid command name",
			tree:    cliTree(pyCLITOML("entrypoint = \"main.py\"\n", "[[commands]]\nname = \"Bad Name\"\n"), mainPy),
			wantErr: "command name",
		},
		{
			name:    "duplicate command name",
			tree:    cliTree(pyCLITOML("entrypoint = \"main.py\"\n", "[[commands]]\nname = \"init\"\n[[commands]]\nname = \"init\"\n"), mainPy),
			wantErr: "duplicate command",
		},
		{
			name:    "write_scope absolute path",
			tree:    cliTree(pyCLITOML("entrypoint = \"main.py\"\n", "[[commands]]\nname = \"init\"\nwrites_workspace = true\nwrite_scope = [\"/etc/**\"]\n"), mainPy),
			wantErr: "must be a relative glob",
		},
		{
			name:    "write_scope dotdot traversal",
			tree:    cliTree(pyCLITOML("entrypoint = \"main.py\"\n", "[[commands]]\nname = \"init\"\nwrites_workspace = true\nwrite_scope = [\"../secrets/**\"]\n"), mainPy),
			wantErr: "must not contain '..'",
		},
		{
			name:    "write_scope malformed glob",
			tree:    cliTree(pyCLITOML("entrypoint = \"main.py\"\n", "[[commands]]\nname = \"init\"\nwrites_workspace = true\nwrite_scope = [\".agents/[unclosed\"]\n"), mainPy),
			wantErr: "invalid glob syntax",
		},
		{
			name:    "write_scope empty glob",
			tree:    cliTree(pyCLITOML("entrypoint = \"main.py\"\n", "[[commands]]\nname = \"init\"\nwrites_workspace = true\nwrite_scope = [\"  \"]\n"), mainPy),
			wantErr: "must not be empty",
		},
	})
}

// Implements: PLG-52
func TestHasSymlink(t *testing.T) {
	clean := files(t, t.TempDir(), map[string]string{"plugin.toml": "name = \"a\"\n", "sub/file.txt": "ok"})
	assert.False(t, HasSymlink(clean))

	withLink := files(t, t.TempDir(), map[string]string{"plugin.toml": "name = \"a\"\n"})
	require.NoError(t, os.Symlink(filepath.Join(withLink, "plugin.toml"), filepath.Join(withLink, "link.toml")))
	assert.True(t, HasSymlink(withLink))

	rootLink := filepath.Join(t.TempDir(), "root-link")
	require.NoError(t, os.Symlink(clean, rootLink))
	assert.True(t, HasSymlink(rootLink))

	assert.False(t, HasSymlink(filepath.Join(t.TempDir(), "missing")))
}

// Implements: PLG-50
func TestPathAndGlobEdgeCases(t *testing.T) {
	dir := t.TempDir()
	_, err := confinedRelPath(dir, "  ")
	assert.ErrorContains(t, err, "must not be empty")
	_, err = confinedRelPath(dir, "a\x00b")
	assert.ErrorContains(t, err, "NUL")
	assert.ErrorContains(t, validateWriteScopeGlob("a\x00b"), "NUL")
	assert.False(t, withinDir(filepath.Join(dir, "missing"), dir))
	assert.False(t, withinDir(dir, filepath.Join(dir, "missing")))
}
