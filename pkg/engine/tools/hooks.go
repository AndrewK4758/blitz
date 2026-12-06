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
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"

	"github.com/retail-cortex/blitz/pkg/api"

	"github.com/retail-cortex/blitz/pkg/engine/audit"
	"github.com/retail-cortex/blitz/pkg/i18n"
	"github.com/retail-cortex/blitz/pkg/observability"
	"go.opentelemetry.io/otel/attribute"
)

// InvokeAgentFunc runs a registered sub-agent with a prompt and returns its reply.
type InvokeAgentFunc func(ctx context.Context, agentName, prompt string) (string, error)

// Policy controls which actions skip the approval prompt.
type Policy struct {
	// Mode is the permission mode ("" is ModeDefault). NewRegistry sets
	// it from [blitz] permission_mode and auto_approve.
	Mode                api.PermissionMode
	AutoApproveCommands bool // tools.auto_approve_commands
}

// ErrNotApproved is returned when an action is denied or cannot be approved.
var ErrNotApproved = errors.New("action not approved")

// Hooks holds callbacks injected by the host application (TUI, engine) and the
// approval rules remembered for this session or persisted across sessions.
type Hooks struct {
	grants   callGrants // calls a pre_tool hook allowed
	mu       sync.RWMutex
	policy   Policy
	approver api.Approver
	prompter api.UserPromptFunc
	invoker  InvokeAgentFunc
	tasks    TaskRunner
	reviewer Reviewer
	session  map[string]bool
	store    *ApprovalStore
	audit    *audit.Logger
	rules    *PermissionRules
	// permHook runs permission_request hooks; notify runs notification
	// hooks (in the background). Nil: none.
	permHook func(context.Context, api.ApprovalRequest) Outcome
	notify   func(ctx context.Context, typ, message string)
	// shared is the gate whose session grants h uses and adds to (Share);
	// nil: its own.
	shared *Hooks
}

// Share makes h decide as from does, for a registry that stands in for
// from's elsewhere (a background task's worktree): from's sub-agents,
// tasks and reviewer, its permission_request and notification hooks,
// its saved rules, and its session's grants, which h uses and adds to.
func (h *Hooks) Share(from *Hooks) {
	from.mu.RLock()
	invoker, tasks, reviewer, store, permHook, notify := from.invoker, from.tasks, from.reviewer, from.store, from.permHook, from.notify
	root := from.grantsHolder()
	from.mu.RUnlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.invoker, h.tasks, h.reviewer, h.store, h.permHook, h.notify = invoker, tasks, reviewer, store, permHook, notify
	h.shared = root
}

// grantsHolder is the gate holding h's session grants. Callers may hold
// h.mu: shared is set once, before h is used.
func (h *Hooks) grantsHolder() *Hooks {
	if h.shared != nil {
		return h.shared
	}
	return h
}

// remembered reports whether the session allowed key.
func (h *Hooks) remembered(key string) bool {
	if key == "" {
		return false
	}
	g := h.grantsHolder()
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.session[key]
}

// SetEventHooks connects the gate to permission_request and notification
// hooks.
func (h *Hooks) SetEventHooks(perm func(context.Context, api.ApprovalRequest) Outcome, notify func(ctx context.Context, typ, message string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.permHook, h.notify = perm, notify
}

// Notify fires notification hooks (e.g. a question waiting for the user).
func (h *Hooks) Notify(ctx context.Context, typ, message string) {
	h.mu.RLock()
	notify := h.notify
	h.mu.RUnlock()
	if notify != nil {
		notify(ctx, typ, message)
	}
}

// SetRules attaches the permission rules the gate applies.
func (h *Hooks) SetRules(r *PermissionRules) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rules = r
}

// Rules returns the permission rules (nil when none are attached).
func (h *Hooks) Rules() *PermissionRules {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.rules
}

// NewHooks creates hooks with the given approval policy.
func NewHooks(policy Policy) *Hooks { return &Hooks{policy: policy, session: map[string]bool{}} }

// SetApprover sets who answers approval requests (the front end's UI).
func (h *Hooks) SetApprover(a api.Approver) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.approver = a
}

// SetUserPrompter sets who answers the agent's questions (ask_user).
func (h *Hooks) SetUserPrompter(p api.UserPromptFunc) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prompter = p
}

// SetSubagentInvoker sets how the invoke_agent tool runs a sub-agent.
func (h *Hooks) SetSubagentInvoker(i InvokeAgentFunc) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.invoker = i
}

// Reviewer decides, in the auto mode, what would otherwise ask the user:
// allowed, or not with the reason.
type Reviewer func(ctx context.Context, req api.ApprovalRequest) (allowed bool, reason string, err error)

// SetReviewer supplies the auto mode's reviewer.
func (h *Hooks) SetReviewer(r Reviewer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reviewer = r
}

