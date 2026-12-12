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
	"context"
	"errors"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/images"
)

// Lifecycle covers workspace opening, UI routing, background processes and teardown.
type Lifecycle interface {
	// Dir is the workspace directory.
	Dir() string
	// ModelErr is why the configured model couldn't be built (nil if it
	// could); the workspace then runs on a placeholder.
	ModelErr() error
	// SetUI routes the agent's approval requests and questions to the
	// front end.
	SetUI(approve Approver, ask UserPromptFunc)
	// Processes are the background processes to account for when the front
	// end exits; nil when they don't belong to it (a remote workspace).
	Processes() Processes
	// AuditShell records a command the user ran directly (!cmd), with why
	// it didn't start if it didn't.
	AuditShell(command string, exitCode int, startErr error)
	// ImagesEnabled reports whether images can be attached.
	ImagesEnabled() bool
	Close() error
}

// TaskBackend covers background task tracking and approval/question handling.
type TaskBackend interface {
	// Background tasks (invoke_agent with background: true) of the
	// sessions this front end ran turns in, oldest first; Task adds its
	// latest events, in words.
	ListTasks() []TaskInfo
	Task(id string) (TaskInfo, []string, error)
	StopTask(id string) (TaskInfo, error)
	// PendingTaskRequests are their approval requests and questions
	// waiting for an answer; AnswerTaskRequest answers one (a decision
	// for an approval, text for a question).
	PendingTaskRequests() []TaskRequest
	AnswerTaskRequest(id string, decision Decision, answer string) error
}

// GoalBackend manages turn goals for a session.
type GoalBackend interface {
	// The active session's goal: SetGoal sets it (the next turns work
	// toward it), Goal returns it (ErrNoGoal), ClearGoal removes it.
	SetGoal(condition string) (Goal, error)
	Goal() (Goal, error)
	ClearGoal() error
}

// StyleBackend handles workspace styles, personalities, hooks, notes, and project settings.
type StyleBackend interface {
	// TakeProcessNotices removes and returns what watched background
	// processes reported while session was idle (the REPL starts a turn).
	TakeProcessNotices(session string) []string

	// The output styles, with the one in use (Set "style" changes it).
	ListStyles() []StyleInfo

	// The personalities (spec_064_personality), with the one in use (Set
	// "personality" changes it).
	ListPersonalities() []Personality

	// The configured hooks, by event, with recent failures (/hooks).
	ListHooks() []HookInfo

	// Notes the agent saved across sessions (remember), newest first;
	// ForgetNote deletes one.
	ListNotes() ([]Note, error)
	ForgetNote(name string) error

	// Reflection is what the harness has to learn from the workspace's
	// runs, for the welcome (/reflect).
	Reflection() (Reflection, error)

	// Project settings.
	ProjectSettings() ProjectSettings
	// TrustProject records trusting (or declining) the project settings
	// whose hash is given (ErrProjectChanged if they have changed since).
	// They load when the workspace next opens.
	TrustProject(hash string, trusted bool) error
}

// SpecBackend handles specification review, tracing, verification, and planning.
type SpecBackend interface {
	// The project's specification (spec_057_spec_driven): its files in
	// order, and a review of one (path, its text as edited; judge asks
	// the model too, which costs).
	ListSpecs() ([]SpecSummary, error)
	ReviewSpec(ctx context.Context, path, text string, judge bool) (SpecReview, error)
	// TraceSpecs is the requirements of the spec at path ("" for every
	// spec) as the ledger traces them; ApproveSpec approves it (force:
	// with errors or open questions); VerifySpec finds each requirement in
	// the work (judge: and has the model judge it; estimate: only says
	// what that would cost).
	TraceSpecs(path string) ([]SpecRequirement, error)
	ApproveSpec(ctx context.Context, path string, force bool) (SpecApproved, error)
	VerifySpec(ctx context.Context, path string, judge, estimate bool) (SpecVerification, error)
	// RecordSpecChange records a saved change to an approved spec (its
	// diff, Status: changed); ImpactSpec scans what the change reaches in
	// the work (judge: and has the model write the fix; estimate: only
	// says what that would cost).
	RecordSpecChange(ctx context.Context, path string) (SpecRecorded, error)
	ImpactSpec(ctx context.Context, path string, judge, estimate bool) (SpecImpact, error)
	// PlanSpec is how the spec at path would be implemented: what's left,
	// what it waits for, and the prompt for an agent.
	PlanSpec(path string) (SpecPlan, error)
}

