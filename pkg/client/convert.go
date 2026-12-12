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

package client

import (
	"context"
	"errors"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/images"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Conversions from the service's messages to pkg/api's types, and from
// its errors back to api's typed errors, so front ends handle a remote
// workspace's results exactly like a local one's.

// sentinels are app's errors that carry no data, by ErrorInfo reason.
var sentinels = map[string]error{
	"NO_ACTIVE_SESSION":            api.ErrNoActiveSession,
	"MAX_TURNS":                    api.ErrMaxTurns,
	"UNKNOWN_MODE":                 api.ErrUnknownMode,
	"BAD_RULE":                     api.ErrBadRule,
	"UNKNOWN_COMMAND":              api.ErrUnknownCommand,
	"BYPASS_NEEDS_SANDBOX":         api.ErrBypassNeedsSandbox,
	"COST_LIMIT":                   api.ErrCostLimit,
	"TIME_LIMIT":                   api.ErrTimeLimit,
	"SNAPSHOT_NAME_TAKEN":          api.ErrSnapshotNameTaken,
	"NO_NOTE":                      api.ErrNoNote,
	"NO_GOAL":                      api.ErrNoGoal,
	"BAD_MODEL_REF":                api.ErrBadModelRef,
	"INVALID_AGENCY":               api.ErrInvalidAgency,
	"UNDO_CONFLICT":                api.ErrUndoConflict,
	"NOTHING_TO_UNDO":              api.ErrNothingToUndo,
	"STEER_TOO_LATE":               api.ErrSteerTooLate,
	"SESSION_BUSY":                 api.ErrSessionBusy,
	"NOT_REWIND_POINT":             api.ErrNotRewindPoint,
	"CANT_REWIND_CONVERSATION":     api.ErrCantRewindConversation,
	"UNKNOWN_REWIND_MODE":          api.ErrUnknownRewindMode,
	"SCRIPTS_DISABLED":             api.ErrScriptsDisabled,
	"UNKNOWN_LOCALE":               api.ErrUnknownLocale,
	"IMAGES_DISABLED":              api.ErrImagesDisabled,
	"NO_FETCH":                     api.ErrNoFetch,
	"NO_SEARCH":                    api.ErrNoSearch,
	"NOTHING_TO_COMPACT":           api.ErrNothingToCompact,
	"WORKSPACE_BUSY":               api.ErrWorkspaceBusy,
	"UNKNOWN_WORKER":               api.ErrUnknownWorker,
	"EVAL_NOT_FOUND":               api.ErrUnknownEval,
	"UNKNOWN_HOOK":                 api.ErrUnknownHook,
	"EVAL_NOT_RUNNABLE":            api.ErrEvalNotRunnable,
	"WORKER_EXISTS":                api.ErrWorkerExists,
	"SANDBOX_UNAVAILABLE":          api.ErrSandboxUnavailable,
	"OUTPUT_LIMIT":                 api.ErrOutputLimit,
	"WORKER_INVALID":               api.ErrWorkerInvalid,
	"WORKER_DISABLED":              api.ErrWorkerNotEnabled,
	"RUN_IN_PROGRESS":              api.ErrRunInProgress,
	"WORKERS_DISABLED":             api.ErrWorkersDisabled,
	"HASH_MISMATCH":                api.ErrHashMismatch,
	"UNKNOWN_PROCESS":              api.ErrUnknownProcess,
	"PROJECT_CHANGED":              api.ErrProjectChanged,
	"UNKNOWN_TASK":                 api.ErrUnknownTask,
	"UNKNOWN_RUN":                  api.ErrUnknownRun,
	"UNKNOWN_REQUEST":              api.ErrUnknownRequest,
	"APPROVALS_STILL_SAVED":        api.ErrApprovalsStillSaved,
	"SEARCH_DISABLED":              api.ErrSearchDisabled,
	"GRAPH_DISABLED":               api.ErrGraphDisabled,
	"UNKNOWN_SEARCH_SOURCE":        api.ErrUnknownSearchSource,
	"EMPTY_SEARCH":                 api.ErrEmptySearch,
	"NO_EMBEDDINGS":                api.ErrNoEmbeddings,
	"UNKNOWN_SEARCH_MODE":          api.ErrUnknownSearchMode,
	"SESSION_OPEN":                 api.ErrSessionOpen,
	"SESSION_NOT_FOUND":            api.ErrSessionNotFound,
	"UNSUPPORTED_MEDIA":            api.ErrUnsupportedMedia,
	"MANAGED":                      config.ErrManaged,
	"INVALID_EXTERNAL_DIR":         config.ErrInvalidExternalDir,
	"BLOCKED_EXTERNAL_DIR":         config.ErrBlockedExternalDir,
	"EXTERNAL_DIR_EXISTS":          config.ErrExternalDirExists,
	"EXTERNAL_DIR_NOT_FOUND":       config.ErrExternalDirNotFound,
	"EXTERNAL_DIR_GLOBAL_READONLY": config.ErrExternalDirGlobalReadOnly,
	"PLUGIN_NOT_FOUND":             api.ErrPluginNotFound,
	"PLUGIN_NOT_TRUSTED":           api.ErrPluginNotTrusted,
	"PLUGIN_HASH_MISMATCH":         api.ErrPluginHashMismatch,
	"PLUGIN_NO_CLI":                api.ErrPluginNoCLI,
	"PLUGIN_COMMAND_NOT_FOUND":     api.ErrPluginCommandNotFound,
	"PLUGIN_ORG_DISABLED":          api.ErrPluginOrgDisabled,
	"PLUGIN_SANDBOX_UNAVAILABLE":   api.ErrPluginSandboxUnavailable,
	"PLUGIN_GO_UNAVAILABLE":        api.ErrPluginGoUnavailable,
	"PLUGIN_APPLY_EXPIRED":         api.ErrPluginApplyExpired,
}

// fromAPI turns a failed call's error into app's typed error for its
// reason, or an error with the service's message. A call cancelled or
// out of time stays context.Canceled or context.DeadlineExceeded, so
// an interrupted run exits as one.
func fromAPI(err error) error {
	if err == nil {
		return nil
	}
	var ce *connect.Error
	if !errors.As(err, &ce) {
		return err
	}
	for _, d := range ce.Details() {
		if v, derr := d.Value(); derr == nil {
			if info, ok := v.(*pb.ErrorInfo); ok {
				return errorFromInfo(info)
			}
		}
	}
	switch ce.Code() {
	case connect.CodeCanceled:
		return context.Canceled
	case connect.CodeDeadlineExceeded:
		return context.DeadlineExceeded
	}
	return errors.New(ce.Message())
}

// errorFromInfo is app's error for an ErrorInfo (nil for nil).
func errorFromInfo(info *pb.ErrorInfo) error {
	if info == nil {
		return nil
	}
	msg := errors.New(info.Message)
	switch info.Reason {
	case "UNKNOWN_AGENT":
		return &api.UnknownAgentError{Name: info.Metadata["name"]}
	case "RESUME_FAILED":
		return &api.ResumeError{Err: msg}
	case "INVALID_SETTING":
		return &api.InvalidSettingError{Err: msg}
	case "UNKNOWN_SETTING":
		return &api.UnknownSettingError{Key: info.Metadata["key"]}
	case "PROMPT_BLOCKED":
		return &api.BlockedError{Reason: info.Metadata["reason"]}
	}
	if s, ok := sentinels[info.Reason]; ok {
		// errors.Is finds the sentinel; the message stays the service's.
		return wrapped{msg: info.Message, sentinel: s}
	}
	return msg
}

// wrapped is a sentinel error with the service's message.
type wrapped struct {
	msg      string
	sentinel error
}

func (w wrapped) Error() string { return w.msg }
func (w wrapped) Unwrap() error { return w.sentinel }

func timeOf(t *timestamppb.Timestamp) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.AsTime()
}

