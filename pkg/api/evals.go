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

package api

import (
	"errors"
	"fmt"
	"time"
)

// Evals (spec_042_evals): cases in .agents/evals/<name>.md, run against
// agents and scored.

// An eval result's status: it passed, or what its failure means by the
// case's scope; error is a case that couldn't be run or scored.
const (
	EvalPass  = "pass"
	EvalFail  = "fail"
	EvalWarn  = "warn"
	EvalInfo  = "info"
	EvalError = "error"
)

// An eval run's status.
const (
	EvalRunning = "running"
	EvalPassed  = "passed"
	EvalFailed  = "failed"
	EvalStopped = "stopped"
)

// ErrUnknownEval means the workspace has no eval of that name.
var ErrUnknownEval = errors.New("no such eval")

// ErrEvalNotRunnable means the eval has a problem, or no case to run.
var ErrEvalNotRunnable = errors.New("the eval can't run")

// EvalResult is one case run by one agent, and its score.
type EvalResult struct {
	Case  string `json:"case"`
	Name  string `json:"name,omitempty"`
	Agent string `json:"agent"`
	// Type is exact or near; Scope is fail, warn or info.
	Type  string `json:"type"`
	Scope string `json:"scope"`
	// Status is EvalPass, or EvalFail, EvalWarn or EvalInfo (the case's
	// scope) when it didn't pass, or EvalError.
	Status    string  `json:"status"`
	Score     float64 `json:"score"`
	Threshold float64 `json:"threshold,omitempty"`
	Prompt    string  `json:"prompt"`
	Expected  string  `json:"expected"`
	Output    string  `json:"output"`
	// Reason is the judge's, or why the case couldn't be run or scored.
	Reason string `json:"reason,omitempty"`
	// Refusals are the actions the eval didn't allow, as "tool: detail".
	Refusals     []string      `json:"refusals,omitempty"`
	CostUSD      float64       `json:"cost_usd,omitempty"`
	InputTokens  int64         `json:"input_tokens,omitempty"`
	OutputTokens int64         `json:"output_tokens,omitempty"`
	CachedTokens int64         `json:"cached_tokens,omitempty"`
	Calls        int           `json:"calls,omitempty"`
	Duration     time.Duration `json:"duration"`
	// SkillsUsed are the skills the agent used (a skill's scenario,
	// spec_013_skills SK-111).
	SkillsUsed []string `json:"skills_used,omitempty"`
}

// TotalTokens returns the sum of input and output tokens recorded for the result.
func (r EvalResult) TotalTokens() int64 { return r.InputTokens + r.OutputTokens }

// SkillEvalPrefix names a skill's scenarios as an eval: RunEval,
// EvalRuns and blitz eval take "skill:<name>" (spec_013_skills SK-111).
const SkillEvalPrefix = "skill:"

// SkillTry is a prompt tried once with a skill (SK-112): what the agent
// answered, the skills it used, and whether this one was among them.
type SkillTry struct {
	Skill, Agent, Prompt string
	Output               string
	SkillsUsed           []string
	// Triggered: the agent used the skill; Forced: it was given it.
	Triggered, Forced bool
	Refusals          []string
	CostUSD           float64
	Duration          time.Duration
}

// EvalRun is a run of an eval: every case (or those asked for) by every
// agent it names.
type EvalRun struct {
	ID        string        `json:"id"`
	Workspace string        `json:"workspace"`
	Eval      string        `json:"eval"`
	Started   time.Time     `json:"started"`
	Duration  time.Duration `json:"duration"`
	// Status is EvalPassed (no fail-scope case failed or errored),
	// EvalFailed, EvalStopped or, while it runs, EvalRunning.
	Status       string       `json:"status"`
	Results      []EvalResult `json:"results"`
	CostUSD      float64      `json:"cost_usd,omitempty"`
	InputTokens  int64        `json:"input_tokens,omitempty"`
	OutputTokens int64        `json:"output_tokens,omitempty"`
	CachedTokens int64        `json:"cached_tokens,omitempty"`
	Calls        int          `json:"calls,omitempty"`
	// Error is why the run couldn't start or finish.
	Error string `json:"error,omitempty"`
}

// TotalTokens returns the sum of input and output tokens recorded for the run.
func (r EvalRun) TotalTokens() int64 { return r.InputTokens + r.OutputTokens }

// EvalComparison compares a candidate eval run against a baseline run for
// quality preservation and token efficiency.
type EvalComparison struct {
	Complete             bool    `json:"complete"`
	BaselinePassRate     float64 `json:"baseline_pass_rate"`
	CandidatePassRate    float64 `json:"candidate_pass_rate"`
	PassRateDelta        float64 `json:"pass_rate_delta"`
	BaselineMeanScore    float64 `json:"baseline_mean_score"`
	CandidateMeanScore   float64 `json:"candidate_mean_score"`
	MeanScoreDelta       float64 `json:"mean_score_delta"`
	BaselineTotalTokens  int64   `json:"baseline_total_tokens"`
	CandidateTotalTokens int64   `json:"candidate_total_tokens"`
	TokenDelta           int64   `json:"token_delta"`
	TokenSavingFraction  float64 `json:"token_saving_fraction"`
	Accepted             bool    `json:"accepted"`
	Reason               string  `json:"reason,omitempty"`
}

type evalPair struct{ base, cand EvalResult }

func matchEvalPairs(baseline, candidate []EvalResult) []evalPair {
	type pairKey struct{ caseID, agent string }
	candByKey := make(map[pairKey][]EvalResult, len(candidate))
	for _, r := range candidate {
		k := pairKey{r.Case, r.Agent}
		candByKey[k] = append(candByKey[k], r)
	}
	var matched []evalPair
	for _, b := range baseline {
		k := pairKey{b.Case, b.Agent}
		list := candByKey[k]
		if len(list) == 0 {
			continue
		}
		matched = append(matched, evalPair{base: b, cand: list[0]})
		candByKey[k] = list[1:]
	}
	return matched
}