// TurnBackend handles executing turns and steering active turns.
type TurnBackend interface {
	// Turns.
	Run(ctx context.Context, sessionID string, t Turn, on func(Event)) (TurnResult, error)
	Steer(ctx context.Context, sessionID, text string) error
}

// SessionBackend manages conversation sessions and snapshots.
type SessionBackend interface {
	// Sessions.
	OpenSession(resume string, cont bool) (SessionInfo, bool, error)
	ActiveSession() (SessionInfo, bool)
	ListSessions(all bool) ([]SessionInfo, error)
	NewSession() (SessionInfo, error)
	LoadSession(ref string) (SessionInfo, bool, error)
	SaveSnapshot(name string, force bool) (SessionInfo, error)
	RenameSession(title string) (SessionInfo, error)
	// ForkSession starts a copy of the active session up to and including
	// prompt turn (1 the first; 0 all of it) and makes it active (/fork).
	ForkSession(ctx context.Context, turn int) (SessionInfo, error)
	// ExportSession is a session (the active one when "") as Markdown,
	// secrets masked (/export).
	ExportSession(id string) (string, error)
	// Reasoning is session id's turns and the graph of its turn-th (from
	// 0; negative or past the end: the last), as the Reasoning view draws
	// it (spec_066_reasoning RSN-01; /reasoning, spec_067 CLP-47).
	Reasoning(id string, turn int) (Reasoning, error)
	// MoveSession carries session id into this workspace from the one it
	// was in, and makes it active (/cd).
	MoveSession(id string) (SessionInfo, error)
	// SessionOptimizer is conversation id's optimizer settings, and
	// SetSessionOptimizer replaces them from its next model call
	// (.agents/specs/008 OPT-09; /optimize).
	SessionOptimizer(ctx context.Context, id string) (OptimizerSettings, error)
	SetSessionOptimizer(ctx context.Context, id string, s OptimizerSettings) (OptimizerSettings, error)
	// SessionTiers is conversation id's resolved model tiering settings, and
	// SetSessionTiers replaces them from its next model call
	// (.agents/specs/009 TIER-10; /tiers).
	SessionTiers(ctx context.Context, id string) (TierSettings, error)
	SetSessionTiers(ctx context.Context, id string, s TierSettings) (TierSettings, error)
}

// AgentModelBackend manages agent definitions, models, model settings, and permission rules.
type AgentModelBackend interface {
	// Agents, models and settings.
	ListAgents() []AgentInfo
	ActiveAgent() AgentInfo
	SetAgent(ctx context.Context, name string) (AgentInfo, error)
	Model() ModelInfo
	SetModel(ctx context.Context, ref string) (string, error)
	// SetSessionModel moves conversation id to ref from its next turn (""
	// back to the workspace's model), and PreviewSessionModel says what
	// that would mean without moving it (spec_056 CA-100, CA-101).
	SetSessionModel(ctx context.Context, id, ref string) (ModelPreview, error)
	PreviewSessionModel(ctx context.Context, id, ref string) (ModelPreview, error)
	// ListModels is every chat model of every provider set up, from the
	// last listing unless refresh (spec_061_models MOD-01, MOD-04).
	ListModels(ctx context.Context, refresh bool) (ModelList, error)
	PinModel(ctx context.Context, agent, ref string) (PinResult, error)
	Unpin(ctx context.Context, agent string) (PinResult, error)
	AllModelSettings() map[string]config.ModelSettings
	ModelSettings(ref string) (ModelSettingsInfo, error)
	UpdateModelSettings(ref string, reset bool, changes []Setting) (ModelSettingsChange, error)
	Settings() Settings
	Set(ctx context.Context, key, value string) (string, error)
	SetPermissionMode(mode string) (string, error)
	ListPermissionRules() []PermissionRule
	AddPermissionRule(effect, rule string, save Scope) (PermissionChange, error)
	RemovePermissionRule(rule string, save Scope) (PermissionChange, error)
}

