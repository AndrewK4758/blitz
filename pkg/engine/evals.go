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

package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/evals"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/retail-cortex/blitz/pkg/engine/session"
	"github.com/retail-cortex/blitz/pkg/engine/skills"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/retail-cortex/blitz/pkg/enterprise"
	"github.com/retail-cortex/blitz/pkg/i18n"
	"github.com/retail-cortex/blitz/pkg/textutil"
)

// Evals (spec_042_evals): each case's prompt runs on each agent the eval
// names, unattended, in a session of its own that's deleted after; its
// output is scored against the expected one.

// Each case's limits: model calls, the agent's time, the scoring's
// time, and the whole case's (setting up and cleaning up included), so a
// case that hangs ends as an error and the run goes on to the next.
var (
	evalMaxTurns     = 25
	evalTimeout      = 5 * time.Minute
	evalScoreTimeout = 2 * time.Minute
	evalCaseTimeout  = evalTimeout + evalScoreTimeout + time.Minute
)

// ProjectEvalsDir is where the workspace's evals are: .agents/evals, or
// for the home workspace the user's global evals (~/.blitz/evals), as its
// jobs are the global jobs (spec_042_evals EV-40).
func (w *Workspace) ProjectEvalsDir() string { return evalsDir(w.Dir()) }

// evalsDir is the evals folder of the workspace at dir.
func evalsDir(dir string) string {
	if config.IsHomeWorkspace("", dir) {
		return config.UserEvalsDir("")
	}
	return filepath.Join(dir, ".agents", "evals")
}

// Evals are the workspace's evals, read afresh, by name.
func (w *Workspace) Evals() []evals.Eval { return evals.Load(w.ProjectEvalsDir()) }

// SaveEval writes an eval in .agents/evals, returning it as read back, or
// the problems that keep it from being saved.
func (w *Workspace) SaveEval(e evals.Eval, previous string) (evals.Eval, []string, error) {
	path, probs, err := evals.Save(w.ProjectEvalsDir(), e, previous)
	if err != nil || len(probs) > 0 {
		return evals.Eval{}, probs, err
	}
	return w.eval(strings.TrimSuffix(filepath.Base(path), ".md"))
}

// DeleteEval removes an eval from .agents/evals.
func (w *Workspace) DeleteEval(name string) error { return evals.Delete(w.ProjectEvalsDir(), name) }

func (w *Workspace) eval(name string) (evals.Eval, []string, error) {
	for _, e := range w.Evals() {
		if e.Name == name {
			return e, nil, nil
		}
	}
	return evals.Eval{}, nil, fmt.Errorf("%w: %q", api.ErrUnknownEval, name)
}

// EvalRuns are an eval's recorded runs, newest first ("skill:<name>":
// a skill's scenario runs).
func (w *Workspace) EvalRuns(name string, limit int) ([]api.EvalRun, error) {
	return w.evalRuns.List(w.Dir(), name, limit)
}

// RunEval runs eval name: each case (or those o.Cases names) on each of
// its agents (the active one when it names none), one after another, and
// records the run. An eval with a problem, or that names no case asked
// for, isn't run.
func (w *Workspace) RunEval(ctx context.Context, name string, o api.EvalOptions) (api.EvalRun, error) {
	w.RefreshAgents(ctx)
	if skill, ok := strings.CutPrefix(name, api.SkillEvalPrefix); ok {
		return w.runSkillScenarios(ctx, name, skill, o) // a skill's scenarios (SK-111)
	}
	e, _, err := w.eval(name)
	if err != nil {
		return api.EvalRun{}, err
	}
	if e.Problem != "" {
		return api.EvalRun{}, fmt.Errorf("%w: %s", api.ErrEvalNotRunnable, e.Problem)
	}
	cases := e.Cases
	if len(o.Cases) > 0 {
		cases = slices.DeleteFunc(slices.Clone(cases), func(c evals.Case) bool { return !slices.Contains(o.Cases, c.ID) })
	}
	if len(cases) == 0 {
		return api.EvalRun{}, fmt.Errorf("%w: it has no case to run", api.ErrEvalNotRunnable)
	}
	agents := e.Agents
	if len(agents) == 0 {
		agents = []string{w.engine.ActiveAgent()}
	}
	run := api.EvalRun{ID: newRunID(), Workspace: w.Dir(), Eval: name, Started: time.Now(), Status: api.EvalRunning}
	if o.OnStart != nil {
		o.OnStart(run)
	}
	score, err := w.evalScorer(ctx, e)
	if err != nil {
		run.Status, run.Error, run.Duration = api.EvalFailed, err.Error(), time.Since(run.Started)
		return run, w.recordEval(run)
	}
	note := w.evalSkillNote(e.Skills)
	for _, c := range cases {
		for _, agent := range agents {
			if ctx.Err() != nil {
				break
			}
			r := w.runEvalCase(ctx, e, c, agent, note, score)
			run.Results = append(run.Results, r)
			addEvalRunUsage(&run, r)
			if o.OnResult != nil {
				o.OnResult(r)
			}
		}
	}
	run.Duration = time.Since(run.Started)
	counts := run.Counts()
	switch {
	case ctx.Err() != nil:
		run.Status = api.EvalStopped
	case counts[api.EvalFail] > 0 || slices.ContainsFunc(run.Results, func(r api.EvalResult) bool { return r.Status == api.EvalError && r.Scope == evals.Fail }):
		run.Status = api.EvalFailed
	default:
		run.Status = api.EvalPassed
	}
	return run, w.recordEval(run)
}

