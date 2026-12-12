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

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/retail-cortex/blitz/apps/cli/internal/tui"
	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/client"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/i18n"
	"github.com/retail-cortex/blitz/pkg/plugins"
	"github.com/retail-cortex/blitz/pkg/socket"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// CLI subcommands for executable plugin micro-CLIs, global hash-pinned trust,
// and per-plugin preferences (spec_033_plugins PLG-52, PLG-53, PLG-54;
// .agents/specs/006 CLI-07).
// Implements: CLI-07, PLG-52, PLG-53, PLG-54

type pluginBackend interface {
	api.ExtensionBackend
	Close() error
}

// openPluginBackend opens the workspace backend for `blitz plugin run`.
// Tests override this to inject a fake api.ExtensionBackend.
var openPluginBackend = defaultOpenPluginBackend

func defaultOpenPluginBackend(ctx context.Context, g *globalFlags, pluginDirs []string, warn func(string)) (pluginBackend, error) {
	flags := *g
	if len(pluginDirs) > 0 {
		flags.pluginDirs = append(slices.Clone(g.pluginDirs), pluginDirs...)
	}
	cfg, err := loadConfig(&flags)
	if err != nil {
		return nil, err
	}
	b, _, _, err := openBackend(ctx, cfg, backendOptions{trustProject: flags.trustProject, flags: &flags}, warn)
	if err != nil {
		return nil, err
	}
	return b, nil
}

// isNonTTY reports whether in is an *os.File that is not connected to a
// terminal (pipes, /dev/null, redirected files). Non-file readers (such as
// strings.Reader in tests) are treated as interactive input.
func isNonTTY(in io.Reader) bool {
	f, ok := in.(*os.File)
	return ok && !term.IsTerminal(int(f.Fd()))
}

func isYesAnswer(line string) bool {
	a := strings.ToLower(strings.TrimSpace(line))
	return a == "y" || a == "yes"
}

// newPluginRunCommand is `blitz plugin run <name> [subcmd] [args...]`.
// Implements: CLI-07, PLG-52, PLG-53, PLG-54
func newPluginRunCommand(g *globalFlags) *cobra.Command {
	var yes bool
	var pluginDirs []string
	cmd := &cobra.Command{
		Use:   "run <name> [subcmd] [args...]",
		Short: "Run an executable plugin micro-CLI command in the current workspace",
		Long: `Runs a plugin's declared cli.toml micro-CLI command inside the Blitz sandbox
for the current workspace (--dir, else the current directory).

If the plugin is not yet globally trusted at its current SHA-256 hash, Blitz
prints the full plugin review card and asks before trusting it (non-interactive
shells fail closed until you run 'blitz plugin trust <name>').

When review_writes is enabled and the command modifies workspace files, Blitz
shows the unified diff and asks before applying (--yes applies without asking
only when the plugin was already trusted).`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			warn := func(s string) { fmt.Fprintln(cmd.ErrOrStderr(), s) }
			b, err := openPluginBackend(cmd.Context(), g, pluginDirs, warn)
			if err != nil {
				return err
			}
			defer b.Close()

			name := args[0]
			if len(args) == 1 || args[1] == "--help" || args[1] == "-h" {
				return printCLIPluginHelp(b, name, cmd.OutOrStdout())
			}
			return executePluginCLI(
				cmd.Context(), b, name, args[1], args[2:], yes,
				cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr(),
			)
		},
	}
	// Flags before <name> belong to blitz plugin run; flags after <name> pass
	// through directly to the plugin micro-CLI without requiring "--".
	cmd.Flags().SetInterspersed(false)
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Apply staged workspace diff without asking (only when the plugin is already trusted)")
	cmd.Flags().StringArrayVar(&pluginDirs, "plugin-dir", nil, "Load a plugin from this directory for this run (repeatable)")
	return cmd
}

