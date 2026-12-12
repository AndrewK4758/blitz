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
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/retail-cortex/blitz/apps/cli/internal/tui"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/i18n"
	"github.com/retail-cortex/blitz/pkg/plugins"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// newPluginCommand is `blitz plugin`: install, list, enable, disable,
// remove and update plugins, add marketplaces, and import other agents'
// plugins (spec_027_parity PAR-PLG-02..04).
func newPluginCommand(g *globalFlags) *cobra.Command {
	return newPluginCommandWith(g, plugins.Default())
}

// orgPluginsOff reports whether the organization's policy turns off the
// person's own plugins (spec_053_enterprise EN-35): then none loads, and
// listing or installing them says so.
func orgPluginsOff(g *globalFlags) bool {
	cfg, err := config.Load(g.config)
	return err == nil && cfg.Org.PluginsOff()
}

func newPluginCommandWith(g *globalFlags, store *plugins.Store) *cobra.Command {
	cmd := &cobra.Command{Use: "plugin", Aliases: []string{"plugins"}, Short: "Install and manage plugins: skills, commands, agents, hooks and MCP servers"}
	var yes bool

	install := &cobra.Command{
		Use:   "install <dir|file.zip|url|git repo|name[@marketplace]>",
		Short: "Install a plugin, after showing what it adds",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := fetchPlugin(cmd, store, args[0])
			if err != nil {
				return err
			}
			defer st.Discard()
			if err := installStaged(cmd, store, st, yes); err != nil {
				return err
			}
			if orgPluginsOff(g) {
				fmt.Fprintln(cmd.OutOrStdout(), i18n.T("plugin.org_off"))
			}
			return nil
		},
	}
	install.Flags().BoolVarP(&yes, "yes", "y", false, "Install without asking")

	update := &cobra.Command{
		Use:   "update [name…]",
		Short: "Reinstall plugins from where they came from (all without names)",
		RunE: func(cmd *cobra.Command, args []string) error {
			list, err := store.List()
			if err != nil {
				return err
			}
			var errs []error
			for _, i := range list {
				if len(args) > 0 && !slices.Contains(args, i.Name) {
					continue
				}
				st, err := fetchPlugin(cmd, store, i.Source)
				if err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", i.Name, err))
					continue
				}
				if st.Version == i.Version {
					if h, _ := plugins.Hash(st.Dir); h == i.Hash {
						fmt.Fprintln(cmd.OutOrStdout(), i18n.T("plugin.up_to_date", "name", i.Name, "version", i.Version))
						st.Discard()
						continue
					}
				}
				err = installStaged(cmd, store, st, yes)
				st.Discard()
				if err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", i.Name, err))
				}
			}
			for _, a := range args {
				if _, err := store.Get(a); err != nil {
					errs = append(errs, err)
				}
			}
			return errors.Join(errs...)
		},
	}
	update.Flags().BoolVarP(&yes, "yes", "y", false, "Update without asking")

	list := &cobra.Command{
		Use:   "list",
		Short: "List the installed plugins",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			all, err := store.List()
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if orgPluginsOff(g) {
				fmt.Fprintln(out, i18n.T("plugin.org_off"))
			}
			if len(all) == 0 {
				fmt.Fprintln(out, i18n.T("plugin.none"))
				return nil
			}
			// Implements: CLI-07, PLG-52, PLG-53, PLG-54
			for _, i := range all {
				state := i18n.T("plugin.state_enabled")
				if !i.Enabled {
					state = i18n.T("plugin.state_disabled")
				}
				trusted, changed, hasSym, _ := installedTrustState(g, store, i)
				if changed || hasSym {
					state += i18n.T("plugin.state_changed")
				}
				meta := i18n.T("plugin.list_meta",
					"trust", tui.PluginTrustLabel(trusted, changed, hasSym),
					"review_writes", tui.PluginBoolLabel(i.ReviewWritesEnabled()),
					"allow_agent_tools", tui.PluginBoolLabel(i.AllowAgentTools),
				)
				if p, err := plugins.Read(store.PluginDir(i)); err == nil && p.CLI != nil && len(p.CLI.Commands) > 0 {
					cmds := make([]string, len(p.CLI.Commands))
					for idx, c := range p.CLI.Commands {
						cmds[idx] = c.Name
					}
					meta += " " + i18n.T("plugin.list_cli", "commands", strings.Join(cmds, ","))
				}
				fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\n", i.Name, i.Version, state, i.Source, meta)
			}
			return nil
		},
	}

	show := &cobra.Command{
		Use:   "show <name>",
		Short: "Show what an installed plugin adds",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			i, err := store.Get(args[0])
			if err != nil {
				return withCode(exitUsage, err)
			}
			p, err := plugins.Read(store.PluginDir(i))
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			printPlugin(out, p)
			fmt.Fprintf(out, "\n%s\n", i18n.T("plugin.from", "source", i.Source, "hash", i.Hash))
			// Implements: CLI-07, PLG-52, PLG-53, PLG-54
			trusted, changed, hasSym, liveHash := installedTrustState(g, store, i)
			if liveHash == "" {
				liveHash = i.Hash
			}
			rev := buildInstalledPluginReview(p, i, liveHash, trusted, changed, hasSym)
			tui.PrintPluginReview(out, rev)
			return nil
		},
	}

	toggle := func(use, short string, on bool) *cobra.Command {
		return &cobra.Command{
			Use:   use + " <name>",
			Short: short,
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := store.SetEnabled(args[0], on); err != nil {
					if errors.Is(err, plugins.ErrNotInstalled) {
						return withCode(exitUsage, err)
					}
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), i18n.T("plugin."+use+"d", "name", args[0]))
				restartHint(cmd.OutOrStdout())
				return nil
			},
		}
	}
	remove := &cobra.Command{
		Use:     "remove <name>",
		Aliases: []string{"uninstall"},
		Short:   "Remove an installed plugin",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var removedDir string
			if inst, err := store.Get(args[0]); err == nil {
				removedDir = store.PluginDir(inst)
			}
			if err := store.Remove(args[0]); err != nil {
				if errors.Is(err, plugins.ErrNotInstalled) {
					return withCode(exitUsage, err)
				}
				return err
			}
			if removedDir != "" {
				_ = config.OpenPluginTrust(config.ConfigDir(g.config)).Forget(removedDir)
			}
			fmt.Fprintln(cmd.OutOrStdout(), i18n.T("plugin.removed", "name", args[0]))
			restartHint(cmd.OutOrStdout())
			return nil
		},
	}

	market := &cobra.Command{Use: "marketplace", Short: "Add, list and remove plugin marketplaces"}
	market.AddCommand(&cobra.Command{
		Use:   "add <url|git repo|dir>",
		Short: "Add a marketplace: a marketplace.toml listing plugins with their hashes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			m, err := store.AddMarketplace(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintln(out, i18n.T("plugin.market_added", "name", m.Name, "count", len(m.Plugins)))
			for _, e := range m.Plugins {
				fmt.Fprintf(out, "  %s %s\t%s\n", e.Name, e.Version, e.Description)
			}
			fmt.Fprintln(out, i18n.T("plugin.market_install_hint", "name", m.Name))
			return nil
		},
	}, &cobra.Command{
		Use:   "list",
		Short: "List the marketplaces",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			list, err := store.Marketplaces()
			if err != nil {
				return err
			}
			if len(list) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), i18n.T("plugin.market_none"))
			}
			for _, k := range list {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", k.Name, k.URL)
			}
			return nil
		},
	}, &cobra.Command{
		Use:   "remove <name>",
		Short: "Forget a marketplace",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := store.RemoveMarketplace(args[0]); err != nil {
				return withCode(exitUsage, err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), i18n.T("plugin.market_removed", "name", args[0]))
			return nil
		},
	})

	var out string
	importCmd := &cobra.Command{
		Use:   "import claude|gemini <dir>",
		Short: "Convert a Claude Code plugin or a Gemini CLI extension into a Blitz plugin",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			var r *plugins.Report
			var err error
			dst := out
			if dst == "" {
				dst = filepath.Base(filepath.Clean(args[1])) + "-blitz"
			}
			switch args[0] {
			case "claude":
				r, err = plugins.ImportClaude(args[1], dst)
			case "gemini":
				r, err = plugins.ImportGemini(args[1], dst)
			default:
				return withCode(exitUsage, fmt.Errorf("import claude or gemini, not %q", args[0]))
			}
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintln(w, i18n.T("plugin.imported", "name", r.Plugin.Name, "version", r.Plugin.Version, "dir", r.Out))
			for _, a := range r.Added {
				fmt.Fprintf(w, "  + %s\n", a)
			}
			if len(r.Skipped) > 0 {
				fmt.Fprintln(w, i18n.T("plugin.not_converted"))
				for _, s := range r.Skipped {
					fmt.Fprintf(w, "  - %s\n", s)
				}
			}
			fmt.Fprintln(w, i18n.T("plugin.import_hint", "dir", r.Out))
			return nil
		},
	}
	importCmd.Flags().StringVarP(&out, "out", "o", "", "Where to write the plugin (default <dir>-blitz)")

	cmd.AddCommand(install, update, list, show, toggle("enable", "Load a plugin in every workspace", true),
		toggle("disable", "Stop loading a plugin", false), asksBeforeRemove(remove, removeQuestion("remove.plugin")),
		newPluginRunCommand(g), newPluginTrustCommand(g, store), newPluginConfigCommand(g, store),
		market, importCmd)
	return cmd
}

