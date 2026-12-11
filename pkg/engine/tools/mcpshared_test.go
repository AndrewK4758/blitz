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
	"errors"
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// helperConfig is the helper stdio server (TestMCPHelperServer) as
// configured where scope says.
func helperConfig(scope string) config.MCPServerConfig {
	return config.MCPServerConfig{
		Name:    "helper",
		Command: os.Args[0],
		Args:    []string{"-test.run=^TestMCPHelperServer$"},
		Env:     map[string]string{"BLITZ_MCP_HELPER": "1", "TEST_TOTAL_SHARDS": "1", "TEST_SHARD_INDEX": "0"},
		Scope:   scope,
	}
}

// testShared shares global servers between the managers a test makes,
// running them unsandboxed.
func testShared(key string) *sharedMCPEnv {
	return &sharedMCPEnv{key: key, build: func() (*ExecEnv, error) { return nil, nil }}
}

// sharedManager is a manager of cfgs sharing as shared does, closed with
// the test (unless the test closes it first).
func sharedManager(t *testing.T, shared *sharedMCPEnv, cfgs ...config.MCPServerConfig) *MCPManager {
	t.Helper()
	m, err := newMCPManager(cfgs, nil, shared, nil)
	require.NoError(t, err)
	t.Cleanup(m.Close)
	return m
}

var fromPID = regexp.MustCompile(`from (\d+)`)

// echoPID calls m's helper's echo tool, listing its tools first as a turn
// does, and is the PID of the process that answered.
func echoPID(t *testing.T, m *MCPManager) int {
	t.Helper()
	tl, err := m.Toolsets()[0].Tools(createTestToolContext())
	require.NoError(t, err)
	for _, x := range tl {
		if x.Name() == "echo" {
			out, err := echoText(t, x.(runnerTool))
			require.NoError(t, err)
			match := fromPID.FindStringSubmatch(out)
			require.NotNil(t, match, out)
			pid, _ := strconv.Atoi(match[1])
			return pid
		}
	}
	t.Fatalf("no echo tool in %v", toolNames(tl))
	return 0
}

// gone waits for process pid to have ended and been reaped.
func gone(t *testing.T, pid int, why string) {
	t.Helper()
	require.Eventually(t, func() bool { return !running(pid) }, 30*time.Second, 20*time.Millisecond, why)
}

// A global server runs once for every workspace's manager, and stops when
// the last of them closes.
func TestGlobalMCPServerIsShared(t *testing.T) {
	shared := testShared(t.Name())
	a := sharedManager(t, shared, helperConfig(config.MCPScopeGlobal))
	b := sharedManager(t, shared, helperConfig(config.MCPScopeGlobal))
	assert.Same(t, a.list()[0], b.list()[0], "one server for both")

	pid := echoPID(t, a)
	assert.Equal(t, pid, echoPID(t, b), "the other workspace uses the same process")

	a.Close()
	assert.True(t, running(pid), "still used by b")
	assert.Equal(t, pid, echoPID(t, b))

	b.Close()
	gone(t, pid, "the last workspace closed")
	sharedMCP.mu.Lock()
	defer sharedMCP.mu.Unlock()
	assert.Empty(t, sharedMCP.servers, "forgotten once unused")
}

