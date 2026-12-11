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
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/retail-cortex/blitz/pkg/client"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/i18n"
	"github.com/retail-cortex/blitz/pkg/socket"
	"github.com/spf13/cobra"
)

// externalDirsSocket returns the daemon socket path when CLI external-dir
// operations should talk to a running blitzd instead of editing files offline.
var externalDirsSocket = func(g *globalFlags) (string, bool) {
	sock := socket.DefaultSocket()
	if g.config == "" && socket.Running(sock) {
		return sock, true
	}
	return "", false
}

// externalDirsCommand is `blitz config external-dirs`: inspect, add, switch
// mode on, and remove external sandbox directories for a workspace (-d/--dir,
// defaulting to the current folder).
func externalDirsCommand(g *globalFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "external-dirs",
		Short: "Manage external directories outside the workspace root",
	}

	var asJSON bool
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List configured external directories for the workspace",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ws, err := workspaceDir(g)
			if err != nil {
				return err
			}
			res, err := listExternalDirsAction(cmd.Context(), g, ws)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(res)
			}
			if len(res.Dirs) == 0 {
				fmt.Fprintln(out, i18n.T("config.external_dirs.none"))
			} else {
				for _, d := range res.Dirs {
					ctxLabel := "context"
					if !d.IncludeContext {
						ctxLabel = "files-only"
					}
					fmt.Fprintf(out, "  %-4s  %-9s  %-10s  %s\n", d.Mode, d.Scope, ctxLabel, d.Path)
				}
			}
			if res.NeedsReopen {
				fmt.Fprintln(out, i18n.T("config.external_dirs.needs_reopen"))
			}
			for _, w := range res.SandboxWarnings {
				fmt.Fprintln(out, i18n.T("config.external_dirs.warning", "warning", w))
			}
			return nil
		},
	}
	listCmd.Flags().BoolVar(&asJSON, "json", false, "Print JSON")

	var addMode string
	var filesOnly bool
	addCmd := &cobra.Command{
		Use:   "add <path>",
		Short: "Add an external directory to the workspace's settings",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			mode, err := parseExternalDirMode(addMode)
			if err != nil {
				return withCode(exitUsage, err)
			}
			ws, err := workspaceDir(g)
			if err != nil {
				return err
			}
			includeContext := !filesOnly
			res, err := addExternalDirAction(cmd.Context(), g, ws, args[0], mode, includeContext)
			if err != nil {
				return err
			}
			msgKey := "config.external_dirs.added"
			if filesOnly {
				msgKey = "config.external_dirs.added_files_only"
			}
			printExternalDirMutation(cmd, res, i18n.T(msgKey, "path", args[0], "mode", string(mode)))
			return nil
		},
	}
	addCmd.Flags().StringVar(&addMode, "mode", string(config.ModeReadOnly), "Access mode (ro or rw)")
	addCmd.Flags().BoolVar(&filesOnly, "files-only", false, "Mount for file access only without automatic context discovery")

	setModeCmd := &cobra.Command{
		Use:   "set-mode <path> <ro|rw>",
		Short: "Change a workspace external directory between ro and rw",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			mode, err := parseExternalDirMode(args[1])
			if err != nil {
				return withCode(exitUsage, err)
			}
			ws, err := workspaceDir(g)
			if err != nil {
				return err
			}
			res, err := updateExternalDirAction(cmd.Context(), g, ws, args[0], mode, nil)
			if err != nil {
				return err
			}
			printExternalDirMutation(cmd, res, i18n.T("config.external_dirs.mode_updated", "path", args[0], "mode", string(mode)))
			return nil
		},
	}

	setContextCmd := &cobra.Command{
		Use:   "set-context <path> <true|false>",
		Short: "Enable or disable automatic context discovery for an external directory",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			inc, err := parseExternalDirContextFlag(args[1])
			if err != nil {
				return withCode(exitUsage, err)
			}
			ws, err := workspaceDir(g)
			if err != nil {
				return err
			}
			res, err := updateExternalDirAction(cmd.Context(), g, ws, args[0], "", &inc)
			if err != nil {
				return err
			}
			state := i18n.T("config.external_dirs.state_context")
			if !inc {
				state = i18n.T("config.external_dirs.state_files_only")
			}
			printExternalDirMutation(cmd, res, i18n.T("config.external_dirs.context_updated", "path", args[0], "state", state))
			return nil
		},
	}

	removeCmd := &cobra.Command{
		Use:   "remove <path>",
		Short: "Remove an external directory from the workspace's settings",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ws, err := workspaceDir(g)
			if err != nil {
				return err
			}
			res, err := removeExternalDirAction(cmd.Context(), g, ws, args[0])
			if err != nil {
				return err
			}
			printExternalDirMutation(cmd, res, i18n.T("config.external_dirs.removed", "path", args[0]))
			return nil
		},
	}

	cmd.AddCommand(listCmd, addCmd, setModeCmd, setContextCmd, removeCmd)
	return cmd
}

