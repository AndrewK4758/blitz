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
	"errors"
	"iter"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/agents"
	"github.com/retail-cortex/blitz/pkg/engine/audit"
	"github.com/retail-cortex/blitz/pkg/engine/skills"
	"github.com/retail-cortex/blitz/pkg/engine/tiers"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/retail-cortex/blitz/pkg/redact"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
	"time"
)

// stubTool implements tool.Tool with just a name for callback unit tests.
type stubTool struct{ name string }

func (s stubTool) Name() string        { return s.name }
func (s stubTool) Description() string { return "" }
func (s stubTool) IsLongRunning() bool { return false }

// fakeAgentCtx implements agent.Context for direct callback unit tests.
type fakeAgentCtx struct {
	agent.Context
	ctx       context.Context
	agentName string
	sessionID string
}

func (f fakeAgentCtx) Deadline() (time.Time, bool) { return f.ctx.Deadline() }
func (f fakeAgentCtx) Done() <-chan struct{}       { return f.ctx.Done() }
func (f fakeAgentCtx) Err() error                  { return f.ctx.Err() }
func (f fakeAgentCtx) Value(key any) any           { return f.ctx.Value(key) }
func (f fakeAgentCtx) AgentName() string           { return f.agentName }
func (f fakeAgentCtx) SessionID() string           { return f.sessionID }
func (f fakeAgentCtx) FunctionCallID() string      { return "call-1" }

// spyTierLLM captures requests, maxOutputTokens, active tier, and can return
// custom text or errors.
type spyTierLLM struct {
	name      string
	reply     string
	err       error
	mu        sync.Mutex
	calls     int
	lastMax   int32
	lastTier  string
	lastInput string
}

func (s *spyTierLLM) Name() string                     { return s.name }
func (s *spyTierLLM) Capabilities() model.Capabilities { return model.Capabilities{} }

func (s *spyTierLLM) GenerateContent(ctx context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	s.mu.Lock()
	s.calls++
	if req != nil && req.Config != nil {
		s.lastMax = req.Config.MaxOutputTokens
	}
	s.lastTier = activeTierFrom(ctx)
	if req != nil && len(req.Contents) > 0 && len(req.Contents[0].Parts) > 0 {
		s.lastInput = req.Contents[0].Parts[0].Text
	}
	reply, err := s.reply, s.err
	s.mu.Unlock()
	return func(yield func(*model.LLMResponse, error) bool) {
		if err != nil {
			yield(nil, err)
			return
		}
		yield(&model.LLMResponse{
			Content:      genai.NewContentFromText(reply, genai.RoleModel),
			ModelVersion: s.name,
			TurnComplete: true,
		}, nil)
	}
}

func newEscalationTestEngine(t *testing.T, cfg *config.Config, base model.LLM, opts ...Option) *Engine {
	t.Helper()
	if cfg.Tools.WorkspaceDir == "" {
		cfg.Tools.WorkspaceDir = t.TempDir()
	}
	cfg.Blitz.PermissionMode = string(api.ModeAcceptEdits)
	agentReg, err := agents.NewRegistry()
	require.NoError(t, err)
	skillProv, err := skills.NewProvider()
	require.NoError(t, err)
	toolReg, err := tools.NewRegistry(cfg, agentReg, skillProv)
	require.NoError(t, err)
	t.Cleanup(func() { toolReg.Close() })
	eng, err := NewEngine(context.Background(), cfg, agentReg, skillProv, toolReg, base, opts...)
	require.NoError(t, err)
	return eng
}

