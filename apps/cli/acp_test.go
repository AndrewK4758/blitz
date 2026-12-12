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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Implements: CLI-08, ACP-01, ACP-08

// cliTestACPClient implements acp.Client for blitz acp CLI round-trip tests.
type cliTestACPClient struct {
	mu      sync.Mutex
	updates []acp.SessionNotification
}

var _ acp.Client = (*cliTestACPClient)(nil)

func (c *cliTestACPClient) SessionUpdate(_ context.Context, params acp.SessionNotification) error {
	c.mu.Lock()
	c.updates = append(c.updates, params)
	c.mu.Unlock()
	return nil
}

func (c *cliTestACPClient) RequestPermission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{
		Outcome: acp.NewRequestPermissionOutcomeSelected(acp.PermissionOptionId("allow_once")),
	}, nil
}

func (c *cliTestACPClient) CreateElicitation(context.Context, acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	return acp.CreateElicitationResponse{}, acp.NewMethodNotFound(acp.ClientMethodElicitationCreate)
}

func (c *cliTestACPClient) CompleteElicitation(context.Context, acp.CompleteElicitationNotification) error {
	return nil
}

func (c *cliTestACPClient) ReadTextFile(context.Context, acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, acp.NewMethodNotFound(acp.ClientMethodFsReadTextFile)
}

func (c *cliTestACPClient) WriteTextFile(context.Context, acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, acp.NewMethodNotFound(acp.ClientMethodFsWriteTextFile)
}

func (c *cliTestACPClient) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalCreate)
}

func (c *cliTestACPClient) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalKill)
}

func (c *cliTestACPClient) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalOutput)
}

func (c *cliTestACPClient) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalRelease)
}

func (c *cliTestACPClient) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalWaitForExit)
}

func (c *cliTestACPClient) collectedAgentText() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var sb strings.Builder
	for _, u := range c.updates {
		if u.Update.AgentMessageChunk != nil && u.Update.AgentMessageChunk.Content.Text != nil {
			sb.WriteString(u.Update.AgentMessageChunk.Content.Text.Text)
		}
	}
	return sb.String()
}

// assertStrictNDJSONRPC verifies that every non-empty line written to stdout is
// a valid JSON-RPC 2.0 object, proving zero stray banners/notices/logs leaked
// onto stdout (Implements: ACP-08).
func assertStrictNDJSONRPC(t *testing.T, raw string) {
	t.Helper()
	scanner := bufio.NewScanner(strings.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lines := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		require.NotEmpty(t, line, "blank line leaked to ACP stdout")
		var msg map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &msg), "non-JSON line leaked to ACP stdout: %q", line)
		assert.Equal(t, "2.0", msg["jsonrpc"], "non-JSON-RPC 2.0 frame on ACP stdout: %q", line)
		lines++
	}
	require.NoError(t, scanner.Err())
	assert.Greater(t, lines, 0, "expected at least one JSON-RPC frame on stdout")
}

// TestACPCommandRegistrationAndHelpGroup verifies CLI registration, help group
// assignment, flag definitions, and argument validation (Implements: CLI-08, ACP-01).
func TestACPCommandRegistrationAndHelpGroup(t *testing.T) {
	root := newRootCommand()
	cmd, _, err := root.Find([]string{"acp"})
	require.NoError(t, err)
	require.NotNil(t, cmd)
	assert.Equal(t, "acp", cmd.Name())
	assert.Equal(t, "run", cmd.GroupID)

	for _, flagName := range []string{"cwd", "log-file", "verbose", "local"} {
		assert.NotNil(t, cmd.Flags().Lookup(flagName), "missing --%s flag", flagName)
	}

	rootHelp := helpOf(t)
	runSection := rootHelp[strings.Index(rootHelp, "Runs and sessions:"):]
	runSection = runSection[:strings.Index(runSection, "\n\n")]
	assert.Contains(t, runSection, "acp")

	acpHelp := helpOf(t, "acp")
	assert.Contains(t, acpHelp, "--cwd")
	assert.Contains(t, acpHelp, "--log-file")
	assert.Contains(t, acpHelp, "--verbose")
	assert.Contains(t, acpHelp, "--local")

	_, err = runCLI(t, "acp", "unexpected-arg")
	require.Error(t, err)
}

