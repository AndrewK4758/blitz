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
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/retail-cortex/blitz/pkg/acp/bridge"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/socket"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/spf13/cobra"
)

// Implements: CLI-08, ACP-01, ACP-08

type acpOptions struct {
	cwd     string
	logFile string
	verbose bool
	local   bool
}

// newACPCommand is `blitz acp`: a thin stdio Agent Client Protocol (ACP)
// server bridging newline-delimited JSON-RPC 2.0 to blitzd over Connect/gRPC
// (Implements: CLI-08, ACP-01, ACP-08).
func newACPCommand(g *globalFlags) *cobra.Command {
	var opts acpOptions
	cmd := &cobra.Command{
		Use:   "acp",
		Short: "Serve Blitz as an Agent Client Protocol (ACP) agent over stdio",
		Long: "Runs a newline-delimited JSON-RPC 2.0 Agent Client Protocol (ACP) server over\n" +
			"stdin and stdout backed by the local blitzd daemon. All file and shell\n" +
			"operations execute inside blitzd's OS sandbox.\n\n" +
			"stdout is strictly reserved for JSON-RPC frames; diagnostic logs are discarded\n" +
			"by default and may be routed to --log-file or stderr (--verbose).",
		Example: "  blitz acp\n" +
			"  blitz acp --cwd ~/src/app --log-file ~/.blitz/acp.log\n" +
			"  blitz acp --verbose",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runACP(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr(), g, opts)
		},
	}
	cmd.Flags().StringVar(&opts.cwd, "cwd", "", "Default workspace directory when the ACP client omits cwd (default: --dir or current directory)")
	cmd.Flags().StringVar(&opts.logFile, "log-file", "", "Write ACP diagnostic logs to this file instead of discarding them")
	cmd.Flags().BoolVar(&opts.verbose, "verbose", false, "Enable debug diagnostic logging (to stderr unless --log-file is set)")
	cmd.Flags().BoolVar(&opts.local, "local", false, "Run in a private Blitz service of this run's own, even when the shared one is running")
	return cmd
}

// runACP wires stdin/stdout to bridge.Serve against blitzd, keeping stdout
// strictly free of non-JSON-RPC output (Implements: CLI-08, ACP-01, ACP-08).
func runACP(ctx context.Context, in io.Reader, out, errOut io.Writer, g *globalFlags, opts acpOptions) error {
	var dirFlag string
	if g != nil {
		dirFlag = g.dir
	}
	defaultCwd, err := resolveACPCwd(opts.cwd, dirFlag)
	if err != nil {
		return err
	}
	logger, closeLog, err := openACPLogger(opts.logFile, opts.verbose, errOut)
	if err != nil {
		return err
	}
	defer closeLog()

	serveCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	clients, cleanup, err := connectACPDaemon(serveCtx, g, opts.local)
	if err != nil {
		return err
	}
	defer cleanup()

	logger.Info("starting blitz acp", "cwd", defaultCwd, "version", version)
	err = bridge.Serve(serveCtx, in, out, clients, bridge.Options{
		DefaultCwd: defaultCwd,
		Version:    version,
		Logger:     logger,
	})
	if errors.Is(err, context.Canceled) && serveCtx.Err() != nil {
		logger.Info("blitz acp stopped", "reason", "cancelled")
		return nil
	}
	return err
}

// resolveACPCwd resolves the fallback workspace directory (--cwd > --dir >
// os.Getwd) and validates that an explicitly provided path is a directory.
func resolveACPCwd(cwdFlag, dirFlag string) (string, error) {
	flagName := "--cwd"
	raw := strings.TrimSpace(cwdFlag)
	if raw == "" {
		flagName = "--dir"
		raw = strings.TrimSpace(dirFlag)
	}
	if raw == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("resolving working directory: %w", err)
		}
		return filepath.Clean(wd), nil
	}
	abs, err := filepath.Abs(config.ExpandHome(raw))
	if err == nil {
		var info os.FileInfo
		if info, err = os.Stat(abs); err == nil && !info.IsDir() {
			err = fmt.Errorf("%s is not a directory", abs)
		}
	}
	if err != nil {
		return "", withCode(exitUsage, fmt.Errorf("cannot use %s: %w", flagName, err))
	}
	return filepath.Clean(abs), nil
}

// openACPLogger configures diagnostic logging for blitz acp without ever
// writing to stdout (Implements: ACP-08).
func openACPLogger(logFile string, verbose bool, stderr io.Writer) (*slog.Logger, func(), error) {
	level := slog.LevelInfo
	if verbose {
		level = slog.LevelDebug
	}
	if p := strings.TrimSpace(logFile); p != "" {
		path := config.ExpandHome(p)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, nil, fmt.Errorf("creating --log-file directory: %w", err)
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return nil, nil, fmt.Errorf("opening --log-file: %w", err)
		}
		return slog.New(slog.NewTextHandler(f, &slog.HandlerOptions{Level: level})), func() { _ = f.Close() }, nil
	}
	if verbose {
		if stderr == nil {
			stderr = os.Stderr
		}
		return slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelDebug})), func() {}, nil
	}
	return slog.New(slog.DiscardHandler), func() {}, nil
}

// connectACPDaemon connects to the shared blitzd service, or starts a private
// blitzd instance when --local or --config is supplied (Implements: ACP-01).
func connectACPDaemon(ctx context.Context, g *globalFlags, local bool) (bridge.DaemonClients, func(), error) {
	var cfgDir string
	if g != nil {
		cfgDir = strings.TrimSpace(g.config)
	}
	var (
		sock    string
		err     error
		cleanup = func() {}
	)
	if local || cfgDir != "" {
		sock, err = startPrivate(ctx, serviceOptions{Config: cfgDir})
		if err != nil {
			return bridge.DaemonClients{}, nil, fmt.Errorf("starting a Blitz service for ACP: %w", err)
		}
		cleanup = func() { stopPrivateAt(sock) }
	} else {
		sock, err = ensureService(ctx)
		if err != nil {
			return bridge.DaemonClients{}, nil, err
		}
	}
	httpClient := socket.Client(sock)
	return bridge.DaemonClients{
		Sessions:   pb.NewSessionServiceClient(httpClient, socket.BaseURL),
		Workspaces: pb.NewWorkspaceServiceClient(httpClient, socket.BaseURL),
		Config:     pb.NewConfigServiceClient(httpClient, socket.BaseURL),
	}, cleanup, nil
}
