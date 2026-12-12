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
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/i18n"
)

// Plugin trust, inspection, and micro-CLI execution in the interactive TUI
// (spec_033_plugins PLG-52, PLG-53, PLG-54; .agents/specs/006 CLI-07).
// Implements: CLI-07, PLG-52, PLG-53, PLG-54

// PluginTrustLabel returns the localized trust status word for a plugin:
// trusted, untrusted, or changed.
// Implements: CLI-07, PLG-52
func PluginTrustLabel(trusted, changed, hasSymlink bool) string {
	switch {
	case hasSymlink || changed:
		return i18n.T("plugin.trust_changed")
	case trusted:
		return i18n.T("plugin.trust_trusted")
	default:
		return i18n.T("plugin.trust_untrusted")
	}
}

// PluginBoolLabel returns localized on/off for plugin boolean preferences.
// Implements: CLI-07, PLG-53, PLG-54
func PluginBoolLabel(on bool) string {
	if on {
		return i18n.T("plugin.bool_on")
	}
	return i18n.T("plugin.bool_off")
}

// PrintPluginReview writes the full plugin trust audit card to w: name,
// version, source, SHA-256 hash, trust/preference state, runtime, entrypoint /
// binary / source, dependencies, declared commands with capabilities, and
// hooks/MCP/components (CLI-07, PLG-52).
// Implements: CLI-07, PLG-52
func PrintPluginReview(w io.Writer, rev *api.PluginReview) {
	if rev == nil {
		return
	}
	fmt.Fprintf(w, "\n%s%s%s\n", Bold, i18n.T("plugin.review_title", "name", safe(rev.Name), "version", safe(rev.Version)), Reset)
	if rev.Description != "" {
		fmt.Fprintf(w, "  %s\n", safe(rev.Description))
	}
	if rev.Source != "" {
		fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_source", "source", safe(rev.Source)))
	}
	if rev.Dir != "" {
		fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_dir", "dir", safe(rev.Dir)))
	}
	if rev.Hash != "" {
		fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_hash", "hash", safe(rev.Hash)))
	}
	trustLabel := PluginTrustLabel(rev.Trusted, rev.HashChanged, rev.HasSymlink)
	fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_trust", "status", trustLabel))
	fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_prefs",
		"review_writes", PluginBoolLabel(rev.ReviewWrites),
		"allow_agent_tools", PluginBoolLabel(rev.AllowAgentTools)))
	if rev.HasSymlink {
		fmt.Fprintf(w, "  %s%s%s\n", Red, i18n.T("plugin.review_symlink_warn"), Reset)
	}
	if rev.HashChanged {
		fmt.Fprintf(w, "  %s%s%s\n", Yellow, i18n.T("plugin.review_changed_warn"), Reset)
	}
	printPluginCLISection(w, rev.CLI)
	printPluginCapabilities(w, rev.Hooks, rev.MCPServers, rev.Skills, rev.Commands, rev.Agents)
}

func printPluginCLISection(w io.Writer, cli *api.PluginCLI) {
	if cli == nil {
		return
	}
	fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_runtime", "runtime", safe(cli.Runtime)))
	if cli.Entrypoint != "" {
		fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_entrypoint", "entrypoint", safe(cli.Entrypoint)))
	}
	if cli.Python != "" {
		fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_python", "python", safe(cli.Python)))
	}
	if len(cli.Dependencies) > 0 {
		fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_deps", "deps", safe(strings.Join(cli.Dependencies, ", "))))
	}
	if cli.Binary != "" {
		fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_binary", "binary", safe(cli.Binary)))
	}
	if cli.Source != "" {
		fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_go_source", "source", safe(cli.Source)))
	}
	if cli.Timeout != "" {
		fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_timeout", "timeout", safe(cli.Timeout)))
	}
	if len(cli.Commands) == 0 {
		return
	}
	fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_commands"))
	for _, cmd := range cli.Commands {
		printPluginCLICommand(w, cmd)
	}
}