// TestResolveACPCwd verifies fallback order (--cwd > --dir > os.Getwd) and
// validation errors for invalid paths (Implements: CLI-08, ACP-01).
func TestResolveACPCwd(t *testing.T) {
	cwdDir := t.TempDir()
	flagDir := t.TempDir()
	regularFile := filepath.Join(t.TempDir(), "not-a-dir.txt")
	require.NoError(t, os.WriteFile(regularFile, []byte("x"), 0o600))
	procWD, err := os.Getwd()
	require.NoError(t, err)

	okCases := []struct {
		name    string
		cwdFlag string
		dirFlag string
		want    string
	}{
		{name: "explicit cwd wins over dir", cwdFlag: cwdDir, dirFlag: flagDir, want: filepath.Clean(cwdDir)},
		{name: "dir fallback when cwd empty", cwdFlag: "", dirFlag: flagDir, want: filepath.Clean(flagDir)},
		{name: "process wd when both empty", cwdFlag: "", dirFlag: "", want: filepath.Clean(procWD)},
	}
	for _, tc := range okCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveACPCwd(tc.cwdFlag, tc.dirFlag)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}

	errCases := []struct {
		name    string
		cwdFlag string
		dirFlag string
		wantErr string
	}{
		{name: "missing cwd", cwdFlag: filepath.Join(t.TempDir(), "missing"), wantErr: "--cwd"},
		{name: "file as cwd", cwdFlag: regularFile, wantErr: "not a directory"},
		{name: "missing dir fallback", dirFlag: filepath.Join(t.TempDir(), "missing"), wantErr: "--dir"},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := resolveACPCwd(tc.cwdFlag, tc.dirFlag)
			require.Error(t, err)
			assert.Equal(t, exitUsage, exitCodeFor(err))
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

// TestOpenACPLogger verifies diagnostic log routing: discard by default,
// stderr when verbose, and appendable file when --log-file is set (Implements: ACP-08).
func TestOpenACPLogger(t *testing.T) {
	t.Run("default discard writes nothing to stderr", func(t *testing.T) {
		var stderr bytes.Buffer
		logger, closeFn, err := openACPLogger("", false, &stderr)
		require.NoError(t, err)
		logger.Info("ignored message")
		closeFn()
		assert.Empty(t, stderr.String())
	})

	t.Run("verbose routes debug logs to stderr", func(t *testing.T) {
		var stderr bytes.Buffer
		logger, closeFn, err := openACPLogger("", true, &stderr)
		require.NoError(t, err)
		logger.Debug("debug-event", "key", "val")
		closeFn()
		assert.Contains(t, stderr.String(), "debug-event")
		assert.Contains(t, stderr.String(), "key=val")
	})

	t.Run("verbose nil stderr defaults cleanly", func(t *testing.T) {
		logger, closeFn, err := openACPLogger("", true, nil)
		require.NoError(t, err)
		require.NotNil(t, logger)
		closeFn()
	})

	t.Run("log-file creates parent directory and writes logs", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "nested", "acp.log")
		var stderr bytes.Buffer
		logger, closeFn, err := openACPLogger(logPath, true, &stderr)
		require.NoError(t, err)
		logger.Debug("file-debug-entry", "ok", true)
		closeFn()
		assert.Empty(t, stderr.String())
		data, err := os.ReadFile(logPath)
		require.NoError(t, err)
		assert.Contains(t, string(data), "file-debug-entry")
	})

	t.Run("unwritable log-file directory returns error", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "blocker")
		require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))
		_, _, err := openACPLogger(filepath.Join(blocker, "acp.log"), false, nil)
		require.Error(t, err)
	})
}

