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
	"log/slog"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"

	"github.com/retail-cortex/blitz/pkg/engine/tiers"
	"github.com/retail-cortex/blitz/pkg/observability"
	"github.com/retail-cortex/blitz/pkg/textutil"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

const (
	escalationMaxOutputTokens int32 = 500
	verifyDiffMaxOutputTokens int32 = 600
	verifyDiffMaxBytes              = 12 * 1024

	escalationInstruction = `You are a Frontier engineering critic advising a lower-tier agent that hit repeated failures.
Diagnose the root cause concisely and propose a concrete, minimal fix or next step. Be direct and avoid fluff.`

	verifyDiffInstruction = `You are a Frontier code reviewer performing an asymmetric diff check after a Mid-Tier coding agent modified files.
Compare the git diff against the task prompt. Report only concrete bugs, logic flaws, race conditions, security issues, or missed requirements in concise bullet points. If no critical flaws are found, reply "No critical issues found."`
)

var (
	escalationTimeout = 30 * time.Second
	verifyDiffTimeout = 30 * time.Second
	gitDiffTimeout    = 5 * time.Second
	gitDiffFn         = runGitDiff
)

// isLowerTier reports whether tier is eligible to escalate to Frontier.
func isLowerTier(tier string) bool {
	return tier == tiers.Lightweight || tier == tiers.Mid
}

// escalatingModel wraps a lower-tier sub-agent's primary model so that once
// waterfall or budget escalation triggers, subsequent tool-loop turns in that
// sub-agent execute directly on the promoted Frontier endpoint
// (Implements: TIER-05, TIER-11).
type escalatingModel struct {
	primary  model.LLM
	promoted atomic.Pointer[model.LLM]
}

// promote swaps subsequent GenerateContent calls to llm.
func (m *escalatingModel) promote(llm model.LLM) {
	if llm == nil {
		return
	}
	m.promoted.Store(&llm)
}

// current returns the active model and whether it has been promoted to Frontier.
func (m *escalatingModel) current() (model.LLM, bool) {
	if p := m.promoted.Load(); p != nil && *p != nil {
		return *p, true
	}
	return m.primary, false
}

// Name returns the active (primary or promoted Frontier) model's name.
func (m *escalatingModel) Name() string {
	cur, _ := m.current()
	return cur.Name()
}

// Capabilities returns the active (primary or promoted Frontier) model's capabilities.
func (m *escalatingModel) Capabilities() model.Capabilities {
	cur, _ := m.current()
	return cur.Capabilities()
}

// GenerateContent delegates to the promoted Frontier endpoint when set (tagging
// ctx with the Frontier tier), else to primary (Implements: TIER-05, TIER-11).
func (m *escalatingModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	cur, promoted := m.current()
	if promoted {
		ctx = withActiveTier(ctx, tiers.Frontier)
	}
	return cur.GenerateContent(ctx, req, stream)
}

// fileWriteTools are tools that modify files in the workspace (used to gate
// asymmetric verify_diff review; Implements: TIER-08).
var fileWriteTools = map[string]bool{
	"create_file":     true,
	"replace_in_file": true,
	"delete_snippet":  true,
	"apply_patch":     true,
	"delete_file":     true,
	"notebook_edit":   true,
}

func isFileWriteTool(name string) bool { return fileWriteTools[name] }

// formatFailureSummary builds a concise, bounded failure trace for escalation
// diagnosis.
func formatFailureSummary(toolName string, args map[string]any, errMsg, detail string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Tool: %s\n", toolName)
	if len(args) > 0 {
		if s := argsSummary(args); s != "" {
			fmt.Fprintf(&b, "Args: %s\n", s)
		}
	}
	if errMsg != "" {
		fmt.Fprintf(&b, "Error: %s\n", textutil.Ellipsize(errMsg, 400))
	}
	if detail != "" {
		fmt.Fprintf(&b, "Output tail:\n%s\n", textutil.Tail(detail, 600))
	}
	return strings.TrimSpace(b.String())
}

// maybeEscalateFailures runs confidence-based waterfall escalation when a
// Lightweight or Mid-Tier run reaches escalate_after_failures consecutive
// deterministic failures (Implements: TIER-05).
func (e *Engine) maybeEscalateFailures(ctx context.Context, st *runState, fails int64) string {
	if st == nil || st.tierEscalated.Load() {
		return ""
	}
	fromTier := activeTierFrom(ctx)
	if !isLowerTier(fromTier) {
		return ""
	}
	resolved := e.resolvedTiers(st)
	if !resolved.IsEnabled() || !resolved.EscalateEnabled() {
		return ""
	}
	if resolved.EscalateAfterFailures <= 0 || fails < int64(resolved.EscalateAfterFailures) {
		return ""
	}
	if !st.tierEscalated.CompareAndSwap(false, true) {
		return ""
	}
	diag, ok := e.escalateDiagnosis(ctx, resolved, fromTier, "failures", st.lastFailureSummary())
	if !ok {
		return ""
	}
	return diag
}

// maybeEscalateBudget runs dynamic budget-cap escalation in beforeModel when
// a lower-tier budgeted run consumes at least escalate_budget_pct% of its
// maxTurns while deterministic failures remain unresolved (Implements: TIER-06).
// It never mutates the caller's contents slice.
func (e *Engine) maybeEscalateBudget(ctx context.Context, contents []*genai.Content) []*genai.Content {
	st := stateFrom(ctx)
	if st == nil || st.tierEscalated.Load() || st.maxTurns <= 0 {
		return contents
	}
	activeTier := activeTierFrom(ctx)
	if !isLowerTier(activeTier) {
		return contents
	}
	resolved := e.resolvedTiers(st)
	if !resolved.IsEnabled() || !resolved.EscalateEnabled() {
		return contents
	}
	pct := resolved.EscalateBudgetPct
	if pct <= 0 || st.turns.Load()*100 < int64(st.maxTurns*pct) || st.tierFailures.Load() <= 0 {
		return contents
	}
	if !st.tierEscalated.CompareAndSwap(false, true) {
		return contents
	}
	diag, ok := e.escalateDiagnosis(ctx, resolved, activeTier, "budget", st.lastFailureSummary())
	if !ok || diag == "" {
		return contents
	}
	cp := make([]*genai.Content, len(contents), len(contents)+1)
	copy(cp, contents)
	cp = append(cp, genai.NewContentFromText(
		"[Frontier escalation guidance — budget threshold reached with unresolved failures]\n"+diag,
		genai.RoleUser,
	))
	return cp
}

