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

package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/config"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genai"
)

func assertMissingProfileErrors(t *testing.T, calls map[string]func() error) {
	t.Helper()
	for name, call := range calls {
		t.Run("a profile that's gone: "+name, func(t *testing.T) {
			_, info := errorReason(t, call())
			assert.Equal(t, "NO_BROWSER_PROFILE", info.Reason)
		})
	}
}

// The browser profiles over the API (spec_049_browser_profiles): made,
// chosen for a workspace, given sites, opened in Chrome to sign in,
// cleared and deleted.
func TestBrowserProfilesOverTheAPI(t *testing.T) {
	_, s := serve(t, nil)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	c := pb.NewConfigServiceClient(http.DefaultClient, srv.URL)
	ctx := context.Background()
	ws := t.TempDir()

	_, err := c.CreateBrowserProfile(ctx, connect.NewRequest(&pb.CreateBrowserProfileRequest{Name: "work"}))
	require.NoError(t, err)
	_, err = c.CreateBrowserProfile(ctx, connect.NewRequest(&pb.CreateBrowserProfileRequest{Name: "Not Valid"}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))

	_, err = c.SetWorkspaceBrowserProfile(ctx, connect.NewRequest(&pb.SetWorkspaceBrowserProfileRequest{Workspace: ws, Name: "work"}))
	require.NoError(t, err)
	d, err := c.SetBrowserProfileDomains(ctx, connect.NewRequest(&pb.SetBrowserProfileDomainsRequest{Name: "work", AllowDomains: []string{" Mail.Example.com ", ""}}))
	require.NoError(t, err)
	assert.Equal(t, []string{"mail.example.com"}, d.Msg.Profile.AllowDomains)
	l, err := c.ListBrowserProfiles(ctx, connect.NewRequest(&pb.ListBrowserProfilesRequest{Workspace: ws}))
	require.NoError(t, err)
	require.Len(t, l.Msg.Profiles, 1)
	assert.Equal(t, "work", l.Msg.WorkspaceProfile)
	assert.Equal(t, "ask", l.Msg.Show, "the default")
	assert.Equal(t, "ask", l.Msg.Open, "the default")
	_, err = c.SetConfigValue(ctx, connect.NewRequest(&pb.SetConfigValueRequest{Key: "browser.show", Value: "silent"}))
	require.NoError(t, err)
	_, err = c.SetConfigValue(ctx, connect.NewRequest(&pb.SetConfigValueRequest{Key: "browser.open", Value: "system"}))
	require.NoError(t, err)
	l, err = c.ListBrowserProfiles(ctx, connect.NewRequest(&pb.ListBrowserProfilesRequest{}))
	require.NoError(t, err)
	assert.Equal(t, "silent", l.Msg.Show)
	assert.Equal(t, "system", l.Msg.Open)
	_, err = c.SetConfigValue(ctx, connect.NewRequest(&pb.SetConfigValueRequest{Key: "browser.show", Value: "sometimes"}))
	assert.Error(t, err)
	_, err = c.SetConfigValue(ctx, connect.NewRequest(&pb.SetConfigValueRequest{Key: "browser.open", Value: "elsewhere"}))
	assert.ErrorContains(t, err, "ask, embedded, system")

	// Signing in by hand: the system's browser on the profile's folder.
	chrome := filepath.Join(t.TempDir(), "chromium")
	require.NoError(t, os.WriteFile(chrome, []byte("#!/bin/sh\n"), 0o755))
	t.Setenv("PATH", filepath.Dir(chrome)+string(os.PathListSeparator)+os.Getenv("PATH"))
	var opened []string
	old := openBrowser
	openBrowser = func(path string, args ...string) error { opened = append([]string{path}, args...); return nil }
	t.Cleanup(func() { openBrowser = old })
	o, err := c.OpenBrowserProfile(ctx, connect.NewRequest(&pb.OpenBrowserProfileRequest{Name: "work", Url: "https://mail.example.com/login"}))
	require.NoError(t, err)
	assert.NotEmpty(t, o.Msg.Browser)
	require.NotEmpty(t, opened)
	assert.Contains(t, opened, "https://mail.example.com/login")
	assert.Contains(t, opened[1], filepath.Join("browser", "profiles", "work"))
	_, err = c.OpenBrowserProfile(ctx, connect.NewRequest(&pb.OpenBrowserProfileRequest{Name: "work", Url: "file:///etc/passwd"}))
	require.NoError(t, err)
	assert.Contains(t, opened, "about:blank", "only web pages are opened")

	_, err = c.ClearBrowserProfile(ctx, connect.NewRequest(&pb.ClearBrowserProfileRequest{Name: "work"}))
	require.NoError(t, err)
	_, err = c.DeleteBrowserProfile(ctx, connect.NewRequest(&pb.DeleteBrowserProfileRequest{Name: "work"}))
	require.NoError(t, err)
	l, err = c.ListBrowserProfiles(ctx, connect.NewRequest(&pb.ListBrowserProfilesRequest{Workspace: ws}))
	require.NoError(t, err)
	assert.Empty(t, l.Msg.Profiles)
	assert.Empty(t, l.Msg.WorkspaceProfile)
	assertMissingProfileErrors(t, map[string]func() error{
		"delete": func() error {
			_, err := c.DeleteBrowserProfile(ctx, connect.NewRequest(&pb.DeleteBrowserProfileRequest{Name: "work"}))
			return err
		},
		"open": func() error {
			_, err := c.OpenBrowserProfile(ctx, connect.NewRequest(&pb.OpenBrowserProfileRequest{Name: "work"}))
			return err
		},
		"choose": func() error {
			_, err := c.SetWorkspaceBrowserProfile(ctx, connect.NewRequest(&pb.SetWorkspaceBrowserProfileRequest{Workspace: ws, Name: "work"}))
			return err
		},
	})
}