// fetchPlugin gets a plugin by marketplace name, or from a path or URL.
func fetchPlugin(cmd *cobra.Command, store *plugins.Store, src string) (*plugins.Staged, error) {
	st, ok, err := store.FromMarketplace(cmd.Context(), src)
	if ok || err != nil {
		return st, err
	}
	return plugins.Fetch(cmd.Context(), src)
}

// installStaged shows what the plugin adds and installs it once agreed.
func installStaged(cmd *cobra.Command, store *plugins.Store, st *plugins.Staged, yes bool) error {
	out := cmd.OutOrStdout()
	printPlugin(out, st.Plugin)
	if !yes {
		ok, err := confirmPlugin(cmd.InOrStdin(), out, st.RunsCode())
		if err != nil {
			return err
		}
		if !ok {
			fmt.Fprintln(out, i18n.T("plugin.not_installed"))
			return nil
		}
	}
	i, err := store.Install(st)
	if err != nil {
		return err
	}
	key := "plugin.installed"
	if !i.Enabled {
		key = "plugin.installed_disabled"
	}
	fmt.Fprintln(out, i18n.T(key, "name", i.Name, "version", i.Version))
	restartHint(out)
	return nil
}

func printPlugin(out io.Writer, p *plugins.Plugin) {
	fmt.Fprintf(out, "%s %s", p.Name, p.Version)
	if p.Description != "" {
		fmt.Fprintf(out, ": %s", p.Description)
	}
	fmt.Fprintln(out)
	summary := p.Summary()
	if len(summary) == 0 {
		fmt.Fprintln(out, i18n.T("plugin.adds_nothing"))
	}
	for _, s := range summary {
		fmt.Fprintf(out, "  %s\n", s)
	}
}

// confirmPlugin asks before installing; without a terminal it refuses
// (--yes installs anyway).
func confirmPlugin(in io.Reader, out io.Writer, runsCode bool) (bool, error) {
	if f, ok := in.(*os.File); ok && !term.IsTerminal(int(f.Fd())) {
		return false, withCode(exitUsage, errors.New("not a terminal to ask in: add --yes to install"))
	}
	q := i18n.T("plugin.confirm")
	if runsCode {
		q = i18n.T("plugin.confirm_code")
	}
	fmt.Fprint(out, q)
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && line == "" {
		return false, nil
	}
	a := strings.ToLower(strings.TrimSpace(line))
	return a == "y" || a == "yes", nil
}