// SetTaskRunner supplies what runs background tasks
// (invoke_agent with background: true, list_tasks, task_output,
// stop_task).
func (h *Hooks) SetTaskRunner(r TaskRunner) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tasks = r
}

func (h *Hooks) taskRunner() TaskRunner {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.tasks
}

// SetStore attaches the persistent "always allow" rules.
func (h *Hooks) SetStore(s *ApprovalStore) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.store = s
}

// SetAudit attaches the audit log.
func (h *Hooks) SetAudit(l *audit.Logger) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.audit = l
}

// Audit returns the audit logger (possibly nil, which is a no-op).
func (h *Hooks) Audit() *audit.Logger {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.audit
}

func (h *Hooks) userPrompter() api.UserPromptFunc {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.prompter
}

func (h *Hooks) subagentInvoker() InvokeAgentFunc {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.invoker
}

// SessionRules returns the keys allowed for this session, sorted.
func (h *Hooks) SessionRules() []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	keys := make([]string, 0, len(h.session))
	for k := range h.session {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Store returns the persistent rule store (may be nil).
func (h *Hooks) Store() *ApprovalStore {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.store
}

// RevokeSession forgets a session rule; it reports whether one existed.
func (h *Hooks) RevokeSession(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	ok := h.session[key]
	delete(h.session, key)
	return ok
}

// unattendedKey carries an unattended run's decision function.
type unattendedKey struct{}

// Unattended marks ctx as an unattended run (a worker): approvals in it go
// only to decide, bypassing auto-approval, remembered and saved rules and
// the interactive approver, and nothing decided is remembered; questions to
// the user are refused. The run gets exactly what decide permits.
func Unattended(ctx context.Context, decide api.Approver) context.Context {
	return context.WithValue(ctx, unattendedKey{}, decide)
}

// Attended reports whether someone can answer in ctx: not an unattended
// run or a background task.
func Attended(ctx context.Context) bool { return !isUnattended(ctx) }

// isUnattended reports whether ctx is an unattended run, or a background
// task: nobody can answer a question.
func isUnattended(ctx context.Context) bool {
	_, ok := ctx.Value(unattendedKey{}).(api.Approver)
	return ok || IsBackground(ctx)
}

type backgroundKey struct{}

// Background marks ctx as a background task's run: what the workspace's
// rules and mode allow runs, and anything that would ask the person is
// refused instead, since nobody is asked for it
// (spec_032_background_agents BGA-40).
func Background(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundKey{}, true)
}

// IsBackground reports whether ctx is a background task's run.
func IsBackground(ctx context.Context) bool {
	v, _ := ctx.Value(backgroundKey{}).(bool)
	return v
}

// TaskAsker is who a background task's approval requests and questions go
// to: its session's people, whenever one of them answers
// (spec_032_background_agents BGA-41).
type TaskAsker struct {
	Approve api.Approver
	Ask     api.UserPromptFunc
}

type decisionKey struct{}

// DecisionObserver hears of each decision on an action: what the audit
// log records (the tool, what it does, the decision, and whether it was
// refused).
type DecisionObserver func(e audit.Entry)

// WithDecisionObserver has f hear of the decisions on ctx's actions, as
// they're recorded (a workflow run's receipt).
func WithDecisionObserver(ctx context.Context, f DecisionObserver) context.Context {
	return context.WithValue(ctx, decisionKey{}, f)
}

type modeKey struct{}

// WithMode runs ctx's actions in permission mode m instead of the
// workspace's (an agent's own permission_mode). The caller checks that
// bypass may be used.
func WithMode(ctx context.Context, m api.PermissionMode) context.Context {
	return context.WithValue(ctx, modeKey{}, m)
}

type taskAskerKey struct{}

// WithTaskAsker routes ctx's approval requests and questions to a,
// instead of the workspace's approver (a background task's run).
func WithTaskAsker(ctx context.Context, a TaskAsker) context.Context {
	return context.WithValue(ctx, taskAskerKey{}, a)
}

type invokeTierKey struct{}

// WithInvokeTier attaches an explicit model tier hint from invoke_agent to ctx
// so runtime sub-agent and background task execution can honor it without
// changing InvokeAgentFunc's signature (Implements: TIER-03).
func WithInvokeTier(ctx context.Context, tier string) context.Context {
	if tier == "" {
		return ctx
	}
	return context.WithValue(ctx, invokeTierKey{}, tier)
}

// InvokeTier returns the explicit model tier hint attached to ctx by
// invoke_agent, or "" when none was supplied (Implements: TIER-03).
func InvokeTier(ctx context.Context) string {
	t, _ := ctx.Value(invokeTierKey{}).(string)
	return t
}