func printCLIPluginHelp(b api.ExtensionBackend, name string, out io.Writer) error {
	for _, p := range b.Plugins() {
		if p.Name == name {
			tui.PrintPluginCLIHelp(out, p)
			return nil
		}
	}
	return withCode(exitUsage, fmt.Errorf("%w: %s", api.ErrPluginNotFound, name))
}

func executePluginCLI(ctx context.Context, b api.ExtensionBackend, name, subcmd string, cmdArgs []string, yes bool, in io.Reader, out, errOut io.Writer) error {
	inReq := api.RunPluginCommandInput{Plugin: name, Command: subcmd, Args: cmdArgs}
	res, wasAlreadyTrusted, err := runOrTrustPlugin(ctx, b, inReq, in, out)
	if err != nil {
		if res != nil {
			printCLIPluginOutput(res, out, errOut)
		}
		return mapPluginRunErr(err)
	}
	if res == nil {
		return nil
	}
	if res.Staged && res.ApplyToken != "" {
		if err := handleCLIPluginDiff(ctx, b, res, yes && wasAlreadyTrusted, in, out); err != nil {
			return err
		}
	}
	return finishCLIPluginRun(res, name, subcmd, out, errOut)
}

func runOrTrustPlugin(ctx context.Context, b api.ExtensionBackend, inReq api.RunPluginCommandInput, in io.Reader, out io.Writer) (*api.RunPluginCommandResult, bool, error) {
	res, err := b.RunPluginCommand(ctx, inReq)
	if res == nil || !res.NeedsTrust {
		return res, true, err
	}
	if err := handleCLIPluginTrust(b, res.Review, inReq.Plugin, in, out); err != nil {
		return nil, false, err
	}
	res, err = b.RunPluginCommand(ctx, inReq)
	return res, false, err
}

func finishCLIPluginRun(res *api.RunPluginCommandResult, name, subcmd string, out, errOut io.Writer) error {
	printCLIPluginOutput(res, out, errOut)
	if res.ReloadSummary != "" {
		fmt.Fprintln(out, i18n.T("plugin.reloaded", "summary", res.ReloadSummary))
	}
	if res.NextPrompt != "" {
		fmt.Fprintln(out, i18n.T("plugin.next_prompt", "prompt", res.NextPrompt))
	}
	if res.TimedOut {
		return withCode(exitFailure, fmt.Errorf("plugin %s %s timed out", name, subcmd))
	}
	if res.ExitCode != 0 {
		return withCode(res.ExitCode, fmt.Errorf("plugin %s %s exited with status %d", name, subcmd, res.ExitCode))
	}
	return nil
}

func handleCLIPluginTrust(b api.ExtensionBackend, rev *api.PluginReview, name string, in io.Reader, out io.Writer) error {
	tui.PrintPluginReview(out, rev)
	fmt.Fprintln(out)
	if isNonTTY(in) {
		return withCode(exitUsage, fmt.Errorf("%w: %s (run 'blitz plugin trust %s' first)", api.ErrPluginNotTrusted, name, name))
	}
	fmt.Fprint(out, i18n.T("plugin.trust_prompt", "name", name))
	line, _ := readLine(in)
	if !isYesAnswer(line) {
		fmt.Fprintln(out, i18n.T("plugin.trust_declined", "name", name))
		return withCode(exitFailure, fmt.Errorf("%w: %s", api.ErrPluginNotTrusted, name))
	}
	target, hash := name, ""
	if rev != nil {
		if rev.Name != "" {
			target = rev.Name
		}
		hash = rev.Hash
	}
	if err := b.TrustPlugin(target, hash); err != nil {
		return err
	}
	fmt.Fprintln(out, i18n.T("plugin.trusted", "name", target))
	return nil
}