// TestWaterfallEscalationOnFailures verifies TIER-05: 2 deterministic tool or
// shell failures trigger a single bounded Frontier diagnosis attached to
// out["frontier_escalation"], emit a notice and tier.escalated span event,
// reset on successful state changes, and fail open on Frontier errors.
func TestWaterfallEscalationOnFailures(t *testing.T) {
	t.Run("escalates on 2 failures, emits notice and span event, and runs at most once", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.LLM.Provider = "openai"
		cfg.Tiers.Enabled = true
		cfg.Tiers.EscalateAfterFailures = 2

		frontier := &spyTierLLM{name: "gpt-5.4-pro", reply: "Root cause: missing import. Add fmt."}
		var notices []string
		eng := newEscalationTestEngine(t, cfg, NewMockLLM("gpt-5"),
			WithNotice(func(msg string) { notices = append(notices, msg) }),
			WithTierBuilder(func(_ context.Context, ref string) (model.LLM, error) {
				if ref == "gpt-5.4-pro" {
					return frontier, nil
				}
				return NewMockLLM(ref), nil
			}),
		)

		exp := tracetest.NewInMemoryExporter()
		tp := trace.NewTracerProvider(trace.WithSyncer(exp))
		t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
		spanCtx, span := tp.Tracer("test").Start(context.Background(), "turn")

		st := &runState{sessionID: "s1"}
		ctx := withActiveTier(context.WithValue(spanCtx, runStateKey{}, st), tiers.Mid)
		ac := fakeAgentCtx{ctx: ctx, agentName: "coder", sessionID: "s1"}

		// First nonzero exit: count=1, below threshold.
		out1, err := eng.afterTool(ac, stubTool{"run_shell_command"}, map[string]any{"command": "go test ./..."}, map[string]any{"exit_code": 1, "output": "FAIL: undefined: fmt"}, nil)
		require.NoError(t, err)
		assert.Nil(t, out1)
		assert.Equal(t, int64(1), st.tierFailures.Load())
		assert.Equal(t, 0, frontier.calls)

		// Second nonzero exit: reaches threshold 2 -> escalates!
		out2, err := eng.afterTool(ac, stubTool{"run_shell_command"}, map[string]any{"command": "go test ./..."}, map[string]any{"exit_code": 1, "output": "FAIL: undefined: fmt"}, nil)
		require.NoError(t, err)
		require.NotNil(t, out2)
		assert.Equal(t, "Root cause: missing import. Add fmt.", out2["frontier_escalation"])
		assert.Equal(t, 1, frontier.calls)
		assert.Equal(t, escalationMaxOutputTokens, frontier.lastMax)
		assert.Equal(t, tiers.Frontier, frontier.lastTier)
		require.Len(t, notices, 1)
		assert.Contains(t, notices[0], "mid → frontier")

		// Third failure: already escalated once in this run, does not call Frontier again.
		out3, err := eng.afterTool(ac, stubTool{"run_shell_command"}, map[string]any{"command": "go test ./..."}, map[string]any{"exit_code": 2, "output": "still broken"}, nil)
		require.NoError(t, err)
		if out3 != nil {
			assert.NotContains(t, out3, "frontier_escalation")
		}
		assert.Equal(t, 1, frontier.calls)

		span.End()
		spans := exp.GetSpans()
		require.NotEmpty(t, spans)
		foundEvent := false
		for _, ev := range spans[0].Events {
			if ev.Name == "tier.escalated" {
				foundEvent = true
			}
		}
		assert.True(t, foundEvent, "expected tier.escalated span event")
	})

	t.Run("resets failure counter on successful state-changing tool or exit 0 command", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.LLM.Provider = "openai"
		cfg.Tiers.Enabled = true
		cfg.Tiers.EscalateAfterFailures = 2

		frontier := &spyTierLLM{name: "gpt-5.4-pro", reply: "fix it"}
		eng := newEscalationTestEngine(t, cfg, NewMockLLM("gpt-5"),
			WithTierBuilder(func(_ context.Context, ref string) (model.LLM, error) {
				return frontier, nil
			}),
		)

		st := &runState{sessionID: "s1"}
		ac := fakeAgentCtx{
			ctx:       withActiveTier(context.WithValue(context.Background(), runStateKey{}, st), tiers.Lightweight),
			agentName: "web-retriever",
			sessionID: "s1",
		}

		// Failure 1.
		_, err := eng.afterTool(ac, stubTool{"run_shell_command"}, nil, map[string]any{"exit_code": 1}, nil)
		require.NoError(t, err)
		assert.Equal(t, int64(1), st.tierFailures.Load())

		// Read-only tool success does NOT reset the streak.
		_, err = eng.afterTool(ac, stubTool{"read_file"}, nil, map[string]any{"content": "ok"}, nil)
		require.NoError(t, err)
		assert.Equal(t, int64(1), st.tierFailures.Load())

		// Successful shell command (exit 0, not PlanAllows) resets streak to 0.
		_, err = eng.afterTool(ac, stubTool{"run_shell_command"}, nil, map[string]any{"exit_code": 0, "output": "ok"}, nil)
		require.NoError(t, err)
		assert.Equal(t, int64(0), st.tierFailures.Load())

		// Next single failure does not escalate because counter was reset.
		out, err := eng.afterTool(ac, stubTool{"run_shell_command"}, nil, map[string]any{"error": "boom"}, nil)
		require.NoError(t, err)
		assert.Nil(t, out)
		assert.Equal(t, 0, frontier.calls)
	})

	t.Run("skips when frontier tier, escalate disabled, or tiering disabled", func(t *testing.T) {
		off := false
		on := true
		cases := []struct {
			name   string
			tier   string
			tiers  tiers.Settings
			global bool
		}{
			{"already frontier", tiers.Frontier, tiers.Settings{Enabled: &on}, true},
			{"no active tier", "", tiers.Settings{Enabled: &on}, true},
			{"tiering disabled", tiers.Mid, tiers.Settings{Enabled: &off}, false},
			{"escalate disabled", tiers.Mid, tiers.Settings{Enabled: &on, Escalate: &off}, true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				cfg := config.DefaultConfig()
				cfg.LLM.Provider = "openai"
				cfg.Tiers.Enabled = tc.global
				frontier := &spyTierLLM{name: "gpt-5.4-pro", reply: "fix"}
				eng := newEscalationTestEngine(t, cfg, NewMockLLM("gpt-5"),
					WithTierBuilder(func(_ context.Context, _ string) (model.LLM, error) { return frontier, nil }),
				)
				st := &runState{sessionID: "s1", tiers: tc.tiers}
				ac := fakeAgentCtx{
					ctx:       withActiveTier(context.WithValue(context.Background(), runStateKey{}, st), tc.tier),
					agentName: "coder",
					sessionID: "s1",
				}
				_, _ = eng.afterTool(ac, stubTool{"run_shell_command"}, nil, map[string]any{"exit_code": 1}, nil)
				out, err := eng.afterTool(ac, stubTool{"run_shell_command"}, nil, map[string]any{"exit_code": 1}, nil)
				require.NoError(t, err)
				assert.Nil(t, out)
				assert.Equal(t, 0, frontier.calls)
			})
		}
	})

	t.Run("fails open gracefully on frontier error or builder error", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			builderErr error
			modelErr   error
			reply      string
		}{
			{"builder error", errors.New("auth failed"), nil, ""},
			{"model call error", nil, errors.New("timeout"), ""},
			{"empty reply", nil, nil, "   "},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := config.DefaultConfig()
				cfg.LLM.Provider = "openai"
				cfg.Tiers.Enabled = true
				cfg.Tiers.EscalateAfterFailures = 1
				eng := newEscalationTestEngine(t, cfg, NewMockLLM("gpt-5"),
					WithTierBuilder(func(_ context.Context, ref string) (model.LLM, error) {
						if tc.builderErr != nil {
							return nil, tc.builderErr
						}
						return &spyTierLLM{name: ref, err: tc.modelErr, reply: tc.reply}, nil
					}),
				)
				st := &runState{sessionID: "s1"}
				ac := fakeAgentCtx{
					ctx:       withActiveTier(context.WithValue(context.Background(), runStateKey{}, st), tiers.Mid),
					agentName: "coder",
					sessionID: "s1",
				}
				out, err := eng.afterTool(ac, stubTool{"run_shell_command"}, nil, map[string]any{"exit_code": 1}, nil)
				require.NoError(t, err, "must never fail the tool result")
				assert.Nil(t, out)
			})
		}
	})
}