func taskAskerFrom(ctx context.Context) (TaskAsker, bool) {
	a, ok := ctx.Value(taskAskerKey{}).(TaskAsker)
	return a, ok
}

// someoneToAsk reports whether ctx's approval requests reach a person:
// a background task's people, or the workspace's approver for a run that
// isn't in the background.
func someoneToAsk(ctx context.Context, approver api.Approver) bool {
	if a, ok := taskAskerFrom(ctx); ok && a.Approve != nil {
		return true
	}
	return !IsBackground(ctx) && approver != nil
}

// refusals are the audit decisions that refuse the action: logged as
// denials, the rest as approvals.
var refusals = map[string]bool{
	"deny": true, "no-approver": true, "error": true,
	"mode-dont-ask": true, "hook-deny": true, "background-refused": true,
}

// Approve decides whether a tool call may proceed, and records the
// decision in the audit log. A deny rule refuses it in any mode. An
// unattended run (a worker) decides by its own permissions and can't ask
// anyone. Otherwise an ask rule goes straight to the approver; else an
// allow rule, the bypass mode, auto-approved commands, or an approval
// remembered for the session or stored for good let it through; else the
// approver is asked, and its answer may be remembered. It returns nil to
// proceed, or an error wrapping ErrNotApproved.
func (h *Hooks) Approve(ctx context.Context, req api.ApprovalRequest) error {
	if h == nil {
		return fmt.Errorf("%w: no approval hooks configured", ErrNotApproved)
	}
	// Every decision goes to the audit log, and to whoever ctx says hears
	// of them (a workflow run's receipt).
	decided := func(e audit.Entry) {
		h.Audit().LogContext(ctx, e)
		if f, ok := ctx.Value(decisionKey{}).(DecisionObserver); ok && f != nil {
			f(e)
		}
	}
	// Permission rules first: deny wins in every mode and run, and ask
	// forces the question below.
	h.mu.RLock()
	rules := h.rules
	h.mu.RUnlock()
	effect, rule := rules.decideRequest(req)
	if effect == EffectDeny {
		decided(audit.Entry{Kind: audit.KindDenial, Tool: req.Tool, Detail: req.Detail, Decision: "rule-deny " + rule.String()})
		return fmt.Errorf("%w: %s is denied by the permission rule deny %s", ErrNotApproved, req.Detail, rule)
	}
	mustAsk := req.MustAsk || effect == EffectAsk || FromText(ctx)

	if decide, ok := ctx.Value(unattendedKey{}).(api.Approver); ok {
		if mustAsk { // an ask rule needs a person, and nobody is watching
			decided(audit.Entry{Kind: audit.KindDenial, Tool: req.Tool, Detail: req.Detail, Decision: "unattended-refused"})
			return fmt.Errorf("%w: %s needs to be asked about (an ask rule), and this run is unattended", ErrNotApproved, req.Detail)
		}
		decision, err := decide(ctx, req)
		allowed := err == nil && decision != api.DecisionDeny
		if allowed {
			decided(audit.Entry{Kind: audit.KindApproval, Tool: req.Tool, Detail: req.Detail, Decision: "unattended-permitted"})
			return nil
		}
		decided(audit.Entry{Kind: audit.KindDenial, Tool: req.Tool, Detail: req.Detail, Decision: "unattended-refused"})
		return fmt.Errorf("%w: %s isn't among this unattended run's permissions", ErrNotApproved, req.Detail)
	}
	h.mu.RLock()
	policy, approver, store := h.policy, h.approver, h.store
	if m, ok := ctx.Value(modeKey{}).(api.PermissionMode); ok {
		policy.Mode = m
	}
	h.mu.RUnlock()
	remembered := h.remembered(req.Key)

	record := func(decision string) {
		kind := audit.KindApproval
		if refusals[decision] {
			kind = audit.KindDenial
		}
		decided(audit.Entry{Kind: kind, Tool: req.Tool, Detail: req.Detail, Decision: decision})
		observability.RecordApproval(ctx, string(req.Kind), decision)
	}

	switch {
	case mustAsk && policy.Mode == api.ModeDontAsk:
		record("mode-dont-ask")
		return fmt.Errorf("%w: %s must be asked about (an ask rule), and the permission mode is dont-ask", ErrNotApproved, req.Tool)
	case mustAsk:
		// Straight to the question: modes, allow rules and remembered
		// approvals don't apply.
	case h.granted(ctx):
		record("hook-allow") // a pre_tool hook allowed the call
		return nil
	case effect == EffectAllow:
		record("rule-allow " + rule.String())
		return nil
	case policy.Mode == api.ModeBypass:
		record("mode-bypass")
		return nil
	case policy.Mode == api.ModeUnsafe:
		record("mode-unsafe")
		return nil
	case req.Kind == api.ActionCommand && req.Tool != "browser" && policy.AutoApproveCommands:
		// Shell commands, not a page's JavaScript (its sign-ins included).
		record("auto-policy")
		return nil
	case remembered:
		record("session-rule")
		return nil
	case req.Key != "" && store.Has(req.Key):
		record("saved-rule")
		return nil
	case policy.Mode == api.ModeAcceptEdits && (req.Kind == api.ActionWrite || req.Kind == api.ActionDelete):
		// The file tools resolved the paths as writable before asking.
		record("mode-accept-edits")
		return nil
	case policy.Mode == api.ModeDontAsk:
		record("mode-dont-ask")
		return fmt.Errorf("%w: %s would need approval, and the permission mode is dont-ask", ErrNotApproved, req.Tool)
	}

	// The user's permission_request hooks may answer instead of the user,
	// but only refuse what an ask rule says the user must see.
	h.mu.RLock()
	permHook, notify, reviewer := h.permHook, h.notify, h.reviewer
	h.mu.RUnlock()
	if permHook != nil {
		switch out := permHook(ctx, req); out.Decision {
		case "allow":
			if mustAsk {
				break
			}
			record("hook-allow")
			return nil
		case "deny":
			record("hook-deny")
			why := out.Reason
			if why == "" {
				why = "a permission_request hook denied it"
			}
			return fmt.Errorf("%w: %s", ErrNotApproved, why)
		}
	}
	// The auto mode: a reviewer model decides instead of the user, except
	// for what an ask rule says the user must see.
	if policy.Mode == api.ModeAuto && !mustAsk && reviewer != nil {
		allowed, reason, err := reviewer(ctx, req)
		switch {
		case err != nil:
			decided(audit.Entry{Kind: audit.KindApproval, Tool: req.Tool, Detail: req.Detail, Decision: "auto-error", Error: err.Error()})
			// No verdict: the user decides, as in the default mode.
		case allowed:
			decided(audit.Entry{Kind: audit.KindApproval, Tool: req.Tool, Detail: req.Detail, Decision: "auto-allow: " + reason})
			return nil
		default:
			decided(audit.Entry{Kind: audit.KindDenial, Tool: req.Tool, Detail: req.Detail, Decision: "auto-deny: " + reason})
			if !someoneToAsk(ctx, approver) {
				return fmt.Errorf("%w: the auto mode's reviewer denied %s: %s", ErrNotApproved, req.Detail, reason)
			}
			// Someone is there: they see the reviewer's reason and decide,
			// with a click, whether to allow it anyway (APR-14d).
			req.ReviewerDenied = cmp.Or(reason, "no reason given")
		}
	}
	if a, ok := taskAskerFrom(ctx); ok && a.Approve != nil {
		approver = a.Approve // its session's people, whenever they answer
	} else if IsBackground(ctx) {
		record("background-refused")
		return fmt.Errorf("%w: %s needs approval, and nobody is asked for a task running in the background", ErrNotApproved, req.Detail)
	}
	if approver == nil {
		record("no-approver")
		if mustAsk {
			return fmt.Errorf("%w: %s must be asked about (an ask rule), but no interactive approver is available", ErrNotApproved, req.Tool)
		}
		return fmt.Errorf("%w: %s requires approval but no interactive approver is available (allow it with a rule or a permission mode such as accept-edits)", ErrNotApproved, req.Tool)
	}
	if notify != nil {
		notify(ctx, "permission_prompt", req.Detail)
	}

	// The span isolates time spent waiting for the user from tool runtime.
	actx, span := observability.Start(ctx, "approval",
		attribute.String("tool", req.Tool), attribute.String("kind", string(req.Kind)))
	decision, err := approver(actx, req)
	span.SetAttributes(attribute.String("decision", decision.String()))
	observability.End(span, err)
	if err != nil {
		record("error")
		return fmt.Errorf("%w: %v", ErrNotApproved, err)
	}
	record(decision.String())

	switch decision {
	case api.DecisionOnce:
		return nil
	case api.DecisionSession, api.DecisionAlways:
		if req.Key == "" {
			return nil
		}
		g := h.grantsHolder()
		g.mu.Lock()
		g.session[req.Key] = true
		g.mu.Unlock()
		if decision == api.DecisionAlways && store != nil {
			if err := store.Add(req.Key, req.KeyLabel); err != nil {
				// The user approved: allow it (for the session), but tell
				// them the rule won't outlive it.
				slog.WarnContext(ctx, "approved, but saving the rule failed; it lasts only this session", "rule", req.Key, "error", err)
				if f := turnNotices(ctx); f != nil {
					f(i18n.T("approvals.save_failed", "error", err.Error()))
				}
			}
		}
		return nil
	default:
		return fmt.Errorf("%w: the user declined this %s", ErrNotApproved, req.Kind)
	}
}