func modelPreview(p *pb.ModelPreview) api.ModelPreview {
	if p == nil {
		return api.ModelPreview{}
	}
	return api.ModelPreview{
		Model: p.Model, Tokens: p.Tokens, CostUSD: p.CostUsd, Priced: p.Priced,
		Compacts: p.Compacts, Unseen: p.Unseen, NoTools: p.NoTools, ActivePin: p.ActivePin,
	}
}

func session(s *pb.SessionInfo) api.SessionInfo {
	if s == nil {
		return api.SessionInfo{}
	}
	out := api.SessionInfo{
		ID: s.Id, Title: s.Title, Agent: s.Agent, Workspace: s.Workspace, Snapshot: s.Snapshot, From: s.From,
		MovedFrom: s.MovedFrom, MovedAt: int(s.MovedAt), Origin: s.Origin, Model: s.Model,
		Worktree: s.Worktree, WorktreePath: s.WorktreePath, WorktreeBranch: s.WorktreeBranch,
		PRNumber: int(s.PrNumber), WatchPR: s.WatchPr,
		Pinned: s.Pinned, Lifecycle: s.Lifecycle, SnoozeUntil: timeOf(s.SnoozeUntil),
		MessageCount: int(s.MessageCount), Created: timeOf(s.Created), Updated: timeOf(s.Updated),
	}
	for _, m := range s.Messages {
		out.Messages = append(out.Messages, api.Message{Role: m.Role, Text: m.Text, Time: timeOf(m.Time), Kind: m.Kind})
	}
	return out
}

