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

package runtime

import (
	"context"
	"fmt"
	"iter"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/config/configtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

// gated answers "review done" once released, or fails with its context.
type gated struct {
	release chan struct{}
	once    sync.Once
}

func newGated() *gated                            { return &gated{release: make(chan struct{})} }
func (g *gated) Name() string                     { return "gemini-3.8-flash" }
func (g *gated) Capabilities() model.Capabilities { return model.Capabilities{} }
func (g *gated) open()                            { g.once.Do(func() { close(g.release) }) }
func (g *gated) GenerateContent(ctx context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		select {
		case <-g.release:
			yield(&model.LLMResponse{
				Content:       genai.NewContentFromText("review done\nno problems found", genai.RoleModel),
				UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 100, CandidatesTokenCount: 10},
			}, nil)
		case <-ctx.Done():
			yield(nil, ctx.Err())
		}
	}
}

// taskEngine is an engine whose qa agent runs on sub (the tasks' model),
// and a run context for session "s".
func taskEngine(t *testing.T, sub model.LLM, cfg func(*config.Config), replies ...*genai.Content) (engineFixture, context.Context, *[]api.TaskInfo) {
	t.Helper()
	var mu sync.Mutex
	var ended []api.TaskInfo
	f := newEngineWith(t, fixtureOpts{cfg: cfg, opts: []Option{
		WithAgentModel("qa", sub),
		WithTaskDone(func(t api.TaskInfo) { mu.Lock(); ended = append(ended, t); mu.Unlock() }),
	}}, replies...)
	t.Cleanup(f.eng.StopTasks)
	ctx := context.WithValue(context.Background(), runStateKey{}, &runState{sessionID: "s"})
	return f, ctx, &ended
}

func TestTaskRunsInTheBackground(t *testing.T) {
	sub := newGated()
	f, ctx, ended := taskEngine(t, sub, nil)
	started, err := f.eng.StartTask(ctx, "qa", "review the cart\nin detail", "")
	require.NoError(t, err)
	assert.Equal(t, "task-1", started.ID)
	assert.Equal(t, api.TaskRunning, started.State)
	assert.Equal(t, "review the cart", started.Prompt)

	assert.Len(t, f.eng.ListTasks([]string{"s"}), 1)
	assert.Empty(t, f.eng.ListTasks([]string{"other"}), "another session's task listed")
	_, _, err = f.eng.WaitTask(ctx, []string{"other"}, "task-1", 0)
	assert.ErrorIs(t, err, api.ErrUnknownTask)
	assert.Empty(t, f.eng.TakeTaskNotes("s"), "a note before it ended")

	sub.open()
	done, events, err := f.eng.WaitTask(ctx, []string{"s"}, "task-1", 10*time.Second)
	require.NoError(t, err)
	assert.Equal(t, api.TaskDone, done.State)
	assert.Equal(t, "review done\nno problems found", done.Result)
	assert.False(t, done.Ended.IsZero())
	assert.Equal(t, 1, done.Usage.Calls, "the task's own usage")
	assert.GreaterOrEqual(t, f.eng.Usage("s").Calls, 1, "its session's usage includes it")
	assert.Contains(t, events, "review done")

	notes := f.eng.TakeTaskNotes("s")
	require.Len(t, notes, 1)
	assert.Contains(t, notes[0], "task-1 (qa) finished")
	assert.Contains(t, notes[0], "no problems found")
	assert.Empty(t, f.eng.TakeTaskNotes("s"), "a note is given once")
	require.Len(t, *ended, 1)
	assert.Equal(t, api.TaskDone, (*ended)[0].State)
}