func handleCLIPluginDiff(ctx context.Context, b api.ExtensionBackend, res *api.RunPluginCommandResult, autoApply bool, in io.Reader, out io.Writer) error {
	if len(res.Changed) > 0 {
		fmt.Fprintln(out, i18n.T("plugin.diff_changed", "count", len(res.Changed), "files", strings.Join(res.Changed, ", ")))
	}
	if len(res.Deleted) > 0 {
		fmt.Fprintln(out, i18n.T("plugin.diff_deleted", "count", len(res.Deleted), "files", strings.Join(res.Deleted, ", ")))
	}
	if res.Diff != "" {
		rendered, _ := tui.RenderDiff(res.Diff, 0)
		fmt.Fprint(out, rendered)
	}
	apply := autoApply
	if !apply {
		if isNonTTY(in) {
			_, _ = b.ApplyPluginChanges(ctx, res.ApplyToken, false)
			return withCode(exitUsage, errors.New("not a terminal to confirm workspace changes: pass --yes after trusting the plugin"))
		}
		fmt.Fprint(out, i18n.T("plugin.diff_confirm"))
		line, _ := readLine(in)
		apply = isYesAnswer(line)
	}
	applied, err := b.ApplyPluginChanges(ctx, res.ApplyToken, apply)
	if err != nil {
		return err
	}
	if !applied.Applied {
		fmt.Fprintln(out, i18n.T("plugin.changes_discarded"))
		return nil
	}
	fmt.Fprintln(out, i18n.T("plugin.changes_applied", "changed", len(applied.Changed), "deleted", len(applied.Deleted)))
	if applied.ReloadSummary != "" {
		res.ReloadSummary = applied.ReloadSummary
	}
	return nil
}

func printCLIPluginOutput(res *api.RunPluginCommandResult, out, errOut io.Writer) {
	if res.Stdout != "" {
		fmt.Fprint(out, res.Stdout)
		if !strings.HasSuffix(res.Stdout, "\n") {
			fmt.Fprintln(out)
		}
	}
	if res.Stderr != "" {
		fmt.Fprint(errOut, res.Stderr)
		if !strings.HasSuffix(res.Stderr, "\n") {
			fmt.Fprintln(errOut)
		}
	}
	if res.Message != "" && strings.TrimSpace(res.Message) != strings.TrimSpace(res.Stdout) {
		fmt.Fprintln(out, res.Message)
	}
}

func mapPluginRunErr(err error) error {
	switch {
	case errors.Is(err, api.ErrPluginNotFound),
		errors.Is(err, api.ErrPluginNoCLI),
		errors.Is(err, api.ErrPluginCommandNotFound):
		return withCode(exitUsage, err)
	default:
		return err
	}
}

// newPluginTrustCommand is `blitz plugin trust <name> [--revoke] [--yes]`.
// Implements: CLI-07, PLG-52
func newPluginTrustCommand(g *globalFlags, store *plugins.Store) *cobra.Command {
	var revoke, yes bool
	cmd := &cobra.Command{
		Use:   "trust <name>",
		Short: "Review and globally trust (or revoke trust for) an installed plugin",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if orgPluginsOff(g) {
				return api.ErrPluginOrgDisabled
			}
			inst, err := store.Get(args[0])
			if err != nil {
				if errors.Is(err, plugins.ErrNotInstalled) {
					return withCode(exitUsage, err)
				}
				return err
			}
			return runPluginTrust(cmd, g, store, inst, revoke, yes)
		},
	}
	cmd.Flags().BoolVar(&revoke, "revoke", false, "Revoke global trust for this plugin")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Trust without prompting")
	return cmd
}