func sessions(list []*pb.SessionInfo) []api.SessionInfo {
	out := make([]api.SessionInfo, len(list))
	for i, s := range list {
		out[i] = session(s)
	}
	return out
}

func agent(a *pb.AgentInfo) api.AgentInfo {
	return api.AgentInfo{Name: a.GetName(), DisplayName: a.GetDisplayName(), Description: a.GetDescription(), Active: a.GetActive(), PinnedModel: a.GetPinnedModel(), OrgLock: a.GetOrgLock()}
}

func saved(s *pb.Saved) api.Saved {
	out := api.Saved{Path: s.GetPath()}
	if s.GetError() != "" {
		out.Err = errors.New(s.GetError())
	}
	return out
}

func usage(u *pb.Usage) api.Usage {
	if u == nil {
		return api.Usage{}
	}
	return api.Usage{
		Calls: int(u.Calls), Input: u.Input, Cached: u.Cached, CacheWrite: u.CacheWrite, Output: u.Output,
		LastPrompt: u.LastPrompt, CostUSD: u.CostUsd, Priced: u.Priced,
		SearchQueries: int(u.SearchQueries), SearchCostUSD: u.SearchCostUsd,
		Reasoning: u.Reasoning, Unpriced: int(u.Unpriced),
	}
}

func usageGroups(gs []*pb.UsageGroup) []api.Group {
	out := make([]api.Group, len(gs))
	for i, g := range gs {
		out[i] = api.Group{Name: g.Name, Usage: usage(g.Usage)}
	}
	return out
}

func usageCall(c *pb.UsageCall) api.Call {
	out := api.Call{API: c.Api, Provider: c.Provider, Model: c.Model, Purpose: c.Purpose, Task: c.Task, Usage: usage(c.Usage)}
	if c.Time != nil {
		out.Time = c.Time.AsTime()
	}
	if p := c.Price; p != nil {
		out.Price = &api.Price{Input: p.Input, CachedInput: p.CachedInput, CacheWrite: p.CacheWrite, Output: p.Output}
	}
	return out
}

func modelSettings(s *pb.ModelSettings) config.ModelSettings {
	out := config.ModelSettings{Temperature: s.Temperature, TopP: s.TopP}
	if s.MaxTokens != nil {
		v := int(*s.MaxTokens)
		out.MaxTokens = &v
	}
	if s.Seed != nil {
		v := int(*s.Seed)
		out.Seed = &v
	}
	out.ReasoningEffort = s.ReasoningEffort
	if s.ThinkingBudget != nil {
		v := int(*s.ThinkingBudget)
		out.ThinkingBudget = &v
	}
	return out
}

func modelSettingsInfo(m *pb.ModelSettingsInfo) api.ModelSettingsInfo {
	if m == nil {
		return api.ModelSettingsInfo{}
	}
	return api.ModelSettingsInfo{
		Model: m.Model, Provider: m.Provider, Settings: modelSettings(m.GetSettings()),
		GlobalTemperature: m.GlobalTemperature, GlobalMaxTokens: int(m.GlobalMaxTokens),
	}
}

