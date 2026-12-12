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

package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Implements: CLI-07, PLG-52, PLG-53, PLG-54

func samplePluginStatus() api.PluginStatus {
	return api.PluginStatus{
		Name:            "kit",
		Version:         "1.2.0",
		Description:     "Workspace bootstrapper",
		Source:          "https://example.com/kit.zip",
		Dir:             "/home/dev/.blitz/plugins/kit/1.2.0",
		Hash:            "sha256:abcdef0123456789",
		Trusted:         true,
		ReviewWrites:    true,
		AllowAgentTools: false,
		RunsCode:        true,
		Skills:          []string{"bootstrap"},
		Commands:        []string{"hi"},
		Agents:          []string{"helper"},
		Hooks:           []string{"stop: true"},
		MCPServers:      []string{"docs: https://docs.example.com"},
		CLI: &api.PluginCLI{
			Protocol:     "blitz-plugin-cli/v1",
			Runtime:      "python",
			Entrypoint:   "cli/main.py",
			Python:       ">=3.11",
			Dependencies: []string{"pyyaml>=6.0"},
			Timeout:      "60s",
			Commands: []api.PluginCLICommand{
				{
					Name:            "init",
					Summary:         "Bootstrap workspace skills",
					Usage:           "init [--stack go|py]",
					WritesWorkspace: true,
					WriteScope:      []string{".agents/**"},
					Network:         true,
					ReloadWorkspace: true,
				},
				{
					Name:    "status",
					Summary: "Check setup",
				},
			},
		},
	}
}

func samplePluginReview() *api.PluginReview {
	p := samplePluginStatus()
	return &api.PluginReview{
		Name:            p.Name,
		Version:         p.Version,
		Description:     p.Description,
		Dir:             p.Dir,
		Source:          p.Source,
		Hash:            p.Hash,
		Trusted:         false,
		RunsCode:        true,
		ReviewWrites:    true,
		AllowAgentTools: false,
		CLI:             p.CLI,
		Skills:          p.Skills,
		Commands:        p.Commands,
		Agents:          p.Agents,
		Hooks:           p.Hooks,
		MCPServers:      p.MCPServers,
	}
}

func TestPluginCommandListAndHelp(t *testing.T) {
	// Implements: CLI-07, PLG-54
	t.Run("no plugins loaded", func(t *testing.T) {
		app, s := stubApp(t, "")
		s.plugins = func() []api.PluginStatus { return nil }
		out := stripANSI(runCmd(t, app, "/plugin"))
		assert.Contains(t, out, "No plugins loaded in this workspace.")
	})

	t.Run("list loaded plugins with trust states and commands", func(t *testing.T) {
		app, s := stubApp(t, "")
		trusted := samplePluginStatus()
		untrusted := api.PluginStatus{
			Name:    "notes",
			Version: "0.1.0",
			Trusted: false,
		}
		changed := api.PluginStatus{
			Name:        "tampered",
			Version:     "0.2.0",
			HashChanged: true,
		}
		s.plugins = func() []api.PluginStatus { return []api.PluginStatus{trusted, untrusted, changed} }

		out := stripANSI(runCmd(t, app, "/plugin list"))
		assert.Contains(t, out, "Loaded plugins (3):")
		assert.Contains(t, out, "kit 1.2.0 [trusted]: Workspace bootstrapper")
		assert.Contains(t, out, "cli=init, status")
		assert.Contains(t, out, "notes 0.1.0 [untrusted]")
		assert.Contains(t, out, "tampered 0.2.0 [changed]")
	})

	t.Run("plugin help and unknown plugin", func(t *testing.T) {
		app, s := stubApp(t, "")
		p := samplePluginStatus()
		noCLI := api.PluginStatus{Name: "plain", Version: "1.0.0", Hash: "sha256:111"}
		s.plugins = func() []api.PluginStatus { return []api.PluginStatus{p, noCLI} }

		for _, line := range []string{"/plugin kit", "/plugin kit --help", "/plugin kit -h"} {
			out := stripANSI(runCmd(t, app, line))
			for _, want := range []string{
				"Plugin review: kit 1.2.0",
				"SHA-256: sha256:abcdef0123456789",
				"Runtime: python",
				"Entrypoint: cli/main.py",
				"Python: >=3.11",
				"Dependencies: pyyaml>=6.0",
				"init [--stack go|py]",
				"writes_workspace",
				"network",
				"reload_workspace",
				"scope: .agents/**",
				"stop: true",
				"docs: https://docs.example.com",
				"Run a command with: /plugin kit <subcmd> [args...]",
			} {
				assert.Contains(t, out, want, "%s missing %q", line, want)
			}
		}

		out := stripANSI(runCmd(t, app, "/plugin plain"))
		assert.Contains(t, out, "This plugin does not declare a micro-CLI.")

		out = stripANSI(runCmd(t, app, "/plugin ghost"))
		assert.Contains(t, out, "Plugin ghost is not loaded in this workspace.")
	})
}