// Signing in where there's no browser, or one that won't start, says so;
// a profile that's gone can't be cleared or given sites.
func TestBrowserProfilesFailOverTheAPI(t *testing.T) {
	_, s := serve(t, nil)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	c := pb.NewConfigServiceClient(http.DefaultClient, srv.URL)
	ctx := context.Background()
	_, err := c.CreateBrowserProfile(ctx, connect.NewRequest(&pb.CreateBrowserProfileRequest{Name: "work"}))
	require.NoError(t, err)
	open := func() error {
		_, err := c.OpenBrowserProfile(ctx, connect.NewRequest(&pb.OpenBrowserProfileRequest{Name: "work"}))
		return err
	}

	settings := func(toml string) {
		dir := filepath.Join(os.Getenv("HOME"), ".blitz")
		require.NoError(t, os.MkdirAll(dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".env.toml"), []byte(toml), 0o600))
	}

	settings("[[[ not toml")
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(open()), "settings it can't read")
	settings("[browser]\npath = \"" + filepath.Join(t.TempDir(), "no-chrome") + "\"\n")
	_, info := errorReason(t, open())
	assert.Equal(t, "NO_BROWSER", info.Reason)

	chrome := filepath.Join(t.TempDir(), "chrome")
	require.NoError(t, os.WriteFile(chrome, []byte("#!/bin/sh\n"), 0o755))
	settings("[browser]\npath = \"" + chrome + "\"\n")
	old := openBrowser
	openBrowser = func(string, ...string) error { return errors.New("won't start") }
	t.Cleanup(func() { openBrowser = old })
	assert.ErrorContains(t, open(), "won't start")

	_, err = c.DeleteBrowserProfile(ctx, connect.NewRequest(&pb.DeleteBrowserProfileRequest{Name: "work"}))
	require.NoError(t, err)
	assertMissingProfileErrors(t, map[string]func() error{
		"clear": func() error {
			_, err := c.ClearBrowserProfile(ctx, connect.NewRequest(&pb.ClearBrowserProfileRequest{Name: "work"}))
			return err
		},
		"sites": func() error {
			_, err := c.SetBrowserProfileDomains(ctx, connect.NewRequest(&pb.SetBrowserProfileDomainsRequest{Name: "work", AllowDomains: []string{"example.com"}}))
			return err
		},
	})
}