func skill(s *pb.SkillInfo) api.SkillInfo {
	out := api.SkillInfo{
		Name: s.Name, Description: s.Description, Version: s.Version, License: s.License, Category: s.Category,
		Compatibility: s.Compatibility, Tags: s.Tags, Hash: s.Hash, Tier: s.Tier, Bypass: s.Bypass,
		Network: s.Network, NeedsNetwork: s.NeedsNetwork, Env: s.Env, Withheld: s.Withheld, Blocked: s.Blocked,
		Dir: s.Dir, Kind: s.Kind, Agents: s.Agents, Members: s.Members, References: s.References, Project: s.Project, PackageFiles: s.PackageFiles, NeedsReview: s.NeedsReview,
		Triggers: s.Triggers, Scenarios: int(s.Scenarios),
	}
	for _, t := range s.Tools {
		out.Tools = append(out.Tools, api.SkillTool{Name: t.Name, Scopes: t.Scopes, Why: t.Why})
	}
	for _, sc := range s.Scripts {
		out.Scripts = append(out.Scripts, api.SkillScript{
			Name: sc.Name, Language: sc.Language, Source: sc.Source, Timeout: sc.GetTimeout().AsDuration(),
			Deps: sc.Deps, Allowed: sc.Allowed, Reasons: sc.Reasons, Found: sc.Found,
		})
	}
	return out
}

// image is an image held by the service: its data stays there.
func imageOf(m *pb.Image) *images.Image {
	return &images.Image{
		Name: m.Name, MIME: m.MimeType, Width: int(m.Width), Height: int(m.Height), SHA256: m.Id,
		Resized: m.Resized, Size: int(m.Size), Pages: int(m.Pages), Kind: images.Kind(m.Kind), Seconds: m.Seconds,
	}
}

// event converts a model event (text, tool call or result).
func event(ev *pb.TurnEvent) (api.Event, bool) {
	out := api.Event{Author: ev.Author}
	switch k := ev.Kind.(type) {
	case *pb.TurnEvent_Text:
		out.Text = &api.Text{Text: k.Text.Text, Partial: k.Text.Partial, Repeat: k.Text.Repeat, Thought: k.Text.Thought}
	case *pb.TurnEvent_ToolCall:
		out.ToolCall = &api.ToolCall{ID: k.ToolCall.Id, Name: k.ToolCall.Name, Args: k.ToolCall.GetArgs().AsMap(), Partial: k.ToolCall.Partial}
	case *pb.TurnEvent_ToolResult:
		out.ToolResult = &api.ToolResult{ID: k.ToolResult.Id, Name: k.ToolResult.Name, Result: k.ToolResult.GetResult().AsMap()}
	case *pb.TurnEvent_Tasks:
		out.Tasks = []api.Task{}
		for _, t := range k.Tasks.Items {
			out.Tasks = append(out.Tasks, api.Task{Content: t.Content, Status: t.Status})
		}
	case *pb.TurnEvent_ReflectDue:
		out.Reflect = &api.ReflectDue{Patterns: int(k.ReflectDue.Patterns), Score: int(k.ReflectDue.Score)}
	case *pb.TurnEvent_Citations:
		for _, c := range k.Citations.Items {
			out.Citations = append(out.Citations, api.Citation{Title: c.Title, URL: c.Url, Text: c.Text})
		}
	case *pb.TurnEvent_Notice:
		out.Notice = &api.Notice{Text: k.Notice.Text, Error: k.Notice.Error, Transient: k.Notice.Transient}
	case *pb.TurnEvent_FlowStep:
		s := k.FlowStep
		out.Step = &api.FlowStep{Workflow: s.Workflow, ID: s.Id, Title: s.Title, Type: s.Type, Index: int(s.Index), Count: int(s.Count), Status: s.Status, Output: s.Output, Error: s.Error, Run: s.Run}
	default:
		return api.Event{}, false
	}
	return out, true
}

// contextMsgs is what the user added to a turn from elsewhere, for the
// service.
func contextMsgs(list []api.ContextBlock) []*pb.ContextBlock {
	var out []*pb.ContextBlock
	for _, c := range list {
		out = append(out, &pb.ContextBlock{Kind: c.Kind, Url: c.URL, Title: c.Title, Html: c.HTML, Text: c.Text, Connection: c.Connection, Statement: c.Statement})
	}
	return out
}