// A workspace's own server, a global one whose settings differ (its
// secrets, say), and any server of a manager that doesn't share, each run
// their own process.
func TestMCPServersSharedOnlyWhenTheSame(t *testing.T) {
	shared := testShared(t.Name())
	own1 := sharedManager(t, shared, helperConfig(config.MCPScopeWorkspace))
	own2 := sharedManager(t, shared, helperConfig(config.MCPScopeWorkspace))
	assert.NotSame(t, own1.list()[0], own2.list()[0], "workspace servers")

	other := helperConfig(config.MCPScopeGlobal)
	other.Env = map[string]string{"BLITZ_MCP_HELPER": "1", "TEST_TOTAL_SHARDS": "1", "TEST_SHARD_INDEX": "0", "TOKEN": "workspace's"}
	g := sharedManager(t, shared, helperConfig(config.MCPScopeGlobal))
	gOther := sharedManager(t, shared, other)
	assert.NotSame(t, g.list()[0], gOther.list()[0], "different secrets")

	elsewhere := sharedManager(t, testShared(t.Name()+" sandboxed differently"), helperConfig(config.MCPScopeGlobal))
	assert.NotSame(t, g.list()[0], elsewhere.list()[0], "a different sandbox")

	unshared := sharedManager(t, nil, helperConfig(config.MCPScopeGlobal))
	assert.Empty(t, unshared.list()[0].sharedKey)

	perWorkspace := helperConfig(config.MCPScopeGlobal)
	no := false
	perWorkspace.Shared = &no
	assert.Empty(t, shared.sharedKey(perWorkspace), "shared = false")
	yes := true
	perWorkspace.Shared = &yes
	assert.NotEmpty(t, shared.sharedKey(perWorkspace), "shared = true")

	inProc := helperConfig(config.MCPScopeGlobal)
	inProc.InProcess = "x"
	assert.Empty(t, shared.sharedKey(inProc), "in-process servers aren't shared")
}

// A stdio server unused for its idle time stops; its next use starts it
// again, and a call in progress keeps it running.
func TestIdleMCPServerStopsAndStartsAgain(t *testing.T) {
	was := mcpIdleTimeout
	mcpIdleTimeout = 300 * time.Millisecond
	t.Cleanup(func() { mcpIdleTimeout = was })

	m := sharedManager(t, testShared(t.Name()), helperConfig(config.MCPScopeGlobal))
	s := m.list()[0]
	first := echoPID(t, m)
	assert.Equal(t, "connected", states(m)["helper"].State)

	gone(t, first, "stopped once idle")
	require.Eventually(t, func() bool { return states(m)["helper"].State == "idle" }, 5*time.Second, 10*time.Millisecond)

	second := echoPID(t, m)
	assert.NotEqual(t, first, second, "started again on next use")

	end := s.startCall(context.Background()) // a call in progress
	time.Sleep(3 * mcpIdleTimeout)
	assert.True(t, running(second), "not stopped mid-call")
	end()
	gone(t, second, "stopped once idle after its call")

	third := echoPID(t, m)
	endList := s.startList() // a listing/connect in progress
	time.Sleep(3 * mcpIdleTimeout)
	assert.True(t, running(third), "not stopped mid-listing")
	endList()
	gone(t, third, "stopped once idle after listing")

	// Shut down for good: no idle check runs afterwards.
	fourth := echoPID(t, m)
	m.Close()
	gone(t, fourth, "closed")
	s.idleMu.Lock()
	assert.Nil(t, s.idleTimer)
	s.idleMu.Unlock()
	s.touch()
	s.idleMu.Lock()
	assert.Nil(t, s.idleTimer, "a closed server isn't watched again")
	s.idleMu.Unlock()
}

// Restarting a shared server restarts it for every workspace in place,
// its failures forgotten.
func TestRestartSharedMCPServer(t *testing.T) {
	shared := testShared(t.Name())
	a := sharedManager(t, shared, helperConfig(config.MCPScopeGlobal))
	b := sharedManager(t, shared, helperConfig(config.MCPScopeGlobal))
	s := a.list()[0]
	pid := echoPID(t, b)
	s.health.Failure()

	require.NoError(t, a.Restart("helper"))
	assert.Same(t, s, a.list()[0], "the same server, started again")
	assert.Same(t, s, b.list()[0])
	assert.Zero(t, s.health.Failures())
	gone(t, pid, "its process stopped")
	assert.NotEqual(t, pid, echoPID(t, b), "a new process for the other workspace too")
}

// A shared server's request for input goes to the workspace whose call
// it came in: the call's own asker, not its manager's.
func TestSharedMCPElicitationAsksTheCallersWorkspace(t *testing.T) {
	m := &MCPManager{}
	s := &mcpServer{cfg: config.MCPServerConfig{Name: "x"}}
	var asked string
	end := s.startCallFor(context.Background(), func(_ context.Context, q string, _ []string) (string, error) {
		asked = q
		return "yes", nil
	})
	defer end()
	res, err := m.elicit(s, &mcp.ElicitRequest{Params: &mcp.ElicitParams{Message: "ok?"}})
	require.NoError(t, err)
	assert.Equal(t, "accept", res.Action)
	assert.Contains(t, asked, "ok?")
}