func (w *Workspace) recordEval(run api.EvalRun) error {
	if err := w.evalRuns.Append(run); err != nil {
		w.warn("recording the eval run: " + err.Error())
	}
	if run.Status != api.EvalRunning {
		ended := run.Started.Add(run.Duration)
		summary := run.Error
		if summary == "" {
			summary = fmt.Sprintf("%d results", len(run.Results))
		}
		w.reportRun(enterprise.RunReport{Kind: "eval", Name: run.Eval, Status: string(run.Status), Workspace: filepath.Base(w.Dir()),
			StartedAt: run.Started, EndedAt: &ended, CostUSD: run.CostUSD, Summary: summary})
	}
	return nil
}

func addEvalResultUsage(r *api.EvalResult, u api.Usage) {
	r.CostUSD += u.CostUSD
	r.InputTokens += u.Input
	r.OutputTokens += u.Output
	r.CachedTokens += u.Cached
	r.Calls += u.Calls
}

func addEvalRunUsage(run *api.EvalRun, r api.EvalResult) {
	run.CostUSD += r.CostUSD
	run.InputTokens += r.InputTokens
	run.OutputTokens += r.OutputTokens
	run.CachedTokens += r.CachedTokens
	run.Calls += r.Calls
}

// scorer scores a case's output: 0 to 1, why, and what scoring used.
type scorer func(ctx context.Context, c evals.Case, output string) (score float64, why string, usage api.Usage, err error)

// evalScorer is how e's near cases are scored: by the judge (the
// suggestions model, as rules are), or by the embeddings of
// search.embedding_model.
func (w *Workspace) evalScorer(ctx context.Context, e evals.Eval) (scorer, error) {
	if e.Near != evals.Embedding {
		return func(ctx context.Context, c evals.Case, output string) (float64, string, api.Usage, error) {
			spent := api.Usage{Priced: true}
			ask := func(ctx context.Context, instruction, prompt string) (string, error) {
				llm, err := w.suggestionsModel(ctx)
				if err != nil {
					return "", fmt.Errorf("%s", ModelErrorSummary(err, w.settings()))
				}
				reply, served, usage, err := runtime.Ask(ctx, llm, instruction, prompt)
				spent.Add(w.engine.EstimateUsage(served, usage))
				return reply, err
			}
			score, why, err := evals.JudgeNear(ctx, ask, c.Prompt, c.Output, output)
			return score, why, spent, err
		}, nil
	}
	ref := w.cfg.Search.EmbeddingModel
	if strings.TrimSpace(ref) == "" {
		return nil, errors.New("near: embedding needs an embedding model (search.embedding_model)")
	}
	emb, err := newEmbedder(ctx, w.cfg, ref)
	if err != nil || emb == nil {
		return nil, fmt.Errorf("the embedding model %s: %v", ref, err)
	}
	var mu sync.Mutex
	cache := map[string][]float32{} // an expected output's vector, once
	return func(ctx context.Context, c evals.Case, output string) (float64, string, api.Usage, error) {
		mu.Lock()
		want, ok := cache[c.Output]
		mu.Unlock()
		texts := []string{output}
		if !ok {
			texts = append(texts, c.Output)
		}
		vecs, err := emb.Embed(ctx, texts)
		if err != nil || len(vecs) != len(texts) {
			return 0, "", api.Usage{}, fmt.Errorf("embedding the outputs: %v", err)
		}
		if !ok {
			want = vecs[1]
			mu.Lock()
			cache[c.Output] = want
			mu.Unlock()
		}
		return evals.Cosine(vecs[0], want), "", api.Usage{}, nil
	}, nil
}

// evalSkillNote is what goes to the agent with each prompt for the
// eval's skills, as \skill-name sends it; skills the workspace hasn't are
// left out.
func (w *Workspace) evalSkillNote(names []string) string {
	var list []*skills.Skill
	for _, n := range names {
		if s, ok := w.skills.Get(n); ok {
			list = append(list, s)
		}
	}
	return skillNote(list)
}