func printPluginCLICommand(w io.Writer, cmd api.PluginCLICommand) {
	label := cmd.Name
	if cmd.Usage != "" {
		label = cmd.Usage
	}
	var caps []string
	if cmd.WritesWorkspace {
		caps = append(caps, i18n.T("plugin.review_cap_writes"))
	}
	if cmd.Network {
		caps = append(caps, i18n.T("plugin.review_cap_network"))
	}
	if cmd.ReloadWorkspace {
		caps = append(caps, i18n.T("plugin.review_cap_reload"))
	}
	fmt.Fprintf(w, "    • %s%s%s", Bold, safe(label), Reset)
	if len(caps) > 0 {
		fmt.Fprintf(w, " %s[%s]%s", Yellow, safe(strings.Join(caps, ", ")), Reset)
	}
	if cmd.Summary != "" {
		fmt.Fprintf(w, " — %s", safe(cmd.Summary))
	}
	fmt.Fprintln(w)
	if len(cmd.WriteScope) > 0 {
		fmt.Fprintf(w, "      %s%s%s\n", Dim, i18n.T("plugin.review_write_scope", "scope", safe(strings.Join(cmd.WriteScope, ", "))), Reset)
	}
}

func printPluginCapabilities(w io.Writer, hooks, mcpServers, skills, commands, agents []string) {
	if len(hooks) > 0 {
		fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_hooks"))
		for _, h := range hooks {
			fmt.Fprintf(w, "    • %s\n", safe(h))
		}
	}
	if len(mcpServers) > 0 {
		fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_mcp"))
		for _, m := range mcpServers {
			fmt.Fprintf(w, "    • %s\n", safe(m))
		}
	}
	if len(skills) > 0 {
		fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_skills", "items", safe(strings.Join(skills, ", "))))
	}
	if len(commands) > 0 {
		fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_slash", "items", safe(strings.Join(commands, ", "))))
	}
	if len(agents) > 0 {
		fmt.Fprintf(w, "  %s\n", i18n.T("plugin.review_agents", "items", safe(strings.Join(agents, ", "))))
	}
}

// PrintPluginCLIHelp writes a plugin's overview, declared CLI commands, usage,
// and capabilities to w.
// Implements: CLI-07, PLG-54
func PrintPluginCLIHelp(w io.Writer, p api.PluginStatus) {
	PrintPluginReview(w, &api.PluginReview{
		Name:            p.Name,
		Version:         p.Version,
		Description:     p.Description,
		Author:          p.Author,
		Homepage:        p.Homepage,
		Dir:             p.Dir,
		Source:          p.Source,
		Hash:            p.Hash,
		Trusted:         p.Trusted,
		HashChanged:     p.HashChanged,
		HasSymlink:      p.HasSymlink,
		RunsCode:        p.RunsCode,
		ReviewWrites:    p.ReviewWrites,
		AllowAgentTools: p.AllowAgentTools,
		Summary:         p.Summary,
		CLI:             p.CLI,
		Skills:          p.Skills,
		Commands:        p.Commands,
		Agents:          p.Agents,
		Hooks:           p.Hooks,
		MCPServers:      p.MCPServers,
	})
	if p.CLI == nil {
		fmt.Fprintf(w, "  %s%s%s\n", Dim, i18n.T("plugin.tui_no_cli"), Reset)
	} else {
		fmt.Fprintf(w, "\n  %s%s%s\n", Dim, i18n.T("plugin.tui_usage_hint", "name", safe(p.Name)), Reset)
	}
	fmt.Fprintln(w)
}

// handlePluginCommand handles /plugin in the REPL:
//   - /plugin or /plugin list
//   - /plugin <name> or /plugin <name> --help
//   - /plugin <name> <subcmd> [args...]
//
// Implements: CLI-07, PLG-52, PLG-53, PLG-54
func handlePluginCommand(ctx context.Context, args []string, app *App) {
	if len(args) == 0 || strings.EqualFold(args[0], "list") {
		printTUIPluginList(app.Workspace.Plugins())
		return
	}
	name := args[0]
	if len(args) == 1 || args[1] == "--help" || args[1] == "-h" {
		p, ok := findWorkspacePlugin(app.Workspace.Plugins(), name)
		if !ok {
			fmt.Printf("%s✗ %s%s\n", Red, i18n.T("plugin.tui_not_found", "name", safe(name)), Reset)
			return
		}
		PrintPluginCLIHelp(os.Stdout, p)
		return
	}
	runTUIPluginCommand(ctx, app, name, args[1], args[2:])
}