// TestConnectACPDaemonSelection verifies shared blitzd selection by default
// and private blitzd selection (with cleanup) when --local or --config is set
// (Implements: CLI-08, ACP-01).
func TestConnectACPDaemonSelection(t *testing.T) {
	t.Run("shared daemon by default", func(t *testing.T) {
		isolate(t)
		sock := startService(t)
		clients, cleanup, err := connectACPDaemon(context.Background(), &globalFlags{}, false)
		require.NoError(t, err)
		defer cleanup()
		assert.NotNil(t, clients.Sessions)
		assert.NotNil(t, clients.Workspaces)
		assert.NotNil(t, clients.Config)
		assert.NotEmpty(t, sock)
	})

	t.Run("local flag starts private daemon and stops on cleanup", func(t *testing.T) {
		isolate(t)
		var gotOpts serviceOptions
		var stopped bool
		fakeSock := filepath.Join(t.TempDir(), "private.sock")
		startPrivate = func(_ context.Context, o serviceOptions) (string, error) {
			gotOpts = o
			keepPrivate(fakeSock, func() { stopped = true })
			return fakeSock, nil
		}
		clients, cleanup, err := connectACPDaemon(context.Background(), &globalFlags{}, true)
		require.NoError(t, err)
		assert.NotNil(t, clients.Sessions)
		assert.Empty(t, gotOpts.Config)
		cleanup()
		assert.True(t, stopped, "private daemon must stop on cleanup")
	})

	t.Run("config flag starts private daemon with config path", func(t *testing.T) {
		isolate(t)
		var gotOpts serviceOptions
		var stopped bool
		fakeSock := filepath.Join(t.TempDir(), "cfg-private.sock")
		startPrivate = func(_ context.Context, o serviceOptions) (string, error) {
			gotOpts = o
			keepPrivate(fakeSock, func() { stopped = true })
			return fakeSock, nil
		}
		cfgDir := t.TempDir()
		_, cleanup, err := connectACPDaemon(context.Background(), &globalFlags{config: cfgDir}, false)
		require.NoError(t, err)
		assert.Equal(t, cfgDir, gotOpts.Config)
		cleanup()
		assert.True(t, stopped, "private daemon must stop on cleanup")
	})

	t.Run("private daemon error propagates", func(t *testing.T) {
		isolate(t)
		startPrivate = func(context.Context, serviceOptions) (string, error) {
			return "", errors.New("boom-private")
		}
		_, _, err := connectACPDaemon(context.Background(), &globalFlags{}, true)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "boom-private")
	})

	t.Run("shared daemon error propagates", func(t *testing.T) {
		isolate(t)
		startShared = func(context.Context, string) error {
			return errors.New("boom-shared")
		}
		_, _, err := connectACPDaemon(context.Background(), &globalFlags{}, false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "boom-shared")
	})
}