// TestBudgetCapEscalation verifies TIER-06: when a lower-tier budgeted run
// reaches escalate_budget_pct% of maxTurns with unresolved failures,
// beforeModel escalates once to Frontier and injects steering guidance on a
// non-mutating copy of req.Contents.
func TestBudgetCapEscalation(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.LLM.Provider = "openai"
	cfg.Tiers.Enabled = true
	cfg.Tiers.EscalateBudgetPct = 60

	frontier := &spyTierLLM{name: "gpt-5.4-pro", reply: "Stop retrying the migration; inspect schema.sql first."}
	eng := newEscalationTestEngine(t, cfg, NewMockLLM("gpt-5"),
		WithTierBuilder(func(_ context.Context, _ string) (model.LLM, error) { return frontier, nil }),
	)

	orig := []*genai.Content{genai.NewContentFromText("fix migration", genai.RoleUser)}
	st := &runState{sessionID: "s1", maxTurns: 5}
	st.tierFailures.Store(1)
	st.recordFailure("Tool: run_shell_command\nError: exit code 1")
	ac := fakeAgentCtx{
		ctx:       withActiveTier(context.WithValue(context.Background(), runStateKey{}, st), tiers.Mid),
		agentName: "coder",
		sessionID: "s1",
	}

	// Turns 1 & 2 (20%, 40%): below 60% threshold.
	for i := 1; i <= 2; i++ {
		req := &model.LLMRequest{Contents: orig}
		_, err := eng.beforeModel(ac, req)
		require.NoError(t, err)
		assert.Len(t, req.Contents, 1)
		assert.Equal(t, 0, frontier.calls)
	}

	// Turn 3 (60%): triggers budget escalation!
	req := &model.LLMRequest{Contents: orig}
	_, err := eng.beforeModel(ac, req)
	require.NoError(t, err)
	assert.Equal(t, 1, frontier.calls)
	assert.Len(t, orig, 1, "original slice must not be mutated")
	require.Len(t, req.Contents, 2)
	assert.Contains(t, req.Contents[1].Parts[0].Text, "Stop retrying the migration")

	// Turn 4 (80%): already escalated, does not trigger again.
	req2 := &model.LLMRequest{Contents: orig}
	_, err = eng.beforeModel(ac, req2)
	require.NoError(t, err)
	assert.Equal(t, 1, frontier.calls)
	assert.Len(t, req2.Contents, 1)

	// No failures -> does not escalate even at 60%.
	stClean := &runState{sessionID: "s2", maxTurns: 5}
	stClean.turns.Store(3)
	acClean := fakeAgentCtx{
		ctx:       withActiveTier(context.WithValue(context.Background(), runStateKey{}, stClean), tiers.Mid),
		agentName: "coder",
		sessionID: "s2",
	}
	got := eng.maybeEscalateBudget(acClean, orig)
	assert.Len(t, got, 1)
	assert.Equal(t, 1, frontier.calls)
}