func runPluginTrust(cmd *cobra.Command, g *globalFlags, store *plugins.Store, inst plugins.Installed, revoke, yes bool) error {
	dir := store.PluginDir(inst)
	trustStore := config.OpenPluginTrust(config.ConfigDir(g.config))
	out := cmd.OutOrStdout()
	if revoke {
		if err := trustStore.Forget(dir); err != nil {
			return err
		}
		withRunningSettings(g, func(s *client.Settings) { _ = s.RevokePluginTrust(cmd.Context(), inst.Name, "") })
		fmt.Fprintln(out, i18n.T("plugin.trust_revoked", "name", inst.Name))
		return nil
	}
	p, liveHash, err := verifyTrustablePlugin(dir, inst)
	if err != nil {
		return err
	}
	rev := buildInstalledPluginReview(p, inst, liveHash, trustStore.Reviewed(dir, liveHash), false, false)
	tui.PrintPluginReview(out, rev)
	fmt.Fprintln(out)
	ok, err := confirmTrustPrompt(cmd.InOrStdin(), out, inst.Name, yes)
	if err != nil || !ok {
		return err
	}
	if err := trustStore.Trust(dir, liveHash); err != nil {
		return err
	}
	withRunningSettings(g, func(s *client.Settings) { _, _ = s.TrustPlugin(cmd.Context(), inst.Name, liveHash, "") })
	fmt.Fprintln(out, i18n.T("plugin.trusted_hash", "name", inst.Name, "hash", liveHash))
	return nil
}

func verifyTrustablePlugin(dir string, inst plugins.Installed) (*plugins.Plugin, string, error) {
	if plugins.HasSymlink(dir) {
		return nil, "", fmt.Errorf("%w: plugin %s contains a symbolic link", api.ErrPluginHashMismatch, inst.Name)
	}
	liveHash, err := plugins.Hash(dir)
	if err != nil {
		return nil, "", err
	}
	if inst.Hash != "" && liveHash != inst.Hash {
		return nil, "", fmt.Errorf("%w: plugin %s files changed since install", api.ErrPluginHashMismatch, inst.Name)
	}
	p, err := plugins.Read(dir)
	if err != nil {
		return nil, "", err
	}
	return p, liveHash, nil
}

func confirmTrustPrompt(in io.Reader, out io.Writer, name string, yes bool) (bool, error) {
	if yes {
		return true, nil
	}
	if isNonTTY(in) {
		return false, withCode(exitUsage, errors.New("not a terminal to confirm trust: add --yes to trust"))
	}
	fmt.Fprint(out, i18n.T("plugin.trust_prompt", "name", name))
	line, _ := readLine(in)
	if !isYesAnswer(line) {
		fmt.Fprintln(out, i18n.T("plugin.trust_declined", "name", name))
		return false, nil
	}
	return true, nil
}