// runEvalCase runs one case on one agent and scores it. The case runs in
// a session of its own (deleted after), unattended: files aren't changed
// and commands aren't run; the web and MCP tools only when the eval allows
// them.
func (w *Workspace) runEvalCase(ctx context.Context, e evals.Eval, c evals.Case, agent, note string, score scorer) (r api.EvalResult) {
	// r is named so the deferred duration reaches the caller.
	r = api.EvalResult{Case: c.ID, Name: c.Name, Agent: agent, Type: c.Type, Scope: c.Scope, Prompt: c.Prompt, Expected: c.Output}
	if c.Type == evals.Near {
		r.Threshold = c.Threshold
	}
	started := time.Now()
	defer func() { r.Duration = time.Since(started) }()
	run := ctx // the run's: stopping it isn't a timeout
	ctx, cancel := context.WithTimeout(ctx, evalCaseTimeout)
	defer cancel()
	fail := func(err error) api.EvalResult {
		if run.Err() == nil && ctx.Err() != nil {
			err = fmt.Errorf("the case took longer than %s: %w", evalCaseTimeout, err)
		}
		r.Status, r.Reason = api.EvalError, err.Error()
		r.Duration = time.Since(started)
		return r
	}
	if _, ok := w.agents.Get(agent); !ok && agent != w.engine.ActiveAgent() {
		return fail(fmt.Errorf("agent %q isn't defined", agent))
	}
	output, spent, refusals, err := w.unattended(ctx, fmt.Sprintf("eval %s %s", e.Name, c.ID), agent, api.Turn{Text: c.Prompt, Prompt: c.Prompt + note}, e.Allow, nil)
	addEvalResultUsage(&r, spent)
	r.Refusals = refusals
	if err != nil {
		return fail(err)
	}
	r.Output = output
	pass := false
	if c.Type == evals.Exact {
		pass = evals.ExactMatch(c.Output, output)
		r.Score = map[bool]float64{true: 1}[pass]
	} else {
		sctx, done := context.WithTimeout(ctx, evalScoreTimeout)
		s, why, scoreUsage, err := score(sctx, c, w.secretRedactor().String(output))
		timedOut := sctx.Err() == context.DeadlineExceeded && ctx.Err() == nil
		done()
		addEvalResultUsage(&r, scoreUsage)
		if timedOut {
			return fail(fmt.Errorf("scoring took longer than %s", evalScoreTimeout))
		}
		if err != nil {
			return fail(fmt.Errorf("scoring: %w", err))
		}
		r.Score, r.Reason = s, why
		pass = s >= c.Threshold
	}
	r.Status = api.EvalPass
	if !pass {
		r.Status = cmp.Or(c.Scope, evals.Fail)
	}
	return r
}

// unattended runs one turn t on agent in a session of its own, deleted
// after, unattended (tools.Unattended): file changes, deletions and
// commands are refused and returned; the web and MCP tools only when
// allow says. t's Text is the prompt as shown, Prompt as sent; without
// limits of its own, it gets an eval's. on (nil: none) sees each event.
// It returns the answer and its token/cost usage.
func (w *Workspace) unattended(ctx context.Context, label, agent string, t api.Turn, allow []string, on func(api.Event)) (output string, usage api.Usage, refusals []string, err error) {
	st, err := session.NewStorage(w.cfg.Session.StorageDir)
	if err != nil {
		return "", api.Usage{}, nil, err
	}
	st.SetWorkspace(w.Dir())
	rec, err := st.CreateSession(session.NewSessionID(), label, agent)
	if err != nil {
		st.Release()
		return "", api.Usage{}, nil, err
	}
	rec.Origin = session.OriginEval
	defer func() {
		st.Release()
		_ = st.Delete(rec.ID)
	}()
	var mu sync.Mutex
	decide := func(_ context.Context, req api.ApprovalRequest) (api.Decision, error) {
		if (req.Kind == api.ActionNetwork && slices.Contains(allow, evals.AllowNetwork)) || (req.Kind == api.ActionMCP && slices.Contains(allow, evals.AllowMCP)) {
			return api.DecisionOnce, nil
		}
		mu.Lock()
		refusals = append(refusals, textutil.Ellipsize(req.Tool+": "+req.Detail, 200))
		mu.Unlock()
		return api.DecisionDeny, nil
	}
	if on == nil {
		on = func(api.Event) {}
	}
	var own string
	if t.MaxTurns == 0 {
		own = i18n.T("guardrail.limit_eval", "n", evalMaxTurns)
	}
	t.MaxTurns, t.Timeout = cmp.Or(t.MaxTurns, evalMaxTurns), cmp.Or(t.Timeout, evalTimeout)
	// An eval's or a scenario's model-call limit is fixed; a scheduled
	// reflection's cost is [harness] max_cost_usd, the only one of them
	// with a cost limit.
	hints := limitHints{turns: own, cost: i18n.T("guardrail.limit_harness")}
	res, err := w.run(tools.Unattended(ctx, decide), rec.ID, turn{Turn: t, limits: hints, agent: agent}, on, st, runtime.WithAgent(agent))
	usage = w.engine.Usage(rec.ID)
	mu.Lock()
	defer mu.Unlock()
	return res.Output, usage, slices.Clone(refusals), err
}