func TestTasksEnd(t *testing.T) {
	listCall := &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "list_files", Args: map[string]any{}}}}}
	cases := []struct {
		name  string
		cfg   func(*config.Config)
		sub   model.LLM // the task's model (nil: one that never answers)
		act   func(e *Engine) error
		state string
		why   string
	}{
		{
			name:  "stopped",
			act:   func(e *Engine) error { _, err := e.StopTask([]string{"s"}, "task-1"); return err },
			state: api.TaskStopped, why: "stopped",
		},
		{
			name:  "past its time limit",
			cfg:   func(c *config.Config) { c.Tools.BackgroundAgentTimeout = "50ms" },
			state: api.TaskFailed, why: "time limit",
		},
		{
			name:  "past its model-call budget",
			cfg:   func(c *config.Config) { c.Tools.BackgroundAgentMaxTurns = 1 },
			sub:   NewMockLLM("sub", listCall, listCall),
			state: api.TaskFailed, why: "maximum turns reached (1 model calls): tools.background_agent_max_turns sets it",
		},
		{
			name:  "the workspace closing",
			act:   func(e *Engine) error { e.StopTasks(); return nil },
			state: api.TaskStopped, why: "stopped",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var sub model.LLM = newGated() // never answers
			if c.sub != nil {
				sub = c.sub
			}
			f, ctx, _ := taskEngine(t, sub, c.cfg)
			_, err := f.eng.StartTask(ctx, "qa", "review", "")
			require.NoError(t, err)
			if c.act != nil {
				require.NoError(t, c.act(f.eng))
			}
			got, _, err := f.eng.WaitTask(ctx, []string{"s"}, "task-1", 10*time.Second)
			require.NoError(t, err)
			assert.Equal(t, c.state, got.State)
			assert.Contains(t, got.Error, c.why)
			notes := f.eng.TakeTaskNotes("s")
			require.Len(t, notes, 1)
			assert.Contains(t, notes[0], "task-1 (qa)")
		})
	}
}

func TestTaskLimits(t *testing.T) {
	f, ctx, _ := taskEngine(t, newGated(), func(c *config.Config) { c.Tools.MaxBackgroundAgents = 1 })
	_, err := f.eng.StartTask(ctx, "qa", "one", "")
	require.NoError(t, err)
	_, err = f.eng.StartTask(ctx, "qa", "two", "")
	assert.ErrorContains(t, err, "max_background_agents")
	_, err = f.eng.StartTask(ctx, "nobody", "x", "")
	var unknown *api.UnknownAgentError
	require.ErrorAs(t, err, &unknown)
	assert.Equal(t, "nobody", unknown.Name)
	_, err = f.eng.StartTask(context.WithValue(ctx, taskKey{}, "task-1"), "qa", "nested", "")
	assert.ErrorContains(t, err, "can't start background tasks")
	_, err = f.eng.StartTask(context.Background(), "qa", "no session", "")
	assert.Error(t, err)

	// A limit that isn't one is reported, not replaced by the default.
	g, gctx, _ := taskEngine(t, newGated(), func(c *config.Config) { c.Tools.BackgroundAgentMaxTurns = 0 })
	_, err = g.eng.StartTask(gctx, "qa", "x", "")
	assert.ErrorContains(t, err, "tools.background_agent_max_turns")
}

// A running turn hears about an ended task with its next tool result.
func TestTaskNoteReachesTheRunningTurn(t *testing.T) {
	sub := newGated()
	call := &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "list_files", Args: map[string]any{}}}}}
	f, ctx, _ := taskEngine(t, sub, nil, call, textContent("ok"))
	_, err := f.eng.StartTask(ctx, "qa", "review", "")
	require.NoError(t, err)
	sub.open()
	_, _, err = f.eng.WaitTask(ctx, []string{"s"}, "task-1", 10*time.Second)
	require.NoError(t, err)

	got, err := functionResponses(t, f.eng, "s", "carry on")
	require.NoError(t, err)
	updates, ok := got["list_files"][TaskUpdatesKey].([]string)
	require.True(t, ok, "no task updates in %v", got["list_files"])
	require.Len(t, updates, 1)
	assert.True(t, strings.HasPrefix(updates[0], "task-1 (qa) finished"))
}