// The window's side of the agent's browser (spec_050_agent_browser): it
// watches until it goes, and a reply for a browser that isn't open, or a
// workspace that isn't one, is an error.
func TestAgentBrowserOverTheAPI(t *testing.T) {
	c, _ := serve(t, nil)
	ws := t.TempDir()
	ctx := context.Background()

	// watch is how the watch ends, whether at the call or the stream.
	watch := func(dir string) error {
		wctx, stop := context.WithTimeout(ctx, 100*time.Millisecond)
		defer stop()
		stream, err := c.workspaces.WatchAgentBrowser(wctx, connect.NewRequest(&pb.WatchAgentBrowserRequest{Workspace: dir}))
		if err != nil {
			return err
		}
		defer stream.Close()
		assert.False(t, stream.Receive(), "nothing asked of it")
		return stream.Err()
	}
	// Opened first, so the watch's short deadline is only the watch's.
	_, err := c.workspaces.ListProcesses(ctx, connect.NewRequest(&pb.ListProcessesRequest{Workspace: ws}))
	require.NoError(t, err)
	// The deadline ends it: the client's error, or the server's clean end
	// when that comes first.
	if werr := watch(ws); werr != nil {
		assert.Equal(t, connect.CodeDeadlineExceeded, connect.CodeOf(werr), "watched until it went: %v", werr)
	}

	_, err = c.workspaces.AgentBrowserReply(ctx, connect.NewRequest(&pb.AgentBrowserReplyRequest{Workspace: ws, BrowserId: "b-1", Closed: true}))
	_, info := errorReason(t, err)
	assert.Equal(t, "NO_AGENT_BROWSER", info.Reason)

	gone := filepath.Join(t.TempDir(), "gone")
	_, err = c.workspaces.AgentBrowserReply(ctx, connect.NewRequest(&pb.AgentBrowserReplyRequest{Workspace: gone, BrowserId: "b-1"}))
	assert.Error(t, err)
	err = watch(gone)
	assert.Error(t, err)
	assert.NotEqual(t, connect.CodeDeadlineExceeded, connect.CodeOf(err), "refused, not watched")
}

func startAgentBrowserWatch(ctx context.Context, client pb.WorkspaceServiceClient, ws string) (<-chan *pb.AgentBrowserCommand, <-chan error) {
	gotCmd := make(chan *pb.AgentBrowserCommand, 4)
	watchErr := make(chan error, 1)
	go func() {
		stream, err := client.WatchAgentBrowser(ctx, connect.NewRequest(&pb.WatchAgentBrowserRequest{Workspace: ws}))
		if err != nil {
			watchErr <- err
			return
		}
		defer stream.Close()
		for stream.Receive() {
			gotCmd <- stream.Msg().Command
		}
		watchErr <- stream.Err()
	}()
	return gotCmd, watchErr
}

func TestAgentBrowserCommandAndReply(t *testing.T) {
	c, _ := serve(t, func(cfg *config.Config) {
		cfg.Web.Enabled = true
		cfg.Browser.Enabled = true
		cfg.Browser.Show = "watch"
		cfg.Browser.Path = filepath.Join(t.TempDir(), "no-chrome")
		cfg.Blitz.AutoApprove = true
	}, &genai.Content{
		Role:  genai.RoleModel,
		Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "browser", Args: map[string]any{"action": "navigate", "url": "https://example.com/"}}}},
	}, text("done"))
	ws := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Ensure workspace is open before starting watch stream, and allow web(example.com).
	sess, err := c.sessions.OpenSession(ctx, connect.NewRequest(&pb.OpenSessionRequest{Workspace: ws}))
	require.NoError(t, err)
	_, err = c.workspaces.AddPermissionRule(ctx, connect.NewRequest(&pb.AddPermissionRuleRequest{
		Workspace: ws,
		Effect:    "allow",
		Rule:      "web(example.com)",
	}))
	require.NoError(t, err)

	wctx, cancelWatch := context.WithCancel(ctx)
	defer cancelWatch()
	gotCmd, watchErr := startAgentBrowserWatch(wctx, c.workspaces, ws)
	time.Sleep(100 * time.Millisecond)

	turnStream, err := c.sessions.RunTurn(ctx, connect.NewRequest(&pb.RunTurnRequest{
		Workspace: ws,
		SessionId: sess.Msg.Session.Id,
		Turn:      &pb.Turn{Text: "open example.com"},
	}))
	require.NoError(t, err)
	turnDone := make(chan error, 1)
	go func() {
		for turnStream.Receive() {
		}
		turnDone <- turnStream.Err()
	}()

	var cmd *pb.AgentBrowserCommand
	select {
	case cmd = <-gotCmd:
	case err := <-turnDone:
		t.Fatalf("turn finished before WatchAgentBrowser command arrived: err=%v", err)
	case <-ctx.Done():
		t.Fatal("timed out waiting for WatchAgentBrowser command")
	}
	assert.Equal(t, "open", cmd.Kind)
	assert.NotEmpty(t, cmd.BrowserId)

	// Acknowledge open, then close the view so AttachTransport fails fast without launching Chrome.
	_, err = c.workspaces.AgentBrowserReply(ctx, connect.NewRequest(&pb.AgentBrowserReplyRequest{
		Workspace: ws,
		BrowserId: cmd.BrowserId,
		Messages:  []string{`{"blitz":"opened"}`},
		Closed:    true,
		Reason:    "closed in test",
	}))
	require.NoError(t, err)

	select {
	case err := <-turnDone:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("timed out waiting for turn to finish")
	}
	cancelWatch()
	<-watchErr
}
