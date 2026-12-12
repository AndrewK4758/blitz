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

package api

import (
	"errors"

	"github.com/retail-cortex/blitz/pkg/config"
)

// Sentinel errors returned by plugin trust, management, and micro-CLI
// operations (spec_033_plugins PLG-45, PLG-48, PLG-50..PLG-55; SRV-09).
// Implements: SRV-09, PLG-50, PLG-52, PLG-53, PLG-54, PLG-55
var (
	// ErrPluginNotFound means no installed or loaded plugin has that name.
	ErrPluginNotFound = errors.New("plugin not found")
	// ErrPluginNotTrusted means the plugin has not been globally trusted at its
	// current content hash (PLG-52).
	ErrPluginNotTrusted = errors.New("plugin is not trusted")
	// ErrPluginHashMismatch means the plugin's files changed or gained a
	// symbolic link since it was installed or reviewed (PLG-45, PLG-52).
	ErrPluginHashMismatch = errors.New("plugin files changed since it was reviewed or installed")
	// ErrPluginNoCLI means the plugin does not declare cli.toml (PLG-50).
	ErrPluginNoCLI = errors.New("plugin does not declare a micro-CLI")
	// ErrPluginCommandNotFound means the plugin's cli.toml has no such command.
	ErrPluginCommandNotFound = errors.New("plugin CLI command not found")
	// ErrPluginOrgDisabled means the organization's policy disables personal plugins (PLG-48).
	ErrPluginOrgDisabled = config.ErrOrgPlugins
	// ErrPluginSandboxUnavailable means no OS sandbox is available for plugin CLI execution (PLG-53).
	ErrPluginSandboxUnavailable = errors.New("no sandbox is available for plugin execution")
	// ErrPluginGoUnavailable means a Go plugin declares source without a
	// pre-built binary for the current OS/arch and no go toolchain is on PATH (PLG-51).
	ErrPluginGoUnavailable = errors.New("go toolchain not found on PATH and no pre-built binary exists for this platform")
	// ErrPluginApplyExpired means a staged plugin write token is unknown,
	// expired, or already applied/discarded (PLG-53).
	ErrPluginApplyExpired = errors.New("staged plugin changes not found or expired")
)

// PluginCLICommand describes one subcommand declared in a plugin's cli.toml
// (spec_033_plugins PLG-50).
// Implements: SRV-09, PLG-50
type PluginCLICommand struct {
	Name            string
	Summary         string
	Usage           string
	WritesWorkspace bool
	WriteScope      []string
	Network         bool
	ReloadWorkspace bool
}

// PluginCLI describes the micro-CLI manifest declared in a plugin's cli.toml
// (spec_033_plugins PLG-50, PLG-51).
// Implements: SRV-09, PLG-50
type PluginCLI struct {
	Protocol     string
	Runtime      string
	Entrypoint   string
	Python       string
	Dependencies []string
	Binary       string
	Source       string
	Timeout      string
	Commands     []PluginCLICommand
}

// PluginStatus describes a loaded plugin and its live trust/preference state
// (spec_033_plugins PLG-50..PLG-54).
// Implements: SRV-09, PLG-50, PLG-52, PLG-53, PLG-54
type PluginStatus struct {
	Name            string
	Version         string
	Description     string
	Author          string
	Homepage        string
	Dir             string
	Source          string
	Hash            string
	Trusted         bool
	HasSymlink      bool
	HashChanged     bool
	ReviewWrites    bool
	AllowAgentTools bool
	RunsCode        bool
	Skills          []string
	Commands        []string
	Agents          []string
	Hooks           []string
	MCPServers      []string
	Summary         []string
	CLI             *PluginCLI
}

// PluginReview is the full trust audit card shown to the user before installing
// or manually trusting a plugin (spec_033_plugins PLG-52, PLG-55).
// Implements: SRV-09, PLG-52, PLG-55
type PluginReview struct {
	Name            string
	Version         string
	Description     string
	Author          string
	Homepage        string
	Dir             string
	Source          string
	Hash            string
	Trusted         bool
	HashChanged     bool
	HasSymlink      bool
	RunsCode        bool
	ReviewWrites    bool
	AllowAgentTools bool
	Summary         []string
	CLI             *PluginCLI
	Skills          []string
	Commands        []string
	Agents          []string
	Hooks           []string
	MCPServers      []string
}

// RunPluginCommandInput names a plugin micro-CLI subcommand and its arguments
// (spec_033_plugins PLG-50, PLG-53, PLG-54).
// Implements: SRV-09, PLG-50, PLG-53, PLG-54
type RunPluginCommandInput struct {
	Plugin  string
	Command string
	Args    []string
}

// RunPluginCommandResult reports the outcome of running a plugin micro-CLI
// command, including trust-review prompts, staged diff tokens, or direct apply
// and reload results (spec_033_plugins PLG-50, PLG-52, PLG-53, PLG-54).
// Implements: SRV-09, PLG-50, PLG-52, PLG-53, PLG-54
type RunPluginCommandResult struct {
	Plugin        string
	Command       string
	ExitCode      int
	Stdout        string
	Stderr        string
	TimedOut      bool
	Sandbox       string
	Status        string
	Message       string
	Artifacts     []string
	NeedsTrust    bool
	Review        *PluginReview
	Staged        bool
	ApplyToken    string
	Diff          string
	Changed       []string
	Deleted       []string
	Reloaded      *ReloadResult
	ReloadSummary string
	NextPrompt    string
}

// ApplyPluginChangesResult reports the outcome of applying or discarding a
// staged plugin micro-CLI write set (spec_033_plugins PLG-53).
// Implements: SRV-09, PLG-53
type ApplyPluginChangesResult struct {
	Applied       bool
	Changed       []string
	Deleted       []string
	Reloaded      *ReloadResult
	ReloadSummary string
}