// escalateDiagnosis runs a bounded Frontier diagnosis call and records trace
// events, user notice, and tier escalation metrics. It fails open on error
// (Implements: TIER-05, TIER-06, TIER-10).
func (e *Engine) escalateDiagnosis(ctx context.Context, resolved tiers.Settings, fromTier, reason, failureSummary string) (string, bool) {
	llm, err := e.resolveTierLLM(ctx, resolved, tiers.Frontier)
	if err != nil || llm == nil {
		slog.WarnContext(ctx, "tier escalation skipped; frontier model unavailable",
			"from_tier", fromTier, "reason", reason, "error", err)
		return "", false
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Escalation reason: %s (from %s tier)\n\n", reason, fromTier)
	if failureSummary != "" {
		fmt.Fprintf(&b, "Latest failure:\n%s\n", failureSummary)
	} else {
		b.WriteString("Latest failure: (no failure detail recorded)\n")
	}

	ectx, cancel := context.WithTimeout(withActiveTier(ctx, tiers.Frontier), escalationTimeout)
	defer cancel()
	text, err := e.askModelCapped(ectx, llm, escalationInstruction, b.String(), escalationMaxOutputTokens)
	if err != nil {
		slog.WarnContext(ctx, "tier escalation failed; failing open",
			"from_tier", fromTier, "to_tier", tiers.Frontier, "reason", reason, "error", err)
		return "", false
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", false
	}
	if st := stateFrom(ctx); st != nil && st.promoteModel != nil {
		// Promote subsequent tool-loop turns in this sub-agent to Frontier
		// (Implements: TIER-05, TIER-11).
		st.promoteModel(llm)
	}
	if notice := e.noticeTo(ctx); notice != nil {
		notice(fmt.Sprintf("Escalated %s → %s (%s) via %s", fromTier, tiers.Frontier, reason, llm.Name()))
	}
	trace.SpanFromContext(ctx).AddEvent("tier.escalated", trace.WithAttributes(
		attribute.String("from_tier", fromTier),
		attribute.String("to_tier", tiers.Frontier),
		attribute.String("reason", reason),
	))
	observability.RecordTierEscalation(ctx, fromTier, tiers.Frontier, reason)
	observability.RecordTierCall(ctx, tiers.Frontier, "escalation", llm.Name())
	return text, true
}

// verifyDiff runs a short, output-capped Frontier diff critique after a
// Mid-Tier sub-agent modifies workspace files (Implements: TIER-08).
// It fails open (returning "") when not in a git repo, when the diff is empty,
// or if the Frontier call fails.
func (e *Engine) verifyDiff(ctx context.Context, resolved tiers.Settings, agentName, prompt, response string) string {
	dir := ""
	if e.toolReg != nil && e.toolReg.Workspace() != nil {
		dir = e.toolReg.Workspace().Dir()
	}
	if dir == "" && e.cfg != nil {
		dir = e.cfg.Tools.WorkspaceDir
	}
	diff := strings.TrimSpace(gitDiffFn(ctx, dir, verifyDiffMaxBytes))
	if diff == "" {
		return ""
	}
	llm, err := e.resolveTierLLM(ctx, resolved, tiers.Frontier)
	if err != nil || llm == nil {
		slog.WarnContext(ctx, "verify_diff skipped; frontier model unavailable", "agent", agentName, "error", err)
		return ""
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Task prompt:\n%s\n\n", textutil.Ellipsize(prompt, 2000))
	if response != "" {
		fmt.Fprintf(&b, "Agent (%s) summary:\n%s\n\n", agentName, textutil.Ellipsize(response, 1500))
	}
	fmt.Fprintf(&b, "Git diff:\n%s\n", diff)

	vctx, cancel := context.WithTimeout(withActiveTier(ctx, tiers.Frontier), verifyDiffTimeout)
	defer cancel()
	text, err := e.askModelCapped(vctx, llm, verifyDiffInstruction, b.String(), verifyDiffMaxOutputTokens)
	if err != nil {
		slog.WarnContext(ctx, "verify_diff failed; failing open", "agent", agentName, "error", err)
		return ""
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	observability.RecordTierCall(ctx, tiers.Frontier, "verifier", llm.Name())
	trace.SpanFromContext(ctx).AddEvent("tier.verify_diff", trace.WithAttributes(
		attribute.String("agent", agentName),
		attribute.String("model", llm.Name()),
	))
	return text
}

// runGitDiff gathers the working tree diff in dir bounded to maxBytes,
// returning "" cleanly if dir is not a git repo or has no diff.
func runGitDiff(ctx context.Context, dir string, maxBytes int) string {
	if dir == "" {
		return ""
	}
	dctx, cancel := context.WithTimeout(ctx, gitDiffTimeout)
	defer cancel()
	cmd := exec.CommandContext(dctx, "git", "-C", dir, "diff")
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return ""
	}
	s := string(out)
	if maxBytes > 0 && len(s) > maxBytes {
		s = textutil.Ellipsize(s, maxBytes)
	}
	return s
}