func TestPluginCommandRunTrustFlow(t *testing.T) {
	// Implements: CLI-07, PLG-52, PLG-54
	t.Run("untrusted plugin prompts inline and runs once trusted", func(t *testing.T) {
		app, s := stubApp(t, "t\n")
		calls := 0
		var trustedName, trustedHash string
		s.trustPlugin = func(name, hash string) error {
			trustedName, trustedHash = name, hash
			return nil
		}
		s.runPluginCommand = func(_ context.Context, in api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
			calls++
			assert.Equal(t, "kit", in.Plugin)
			assert.Equal(t, "status", in.Command)
			assert.Equal(t, []string{"--verbose"}, in.Args)
			if calls == 1 {
				return &api.RunPluginCommandResult{
					Plugin:     "kit",
					Command:    "status",
					NeedsTrust: true,
					Review:     samplePluginReview(),
				}, api.ErrPluginNotTrusted
			}
			return &api.RunPluginCommandResult{
				Plugin:   "kit",
				Command:  "status",
				ExitCode: 0,
				Stdout:   "all good\n",
			}, nil
		}

		out := stripANSI(runCmd(t, app, "/plugin kit status --verbose"))
		assert.Equal(t, 2, calls)
		assert.Equal(t, "kit", trustedName)
		assert.Equal(t, "sha256:abcdef0123456789", trustedHash)
		assert.Contains(t, out, "SHA-256: sha256:abcdef0123456789")
		assert.Contains(t, out, "Trusted plugin kit.")
		assert.Contains(t, out, "all good")
	})

	t.Run("untrusted plugin declined does not run", func(t *testing.T) {
		app, s := stubApp(t, "d\n")
		calls := 0
		s.runPluginCommand = func(_ context.Context, _ api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
			calls++
			return &api.RunPluginCommandResult{
				Plugin:     "kit",
				Command:    "status",
				NeedsTrust: true,
				Review:     samplePluginReview(),
			}, api.ErrPluginNotTrusted
		}

		out := stripANSI(runCmd(t, app, "/plugin kit status"))
		assert.Equal(t, 1, calls)
		assert.Contains(t, out, "Plugin kit was not trusted.")
	})

	t.Run("untrusted plugin without interactive input prints trust hint", func(t *testing.T) {
		app, s := stubApp(t, "")
		app.Input = nil
		s.runPluginCommand = func(_ context.Context, _ api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
			return &api.RunPluginCommandResult{
				Plugin:     "kit",
				Command:    "status",
				NeedsTrust: true,
				Review:     samplePluginReview(),
			}, api.ErrPluginNotTrusted
		}

		out := stripANSI(runCmd(t, app, "/plugin kit status"))
		assert.Contains(t, out, "Trust kit first with: blitz plugin trust kit")
	})

	t.Run("trust error is shown", func(t *testing.T) {
		app, s := stubApp(t, "y\n")
		s.trustPlugin = func(_, _ string) error { return errors.New("hash mismatch") }
		s.runPluginCommand = func(_ context.Context, _ api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
			return &api.RunPluginCommandResult{
				Plugin:     "kit",
				Command:    "status",
				NeedsTrust: true,
				Review:     samplePluginReview(),
			}, api.ErrPluginNotTrusted
		}

		out := stripANSI(runCmd(t, app, "/plugin kit status"))
		assert.Contains(t, out, "hash mismatch")
	})
}