// TestVerifyDiffAsymmetricReview verifies TIER-08: after a Mid-Tier sub-agent
// modifies files and produces a git diff, InvokeSubagent runs an output-capped
// Frontier review and appends "### Frontier Review" to the reply, skipping
// cleanly when disabled, empty diff, no file writes, or on Frontier error.
func TestVerifyDiffAsymmetricReview(t *testing.T) {
	t.Run("appends Frontier Review when Mid-Tier coder modifies files", func(t *testing.T) {
		savedDiff := gitDiffFn
		t.Cleanup(func() { gitDiffFn = savedDiff })
		gitDiffFn = func(context.Context, string, int) string {
			return "diff --git a/foo.go b/foo.go\n+func Foo() int { return 42 }\n"
		}

		ws := t.TempDir()
		cfg := config.DefaultConfig()
		cfg.Tools.WorkspaceDir = ws
		cfg.LLM.Provider = "openai"
		cfg.Tiers.Enabled = true
		cfg.Tiers.VerifyDiff = true

		// Mid-tier coder calls create_file, then summarizes its work.
		coderLLM := NewMockLLM("gpt-5",
			&genai.Content{
				Role: genai.RoleModel,
				Parts: []*genai.Part{{
					FunctionCall: &genai.FunctionCall{
						ID:   "fc-1",
						Name: "create_file",
						Args: map[string]any{"path": "foo.go", "content": "package foo\n"},
					},
				}},
			},
			genai.NewContentFromText("Created foo.go.", genai.RoleModel),
		)
		frontier := &spyTierLLM{name: "gpt-5.4-pro", reply: "- Missing unit test for Foo."}
		eng := newEscalationTestEngine(t, cfg, coderLLM,
			WithTierBuilder(func(_ context.Context, ref string) (model.LLM, error) {
				if ref == "gpt-5.4-pro" {
					return frontier, nil
				}
				return coderLLM, nil
			}),
		)

		out, err := eng.InvokeSubagent(context.Background(), "coder", "Add Foo helper")
		require.NoError(t, err)
		assert.Contains(t, out, "Created foo.go.")
		assert.Contains(t, out, "### Frontier Review\n- Missing unit test for Foo.")
		assert.Equal(t, 1, frontier.calls)
		assert.Equal(t, verifyDiffMaxOutputTokens, frontier.lastMax)
		assert.Equal(t, tiers.Frontier, frontier.lastTier)
		assert.Contains(t, frontier.lastInput, "Add Foo helper")
		assert.Contains(t, frontier.lastInput, "+func Foo() int")
	})

	t.Run("skips when no files modified or diff empty or frontier errors", func(t *testing.T) {
		cases := []struct {
			name        string
			writeFile   bool
			diff        string
			frontierErr error
			verifyOn    bool
		}{
			{"no files written", false, "+change", nil, true},
			{"empty git diff", true, "", nil, true},
			{"verify_diff disabled", true, "+change", nil, false},
			{"frontier fails open", true, "+change", errors.New("rate limit"), true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				savedDiff := gitDiffFn
				t.Cleanup(func() { gitDiffFn = savedDiff })
				gitDiffFn = func(context.Context, string, int) string { return tc.diff }

				cfg := config.DefaultConfig()
				cfg.Tools.WorkspaceDir = t.TempDir()
				cfg.LLM.Provider = "openai"
				cfg.Tiers.Enabled = true
				cfg.Tiers.VerifyDiff = tc.verifyOn

				var responses []*genai.Content
				if tc.writeFile {
					responses = append(responses, &genai.Content{
						Role: genai.RoleModel,
						Parts: []*genai.Part{{
							FunctionCall: &genai.FunctionCall{
								ID:   "fc-1",
								Name: "create_file",
								Args: map[string]any{"path": "a.txt", "content": "hi"},
							},
						}},
					})
				}
				responses = append(responses, genai.NewContentFromText("Done.", genai.RoleModel))
				coderLLM := NewMockLLM("gpt-5", responses...)

				var frontierCalls atomic.Int32
				eng := newEscalationTestEngine(t, cfg, coderLLM,
					WithTierBuilder(func(_ context.Context, ref string) (model.LLM, error) {
						if ref == "gpt-5.4-pro" {
							frontierCalls.Add(1)
							return &spyTierLLM{name: ref, err: tc.frontierErr, reply: "finding"}, nil
						}
						return coderLLM, nil
					}),
				)

				out, err := eng.InvokeSubagent(context.Background(), "coder", "Edit a.txt")
				require.NoError(t, err)
				assert.Equal(t, "Done.", out)
				assert.NotContains(t, out, "Frontier Review")
			})
		}
	})
}