func parseExternalDirContextFlag(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, errors.New(i18n.T("config.external_dirs.bad_context", "value", raw))
	}
}

func parseExternalDirMode(raw string) (config.ExternalDirMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ro", "read-only", "readonly":
		return config.ModeReadOnly, nil
	case "rw", "read-write", "readwrite":
		return config.ModeReadWrite, nil
	default:
		return "", errors.New(i18n.T("config.external_dirs.bad_mode", "mode", raw))
	}
}

func printExternalDirMutation(cmd *cobra.Command, res client.ExternalDirMutation, summary string) {
	out := cmd.OutOrStdout()
	fmt.Fprintln(out, summary)
	if res.Reopened {
		fmt.Fprintln(out, i18n.T("config.external_dirs.reopened"))
	} else if res.NeedsReopen {
		fmt.Fprintln(out, i18n.T("config.external_dirs.needs_reopen"))
	}
}

func listExternalDirsAction(ctx context.Context, g *globalFlags, ws string) (client.ExternalDirsList, error) {
	if sock, ok := externalDirsSocket(g); ok {
		res, err := client.ListExternalDirs(ctx, sock, ws)
		if err != nil {
			return client.ExternalDirsList{}, errors.New(errorText(err, false))
		}
		return res, nil
	}
	entries, err := config.EffectiveExternalDirs(g.config, ws)
	if err != nil {
		return client.ExternalDirsList{}, err
	}
	return client.ExternalDirsList{Dirs: externalDirsFromConfig(entries)}, nil
}

func addExternalDirAction(ctx context.Context, g *globalFlags, ws, target string, mode config.ExternalDirMode, includeContext bool) (client.ExternalDirMutation, error) {
	if sock, ok := externalDirsSocket(g); ok {
		res, err := client.AddExternalDirWithContext(ctx, sock, ws, target, mode, includeContext)
		if err != nil {
			return client.ExternalDirMutation{}, errors.New(errorText(err, false))
		}
		return res, nil
	}
	if _, _, err := config.AddExternalDirWithContext(g.config, ws, target, mode, includeContext); err != nil {
		return client.ExternalDirMutation{}, err
	}
	entries, err := config.EffectiveExternalDirs(g.config, ws)
	if err != nil {
		return client.ExternalDirMutation{}, err
	}
	return client.ExternalDirMutation{Dirs: externalDirsFromConfig(entries)}, nil
}

func updateExternalDirAction(ctx context.Context, g *globalFlags, ws, target string, mode config.ExternalDirMode, includeContext *bool) (client.ExternalDirMutation, error) {
	if sock, ok := externalDirsSocket(g); ok {
		res, err := client.UpdateExternalDirWithOptions(ctx, sock, ws, target, mode, includeContext)
		if err != nil {
			return client.ExternalDirMutation{}, errors.New(errorText(err, false))
		}
		return res, nil
	}
	if _, _, err := config.UpdateExternalDirWithOptions(g.config, ws, target, config.ExternalDirUpdate{Mode: mode, IncludeContext: includeContext}); err != nil {
		return client.ExternalDirMutation{}, err
	}
	entries, err := config.EffectiveExternalDirs(g.config, ws)
	if err != nil {
		return client.ExternalDirMutation{}, err
	}
	return client.ExternalDirMutation{Dirs: externalDirsFromConfig(entries)}, nil
}

func removeExternalDirAction(ctx context.Context, g *globalFlags, ws, target string) (client.ExternalDirMutation, error) {
	if sock, ok := externalDirsSocket(g); ok {
		res, err := client.RemoveExternalDir(ctx, sock, ws, target)
		if err != nil {
			return client.ExternalDirMutation{}, errors.New(errorText(err, false))
		}
		return res, nil
	}
	if _, _, err := config.RemoveExternalDir(g.config, ws, target); err != nil {
		return client.ExternalDirMutation{}, err
	}
	entries, err := config.EffectiveExternalDirs(g.config, ws)
	if err != nil {
		return client.ExternalDirMutation{}, err
	}
	return client.ExternalDirMutation{Dirs: externalDirsFromConfig(entries)}, nil
}

func externalDirsFromConfig(entries []config.ExternalDirEntry) []client.ExternalDir {
	out := make([]client.ExternalDir, 0, len(entries))
	for _, e := range entries {
		out = append(out, client.ExternalDir{
			Path:           e.Path,
			Mode:           e.Mode,
			Scope:          e.Scope,
			IncludeContext: e.IncludeContext,
		})
	}
	return out
}
