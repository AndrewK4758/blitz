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
	"fmt"
	"sync"

	"github.com/retail-cortex/blitz/pkg/plugins"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
)

// AgentPlugin describes a loaded plugin eligible for agent execution via
// run_plugin_command (globally trusted + allow_agent_tools == true) (PLG-54).
// Implements: PLG-54
type AgentPlugin struct {
	Plugin       *plugins.Plugin
	Hash         string
	ReviewWrites bool
}

// PluginCommandProvider resolves loaded plugins that are globally trusted
// (hash matches, no symlinks) and opted in via allow_agent_tools (PLG-54).
// Implements: PLG-54
type PluginCommandProvider interface {
	EligiblePlugins() []AgentPlugin
	ResolveForAgent(pluginName string) (AgentPlugin, error)
	OnPluginApplied(ctx context.Context, reload bool) (string, error)
}

// RunPluginCommandToolInput is the input schema for run_plugin_command (PLG-54).
// Implements: PLG-54
type RunPluginCommandToolInput struct {
	Plugin  string   `json:"plugin" jsonschema:"Name of the trusted, agent-enabled plugin"`
	Command string   `json:"command" jsonschema:"Declared CLI subcommand name"`
	Args    []string `json:"args,omitempty" jsonschema:"Optional arguments passed to the plugin subcommand"`
}

// RunPluginCommandToolOutput is the result returned by run_plugin_command (PLG-54).
// Implements: PLG-54
type RunPluginCommandToolOutput struct {
	ExitCode      int                `json:"exit_code"`
	Stdout        string             `json:"stdout,omitempty"`
	Stderr        string             `json:"stderr,omitempty"`
	TimedOut      bool               `json:"timed_out,omitempty"`
	Sandbox       string             `json:"sandbox,omitempty"`
	Envelope      *PluginCLIEnvelope `json:"envelope,omitempty"`
	Changed       []string           `json:"changed_files,omitempty"`
	Deleted       []string           `json:"deleted_files,omitempty"`
	ReloadSummary string             `json:"reload_summary,omitempty"`
	Error         string             `json:"error,omitempty"`
}

// NewRunPluginCommandTool creates the opt-in ADK tool run_plugin_command
// (spec_033_plugins PLG-54). It executes commands only for plugins verified by
// provider as globally trusted and opted in via allow_agent_tools = true.
// Implements: PLG-54
func NewRunPluginCommandTool(runner *PluginCLI, provider PluginCommandProvider) (tool.Tool, error) {
	return newRunPluginCommandTool(func() (*PluginCLI, PluginCommandProvider) {
		return runner, provider
	})
}

func newRunPluginCommandTool(get func() (*PluginCLI, PluginCommandProvider)) (tool.Tool, error) {
	return functiontool.New(
		functiontool.Config{
			Name: "run_plugin_command",
			Description: "Run a declared micro-CLI command from a globally trusted, agent-enabled Blitz plugin. " +
				"Commands execute inside the script sandbox; commands that write workspace files request user diff approval when review_writes is enabled.",
		},
		func(ctx agent.Context, in RunPluginCommandToolInput) (RunPluginCommandToolOutput, error) {
			runner, provider := get()
			if runner == nil || provider == nil {
				return RunPluginCommandToolOutput{Error: "plugin CLI commands are not available"}, nil
			}
			ap, err := provider.ResolveForAgent(in.Plugin)
			if err != nil {
				return RunPluginCommandToolOutput{Error: err.Error()}, nil
			}
			res, err := runner.Run(ctx, PluginCLIRequest{
				Plugin:       ap.Plugin,
				Hash:         ap.Hash,
				Command:      in.Command,
				Args:         in.Args,
				ReviewWrites: ap.ReviewWrites,
				FromAgent:    true,
			})
			return buildPluginToolOutput(ctx, provider, res, err), nil
		},
	)
}

func buildPluginToolOutput(ctx context.Context, provider PluginCommandProvider, res *PluginCLIResult, runErr error) RunPluginCommandToolOutput {
	var out RunPluginCommandToolOutput
	if res != nil {
		out = RunPluginCommandToolOutput{
			ExitCode: res.ExitCode,
			Stdout:   res.Stdout,
			Stderr:   res.Stderr,
			TimedOut: res.TimedOut,
			Sandbox:  res.Sandbox,
			Envelope: res.Envelope,
			Changed:  res.Changed,
			Deleted:  res.Deleted,
		}
	}
	if runErr != nil {
		out.Error = runErr.Error()
		return out
	}
	if res != nil && res.ExitCode == 0 && !res.TimedOut && res.NeedsReload {
		if summary, err := provider.OnPluginApplied(ctx, true); err != nil {
			out.Error = fmt.Sprintf("reloading workspace after plugin command: %v", err)
		} else {
			out.ReloadSummary = summary
		}
	}
	return out
}

// pluginTool holds the Registry's PluginCLI runner and provider behind a mutex.
type pluginTool struct {
	mu       sync.RWMutex
	runner   *PluginCLI
	provider PluginCommandProvider
}

func (p *pluginTool) get() (*PluginCLI, PluginCommandProvider) {
	if p == nil {
		return nil, nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.runner, p.provider
}

// WithPluginCLI configures the Registry's plugin micro-CLI runner and provider.
// Implements: PLG-54
func WithPluginCLI(runner *PluginCLI, provider PluginCommandProvider) RegistryOption {
	return func(o *registryOptions) {
		o.pluginRunner = runner
		o.pluginProvider = provider
	}
}

// SetPluginCLI attaches or updates the plugin micro-CLI runner and provider on r.
// Agents only receive run_plugin_command when provider reports at least one
// globally trusted plugin with allow_agent_tools == true (PLG-54).
// Implements: PLG-54
func (r *Registry) SetPluginCLI(runner *PluginCLI, provider PluginCommandProvider) {
	r.pluginCLI.mu.Lock()
	defer r.pluginCLI.mu.Unlock()
	r.pluginCLI.runner = runner
	r.pluginCLI.provider = provider
}

// PluginCLI returns the Registry's plugin micro-CLI runner, or nil.
func (r *Registry) PluginCLI() *PluginCLI {
	runner, _ := r.pluginCLI.get()
	return runner
}

// hasEligiblePluginCommands reports whether at least one loaded plugin is
// globally trusted and opted in via allow_agent_tools == true.
func (r *Registry) hasEligiblePluginCommands() bool {
	runner, provider := r.pluginCLI.get()
	return runner != nil && provider != nil && len(provider.EligiblePlugins()) > 0
}