func findWorkspacePlugin(list []api.PluginStatus, name string) (api.PluginStatus, bool) {
	for _, p := range list {
		if p.Name == name {
			return p, true
		}
	}
	return api.PluginStatus{}, false
}

func printTUIPluginList(list []api.PluginStatus) {
	if len(list) == 0 {
		fmt.Printf("%s%s%s\n", Dim, i18n.T("plugin.tui_none"), Reset)
		return
	}
	fmt.Printf("\n%s%s:%s\n", Bold, i18n.T("plugin.tui_title", "count", len(list)), Reset)
	for _, p := range list {
		trustColor := Dim
		switch {
		case p.HasSymlink || p.HashChanged:
			trustColor = Yellow
		case p.Trusted:
			trustColor = Green
		}
		trust := PluginTrustLabel(p.Trusted, p.HashChanged, p.HasSymlink)
		fmt.Printf("  • %s%s%s %s%s%s %s[%s]%s", Bold, safe(p.Name), Reset, Dim, safe(p.Version), Reset, trustColor, trust, Reset)
		if p.Description != "" {
			fmt.Printf(": %s", safe(p.Description))
		}
		fmt.Println()
		if p.CLI != nil && len(p.CLI.Commands) > 0 {
			names := make([]string, len(p.CLI.Commands))
			for i, c := range p.CLI.Commands {
				names[i] = c.Name
			}
			fmt.Printf("      %s%s%s\n", Dim, i18n.T("plugin.list_cli", "commands", safe(strings.Join(names, ", "))), Reset)
		}
	}
	fmt.Println()
}

func runTUIPluginCommand(ctx context.Context, app *App, name, subcmd string, cmdArgs []string) {
	in := api.RunPluginCommandInput{Plugin: name, Command: subcmd, Args: cmdArgs}
	res, err := app.Workspace.RunPluginCommand(ctx, in)
	if res != nil && res.NeedsTrust {
		if !handleTUIPluginTrust(ctx, app, res.Review, name) {
			return
		}
		res, err = app.Workspace.RunPluginCommand(ctx, in)
	}
	if err != nil {
		if res != nil {
			printTUIPluginOutput(res)
		}
		fmt.Printf("%s✗ %s%s\n", Red, safe(err.Error()), Reset)
		return
	}
	if res == nil {
		return
	}
	if res.Staged && res.ApplyToken != "" {
		handleTUIPluginDiff(ctx, app, res)
	}
	finishTUIPluginRun(ctx, app, res, name, subcmd)
}

func finishTUIPluginRun(ctx context.Context, app *App, res *api.RunPluginCommandResult, name, subcmd string) {
	printTUIPluginOutput(res)
	if res.TimedOut {
		fmt.Printf("%s✗ %s%s\n", Red, i18n.T("plugin.timed_out", "name", safe(name), "command", safe(subcmd)), Reset)
	} else if res.ExitCode != 0 {
		fmt.Printf("%s✗ %s%s\n", Red, i18n.T("plugin.exited", "name", safe(name), "command", safe(subcmd), "code", res.ExitCode), Reset)
	}
	if res.ReloadSummary != "" {
		fmt.Printf("%s✓ %s%s\n", Cyan, i18n.T("plugin.reloaded", "summary", safe(res.ReloadSummary)), Reset)
	}
	if res.NextPrompt != "" {
		offerTUIPluginNextPrompt(ctx, app, res.NextPrompt)
	}
}

func handleTUIPluginTrust(ctx context.Context, app *App, rev *api.PluginReview, name string) bool {
	PrintPluginReview(os.Stdout, rev)
	fmt.Println()
	if app.Input == nil {
		fmt.Printf("%s%s%s\n", Yellow, i18n.T("plugin.tui_trust_hint", "name", safe(name)), Reset)
		return false
	}
	answer, err := app.Input.Ask(ctx, "   "+i18n.T("plugin.tui_trust_ask")+" ")
	if err != nil {
		fmt.Printf("%s%s%s\n", Dim, i18n.T("plugin.trust_declined", "name", safe(name)), Reset)
		return false
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "t", "trust", "y", "yes":
	default:
		fmt.Printf("%s%s%s\n", Dim, i18n.T("plugin.trust_declined", "name", safe(name)), Reset)
		return false
	}
	hash := ""
	target := name
	if rev != nil {
		hash = rev.Hash
		if rev.Name != "" {
			target = rev.Name
		}
	}
	if err := app.Workspace.TrustPlugin(target, hash); err != nil {
		fmt.Printf("%s✗ %s%s\n", Red, safe(err.Error()), Reset)
		return false
	}
	fmt.Printf("%s✓ %s%s\n", Green, i18n.T("plugin.trusted", "name", safe(target)), Reset)
	return true
}