// A task's approval requests and questions wait for its session's people,
// who hear of them through Watch; the task goes on once answered.
func TestTaskAsksItsSession(t *testing.T) {
	cases := []struct {
		name   string
		call   *genai.FunctionCall
		answer func(e *Engine, r api.TaskRequest) error
		state  string
	}{
		{
			name: "an approval, allowed",
			call: &genai.FunctionCall{Name: "create_file", Args: map[string]any{"path": "made.txt", "content": "hi\n"}},
			answer: func(e *Engine, r api.TaskRequest) error {
				return e.AnswerRequest([]string{"s"}, r.ID, api.DecisionOnce, "")
			},
			state: api.TaskDone,
		},
		{
			name: "a question, answered",
			call: &genai.FunctionCall{Name: "ask_user_question", Args: map[string]any{"question": "Tabs or spaces?"}},
			answer: func(e *Engine, r api.TaskRequest) error {
				return e.AnswerRequest([]string{"s"}, r.ID, 0, "tabs")
			},
			state: api.TaskDone,
		},
		{
			name:   "stopped while it waits",
			call:   &genai.FunctionCall{Name: "create_file", Args: map[string]any{"path": "made.txt", "content": "hi\n"}},
			answer: func(e *Engine, r api.TaskRequest) error { _, err := e.StopTask([]string{"s"}, r.TaskID); return err },
			state:  api.TaskStopped,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sub := NewMockLLM("qa-model", &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: c.call}}}, textContent("finished"))
			f, ctx, _ := taskEngine(t, sub, func(cfg *config.Config) { cfg.Blitz.AutoApprove, cfg.Blitz.PermissionMode = false, "default" })
			watchCtx, stop := context.WithCancel(context.Background())
			defer stop()
			events := f.eng.Watch(watchCtx, []string{"s"})
			_, err := f.eng.StartTask(ctx, "qa", "make a file", "")
			require.NoError(t, err)

			var req api.TaskRequest
			waiting := false
			for req.ID == "" || !waiting {
				select {
				case ev := <-events:
					if ev.Request != nil {
						req = *ev.Request
					}
					if ev.Task != nil && ev.Task.State == api.TaskWaiting {
						waiting = true
					}
				case <-time.After(10 * time.Second):
					t.Fatal("the task didn't ask")
				}
			}
			assert.Equal(t, "qa · task-1", req.Label())
			assert.Equal(t, []api.TaskRequest{req}, f.eng.PendingRequests([]string{"s"}))
			assert.Empty(t, f.eng.PendingRequests([]string{"other"}))
			assert.ErrorIs(t, f.eng.AnswerRequest([]string{"other"}, req.ID, api.DecisionOnce, ""), api.ErrUnknownRequest)

			require.NoError(t, c.answer(f.eng, req))
			got, _, err := f.eng.WaitTask(ctx, []string{"s"}, "task-1", 10*time.Second)
			require.NoError(t, err)
			assert.Equal(t, c.state, got.State, "%+v", got)
			assert.Empty(t, f.eng.PendingRequests(nil), "a request still waits")
		})
	}
}

// agentFile writes an agent with frontmatter front into dir and loads it.
func agentFile(t *testing.T, e *Engine, dir, name, front string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name+".md"), []byte("---\nname: "+name+"\ndescription: test\ntools: [create_file, list_files]\n"+front+"\n---\nDo it."), 0o644))
	require.NoError(t, e.agentReg.LoadExternalAgents(dir))
}