// ExtensionBackend manages skills, environments, MCP servers, commands, evals, and git hooks.
type ExtensionBackend interface {
	// Skills, environments, MCP and tools.
	ListSkills() []SkillInfo
	SearchSkills(query string) []SkillInfo
	Skill(name string) (SkillInfo, bool)
	ListEnvs() ([]Env, error)
	RemoveEnv(key string) error
	PruneEnvs() (PruneResult, error)
	ListMCPServers() []MCPServer
	ListCommands() []CommandInfo
	ActiveAgentTools() AgentTools
	// RunEval runs the workspace's eval name (spec_042_evals) and records
	// the run.
	RunEval(ctx context.Context, name string, o EvalOptions) (EvalRun, error)
	// RunGitHook runs the workflows that run on the git hook event
	// (pre-commit, pre-push) on input, the changes (spec_043 WF-32).
	RunGitHook(ctx context.Context, event, input string) ([]HookResult, error)
	// ValidateAssets checks the workspace's assets (.agents) as Blitz reads
	// them, and what's worth fixing (spec_065 PK-14).
	ValidateAssets(ctx context.Context) ([]AssetFinding, error)
	// Plugins, trust review, and sandboxed micro-CLI execution
	// (spec_033_plugins PLG-50..PLG-54; SRV-09).
	// Implements: SRV-09, PLG-50, PLG-52, PLG-53, PLG-54
	Plugins() []PluginStatus
	PluginReview(name string) (*PluginReview, error)
	TrustPlugin(name, hash string) error
	RevokePluginTrust(name string) error
	RunPluginCommand(ctx context.Context, in RunPluginCommandInput) (*RunPluginCommandResult, error)
	ApplyPluginChanges(ctx context.Context, token string, confirm bool) (*ApplyPluginChangesResult, error)
}

// ContextMemoryBackend manages usage, ledger, compaction, memory files, locales, and sandbox status.
type ContextMemoryBackend interface {
	// Context, memory and language.
	SessionUsage() (Usage, error)
	// SessionLedger is the active session's calls, oldest first, and their
	// totals by model and purpose (spec_056 CA-120, CA-121).
	SessionLedger() ([]Call, Totals, error)
	// Context is how full the context is, with its breakdown by category
	// when parts is set (which reads the session).
	Context(parts bool) (ContextInfo, error)
	Compact(ctx context.Context, focus string) (CompactResult, error)
	MemoryFiles() []string
	ReloadMemory(ctx context.Context) ([]string, error)
	// Reload reads the agents, skills, instruction files and rules again
	// whether or not they look changed (each turn reloads what changed).
	Reload(ctx context.Context) (ReloadResult, error)
	AddMemory(ctx context.Context, text string) (string, error)
	AvailableLocales() ([]LocaleInfo, string)
	SetLocale(ctx context.Context, input string) (LocaleChange, error)
	SandboxSummary() []string
}

// ChangeBackend manages checkpoints, undo, rewind, diffs, and approvals.
type ChangeBackend interface {
	// Checkpoints and approvals.
	ListCheckpoints() []Checkpoint
	// Undo restores the files session's latest turn changed ("": the
	// active session's); other sessions' turns are left alone.
	Undo(session string, force bool) (UndoResult, error)
	RewindPoints() ([]RewindPoint, error)
	Rewind(ctx context.Context, index int, mode RewindMode, force bool) (RewindResult, error)
	SessionDiff() string
	GitDiff(ctx context.Context, color bool) (string, error)
	ListApprovals() []Approval
	RevokeApprovals(keys ...string) (int, error)
	ClearApprovals() (int, error)
}

// SearchBackend handles workspace and web search.
type SearchBackend interface {
	// Workspace search (spec_035_search).
	Search(ctx context.Context, q SearchQuery) (SearchResult, error)
	QueryGraph(ctx context.Context, q GraphQuery) (GraphResult, error)
	SearchStatus() SearchStatus
	// Reindex starts a scan of the workspace for search and returns at once.
	Reindex() error
	SearchProvider() (string, error)
	SearchWeb(ctx context.Context, terms string) (WebSearch, error)
	SearchSession(terms string) (int, string)
}

// DataBackend manages database connections and read-only data queries.
type DataBackend interface {
	// Data (spec_059_data DAT-45): the workspace's database connections
	// and their saved queries, and a query run read-only on one of them
	// by name (on, trusted and readable, as a chat's @db: finds it).
	DataConnections(ctx context.Context) ([]DataConnection, error)
	RunDataQuery(ctx context.Context, q DataQuery) (DataTable, error)
}

// ImageBackend manages loading and preparing image attachments.
type ImageBackend interface {
	// Images and search.
	LoadImage(path string) (*images.Image, error)
	AddImage(name string, data []byte) (*images.Image, error)
	LoadAttachments(paths []string, prompt string, warn func(string)) ([]*images.Image, error)
}