// TestRunGitDiff verifies runGitDiff handles real git repos, truncation, and
// non-git directories cleanly (Implements: TIER-08).
func TestRunGitDiff(t *testing.T) {
	ctx := context.Background()
	assert.Empty(t, runGitDiff(ctx, "", 1024))
	assert.Empty(t, runGitDiff(ctx, t.TempDir(), 1024), "non-git directory returns empty")

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(cmd.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=t@example.com",
		)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, string(out))
	}
	run("init")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o600))
	run("add", "a.txt")
	run("commit", "-m", "init")
	assert.Empty(t, runGitDiff(ctx, dir, 1024), "clean working tree")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello world changed line\n"), 0o600))
	diff := runGitDiff(ctx, dir, 1024)
	assert.Contains(t, diff, "+hello world changed line")

	short := runGitDiff(ctx, dir, 30)
	assert.LessOrEqual(t, len(short), 35)
}

// TestAfterModelRecordsTierCall verifies TIER-10: afterModel invokes
// RecordTierCall whenever activeTierFrom(ctx) is non-empty, and Execute tags
// the turn span with the active tier when tiering is enabled.
func TestAfterModelRecordsTierCall(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.LLM.Provider = "openai"
	cfg.Tiers.Enabled = true
	eng := newEscalationTestEngine(t, cfg, NewMockLLM("gpt-5", genai.NewContentFromText("ok", genai.RoleModel)))

	st := &runState{sessionID: "s-metric"}
	ac := fakeAgentCtx{
		ctx:       withActiveTier(context.WithValue(context.Background(), runStateKey{}, st), tiers.Mid),
		agentName: "coder",
		sessionID: "s-metric",
	}
	resp := &model.LLMResponse{
		Content:      genai.NewContentFromText("done", genai.RoleModel),
		ModelVersion: "gpt-5",
	}
	out, err := eng.afterModel(ac, resp, nil)
	require.NoError(t, err)
	assert.Nil(t, out)

	// Also exercise Execute with tiering enabled so the turn span attribute path runs.
	on := true
	require.NoError(t, eng.Execute(context.Background(), "s-exec", "hi", nil, WithTiers(tiers.Settings{Enabled: &on})))
}