func actionKind(k pb.ActionKind) api.ActionKind {
	switch k {
	case pb.ActionKind_ACTION_KIND_COMMAND:
		return api.ActionCommand
	case pb.ActionKind_ACTION_KIND_WRITE:
		return api.ActionWrite
	case pb.ActionKind_ACTION_KIND_DELETE:
		return api.ActionDelete
	case pb.ActionKind_ACTION_KIND_NETWORK:
		return api.ActionNetwork
	case pb.ActionKind_ACTION_KIND_MCP:
		return api.ActionMCP
	}
	return ""
}

func decisionMsg(d api.Decision) pb.Decision {
	switch d {
	case api.DecisionOnce:
		return pb.Decision_DECISION_ONCE
	case api.DecisionSession:
		return pb.Decision_DECISION_SESSION
	case api.DecisionAlways:
		return pb.Decision_DECISION_ALWAYS
	}
	return pb.Decision_DECISION_DENY
}

// evalResultOf is an eval result from the service.
func evalResultOf(m *pb.EvalResult) api.EvalResult {
	return api.EvalResult{Case: m.GetCase(), Name: m.GetName(), Agent: m.GetAgent(), Type: m.GetType(), Scope: m.GetScope(), Status: m.GetStatus(), Score: m.GetScore(),
		Threshold: m.GetThreshold(), Prompt: m.GetPrompt(), Expected: m.GetExpected(), Output: m.GetOutput(), Reason: m.GetReason(), Refusals: m.GetRefusals(),
		CostUSD: m.GetCostUsd(), Duration: m.GetDuration().AsDuration(), SkillsUsed: m.GetSkillsUsed()}
}

// evalRunOf is an eval run from the service, of the workspace dir.
func evalRunOf(m *pb.EvalRun, dir string) api.EvalRun {
	run := api.EvalRun{ID: m.GetId(), Workspace: dir, Eval: m.GetEval(), Started: timeOf(m.GetStarted()), Duration: m.GetDuration().AsDuration(), Status: m.GetStatus(), CostUSD: m.GetCostUsd(), Error: m.GetError()}
	for _, x := range m.GetResults() {
		run.Results = append(run.Results, evalResultOf(x))
	}
	return run
}

// choicesOf are a question's explained options from the API (APR-40b).
func choicesOf(list []*pb.QuestionChoice) []api.Choice {
	var out []api.Choice
	for _, c := range list {
		out = append(out, api.Choice{Label: c.Label, Summary: c.Summary, Details: c.Details, Why: c.Why})
	}
	return out
}

// reasoningOf is a reasoning graph from the service (spec_066_reasoning).
func reasoningOf(m *pb.GetReasoningResponse) api.Reasoning {
	out := api.Reasoning{Turn: int(m.GetTurn()), Cut: m.GetCut()}
	for _, t := range m.GetTurns() {
		out.Turns = append(out.Turns, api.ReasoningTurn{
			Index: int(t.GetIndex()), Prompt: t.GetPrompt(), Start: timeOf(t.GetStart()),
			Calls: int(t.GetCalls()), Thoughts: int(t.GetThoughts()), Usage: usage(t.GetUsage()),
		})
	}
	for _, n := range m.GetNodes() {
		node := api.ReasoningNode{
			ID: n.GetId(), Parent: n.GetParent(), Kind: n.GetKind(), Title: n.GetTitle(), Text: n.GetText(), Author: n.GetAuthor(),
			Provider: n.GetProvider(), Model: n.GetModel(), Tool: n.GetTool(), Status: n.GetStatus(),
			Start: timeOf(n.GetStart()), Duration: time.Duration(n.GetDurationMs()) * time.Millisecond, Hidden: n.GetHidden(),
		}
		if a := n.GetArgs(); a != nil {
			node.Args = a.AsMap()
		}
		if r := n.GetResult(); r != nil {
			node.Result = r.AsMap()
		}
		if u := n.GetUsage(); u != nil {
			x := usage(u)
			node.Usage = &x
		}
		out.Nodes = append(out.Nodes, node)
	}
	return out
}