// Backend is what a front end drives: a *Workspace in this process, or a
// workspace held by the Blitz service (through the client). Front ends
// use nothing else, so they work the same either way. Composed of domain sub-interfaces (ISP).
type Backend interface {
	Lifecycle
	TaskBackend
	GoalBackend
	StyleBackend
	SpecBackend
	TurnBackend
	SessionBackend
	AgentModelBackend
	ExtensionBackend
	ContextMemoryBackend
	ChangeBackend
	SearchBackend
	DataBackend
	ImageBackend
}

// Processes are a workspace's background processes, as a front end sees
// them when it exits: which still run, waiting for them, or stopping them.
type Processes interface {
	Running() []ProcessInfo
	WaitAll(ctx context.Context) error
	Shutdown()
}

// ProjectSettings are what a workspace's project files
// (.blitz/settings.toml, .blitz/settings.local.toml) say, and whether the
// person trusts the part that needs it (spec_031_project_config).
type ProjectSettings struct {
	// Files are the project files found, relative to the workspace.
	Files []string
	// State is the trust decision for the content as it is now: none
	// (nothing needs trust), new, changed, trusted or declined.
	State string
	// Hash identifies the content that needs trust; TrustProject takes it
	// back.
	Hash string
	// Loaded means the settings that need trust are in force (trusted when the
	// workspace opened, or for this run only).
	Loaded bool
	// Applied are the settings in force without trust: they only tighten.
	Applied []ProjectItem
	// Pending need trust: they run code or loosen a policy.
	Pending []ProjectItem
	// Ignored may not come from a project, or change nothing.
	Ignored []ProjectItem
	// Problems are files that couldn't be read.
	Problems []string
}

// ProjectItem is one project setting. Kind is deny, ask, blocked_path,
// limit, skill_policy, worker_limit, plugin_off (applied); hook, mcp,
// allow, writable, model, agent_model, worker_allow, plugin,
// skill_scripts (needing trust); or setting (another key).
type ProjectItem struct {
	File  string
	Kind  string
	Key   string // the hook's event, the server's, agent's or skill's name, or the setting
	Value string // the rule, command, path, model or number
	// Reason, for an ignored item: never, unknown, not_stricter, outside,
	// provider or user_set.
	Reason string
}

// The trust states of ProjectSettings.State.
const (
	TrustNone     = "none"
	TrustNew      = "new"
	TrustChanged  = "changed"
	TrustTrusted  = "trusted"
	TrustDeclined = "declined"
	// TrustUnknown: the service couldn't be asked, so it isn't known
	// what the project settings hold or whether they're trusted.
	TrustUnknown = "unknown"
)

// ErrProjectChanged means the project settings changed since they were
// shown; review them again.
var ErrProjectChanged = errors.New("the project settings changed since they were shown")

// ErrUnknownProcess means no background process with that ID was started
// for the sessions asking.
var ErrUnknownProcess = errors.New("no such background process")

// ProcessInfo is a snapshot of a background process's status.
type ProcessInfo struct {
	ID        int    `json:"id"`
	Command   string `json:"command"`
	Running   bool   `json:"running"`
	ExitCode  int    `json:"exit_code"`
	RuntimeMs int64  `json:"runtime_ms"`
	// Session is the session whose turn started it ("" outside one).
	Session string `json:"session,omitempty"`
	// CPUPercent is what it and its children used of one core over the
	// last sample, and MemoryBytes their resident memory; both 0 until
	// sampled, and on a system that isn't sampled (Measured false).
	CPUPercent  float64 `json:"cpu_percent,omitempty"`
	MemoryBytes int64   `json:"memory_bytes,omitempty"`
	Measured    bool    `json:"measured,omitempty"`
	// Flags say why it looks bad (ProcessFlagCPU, ProcessFlagMemory,
	// ProcessFlagLeft); none while it looks fine.
	Flags []string `json:"flags,omitempty"`
	// IdleMs is how long its session has gone without a turn (0 while
	// one runs).
	IdleMs int64 `json:"idle_ms,omitempty"`
}

// WorkspaceProcess is a background process and the workspace it runs in.
type WorkspaceProcess struct {
	Workspace string
	Process   ProcessInfo
}

// Why a background process looks bad (spec_052_processes).
const (
	// ProcessFlagCPU: it has kept a core busy for a while.
	ProcessFlagCPU = "cpu"
	// ProcessFlagMemory: its memory is over the limit, or keeps growing.
	ProcessFlagMemory = "memory"
	// ProcessFlagLeft: it was left running: its session ended, or has had
	// no turn for a long time.
	ProcessFlagLeft = "left"
)