// An agent's frontmatter sets its own mode and budget through invoke_agent.
func TestAgentRunDefaults(t *testing.T) {
	create := &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "create_file", Args: map[string]any{"path": "made.txt", "content": "hi\n"}}}}}
	list := &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "list_files", Args: map[string]any{}}}}}
	cases := []struct {
		name    string
		front   string
		inside  bool // the project's own agent
		replies []*genai.Content
		created bool
		err     error
	}{
		{name: "accept-edits, the user's agent", front: "permission_mode: accept-edits", replies: []*genai.Content{create, textContent("ok")}, created: true},
		{name: "accept-edits, an untrusted project's agent", front: "permission_mode: accept-edits", inside: true, replies: []*genai.Content{create, textContent("ok")}},
		{name: "plan", front: "permission_mode: plan", replies: []*genai.Content{create, textContent("ok")}},
		// An alias is its canonical mode: it applies, and can't slip past the checks.
		{name: "an alias, the user's agent", front: "permission_mode: acceptEdits", replies: []*genai.Content{create, textContent("ok")}, created: true},
		{name: "an alias, an untrusted project's agent", front: "permission_mode: acceptEdits", inside: true, replies: []*genai.Content{create, textContent("ok")}},
		{name: "its own budget", front: "max_turns: 2", replies: []*genai.Content{list, list, list, list}, err: api.ErrMaxTurns},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			sub := NewMockLLM("sub", c.replies...)
			f := newEngineWith(t, fixtureOpts{
				cfg:  func(cfg *config.Config) { cfg.Blitz.AutoApprove, cfg.Blitz.PermissionMode = false, "default" },
				opts: []Option{WithAgentModel("worker", sub)},
			})
			dir := config.ExpandHome(config.UserAgentsDir)
			if c.inside {
				dir = filepath.Join(f.cfg.Tools.WorkspaceDir, "agents")
			}
			agentFile(t, f.eng, dir, "worker", c.front)
			ctx := context.WithValue(context.Background(), runStateKey{}, &runState{sessionID: "s", maxTurns: 50})
			_, err := f.eng.InvokeSubagent(ctx, "worker", "make a file")
			if c.err != nil {
				assert.ErrorIs(t, err, c.err)
				return
			}
			require.NoError(t, err)
			_, statErr := os.Stat(filepath.Join(f.cfg.Tools.WorkspaceDir, "made.txt"))
			assert.Equal(t, c.created, statErr == nil, "made.txt created: %v", statErr == nil)
		})
	}
}

// A task with a cost cap on a model without a price is told, once, that
// the cap can't stop it (N26 engine-runtime#5).
func TestTaskCostCapOnAnUnpricedModel(t *testing.T) {
	list := &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "list_files", Args: map[string]any{}}}}}
	cases := []struct {
		name   string
		cap    float64
		served string
		told   bool
	}{
		{name: "an unpriced model", cap: 1, served: "local-llama", told: true},
		{name: "a priced model", cap: 1, served: "gemini-3.8-flash"},
		{name: "no cap", served: "local-llama"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sub := NewMockLLM(c.served, list, list, textContent("done"))
			sub.Usage = &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 10, CandidatesTokenCount: 1}
			sub.ServedBy = c.served
			var notices []string
			var mu sync.Mutex
			f, ctx, _ := taskEngine(t, sub, func(cfg *config.Config) { cfg.Tools.BackgroundAgentMaxCostUSD = c.cap })
			f.eng.notice = func(m string) { mu.Lock(); notices = append(notices, m); mu.Unlock() }
			_, err := f.eng.StartTask(ctx, "qa", "look", "")
			require.NoError(t, err)
			done, events, err := f.eng.WaitTask(ctx, []string{"s"}, "task-1", 10*time.Second)
			require.NoError(t, err)
			require.Equal(t, api.TaskDone, done.State, "%+v", done)
			told := 0
			for _, e := range events {
				if strings.Contains(e, "has no price") {
					told++
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if c.told {
				assert.Equal(t, 1, told, "told once in its events: %v", events)
				require.Len(t, notices, 1)
				assert.Contains(t, notices[0], "local-llama")
			} else {
				assert.Zero(t, told, "%v", events)
				assert.Empty(t, notices)
			}
		})
	}
}

// A background task keeps the restrictions of the run that started it: a
// /plan turn, a read-only /btw or /search, or a command's allowed tools
// can't write through a background agent (N26 engine-runtime#1).
func TestTaskKeepsItsStartersRestrictions(t *testing.T) {
	create := &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "create_file", Args: map[string]any{"path": "made.txt", "content": "hi\n"}}}}}
	cases := []struct {
		name    string
		opt     ExecOption
		created bool
		refusal string
	}{
		{name: "an ordinary run", created: true},
		{name: "plan-only", opt: WithPlanOnly(), refusal: "plan mode"},
		{name: "read-only", opt: WithReadOnly("/btw"), refusal: "/btw is read-only"},
		{name: "allowed tools", opt: WithAllowedTools([]string{"Read", "Task"}), refusal: "isn't among the tools"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newEngineWith(t, fixtureOpts{cfg: configtest.RunTools, opts: []Option{WithAgentModel("worker", NewMockLLM("sub", create, textContent("ok")))}})
			t.Cleanup(f.eng.StopTasks)
			agentFile(t, f.eng, t.TempDir(), "worker", "")
			st := &runState{sessionID: "s"}
			if c.opt != nil {
				c.opt(st)
			}
			ctx := context.WithValue(context.Background(), runStateKey{}, st)
			_, err := f.eng.StartTask(ctx, "worker", "make a file", "")
			require.NoError(t, err)
			_, events, err := f.eng.WaitTask(ctx, []string{"s"}, "task-1", 10*time.Second)
			require.NoError(t, err)
			_, statErr := os.Stat(filepath.Join(f.cfg.Tools.WorkspaceDir, "made.txt"))
			assert.Equal(t, c.created, statErr == nil, "made.txt created")
			if c.refusal != "" {
				assert.Contains(t, strings.Join(events, "\n"), c.refusal)
			}
		})
	}
}