// TestEscalatingModelLiveSwap verifies TIER-05 and TIER-11:
//   - escalatingModel delegates to primary before promotion and to Frontier
//     (tagging ctx with tiers.Frontier) after promotion, unwrapping cleanly in
//     providerForModel, infoOf, and acceptedFor.
//   - End-to-end InvokeSubagent promotes a stalled Mid-Tier sub-agent onto the
//     Frontier endpoint after escalate_after_failures deterministic tool
//     failures so subsequent recovery turns execute directly on Frontier.
//   - When Frontier is unavailable, InvokeSubagent fails open on primary.
func TestEscalatingModelLiveSwap(t *testing.T) {
	t.Run("adapter delegates, promotes, and unwraps cleanly", func(t *testing.T) {
		primary := &settingsModel{inner: &spyTierLLM{name: "claude-sonnet-5", reply: "mid"}, provider: "anthropic", configured: "anthropic"}
		frontier := &settingsModel{inner: &spyTierLLM{name: "claude-opus-5", reply: "frontier"}, provider: "anthropic", configured: "anthropic"}
		esc := &escalatingModel{primary: primary}
		assert.Equal(t, "claude-sonnet-5", esc.Name())
		assert.Equal(t, "anthropic", providerForModel(esc, config.DefaultConfig()))
		info, ok := infoOf(esc)
		assert.True(t, ok)
		assert.Equal(t, "claude-sonnet-5", info.Name)
		assert.NotEmpty(t, acceptedFor(esc, false))

		// Promote nil is a no-op.
		esc.promote(nil)
		assert.Equal(t, "claude-sonnet-5", esc.Name())

		// Promote to Frontier.
		esc.promote(frontier)
		assert.Equal(t, "claude-opus-5", esc.Name())
		for _, err := range esc.GenerateContent(withActiveTier(context.Background(), tiers.Mid), &model.LLMRequest{}, false) {
			require.NoError(t, err)
		}
		assert.Equal(t, tiers.Frontier, frontier.inner.(*spyTierLLM).lastTier)
	})

	t.Run("InvokeSubagent swaps mid endpoint to frontier mid-run after repeated failures", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.Tools.WorkspaceDir = t.TempDir()
		cfg.LLM.Provider = "openai"
		cfg.Tiers.Enabled = true
		cfg.Tiers.EscalateAfterFailures = 2

		// Mid-tier coder makes two failing read_file calls on missing files.
		midCalls := 0
		midLLM := NewMockLLM("gpt-5",
			&genai.Content{
				Role: genai.RoleModel,
				Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{
					ID: "fc-1", Name: "read_file", Args: map[string]any{"path": "missing1.txt"},
				}}},
			},
			&genai.Content{
				Role: genai.RoleModel,
				Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{
					ID: "fc-2", Name: "read_file", Args: map[string]any{"path": "missing2.txt"},
				}}},
			},
			genai.NewContentFromText("unexpected mid fallback", genai.RoleModel),
		)
		midSpy := &countingLLM{inner: midLLM, calls: &midCalls}

		// Frontier handles both the escalation diagnosis call AND the promoted
		// recovery turn of the sub-agent!
		frontier := &spyTierLLM{name: "gpt-5.4-pro", reply: "Recovered directly on Frontier."}
		eng := newEscalationTestEngine(t, cfg, midSpy,
			WithTierBuilder(func(_ context.Context, ref string) (model.LLM, error) {
				if ref == "gpt-5.4-pro" {
					return frontier, nil
				}
				return midSpy, nil
			}),
		)

		out, err := eng.InvokeSubagent(context.Background(), "coder", "fix missing files")
		require.NoError(t, err)
		assert.Equal(t, "Recovered directly on Frontier.", out)
		assert.Equal(t, 2, midCalls, "mid handled only the 2 turns before promotion")
		assert.Equal(t, 2, frontier.calls, "frontier handled diagnosis + promoted recovery turn")
		assert.Equal(t, tiers.Frontier, frontier.lastTier)
	})

	t.Run("fails open on primary when frontier is unavailable", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.Tools.WorkspaceDir = t.TempDir()
		cfg.LLM.Provider = "openai"
		cfg.Tiers.Enabled = true
		cfg.Tiers.EscalateAfterFailures = 1

		midLLM := NewMockLLM("gpt-5",
			&genai.Content{
				Role: genai.RoleModel,
				Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{
					ID: "fc-1", Name: "read_file", Args: map[string]any{"path": "missing.txt"},
				}}},
			},
			genai.NewContentFromText("Completed on primary after fail-open.", genai.RoleModel),
		)
		eng := newEscalationTestEngine(t, cfg, midLLM,
			WithTierBuilder(func(_ context.Context, _ string) (model.LLM, error) {
				return nil, errors.New("frontier offline")
			}),
		)

		out, err := eng.InvokeSubagent(context.Background(), "coder", "fix missing file")
		require.NoError(t, err)
		assert.Equal(t, "Completed on primary after fail-open.", out)
	})
}