func TestPluginCommandStagedDiffAndNextPrompt(t *testing.T) {
	// Implements: CLI-07, PLG-53, PLG-54
	t.Run("staged diff applied with full diff view, reload summary, and accepted next prompt", func(t *testing.T) {
		app, s := stubApp(t, "d\na\ny\n")
		app.DiffLines = 2
		var confirmed bool
		var gotToken string
		s.runPluginCommand = func(_ context.Context, _ api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
			return &api.RunPluginCommandResult{
				Plugin:     "kit",
				Command:    "init",
				ExitCode:   0,
				Staged:     true,
				ApplyToken: "tok-123",
				Changed:    []string{".agents/skills/a/SKILL.md"},
				Deleted:    []string{"old.txt"},
				Diff:       "--- a/x\n+++ b/x\n@@ -1 +1 @@\n-old\n+new\n",
				Message:    "Bootstrapped skills",
				NextPrompt: "Review the new skills in .agents/skills",
			}, nil
		}
		s.applyPluginChanges = func(_ context.Context, token string, confirm bool) (*api.ApplyPluginChangesResult, error) {
			gotToken, confirmed = token, confirm
			return &api.ApplyPluginChangesResult{
				Applied:       true,
				Changed:       []string{".agents/skills/a/SKILL.md"},
				Deleted:       []string{"old.txt"},
				ReloadSummary: "1 skill loaded",
			}, nil
		}

		out := stripANSI(runCmd(t, app, "/plugin kit init"))
		assert.Equal(t, "tok-123", gotToken)
		assert.True(t, confirmed)
		assert.Contains(t, out, "Changed files (1): .agents/skills/a/SKILL.md")
		assert.Contains(t, out, "Deleted files (1): old.txt")
		assert.Contains(t, out, "+new")
		assert.Contains(t, out, "Applied workspace changes (1 changed, 1 deleted).")
		assert.Contains(t, out, "Bootstrapped skills")
		assert.Contains(t, out, "Workspace reloaded: 1 skill loaded")
		assert.Contains(t, out, "Suggested next prompt: Review the new skills in .agents/skills")
		assert.Equal(t, "Review the new skills in .agents/skills", app.pendingPrompt)
	})

	t.Run("staged diff discarded when declined", func(t *testing.T) {
		app, s := stubApp(t, "n\n")
		confirmed := true
		s.runPluginCommand = func(_ context.Context, _ api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
			return &api.RunPluginCommandResult{
				Plugin:     "kit",
				Command:    "init",
				Staged:     true,
				ApplyToken: "tok-456",
				Changed:    []string{"a.txt"},
				Diff:       "+hello\n",
			}, nil
		}
		s.applyPluginChanges = func(_ context.Context, _ string, confirm bool) (*api.ApplyPluginChangesResult, error) {
			confirmed = confirm
			return &api.ApplyPluginChangesResult{Applied: false}, nil
		}

		out := stripANSI(runCmd(t, app, "/plugin kit init"))
		assert.False(t, confirmed)
		assert.Contains(t, out, "Discarded staged workspace changes.")
	})

	t.Run("non-zero exit, timeout, stderr, and backend errors", func(t *testing.T) {
		tests := []struct {
			name string
			res  *api.RunPluginCommandResult
			err  error
			want []string
		}{
			{
				name: "non-zero exit with stderr",
				res:  &api.RunPluginCommandResult{Plugin: "kit", Command: "check", ExitCode: 3, Stderr: "lint failed"},
				want: []string{"lint failed", "Plugin command kit check exited with status 3."},
			},
			{
				name: "timed out",
				res:  &api.RunPluginCommandResult{Plugin: "kit", Command: "check", TimedOut: true},
				want: []string{"Plugin command kit check timed out."},
			},
			{
				name: "backend error with partial stdout",
				res:  &api.RunPluginCommandResult{Plugin: "kit", Command: "check", Stdout: "partial"},
				err:  api.ErrPluginSandboxUnavailable,
				want: []string{"partial", api.ErrPluginSandboxUnavailable.Error()},
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				app, s := stubApp(t, "")
				s.runPluginCommand = func(_ context.Context, _ api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
					return tc.res, tc.err
				}
				out := stripANSI(runCmd(t, app, "/plugin kit check"))
				for _, w := range tc.want {
					assert.Contains(t, out, w)
				}
			})
		}
	})
}

func TestPluginReviewGoRuntimeAndWarnings(t *testing.T) {
	// Implements: CLI-07, PLG-52
	var sb strings.Builder
	PrintPluginReview(&sb, &api.PluginReview{
		Name:        "goplug",
		Version:     "2.0.0",
		Hash:        "sha256:deadbeef",
		HasSymlink:  true,
		HashChanged: true,
		CLI: &api.PluginCLI{
			Runtime: "go",
			Binary:  "bin/{os}-{arch}/goplug",
			Source:  "cmd/goplug",
			Commands: []api.PluginCLICommand{
				{Name: "run", Summary: "Run it"},
			},
		},
	})
	out := stripANSI(sb.String())
	require.Contains(t, out, "Runtime: go")
	assert.Contains(t, out, "Binary: bin/{os}-{arch}/goplug")
	assert.Contains(t, out, "Go source: cmd/goplug")
	assert.Contains(t, out, "symbolic link")
	assert.Contains(t, out, "files changed since it was installed")
}