// newPluginConfigCommand is `blitz plugin config <name> [--review-writes=true|false] [--allow-agent-tools=true|false]`.
// Implements: CLI-07, PLG-52, PLG-53, PLG-54
func newPluginConfigCommand(g *globalFlags, store *plugins.Store) *cobra.Command {
	var reviewWrites, allowAgentTools bool
	cmd := &cobra.Command{
		Use:   "config <name>",
		Short: "Show or update per-plugin write review and agent tool preferences",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			var rwPtr, aatPtr *bool
			if cmd.Flags().Changed("review-writes") {
				v := reviewWrites
				rwPtr = &v
			}
			if cmd.Flags().Changed("allow-agent-tools") {
				v := allowAgentTools
				aatPtr = &v
			}
			inst, err := applyPluginConfig(cmd.Context(), g, store, name, rwPtr, aatPtr)
			if err != nil {
				if errors.Is(err, plugins.ErrNotInstalled) {
					return withCode(exitUsage, err)
				}
				return err
			}
			trusted, changed, hasSym, _ := installedTrustState(g, store, inst)
			out := cmd.OutOrStdout()
			fmt.Fprintln(out, i18n.T("plugin.config_state",
				"name", inst.Name,
				"review_writes", tui.PluginBoolLabel(inst.ReviewWritesEnabled()),
				"allow_agent_tools", tui.PluginBoolLabel(inst.AllowAgentTools),
				"trust", tui.PluginTrustLabel(trusted, changed, hasSym),
			))
			if inst.AllowAgentTools && !trusted {
				fmt.Fprintln(out, i18n.T("plugin.config_agent_untrusted_hint", "name", inst.Name))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&reviewWrites, "review-writes", true, "Show and confirm unified diff before applying workspace writes")
	cmd.Flags().BoolVar(&allowAgentTools, "allow-agent-tools", false, "Allow agents to invoke this plugin's CLI commands once trusted")
	return cmd
}

func applyPluginConfig(ctx context.Context, g *globalFlags, store *plugins.Store, name string, rwPtr, aatPtr *bool) (plugins.Installed, error) {
	if rwPtr == nil && aatPtr == nil {
		return store.Get(name)
	}
	inst, err := store.SetPreferences(name, rwPtr, aatPtr)
	if err == nil {
		withRunningSettings(g, func(s *client.Settings) { _, _ = s.SetPluginPreferences(ctx, name, rwPtr, aatPtr) })
	}
	return inst, err
}

func installedTrustState(g *globalFlags, store *plugins.Store, inst plugins.Installed) (trusted, changed, hasSym bool, liveHash string) {
	dir := store.PluginDir(inst)
	hasSym = plugins.HasSymlink(dir)
	var err error
	liveHash, err = plugins.Hash(dir)
	changed = err != nil || (inst.Hash != "" && liveHash != inst.Hash)
	if !hasSym && !changed && liveHash != "" {
		trusted = config.OpenPluginTrust(config.ConfigDir(g.config)).Reviewed(dir, liveHash)
	}
	return trusted, changed, hasSym, liveHash
}

func buildInstalledPluginReview(p *plugins.Plugin, inst plugins.Installed, liveHash string, trusted, changed, hasSym bool) *api.PluginReview {
	rev := &api.PluginReview{
		Name:            p.Name,
		Version:         p.Version,
		Description:     p.Description,
		Author:          p.Author,
		Homepage:        p.Homepage,
		Dir:             p.Dir,
		Source:          inst.Source,
		Hash:            liveHash,
		Trusted:         trusted,
		HashChanged:     changed,
		HasSymlink:      hasSym,
		RunsCode:        p.RunsCode(),
		ReviewWrites:    inst.ReviewWritesEnabled(),
		AllowAgentTools: inst.AllowAgentTools,
		Summary:         p.Summary(),
		Skills:          slices.Clone(p.Skills),
		Commands:        slices.Clone(p.Commands),
		Agents:          slices.Clone(p.Agents),
		Hooks:           p.HookDescriptions(),
		MCPServers:      p.MCPDescriptions(),
	}
	if p.CLI != nil {
		cmds := make([]api.PluginCLICommand, len(p.CLI.Commands))
		for i, c := range p.CLI.Commands {
			cmds[i] = api.PluginCLICommand{
				Name:            c.Name,
				Summary:         c.Summary,
				Usage:           c.Usage,
				WritesWorkspace: c.WritesWorkspace,
				WriteScope:      slices.Clone(c.WriteScope),
				Network:         c.Network,
				ReloadWorkspace: c.ReloadWorkspace,
			}
		}
		rev.CLI = &api.PluginCLI{
			Protocol:     p.CLI.Protocol,
			Runtime:      string(p.CLI.Runtime),
			Entrypoint:   p.CLI.Entrypoint,
			Python:       p.CLI.Python,
			Dependencies: slices.Clone(p.CLI.Dependencies),
			Binary:       p.CLI.Binary,
			Source:       p.CLI.Source,
			Timeout:      p.CLI.Timeout,
			Commands:     cmds,
		}
	}
	return rev
}

// withRunningSettings notifies the running shared daemon (when default config
// is active) so open workspaces immediately reflect trust and preference changes.
func withRunningSettings(g *globalFlags, fn func(*client.Settings)) {
	if g.config != "" {
		return
	}
	if sock := socket.DefaultSocket(); socket.Running(sock) {
		fn(client.AttachSettings(sock))
	}
}