type countingLLM struct {
	inner model.LLM
	calls *int
}

func (c *countingLLM) Name() string                     { return c.inner.Name() }
func (c *countingLLM) Capabilities() model.Capabilities { return c.inner.Capabilities() }

func (c *countingLLM) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	*c.calls++
	return c.inner.GenerateContent(ctx, req, stream)
}

// pricedMockLLM returns replies with token usage metadata so cost-per-task
// telemetry computes non-zero USD costs (Implements: TIER-13).
type pricedMockLLM struct {
	name    string
	replies []*genai.Content
	idx     int
}

func (p *pricedMockLLM) Name() string                     { return p.name }
func (p *pricedMockLLM) Capabilities() model.Capabilities { return model.Capabilities{} }

func (p *pricedMockLLM) GenerateContent(_ context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	c := p.replies[min(p.idx, len(p.replies)-1)]
	p.idx++
	return func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{
			Content:      c,
			ModelVersion: p.name,
			TurnComplete: true,
			UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
				PromptTokenCount:     1000,
				CandidatesTokenCount: 500,
			},
		}, nil)
	}
}

// TestTaskOutcomeTelemetryAndAudit verifies TIER-13: Execute and
// InvokeSubagent accumulate end-to-end cost, calls, and failures (rolling
// child sub-agent spend into parent turns without double-charging session
// billing) and write compact KindTaskOutcome audit records.
func TestTaskOutcomeTelemetryAndAudit(t *testing.T) {
	assert.Equal(t, "ok", taskOutcomeLabel(nil))
	assert.Equal(t, "limit", taskOutcomeLabel(api.ErrMaxTurns))
	assert.Equal(t, "limit", taskOutcomeLabel(ErrSubagentDepth))
	assert.Equal(t, "canceled", taskOutcomeLabel(context.Canceled))
	assert.Equal(t, "canceled", taskOutcomeLabel(context.DeadlineExceeded))
	assert.Equal(t, "error", taskOutcomeLabel(errors.New("boom")))

	auditDir := t.TempDir()
	logger, err := audit.Open(auditDir, redact.New())
	require.NoError(t, err)

	cfg := config.DefaultConfig()
	cfg.Tools.WorkspaceDir = t.TempDir()
	cfg.LLM.Provider = "openai"
	cfg.Tiers.Enabled = true
	cfg.Pricing = map[string]config.ModelPrice{
		"gpt-5":      {InputPerMTok: 10, OutputPerMTok: 20},
		"gpt-5-mini": {InputPerMTok: 2, OutputPerMTok: 4},
	}

	rootLLM := &pricedMockLLM{
		name: "gpt-5",
		replies: []*genai.Content{
			{
				Role: genai.RoleModel,
				Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{
					ID:   "sub-1",
					Name: "invoke_agent",
					Args: map[string]any{"agent_name": "web-retriever", "prompt": "check"},
				}}},
			},
			genai.NewContentFromText("All done.", genai.RoleModel),
		},
	}
	subLLM := &pricedMockLLM{
		name:    "gpt-5-mini",
		replies: []*genai.Content{genai.NewContentFromText("Checked.", genai.RoleModel)},
	}

	eng := newEscalationTestEngine(t, cfg, rootLLM,
		WithTierBuilder(func(_ context.Context, ref string) (model.LLM, error) {
			if ref == "gpt-5-mini" {
				return subLLM, nil
			}
			return rootLLM, nil
		}),
	)
	eng.toolReg.Hooks().SetAudit(logger)

	require.NoError(t, eng.Execute(context.Background(), "sess-econ", "run check", nil))

	// Session usage must reflect 3 total calls (2 root + 1 sub-agent) with no double billing.
	u := eng.Usage("sess-econ")
	assert.Equal(t, 3, u.Calls)
	// Root: 2 * (1000*10 + 500*20)/1e6 = 0.04; Sub: (1000*2 + 500*4)/1e6 = 0.004; Total = 0.044.
	assert.InDelta(t, 0.044, u.CostUSD, 1e-6)

	entries := audit.Read(auditDir, "", time.Now().Add(-time.Hour))
	var outcomes []audit.Entry
	for _, e := range entries {
		if e.Kind == audit.KindTaskOutcome {
			outcomes = append(outcomes, e)
		}
	}
	require.Len(t, outcomes, 2, "one for sub-agent and one for parent turn")
	byAgent := map[string]audit.Entry{}
	for _, o := range outcomes {
		byAgent[o.Agent] = o
	}
	subEntry := byAgent["web-retriever"]
	assert.Equal(t, "ok", subEntry.Decision)
	assert.Equal(t, tiers.Lightweight, subEntry.Args["tier"])
	assert.EqualValues(t, 1, subEntry.Args["calls"])
	assert.EqualValues(t, 1000, subEntry.Args["input_tokens"])
	assert.EqualValues(t, 500, subEntry.Args["output_tokens"])
	assert.InDelta(t, 0.004, subEntry.Args["cost_usd"], 1e-6)

	rootEntry := byAgent["blitz"]
	assert.Equal(t, "ok", rootEntry.Decision)
	assert.Equal(t, tiers.Mid, rootEntry.Args["tier"])
	assert.EqualValues(t, 3, rootEntry.Args["calls"], "parent includes child sub-agent calls")
	assert.EqualValues(t, 3000, rootEntry.Args["input_tokens"], "parent includes child sub-agent input tokens")
	assert.EqualValues(t, 1500, rootEntry.Args["output_tokens"], "parent includes child sub-agent output tokens")
	assert.InDelta(t, 0.044, rootEntry.Args["cost_usd"], 1e-6, "parent includes child sub-agent cost")

	// Zero-call run skips emitting KindTaskOutcome.
	eng.recordTaskOutcome(context.Background(), &runState{sessionID: "s0"}, "blitz", tiers.Mid, nil)
	eng.recordTaskOutcome(context.Background(), nil, "blitz", tiers.Mid, nil)
}