func handleTUIPluginDiff(ctx context.Context, app *App, res *api.RunPluginCommandResult) {
	fmt.Printf("\n%s!  %s%s\n", Yellow+Bold, i18n.T("plugin.tui_diff_title", "name", safe(res.Plugin), "command", safe(res.Command)), Reset)
	if len(res.Changed) > 0 {
		fmt.Printf("   %s\n", i18n.T("plugin.diff_changed", "count", len(res.Changed), "files", safe(strings.Join(res.Changed, ", "))))
	}
	if len(res.Deleted) > 0 {
		fmt.Printf("   %s\n", i18n.T("plugin.diff_deleted", "count", len(res.Deleted), "files", safe(strings.Join(res.Deleted, ", "))))
	}
	diffLines := app.DiffLines
	if diffLines <= 0 {
		diffLines = 120
	}
	truncated := false
	if res.Diff != "" {
		var rendered string
		rendered, truncated = RenderDiff(res.Diff, diffLines)
		fmt.Print(rendered)
	}
	confirm := promptApplyPluginDiff(ctx, app.Input, res.Diff, truncated)
	applied, err := app.Workspace.ApplyPluginChanges(ctx, res.ApplyToken, confirm)
	if err != nil {
		fmt.Printf("%s✗ %s%s\n", Red, safe(err.Error()), Reset)
		return
	}
	if !applied.Applied {
		fmt.Printf("%s%s%s\n", Dim, i18n.T("plugin.changes_discarded"), Reset)
		return
	}
	fmt.Printf("%s✓ %s%s\n", Green, i18n.T("plugin.changes_applied", "changed", len(applied.Changed), "deleted", len(applied.Deleted)), Reset)
	if applied.ReloadSummary != "" {
		res.ReloadSummary = applied.ReloadSummary
	}
}

func promptApplyPluginDiff(ctx context.Context, in Input, diff string, truncated bool) bool {
	if in == nil {
		return false
	}
	for {
		promptKey := "plugin.tui_diff_ask"
		if truncated {
			promptKey = "plugin.tui_diff_ask_full"
		}
		answer, err := in.Ask(ctx, "   "+i18n.T(promptKey)+" ")
		if err != nil {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "a", "apply", "y", "yes":
			return true
		case "d", "diff":
			if truncated {
				full, _ := RenderDiff(diff, 0)
				fmt.Print(full)
				truncated = false
				continue
			}
		}
		return false
	}
}

func printTUIPluginOutput(res *api.RunPluginCommandResult) {
	if res.Stdout != "" {
		out := safe(res.Stdout)
		fmt.Print(out)
		if !strings.HasSuffix(out, "\n") {
			fmt.Println()
		}
	}
	if res.Stderr != "" {
		errOut := safe(res.Stderr)
		fmt.Printf("%s%s%s", Yellow, errOut, Reset)
		if !strings.HasSuffix(errOut, "\n") {
			fmt.Println()
		}
	}
	if res.Message != "" && strings.TrimSpace(res.Message) != strings.TrimSpace(res.Stdout) {
		fmt.Println(safe(res.Message))
	}
}

func offerTUIPluginNextPrompt(ctx context.Context, app *App, prompt string) {
	fmt.Printf("\n%s%s%s\n", Cyan, i18n.T("plugin.next_prompt", "prompt", safe(prompt)), Reset)
	if app.Input == nil {
		return
	}
	answer, err := app.Input.Ask(ctx, i18n.T("plugin.next_prompt_ask"))
	if err != nil {
		return
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		app.pendingPrompt = prompt
	}
}