// The shared environment runs servers from the home directory, sandboxed
// as the settings say, and its key follows what running them depends on.
func TestNewSharedMCPEnv(t *testing.T) {
	sb := config.SandboxConfig{Shell: string(SandboxOff), ScrubEnv: []string{"*_KEY"}}
	e := newSharedMCPEnv(sb, []string{"~/.ssh", "/b", "/a"}, []Credential{{Env: "GOOGLE_APPLICATION_CREDENTIALS", Path: func() string { return "" }}})
	env, err := e.build()
	require.NoError(t, err)
	home, _ := os.UserHomeDir()
	assert.Equal(t, home, env.Dir)
	assert.Equal(t, []string{"*_KEY"}, env.ScrubEnv)
	assert.Len(t, env.Credentials, 1)
	assert.False(t, env.Sandbox.Active())

	same := newSharedMCPEnv(sb, []string{"/a", "/b", "~/.ssh"}, []Credential{{Env: "GOOGLE_APPLICATION_CREDENTIALS"}})
	assert.Equal(t, e.key, same.key, "the blocked paths' order doesn't matter")
	sb.AllowNetwork = !sb.AllowNetwork
	assert.NotEqual(t, e.key, newSharedMCPEnv(sb, []string{"/a"}, nil).key)

	_, err = newSharedMCPEnv(config.SandboxConfig{Shell: "bogus"}, nil, nil).build()
	assert.Error(t, err, "an unknown sandbox mode")
	_, err = newSharedMCPEnv(config.SandboxConfig{Shell: string(SandboxOff)}, []string{"bad\"path"}, nil).build()
	assert.Error(t, err, "a bad blocked path")

	var none *sharedMCPEnv
	assert.Empty(t, none.sharedKey(helperConfig(config.MCPScopeGlobal)))
}

// A shared server that fails to build is nobody's; a manager whose later
// server fails releases the shared ones it took.
func TestSharedMCPServerBuildFailure(t *testing.T) {
	bad := &sharedMCPEnv{key: t.Name(), build: func() (*ExecEnv, error) { return nil, errors.New("no sandbox") }}
	_, err := newMCPManager([]config.MCPServerConfig{helperConfig(config.MCPScopeGlobal)}, nil, bad, nil)
	assert.ErrorContains(t, err, "no sandbox")

	builds := 0
	second := &sharedMCPEnv{key: t.Name() + " second", build: func() (*ExecEnv, error) {
		if builds++; builds > 1 {
			return nil, errors.New("no sandbox the second time")
		}
		return nil, nil
	}}
	other := helperConfig(config.MCPScopeGlobal)
	other.Name = "other"
	_, err = newMCPManager([]config.MCPServerConfig{helperConfig(config.MCPScopeGlobal), other}, nil, second, nil)
	require.ErrorContains(t, err, "second time")
	sharedMCP.mu.Lock()
	defer sharedMCP.mu.Unlock()
	assert.NotContains(t, sharedMCP.servers, second.sharedKey(helperConfig(config.MCPScopeGlobal)), "the first released")
}

// A shared server's request for input made outside any call that says
// whom to ask is declined, not put to the workspace that started it.
func TestSharedMCPElicitationWithoutAskerDeclines(t *testing.T) {
	m := &MCPManager{Ask: func(context.Context, string, []string) (string, error) {
		t.Fatal("asked another workspace")
		return "", nil
	}}
	s := &mcpServer{cfg: config.MCPServerConfig{Name: "x"}, sharedKey: "k"}
	defer s.startCall(context.Background())()
	res, err := m.elicit(s, &mcp.ElicitRequest{Params: &mcp.ElicitParams{Message: "ok?"}})
	require.NoError(t, err)
	assert.Equal(t, "decline", res.Action)
}