// An agent's own max_turns caps it inside the calling run's budget: a
// high one doesn't escape the run's (N26 engine-runtime#14).
func TestAgentBudgetStaysInTheRunsBudget(t *testing.T) {
	list := &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "list_files", Args: map[string]any{}}}}}
	cases := []struct {
		name   string
		front  string
		parent int
		want   string
	}{
		{name: "the run's budget is lower", front: "max_turns: 100", parent: 3, want: "(3 model calls)"},
		{name: "the agent's own is lower", front: "max_turns: 2", parent: 50, want: "(2 model calls)"},
		{name: "no own budget: the run's", front: "", parent: 3, want: "(3 model calls)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sub := NewMockLLM("sub", list, list, list, list, list, list)
			f := newEngineWith(t, fixtureOpts{opts: []Option{WithAgentModel("worker", sub)}})
			agentFile(t, f.eng, t.TempDir(), "worker", c.front)
			parent := &runState{sessionID: "s", maxTurns: c.parent}
			ctx := context.WithValue(context.Background(), runStateKey{}, parent)
			_, err := f.eng.InvokeSubagent(ctx, "worker", "list")
			require.ErrorIs(t, err, api.ErrMaxTurns)
			assert.ErrorContains(t, err, c.want)
			assert.Positive(t, parent.turns.Load(), "the agent's calls count toward the run's")
		})
	}
}

// An agent whose frontmatter says background: true runs in the
// background unless the call says otherwise.
func TestAgentBackgroundByDefault(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
		task bool
	}{
		{name: "the agent's default", args: map[string]any{"agent_name": "worker", "prompt": "review"}, task: true},
		{name: "the call says no", args: map[string]any{"agent_name": "worker", "prompt": "review", "background": false}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			invoke := &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "invoke_agent", Args: c.args}}}}
			f := newEngineWith(t, fixtureOpts{opts: []Option{WithAgentModel("worker", NewMockLLM("sub"))}}, invoke, textContent("ok"))
			t.Cleanup(f.eng.StopTasks)
			agentFile(t, f.eng, t.TempDir(), "worker", "background: true")
			got, err := functionResponses(t, f.eng, "s", "go")
			require.NoError(t, err)
			_, isTask := got["invoke_agent"]["task_id"]
			assert.Equal(t, c.task, isTask, "%v", got["invoke_agent"])
		})
	}
}

// A task isolated in a worktree changes the worktree's files, not the
// workspace's, and says where its branch is.
func TestTaskInItsOwnWorktree(t *testing.T) {
	create := &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "create_file", Args: map[string]any{"path": "made.txt", "content": "hi\n"}}}}}
	sub := NewMockLLM("sub", create, textContent("made it"))
	f, ctx, _ := taskEngine(t, sub, func(c *config.Config) {
		c.Blitz.AutoApprove, c.Blitz.PermissionMode = false, "default"
		c.Permissions.Allow = []string{"write(**)"}
		ws := c.Tools.WorkspaceDir
		for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "first"}} {
			cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
			cmd.Dir = ws
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", out)
		}
	})
	started, err := f.eng.StartTask(ctx, "qa", "make a file", "worktree")
	require.NoError(t, err)
	require.NotEmpty(t, started.Worktree)
	assert.True(t, strings.HasPrefix(started.Branch, "blitz/task-1-"))

	done, _, err := f.eng.WaitTask(ctx, []string{"s"}, started.ID, 10*time.Second)
	require.NoError(t, err)
	require.Equal(t, api.TaskDone, done.State, "%+v", done)
	_, err = os.Stat(filepath.Join(started.Worktree, "made.txt"))
	assert.NoError(t, err, "not made in the worktree")
	_, err = os.Stat(filepath.Join(f.cfg.Tools.WorkspaceDir, "made.txt"))
	assert.True(t, os.IsNotExist(err), "made in the workspace itself")
	assert.Contains(t, TaskNote(done), "on the branch "+started.Branch)

	_, err = f.eng.StartTask(ctx, "qa", "x", "worktree")
	require.NoError(t, err, "a second isolated task")
}

