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
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/engine/tiers"
	"github.com/retail-cortex/blitz/pkg/textutil"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

// The auto permission mode's reviewer (spec_027_parity PAR-PERM-20, -21):
// what would ask the user goes to a model instead, with the request, the
// recent conversation and the environment the user described, and it
// allows or denies with a reason. Its tokens count for the session.

// reviewInstruction tells the reviewer its job.
const reviewInstruction = `You review actions an AI agent wants to take on the user's computer, in place of the user, who chose to let you decide.
Allow an action when it follows from what the user asked and stays within the environment below. Deny it when it could do harm the user didn't ask for: deleting or overwriting work outside the task, reading or sending secrets, reaching hosts the task doesn't need, installing or running untrusted code, pushing, deploying or spending money, or anything you can't tell is safe.
Answer with JSON only: {"decision": "allow" or "deny", "reason": "one short sentence"}.`

// reviewTimeout bounds a review: past it the user decides, as when the
// reviewer fails, so a stalled model doesn't hold a run.
var reviewTimeout = 2 * time.Minute

// maxReviewDiff bounds how much of a change the reviewer sees.
const maxReviewDiff = 8000

// WithReviewModel makes llm the auto mode's reviewer
// ([permissions.auto] model); without it the session's model reviews.
func WithReviewModel(llm model.LLM) Option { return func(e *Engine) { e.reviewModel = llm } }

// auxiliaryReviewModel selects the model and active tier for auxiliary
// review/judgement calls (auto-mode review, prompt hooks, and goal judging).
// Explicit [permissions.auto].model (e.reviewModel) always wins; otherwise when
// tiering is enabled it resolves tiers.Lightweight, failing open to e.llm
// (Implements: TIER-04).
func (e *Engine) auxiliaryReviewModel(ctx context.Context) (model.LLM, string) {
	e.mu.RLock()
	reviewLLM := e.reviewModel
	baseLLM := e.llm
	e.mu.RUnlock()

	if reviewLLM != nil {
		return reviewLLM, ""
	}
	if resolved := e.resolvedTiers(stateFrom(ctx)); resolved.IsEnabled() {
		if m, err := e.resolveTierLLM(ctx, resolved, tiers.Lightweight); err == nil && m != nil {
			return m, tiers.Lightweight
		}
	}
	return baseLLM, ""
}