func evalIncompleteReason(baseline, candidate EvalRun, hasError bool, baseTokens, candTokens int64) string {
	switch {
	case len(baseline.Results) == 0 || len(candidate.Results) == 0:
		return "incomplete: eval run has no results"
	case baseline.Status == EvalRunning || baseline.Status == EvalStopped || baseline.Error != "":
		return "incomplete: baseline run did not complete"
	case candidate.Status == EvalRunning || candidate.Status == EvalStopped || candidate.Error != "":
		return "incomplete: candidate run did not complete"
	case hasError:
		return "incomplete: matched case ended in error"
	case baseTokens <= 0 || candTokens <= 0:
		return "incomplete: measured total tokens must be > 0"
	default:
		return ""
	}
}

func evalAcceptanceReason(c EvalComparison) (accepted bool, reason string) {
	const eps = 1e-12
	switch {
	case c.PassRateDelta < -eps:
		return false, fmt.Sprintf("rejected: pass rate regressed (%.3f -> %.3f)", c.BaselinePassRate, c.CandidatePassRate)
	case c.MeanScoreDelta < -eps:
		return false, fmt.Sprintf("rejected: mean score regressed (%.3f -> %.3f)", c.BaselineMeanScore, c.CandidateMeanScore)
	case c.CandidateTotalTokens >= c.BaselineTotalTokens:
		return false, fmt.Sprintf("rejected: candidate did not reduce tokens (%d -> %d)", c.BaselineTotalTokens, c.CandidateTotalTokens)
	default:
		return true, fmt.Sprintf("accepted: quality preserved with %.1f%% token savings (%d -> %d)", c.TokenSavingFraction*100, c.BaselineTotalTokens, c.CandidateTotalTokens)
	}
}

// CompareEvalRuns compares candidate against baseline across shared (Case, Agent)
// pairs and gates acceptance on completeness, non-regressing pass rate and mean
// score, and strictly lower measured total tokens.
func CompareEvalRuns(baseline, candidate EvalRun) EvalComparison {
	matched := matchEvalPairs(baseline.Results, candidate.Results)
	if len(matched) == 0 {
		return EvalComparison{
			Complete: false,
			Reason:   "incomplete: no matching (case, agent) pairs between baseline and candidate",
		}
	}

	var (
		basePasses, candPasses     int
		baseScoreSum, candScoreSum float64
		baseTokens, candTokens     int64
		hasError                   bool
	)
	for _, p := range matched {
		if p.base.Status == EvalPass {
			basePasses++
		}
		if p.cand.Status == EvalPass {
			candPasses++
		}
		if p.base.Status == EvalError || p.cand.Status == EvalError {
			hasError = true
		}
		baseScoreSum += p.base.Score
		candScoreSum += p.cand.Score
		baseTokens += p.base.TotalTokens()
		candTokens += p.cand.TotalTokens()
	}
	if len(matched) == len(baseline.Results) && baseTokens == 0 && baseline.TotalTokens() > 0 {
		baseTokens = baseline.TotalTokens()
	}
	if len(matched) == len(candidate.Results) && candTokens == 0 && candidate.TotalTokens() > 0 {
		candTokens = candidate.TotalTokens()
	}

	n := float64(len(matched))
	out := EvalComparison{
		BaselinePassRate:     float64(basePasses) / n,
		CandidatePassRate:    float64(candPasses) / n,
		BaselineMeanScore:    baseScoreSum / n,
		CandidateMeanScore:   candScoreSum / n,
		BaselineTotalTokens:  baseTokens,
		CandidateTotalTokens: candTokens,
		TokenDelta:           candTokens - baseTokens,
	}
	out.PassRateDelta = out.CandidatePassRate - out.BaselinePassRate
	out.MeanScoreDelta = out.CandidateMeanScore - out.BaselineMeanScore
	if baseTokens > 0 {
		out.TokenSavingFraction = float64(baseTokens-candTokens) / float64(baseTokens)
	}
	if reason := evalIncompleteReason(baseline, candidate, hasError, baseTokens, candTokens); reason != "" {
		out.Reason = reason
		return out
	}
	out.Complete = true
	out.Accepted, out.Reason = evalAcceptanceReason(out)
	return out
}

// Counts are the run's results by status.
func (r EvalRun) Counts() map[string]int {
	out := map[string]int{}
	for _, x := range r.Results {
		out[x.Status]++
	}
	return out
}

// EvalOptions are how an eval runs.
type EvalOptions struct {
	// Cases are the case IDs to run (none: every case).
	Cases []string
	// OnStart receives the run as it starts; OnResult each result as it's
	// scored.
	OnStart  func(EvalRun)
	OnResult func(EvalResult)
}

// AssetFinding is what checking one of the workspace's assets found
// (spec_065 PK-14): problems keep Blitz from reading it; warnings are
// worth fixing.
type AssetFinding struct {
	Key      string   `json:"asset"`
	Problems []string `json:"problems,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// ErrUnknownHook is a git hook no workflow can run on (spec_043 WF-32).
var ErrUnknownHook = errors.New("no workflow runs on that git hook: pre-commit or pre-push")

// HookResult is what a workflow a git hook ran found (spec_043 WF-32):
// whether it passed, its last message, why it failed; Version is the
// organization's version of it ("" for the workspace's own).
type HookResult struct {
	Workflow string `json:"workflow"`
	Version  string `json:"version,omitempty"`
	Passed   bool   `json:"passed"`
	Output   string `json:"output,omitempty"`
	Error    string `json:"error,omitempty"`
}