// Background processes started inside a worktree-isolated sub-agent register
// on the workspace's shared ProcessManager and outlive the sub-agent task so
// the taskbar/tray process view displays and can stop them.
func TestWorktreeTaskSharesProcessManager(t *testing.T) {
	bgShell := &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{
		Name: "run_shell_command",
		Args: map[string]any{"command": "sleep 30", "background": true},
	}}}}
	sub := NewMockLLM("sub", bgShell, textContent("server started"))
	f, ctx, _ := taskEngine(t, sub, func(c *config.Config) {
		c.Blitz.AutoApprove, c.Blitz.PermissionMode = false, "default"
		c.Permissions.Allow = []string{"shell(**)"}
		ws := c.Tools.WorkspaceDir
		for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "first"}} {
			cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
			cmd.Dir = ws
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", out)
		}
	})

	started, err := f.eng.StartTask(ctx, "qa", "start server", "worktree")
	require.NoError(t, err)
	done, _, err := f.eng.WaitTask(ctx, []string{"s"}, started.ID, 10*time.Second)
	require.NoError(t, err)
	require.Equal(t, api.TaskDone, done.State, "%+v", done)

	running := f.eng.toolReg.Processes().Running()
	require.Len(t, running, 1, "worktree sub-agent background process must stay registered and alive")
	assert.Equal(t, "sleep 30", running[0].Command)
	assert.Equal(t, "s", running[0].Session)
	_, err = f.eng.toolReg.Processes().Kill(running[0].ID)
	require.NoError(t, err)
}

// A task in its own worktree can still delegate in the foreground
// (BGA-04): its registry runs sub-agents as the workspace's does (N26
// engine-runtime#1b).
func TestTaskInAWorktreeDelegates(t *testing.T) {
	invoke := &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "invoke_agent", Args: map[string]any{"agent_name": "helper", "prompt": "help"}}}}}
	f := newEngineWith(t, fixtureOpts{
		cfg: func(c *config.Config) {
			ws := c.Tools.WorkspaceDir
			for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "first"}} {
				cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
				cmd.Dir = ws
				out, err := cmd.CombinedOutput()
				require.NoError(t, err, "%s", out)
			}
		},
		opts: []Option{
			WithAgentModel("worker", NewMockLLM("sub", invoke, textContent("done"))),
			WithAgentModel("helper", NewMockLLM("helper", textContent("helped"))),
		},
	})
	t.Cleanup(f.eng.StopTasks)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "worker.md"), []byte("---\nname: worker\ndescription: test\ntools: [invoke_agent]\n---\nDo it."), 0o644))
	require.NoError(t, f.eng.agentReg.LoadExternalAgents(dir))
	agentFile(t, f.eng, t.TempDir(), "helper", "")
	ctx := context.WithValue(context.Background(), runStateKey{}, &runState{sessionID: "s"})
	started, err := f.eng.StartTask(ctx, "worker", "delegate", "worktree")
	require.NoError(t, err)
	done, events, err := f.eng.WaitTask(ctx, []string{"s"}, started.ID, 10*time.Second)
	require.NoError(t, err)
	require.Equal(t, api.TaskDone, done.State, "%+v", done)
	assert.Contains(t, events, "← invoke_agent", "the delegation failed: %v", events)
}