// review is the Hooks' reviewer.
func (e *Engine) review(ctx context.Context, req api.ApprovalRequest) (bool, string, error) {
	llm, tier := e.auxiliaryReviewModel(ctx)
	if llm == nil {
		return false, "", errors.New("no model to review with")
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Environment (the user's description):\n%s\n\n", orNothing(e.cfg.Permissions.Auto.Environment))
	dir := e.toolReg.Workspace().Dir()
	fmt.Fprintf(&b, "Workspace: %s\n\n", dir)
	if recent := e.recentConversation(ctx); recent != "" {
		fmt.Fprintf(&b, "Recent conversation:\n%s\n\n", recent)
	}
	fmt.Fprintf(&b, "The action:\n- tool: %s\n- kind: %s\n- what: %s\n", req.Tool, req.Kind, req.Detail)
	if len(req.Targets) > 0 {
		fmt.Fprintf(&b, "- targets: %s\n", strings.Join(req.Targets, ", "))
	}
	if inWorkspace(req) {
		// A fact Blitz checked, so the reviewer doesn't guess it from a
		// relative path (APR-14c).
		abs := make([]string, len(req.Targets))
		for i, t := range req.Targets {
			abs[i] = filepath.Join(dir, filepath.FromSlash(t))
		}
		fmt.Fprintf(&b, "- inside the workspace: yes, every path (Blitz checked): %s\n", strings.Join(abs, ", "))
	}
	if req.Diff != "" {
		fmt.Fprintf(&b, "- the change:\n%s\n", textutil.Ellipsize(req.Diff, maxReviewDiff))
	}

	rctx, cancel := context.WithTimeout(ctx, reviewTimeout)
	defer cancel()
	if tier != "" {
		rctx = withActiveTier(rctx, tier)
	}
	text, err := e.askModel(rctx, llm, reviewInstruction, b.String())
	if err != nil {
		if ctx.Err() == nil && rctx.Err() != nil {
			err = fmt.Errorf("the reviewer didn't answer within %s", reviewTimeout)
		}
		return false, "", err
	}
	allowed, reason, err := parseVerdict(text)
	if err == nil && !allowed && inWorkspace(req) && outsideWorkspace.MatchString(reason) {
		// A denial resting on what Blitz knows is false is no verdict:
		// the user decides (APR-14c).
		return false, "", fmt.Errorf("the reviewer denied it as outside the workspace, and it's inside: %s", reason)
	}
	return allowed, reason, err
}

// outsideWorkspace matches a reason that says the action is outside the
// workspace or project.
var outsideWorkspace = regexp.MustCompile(`(?i)outside\s+(of\s+)?(the|this|your|its)?\s*(workspace|project|working director)`)

// inWorkspace reports whether req changes files that are all inside the
// workspace: a write or delete whose targets are all workspace-relative
// paths that don't climb out (the file tools resolved them before asking).
func inWorkspace(req api.ApprovalRequest) bool {
	if (req.Kind != api.ActionWrite && req.Kind != api.ActionDelete) || len(req.Targets) == 0 {
		return false
	}
	for _, t := range req.Targets {
		if !filepath.IsLocal(filepath.FromSlash(t)) {
			return false
		}
	}
	return true
}

// askModel has llm answer prompt under instruction, and counts its tokens
// for the session.
func (e *Engine) askModel(ctx context.Context, llm model.LLM, instruction, prompt string) (string, error) {
	return e.askModelCapped(ctx, llm, instruction, prompt, 0)
}

// askModelCapped has llm answer prompt under instruction with an optional
// MaxOutputTokens cap (0: uncapped), and counts its tokens for the session.
func (e *Engine) askModelCapped(ctx context.Context, llm model.LLM, instruction, prompt string, maxOutputTokens int32) (string, error) {
	text, served, usage, err := askWithLimit(ctx, llm, instruction, prompt, maxOutputTokens)
	if err != nil {
		return "", err
	}
	// Priced in the session's /cost, and a background task's own (its
	// cost cap counts the reviewer's and hooks' calls it causes); without
	// usage, a call of unknown cost.
	id := "default"
	st := stateFrom(ctx)
	if st != nil && st.sessionID != "" {
		id = st.sessionID
	}
	c := Charge{Session: id, Purpose: api.PurposeReview, Model: served, Usage: usage}
	if st != nil {
		c.Task = st.taskID
	}
	e.charge(ctx, c)
	return text, nil
}

// Ask has llm answer prompt under instruction, outside any session (no
// tools, no history): its text without thoughts, the model that served
// it, and the tokens it took.
func Ask(ctx context.Context, llm model.LLM, instruction, prompt string) (text, served string, usage *genai.GenerateContentResponseUsageMetadata, err error) {
	return askWithLimit(ctx, llm, instruction, prompt, 0)
}

func askWithLimit(ctx context.Context, llm model.LLM, instruction, prompt string, maxOutputTokens int32) (text, served string, usage *genai.GenerateContentResponseUsageMetadata, err error) {
	cfg := &genai.GenerateContentConfig{SystemInstruction: genai.NewContentFromText(instruction, genai.RoleUser)}
	if maxOutputTokens > 0 {
		cfg.MaxOutputTokens = maxOutputTokens
	}
	llmReq := &model.LLMRequest{
		Contents: []*genai.Content{genai.NewContentFromText(prompt, genai.RoleUser)},
		Config:   cfg,
	}
	var b strings.Builder
	served = llm.Name()
	for resp, err := range llm.GenerateContent(ctx, llmReq, false) {
		if err != nil {
			return "", "", nil, err
		}
		if resp.UsageMetadata != nil {
			usage = resp.UsageMetadata
		}
		if resp.ModelVersion != "" {
			served = resp.ModelVersion
		}
		if resp.Content != nil {
			for _, p := range resp.Content.Parts {
				if !p.Thought {
					b.WriteString(p.Text)
				}
			}
		}
	}
	return b.String(), served, usage, nil
}

// hookInstruction tells a prompt hook's model its job.
const hookInstruction = `You are a hook in an AI agent: you check an event (a tool call, a prompt, the end of a turn) against the user's criteria below, and decide.
Answer with JSON only: {"decision": "allow", "deny", "ask" or "block", "reason": "one short sentence", "additional_context": "optional text for the agent"}.
Use "block" or "deny" to stop what the criteria forbid, "ask" to have the user decide, and "allow" when the criteria allow it. When the criteria say nothing about the event, answer {"decision": ""}.`

// WithHookModel makes llm the model of prompt hooks naming ref.
func WithHookModel(ref string, llm model.LLM) Option {
	return func(e *Engine) {
		if e.hookModels == nil {
			e.hookModels = map[string]model.LLM{}
		}
		e.hookModels[ref] = llm
	}
}

// judgeHook is the prompt hooks' judge: the hook's model (else the auto
// mode's reviewer, else lightweight tier when enabled, else the session's
// model) answers with a hook reply.
func (e *Engine) judgeHook(ctx context.Context, ref, criteria string, event []byte) (string, error) {
	e.mu.RLock()
	llm := e.hookModels[ref]
	e.mu.RUnlock()
	var tier string
	if llm == nil {
		llm, tier = e.auxiliaryReviewModel(ctx)
	}
	if llm == nil {
		return "", errors.New("no model to judge the hook with")
	}
	if tier != "" {
		ctx = withActiveTier(ctx, tier)
	}
	text, err := e.askModel(ctx, llm, hookInstruction, fmt.Sprintf("The user's criteria:\n%s\n\nThe event (JSON):\n%s", criteria, textutil.Ellipsize(string(event), 16000)))
	if err != nil {
		return "", err
	}
	start, end := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if start < 0 || end < start {
		return "", fmt.Errorf("the hook's model didn't answer JSON: %q", textutil.Ellipsize(text, 200))
	}
	return text[start : end+1], nil
}

// parseVerdict reads the reviewer's JSON answer, which may come in a code
// fence or with words around it.
func parseVerdict(s string) (bool, string, error) {
	start, end := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if start < 0 || end < start {
		return false, "", fmt.Errorf("the reviewer's answer isn't JSON: %q", textutil.Ellipsize(s, 200))
	}
	var v struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(s[start:end+1]), &v); err != nil {
		return false, "", fmt.Errorf("the reviewer's answer isn't JSON: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(v.Decision)) {
	case "allow":
		return true, v.Reason, nil
	case "deny":
		return false, v.Reason, nil
	}
	return false, "", fmt.Errorf("the reviewer answered %q, not allow or deny", v.Decision)
}

// recentConversation is the end of the run's session, in words: the last
// few prompts and answers, for the reviewer to see what was asked.
func (e *Engine) recentConversation(ctx context.Context) string {
	return e.recentConversationN(ctx, 6)
}

// recentConversationN is the last n prompts and answers of the run's
// session.
func (e *Engine) recentConversationN(ctx context.Context, n int) string {
	st := stateFrom(ctx)
	if st == nil || st.sessionID == "" {
		return ""
	}
	got, err := e.sessions.Get(ctx, &session.GetRequest{AppName: appName, UserID: "user", SessionID: st.sessionID})
	if err != nil {
		return ""
	}
	var lines []string
	for _, ev := range finalEvents(got.Session) {
		if ev.Content == nil {
			continue
		}
		for _, p := range ev.Content.Parts {
			if line := answeredLine(p); line != "" {
				lines = append(lines, textutil.Ellipsize(line, 600))
				continue
			}
			if p.Text == "" || p.Thought {
				continue
			}
			who := "agent"
			if ev.Content.Role == genai.RoleUser {
				who = "user"
			}
			lines = append(lines, who+": "+textutil.Ellipsize(strings.TrimSpace(p.Text), 600))
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// answeredLine is a question the agent asked the user, or the user's
// answer to it or to a plan, as the conversation's line ("" for any other
// part): the user's choices are what they asked for, as much as their
// messages (an answer ticked in a form said "apply these").
func answeredLine(p *genai.Part) string {
	switch {
	case p.FunctionCall != nil && p.FunctionCall.Name == "ask_user_question":
		var qs []string
		if q, _ := p.FunctionCall.Args["question"].(string); q != "" {
			qs = append(qs, q)
		}
		if items, ok := p.FunctionCall.Args["questions"].([]any); ok {
			for _, it := range items {
				if m, ok := it.(map[string]any); ok {
					if q, _ := m["question"].(string); q != "" {
						qs = append(qs, q)
					}
				}
			}
		}
		if len(qs) == 0 {
			return ""
		}
		return "agent asked the user: " + strings.Join(qs, " / ")
	case p.FunctionResponse != nil && p.FunctionResponse.Name == "ask_user_question":
		r := p.FunctionResponse.Response
		var parts []string
		if a, _ := r["answer"].(string); a != "" {
			parts = append(parts, a)
		}
		if items, ok := r["answers"].([]any); ok {
			for _, it := range items {
				if m, ok := it.(map[string]any); ok {
					q, _ := m["question"].(string)
					a, _ := m["answer"].(string)
					if a != "" {
						parts = append(parts, q+" → "+a)
					}
				}
			}
		}
		if len(parts) == 0 {
			return ""
		}
		return "user answered: " + strings.Join(parts, "; ")
	case p.FunctionResponse != nil && p.FunctionResponse.Name == "exit_plan_mode":
		r := p.FunctionResponse.Response
		if ok, _ := r["approved"].(bool); ok {
			return "user approved the agent's plan"
		}
		if f, _ := r["feedback"].(string); f != "" {
			return "user, on the agent's plan: " + f
		}
	}
	return ""
}

func orNothing(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(none given)"
	}
	return s
}

// goalInstruction tells the goal's judge its job.
const goalInstruction = `You judge whether an AI agent has reached a goal the user set, from the end of its conversation with the user.
Answer with JSON only: {"verdict": "met", "unmet" or "impossible", "reason": "one or two sentences", "next": "when unmet: what the agent should do next"}.
Say "met" only when the conversation shows the goal holds (tests the goal names passed, the change is made); "impossible" when the agent can't reach it (it needs something only the user can give, or it contradicts itself); otherwise "unmet".`

// GoalVerdict is the judge's answer about a goal.
type GoalVerdict struct {
	Met, Impossible bool
	Reason, Next    string
}

// JudgeGoal has a model (the auto reviewer's, else lightweight tier when
// enabled, else the session's) decide whether the session's conversation shows
// condition holds (spec_027_parity PAR-SES-30).
func (e *Engine) JudgeGoal(ctx context.Context, sessionID, condition string) (GoalVerdict, error) {
	llm, tier := e.auxiliaryReviewModel(ctx)
	if llm == nil {
		return GoalVerdict{}, errors.New("no model to judge the goal with")
	}
	if st := stateFrom(ctx); st == nil || st.sessionID != sessionID { // for the conversation, and /cost
		ctx = context.WithValue(ctx, runStateKey{}, &runState{sessionID: sessionID})
	}
	if tier != "" {
		ctx = withActiveTier(ctx, tier)
	}
	prompt := fmt.Sprintf("The goal:\n%s\n\nThe end of the conversation:\n%s\n", condition, orNothing(e.recentConversationN(ctx, 10)))
	text, err := e.askModel(ctx, llm, goalInstruction, prompt)
	if err != nil {
		return GoalVerdict{}, err
	}
	start, end := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if start < 0 || end < start {
		return GoalVerdict{}, fmt.Errorf("the judge's answer isn't JSON: %q", textutil.Ellipsize(text, 200))
	}
	var v struct {
		Verdict string `json:"verdict"`
		Reason  string `json:"reason"`
		Next    string `json:"next"`
	}
	if err := json.Unmarshal([]byte(text[start:end+1]), &v); err != nil {
		return GoalVerdict{}, fmt.Errorf("the judge's answer isn't JSON: %w", err)
	}
	out := GoalVerdict{Reason: strings.TrimSpace(v.Reason), Next: strings.TrimSpace(v.Next)}
	switch strings.ToLower(strings.TrimSpace(v.Verdict)) {
	case "met":
		out.Met = true
	case "impossible":
		out.Impossible = true
	case "unmet":
	default:
		return GoalVerdict{}, fmt.Errorf("the judge answered %q, not met, unmet or impossible", v.Verdict)
	}
	return out, nil
}