// TestACPEndToEndStdioRoundTrip runs `blitz acp` over stdio pipes against a
// live in-process blitzd Unix socket, verifying initialize + session/new +
// session/prompt, --cwd fallback, --log-file diagnostics, strict NDJSON stdout
// hygiene, and clean EOF shutdown (Implements: CLI-08, ACP-01, ACP-08).
func TestACPEndToEndStdioRoundTrip(t *testing.T) {
	newControlledModel(t, isolate(t))
	startService(t)
	ws := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "logs", "acp.log")

	c2aR, c2aW := io.Pipe()
	a2cR, a2cW := io.Pipe()
	var stdoutCapture, stderrCapture syncBuffer

	root := newRootCommand()
	root.SetIn(c2aR)
	root.SetOut(io.MultiWriter(a2cW, &stdoutCapture))
	root.SetErr(&stderrCapture)
	root.SetArgs([]string{"acp", "--cwd", ws, "--log-file", logPath, "--verbose"})

	execDone := make(chan error, 1)
	go func() {
		execDone <- root.Execute()
	}()

	tc := &cliTestACPClient{}
	clientConn := acp.NewClientSideConnection(tc, c2aW, a2cR)

	t.Cleanup(func() {
		_ = c2aW.Close()
		_ = a2cW.Close()
		_ = c2aR.Close()
		_ = a2cR.Close()
		<-clientConn.Done()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 1. Initialize handshake.
	initResp, err := clientConn.Initialize(ctx, acp.InitializeRequest{
		ProtocolVersion: acp.ProtocolVersionNumber,
		ClientInfo:      &acp.Implementation{Name: "cli-test", Version: "1.0.0"},
	})
	require.NoError(t, err)
	assert.Equal(t, acp.ProtocolVersion(acp.ProtocolVersionNumber), initResp.ProtocolVersion)
	require.NotNil(t, initResp.AgentInfo)
	assert.Equal(t, "blitz", initResp.AgentInfo.Name)

	// 2. session/new with explicit workspace cwd (and verify session created).
	sessResp, err := clientConn.NewSession(ctx, acp.NewSessionRequest{
		Cwd:        ws,
		McpServers: []acp.McpServer{},
	})
	require.NoError(t, err)
	require.NotEmpty(t, sessResp.SessionId)

	// 3. session/prompt round-trip against blitzd controlled model.
	promptResp, err := clientConn.Prompt(ctx, acp.PromptRequest{
		SessionId: sessResp.SessionId,
		Prompt:    []acp.ContentBlock{acp.TextBlock("hello from acp cli test")},
	})
	require.NoError(t, err)
	assert.Equal(t, acp.StopReasonEndTurn, promptResp.StopReason)
	assert.Contains(t, tc.collectedAgentText(), "done")

	// 4. Close client stdin (EOF) and verify clean shutdown.
	require.NoError(t, c2aW.Close())
	select {
	case err := <-execDone:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("blitz acp did not exit on stdin EOF")
	}
	_ = a2cW.Close()
	<-clientConn.Done()

	// 5. Verify zero stray stdout pollution, empty stderr, and populated log file.
	assertStrictNDJSONRPC(t, stdoutCapture.String())
	assert.Empty(t, stderrCapture.String(), "logs must go to --log-file, not stderr")
	logBytes, err := os.ReadFile(logPath)
	require.NoError(t, err)
	assert.Contains(t, string(logBytes), "starting blitz acp")
}

// TestACPSignalContextShutdown verifies clean shutdown when the command context
// is cancelled (modeling SIGINT/SIGTERM) and confirms --verbose routes logs
// strictly to stderr rather than stdout (Implements: CLI-08, ACP-01, ACP-08).
func TestACPSignalContextShutdown(t *testing.T) {
	newControlledModel(t, isolate(t))
	startService(t)
	ws := t.TempDir()

	c2aR, c2aW := io.Pipe()
	a2cR, a2cW := io.Pipe()
	var stdoutCapture, stderrCapture syncBuffer

	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()

	root := newRootCommand()
	root.SetIn(c2aR)
	root.SetOut(io.MultiWriter(a2cW, &stdoutCapture))
	root.SetErr(&stderrCapture)
	root.SetArgs([]string{"acp", "--cwd", ws, "--verbose"})

	execDone := make(chan error, 1)
	go func() {
		execDone <- root.ExecuteContext(runCtx)
	}()

	tc := &cliTestACPClient{}
	clientConn := acp.NewClientSideConnection(tc, c2aW, a2cR)

	t.Cleanup(func() {
		cancelRun()
		_ = c2aW.Close()
		_ = a2cW.Close()
		_ = c2aR.Close()
		_ = a2cR.Close()
		<-clientConn.Done()
	})

	callCtx, cancelCall := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelCall()

	initResp, err := clientConn.Initialize(callCtx, acp.InitializeRequest{
		ProtocolVersion: acp.ProtocolVersionNumber,
	})
	require.NoError(t, err)
	assert.Equal(t, acp.ProtocolVersion(acp.ProtocolVersionNumber), initResp.ProtocolVersion)

	// Trigger signal/context cancellation and ensure clean nil exit.
	cancelRun()
	select {
	case err := <-execDone:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("blitz acp did not stop on context cancellation")
	}
	_ = c2aW.Close()
	_ = a2cW.Close()
	<-clientConn.Done()

	assertStrictNDJSONRPC(t, stdoutCapture.String())
	assert.Contains(t, stderrCapture.String(), "starting blitz acp")
	assert.Contains(t, stderrCapture.String(), "blitz acp stopped")
}

// TestACPRunErrors verifies usage and initialization error paths in runACP
// (Implements: CLI-08, ACP-08).
func TestACPRunErrors(t *testing.T) {
	t.Run("invalid cwd returns exitUsage", func(t *testing.T) {
		err := runACP(context.Background(), strings.NewReader(""), io.Discard, io.Discard, &globalFlags{}, acpOptions{
			cwd: filepath.Join(t.TempDir(), "does-not-exist"),
		})
		require.Error(t, err)
		assert.Equal(t, exitUsage, exitCodeFor(err))
	})

	t.Run("unwritable log-file returns error", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "file")
		require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))
		err := runACP(context.Background(), strings.NewReader(""), io.Discard, io.Discard, &globalFlags{}, acpOptions{
			cwd:     t.TempDir(),
			logFile: filepath.Join(blocker, "acp.log"),
		})
		require.Error(t, err)
	})

	t.Run("daemon connection failure returns error", func(t *testing.T) {
		isolate(t)
		startShared = func(context.Context, string) error {
			return errors.New("daemon unavailable")
		}
		err := runACP(context.Background(), strings.NewReader(""), io.Discard, io.Discard, &globalFlags{}, acpOptions{
			cwd: t.TempDir(),
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "daemon unavailable")
	})
}