// A task stopped while its worktree is still being made (a slow
// post-checkout hook) ends stopped, rather than panicking on a missing
// cancel.
func TestTaskStoppedWhileItsWorktreeIsMade(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "checking-out")
	f, ctx, _ := taskEngine(t, newGated(), func(c *config.Config) {
		ws := c.Tools.WorkspaceDir
		for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "first"}} {
			cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
			cmd.Dir = ws
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", out)
		}
		hook := "#!/bin/sh\ntouch '" + marker + "'\nsleep 1\n"
		require.NoError(t, os.WriteFile(filepath.Join(ws, ".git", "hooks", "post-checkout"), []byte(hook), 0o755))
	})
	type result struct {
		info api.TaskInfo
		err  error
	}
	started := make(chan result, 1)
	go func() {
		info, err := f.eng.StartTask(ctx, "qa", "x", "worktree")
		started <- result{info, err}
	}()
	require.Eventually(t, func() bool { _, err := os.Stat(marker); return err == nil }, 10*time.Second, 10*time.Millisecond)
	_, err := f.eng.StopTask([]string{"s"}, "task-1")
	require.NoError(t, err)

	r := <-started
	require.NoError(t, r.err)
	done, _, err := f.eng.WaitTask(ctx, []string{"s"}, r.info.ID, 10*time.Second)
	require.NoError(t, err)
	assert.NotEqual(t, api.TaskRunning, done.State, "%+v", done)
}

func TestTaskWorktreeNeedsARepository(t *testing.T) {
	f, ctx, _ := taskEngine(t, newGated(), nil)
	_, err := f.eng.StartTask(ctx, "qa", "x", "worktree")
	assert.ErrorContains(t, err, "not in a git repository")
	assert.Empty(t, f.eng.ListTasks(nil), "a task left behind")
}

// A task's events read as lines (calls, results with their errors, the
// first line of text), keep only the latest, and stop the task once it
// costs more than allowed.
func TestTaskEventLines(t *testing.T) {
	f := newEngineWith(t, fixtureOpts{cfg: func(c *config.Config) {
		c.Tools.BackgroundAgentMaxCostUSD = 0.01
		c.Pricing = map[string]config.ModelPrice{"m": {InputPerMTok: 1_000_000}}
	}})
	var cause error
	tk := &task{info: api.TaskInfo{ID: "task-9"}, cancel: func(err error) { cause = err }}
	f.eng.taskEvent(tk, &session.Event{LLMResponse: model.LLMResponse{Partial: true, Content: textContent("partial")}})
	assert.Empty(t, tk.events, "partial events aren't recorded")
	f.eng.taskEvent(tk, &session.Event{LLMResponse: model.LLMResponse{Content: &genai.Content{Parts: []*genai.Part{
		{FunctionCall: &genai.FunctionCall{Name: "grep", Args: map[string]any{"q": "x"}}},
		{FunctionResponse: &genai.FunctionResponse{Name: "grep", Response: map[string]any{"error": "bad pattern"}}},
		{Text: "thinking", Thought: true},
		{Text: "\n  found it\nmore"},
	}}}})
	assert.Equal(t, []string{`→ grep {"q":"x"}`, "← grep: bad pattern", "found it"}, tk.events)
	assert.NoError(t, cause, "under the cost limit")

	for range maxTaskEvents {
		f.eng.taskEvent(tk, &session.Event{LLMResponse: model.LLMResponse{Content: textContent("line")}})
	}
	assert.Len(t, tk.events, maxTaskEvents)

	f.eng.usage.Record("task-9", "m", &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 10})
	f.eng.taskEvent(tk, &session.Event{LLMResponse: model.LLMResponse{Content: textContent("costly")}})
	assert.ErrorContains(t, cause, "cost limit")
}

// Only the latest ended tasks of a session are kept; running ones stay.
func TestTaskPruning(t *testing.T) {
	m := newTaskManager()
	for i := 1; i <= maxTasksRetained+3; i++ {
		id := fmt.Sprintf("task-%d", i)
		m.tasks[id] = &task{info: api.TaskInfo{ID: id, Session: "s", State: api.TaskDone}}
	}
	m.tasks["task-1"].info.State = api.TaskRunning
	m.tasks["other"] = &task{info: api.TaskInfo{ID: "other", Session: "x", State: api.TaskDone}}
	m.pruneLocked("s")
	assert.Len(t, m.tasks, maxTasksRetained+2)
	assert.Contains(t, m.tasks, "task-1", "running")
	assert.NotContains(t, m.tasks, "task-2", "oldest ended")
	assert.NotContains(t, m.tasks, "task-3")
	assert.Contains(t, m.tasks, "task-5")
	assert.Equal(t, 0, taskNumber("other"))
}

// Across sessions, only the latest maxEndedTasks ended tasks are kept;
// pruning says which went.
func TestTaskPruningAcrossSessions(t *testing.T) {
	m := newTaskManager()
	for i := 1; i <= maxEndedTasks+5; i++ {
		id := fmt.Sprintf("task-%d", i)
		m.tasks[id] = &task{info: api.TaskInfo{ID: id, Session: fmt.Sprintf("worker-run-%d", i), State: api.TaskDone}}
	}
	dropped := m.pruneLocked("worker-run-1")
	assert.Len(t, m.tasks, maxEndedTasks)
	assert.ElementsMatch(t, []string{"task-1", "task-2", "task-3", "task-4", "task-5"}, dropped)
}

// A deleted session's ended tasks, notes, usage and handed-out rules are
// forgotten; other sessions' stay.
func TestForgetSessionForgetsItsState(t *testing.T) {
	f := newEngineWith(t, fixtureOpts{})
	e := f.eng
	e.tasks.mu.Lock()
	e.tasks.tasks["task-1"] = &task{info: api.TaskInfo{ID: "task-1", Session: "gone", State: api.TaskDone}}
	e.tasks.tasks["task-2"] = &task{info: api.TaskInfo{ID: "task-2", Session: "gone", State: api.TaskRunning}}
	e.tasks.tasks["task-3"] = &task{info: api.TaskInfo{ID: "task-3", Session: "kept", State: api.TaskDone}}
	e.tasks.notes["gone"] = []string{"note"}
	e.tasks.notes["kept"] = []string{"note"}
	e.tasks.mu.Unlock()
	for _, id := range []string{"gone", "kept", "task-1"} {
		e.usage.Record(id, "m", &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 10})
	}
	e.scoped.mu.Lock()
	e.scoped.given = map[string]map[string]bool{"gone": {"r.md": true}, "kept": {"r.md": true}}
	e.scoped.mu.Unlock()

	e.ForgetSession(context.Background(), "gone")

	e.tasks.mu.Lock()
	assert.NotContains(t, e.tasks.tasks, "task-1")
	assert.Contains(t, e.tasks.tasks, "task-2", "still running")
	assert.Contains(t, e.tasks.tasks, "task-3")
	assert.NotContains(t, e.tasks.notes, "gone")
	assert.Contains(t, e.tasks.notes, "kept")
	e.tasks.mu.Unlock()
	assert.Zero(t, e.usage.Session("gone").Input)
	assert.Zero(t, e.usage.Session("task-1").Input)
	assert.Equal(t, int64(10), e.usage.Session("kept").Input)
	e.scoped.mu.Lock()
	assert.NotContains(t, e.scoped.given, "gone")
	assert.Contains(t, e.scoped.given, "kept")
	e.scoped.mu.Unlock()
}

// Waiting on a running task returns when the wait is over, and stopping an
// unknown task fails.
func TestWaitTaskTimesOut(t *testing.T) {
	sub := newGated()
	f, ctx, _ := taskEngine(t, sub, nil)
	_, err := f.eng.StartTask(ctx, "qa", "review", "")
	require.NoError(t, err)
	assert.True(t, f.eng.HasActiveTasks())
	info, _, err := f.eng.WaitTask(ctx, []string{"s"}, "task-1", 10*time.Millisecond)
	require.NoError(t, err)
	assert.Equal(t, api.TaskRunning, info.State)
	_, err = f.eng.StopTask([]string{"s"}, "task-404")
	assert.ErrorIs(t, err, api.ErrUnknownTask)
	sub.open()
	_, _, err = f.eng.WaitTask(ctx, []string{"s"}, "task-1", 5*time.Second)
	require.NoError(t, err)
	assert.False(t, f.eng.HasActiveTasks())
}
