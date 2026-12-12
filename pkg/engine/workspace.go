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

// Package engine is Blitz without a user interface: it opens a workspace
// (registries, tools, sessions, the model and the engine) and exposes what a
// front end needs as an api.Backend. The service and the CLI's --local mode
// run it; none of it prints (spec_018_workspace).
package engine

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/agents"
	"github.com/retail-cortex/blitz/pkg/engine/audit"
	"github.com/retail-cortex/blitz/pkg/engine/evals"
	"github.com/retail-cortex/blitz/pkg/engine/harness"
	"github.com/retail-cortex/blitz/pkg/engine/memory"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/retail-cortex/blitz/pkg/engine/session"
	"github.com/retail-cortex/blitz/pkg/engine/skills"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/retail-cortex/blitz/pkg/engine/workers"
	"github.com/retail-cortex/blitz/pkg/i18n"
	"github.com/retail-cortex/blitz/pkg/observability"
	"github.com/retail-cortex/blitz/pkg/plugins"
	"github.com/retail-cortex/blitz/pkg/terminal"
	"google.golang.org/adk/v2/model"
)

// Options configure Open.
type Options struct {
	// Streaming asks the model for partial responses as they are generated.
	Streaming bool
	// NewVoiceModel builds the voice's model (spec_063_voice; nil:
	// runtime.NewVoiceModel).
	NewVoiceModel func(ctx context.Context, cfg *config.Config) (*runtime.VoiceModel, error)
	// NewCloudVoice builds the cloud voice engine's Speech-to-Text and
	// Text-to-Speech (spec_063_voice VOX-70; nil: runtime.NewCloudVoice).
	NewCloudVoice func(ctx context.Context, cfg *config.Config) (*runtime.CloudVoice, error)
	// AppendSystemPrompt is added to the agent's instructions for this run
	// (--append-system-prompt).
	AppendSystemPrompt string
	// Warn receives problems that don't stop the workspace from opening.
	Warn func(string)
	// Model replaces the model built from the configuration (tests use a
	// mock). Agents with their own model still get theirs.
	Model model.LLM
	// Workers records which workers are enabled; one store serves every
	// workspace in a process (nil: ~/.blitz/workers.json).
	Workers *workers.Store
	// NewModel builds models by name for /model, pins and agents' own
	// models (nil: runtime.NewModel).
	NewModel func(ctx context.Context, cfg *config.Config, name string) (model.LLM, error)
	// TrustProject loads the project settings that need trust for this
	// run, without recording a decision (--trust-project).
	TrustProject bool
	// PluginBox optionally replaces the ScriptBox used to run plugin
	// micro-CLIs (for tests running inside a nested sandbox).
	PluginBox tools.ScriptBox
}

// Workspace is a folder opened in Blitz: everything a session needs.
type Workspace struct {
	// trashed is where the tree's deletions went in the system's trash
	// (FIL-37a), for Undo.
	trashed systemTrashed

	// terms are the workspace's terminals (spec_062_terminal), made on
	// first use.
	termsMu sync.Mutex
	terms   *terminal.Manager

	// settingsWatch keeps the permission rules in step with their files;
	// settingsListeners hear of a change.
	settingsWatch     *settingsWatch
	settingsMu        sync.Mutex
	settingsListeners map[int]func()
	settingsNext      int
	// mcpMu runs one applyMCP at a time (the settings watch and the
	// service both reload); what it changes is cfgMu's.
	mcpMu sync.Mutex
	// permProblem is why rules were left out at the last reload.
	permMu      sync.Mutex
	permProblem error
	// autoHeld says auto mode was switched to default because a local
	// model would review its own actions (holdLocalAuto), so it comes back
	// when the model doesn't run here any more.
	autoHeld atomic.Bool
	// ownReviewer says auto mode's reviewer is a model of its own
	// ([permissions.auto] model, built as the workspace opened), not the
	// session's.
	ownReviewer bool
	// models is the last model list and modelsUntil when it's stale
	// (ListModels); modelsMu guards both.
	modelsMu    sync.Mutex
	models      *api.ModelList
	modelsUntil time.Time
	// listedModels caches gateway model IDs (api/enterprise) for tier
	// auto-matching without per-turn network calls (Implements: TIER-04, TIER-11).
	listedMu        sync.RWMutex
	listedModels    []string
	pluginReloadMu  sync.Mutex
	pluginState     pluginLoadState
	pluginsMu       sync.RWMutex
	plugins         []plugins.Loaded
	pluginStore     *plugins.Store
	pluginTrust     *config.HashTrust
	pluginCLI       *tools.PluginCLI
	stagedMu        sync.Mutex
	stagedPlugins   map[string]*tools.StagedPluginChanges
	contextReloadMu sync.Mutex
	activeOps       atomic.Int32
	forRunTrust     bool
	noticeMu        sync.Mutex
	notices         map[string][]string // background processes' notices waiting, by session
	styleMu         sync.Mutex
	style           string // the output style ("": [ui] style, else none)
	personality     string // the personality's name ("": default), under styleMu
	// appendPrompt is added to the instructions for this run
	// (--append-system-prompt).
	appendPrompt string
	goalMu       sync.Mutex
	goals        map[string]api.Goal // by session
	uploadMu     sync.Mutex
	uploads      map[string]*upload // files being uploaded (UploadFile), by id
	browsers     browserHub         // the desktop windows hosting the agent's browser
	cfg          *config.Config
	// shared keeps the organization's shared connectors (EN-72).
	shared sharedCache
	// cfgMu guards what changes in cfg once it's open (reloads and
	// setters write it through setSettings), reply and mcpLive; readers
	// that hand the settings on take a copy (settings).
	cfgMu sync.RWMutex
	// mcpLive are the MCP servers as they run: cfg.MCP's with their
	// secrets filled in, and the connector servers (cfg.MCP stays as
	// written).
	mcpLive  []config.MCPServerConfig
	policyMu sync.Mutex // guards cfg.Workers.Policy, which the settings can change
	guards   guarding   // each turn's guardrails (spec_041_gates)
	agents   *agents.Registry
	skills   *skills.Provider
	// orgVersions are the organization's agents' own skill versions
	// (spec_053 EN-82).
	orgVersions orgVersions
	tools       *tools.Registry
	engine      *runtime.Engine
	storage     *session.Storage
	audit       *audit.Logger
	memory      memory.Loaded
	// memoryStamp is what the instruction files and rules held when last
	// loaded (memory.Stamp); memoryMu guards reloading them.
	memoryStamp string
	memoryMu    sync.Mutex
	// evidenceCache is the harness's evidence by the audit log's stamp
	// (cachedEvidence), guarded by evidenceMu.
	evidenceMu sync.Mutex
	// reflectChecked is when the end of a turn last weighed the evidence
	// for the chat's suggestion to reflect (offerReflect), guarded by
	// evidenceMu.
	reflectChecked time.Time
	evidenceCache  map[string]harness.Evidence
	locales        *i18n.Bundle
	// project are the project settings as the workspace opened.
	project api.ProjectSettings
	// moveNotes tell a session's next prompt that /cd moved it here
	// (guarded by hookCtxMu).
	moveNotes map[string]string
	// modelErr is set when the configured model failed to initialise;
	// modelMu guards it (the service reloads and retries concurrently).
	modelErr error
	modelMu  sync.Mutex
	// rebuildMu serialises rebuilding the models (and the agents, whose
	// default_model is one); agentRefs are the models agents were last
	// pinned to by default_model or [agent_models].
	rebuildMu sync.Mutex
	// healthMu lets one health check of the workspace run at a time.
	healthMu  sync.Mutex
	agentRefs map[string]string
	// bgCtx ends when the workspace closes; bg counts the work it bounds
	// (writing suggestions), which Close waits for.
	bgCtx  context.Context
	bgStop context.CancelFunc
	bg     tools.WorkGroup
	// summaryMu lets one session summary be written at a time;
	// summaryQueued are the sessions waiting for one (guarded by
	// hookCtxMu).
	summaryMu     sync.Mutex
	summaryQueued map[string]bool
	// search is the workspace's open index (nil: off); searchSettings are
	// the [search] settings it follows, searchProblem why they don't apply
	// in full. searchMu guards the three.
	searchMu       sync.Mutex
	search         *searchState
	searchSettings config.SearchConfig
	searchProblem  string
	// ideasRunning: suggestions are being written (guarded by ideasMu).
	ideasMu      sync.Mutex
	ideasRunning bool
	warn         func(string)
	// reply is the language the model replies in, per workspace.
	reply *i18n.Localizer
	lock  *workspaceLock
	// workerStore records which workers are enabled.
	workerStore *workers.Store
	runLog      *workers.RunLog
	evalRuns    *evals.RunLog
	// flowStore keeps workflows' orchestration sessions (opened on first
	// use); flowMu guards it.
	flowStore *session.PersistentService
	flowMu    sync.Mutex
	runsMu    sync.Mutex
	running   map[string]bool // workers running now, by name
	newModel  func(ctx context.Context, cfg *config.Config, name string) (model.LLM, error)
	// newVoiceModel builds the voice's model (runtime.NewVoiceModel; tests
	// set a fake's).
	newVoiceModel func(ctx context.Context, cfg *config.Config) (*runtime.VoiceModel, error)
	// newCloudVoice builds the cloud voice engine's Speech-to-Text and
	// Text-to-Speech (runtime.NewCloudVoice; tests set fakes).
	newCloudVoice func(ctx context.Context, cfg *config.Config) (*runtime.CloudVoice, error)
	// turns are the sessions' turns' facts, for the voice (spec_063_voice
	// VOX-17).
	turns    turnWatch
	warnedMu sync.Mutex
	warned   map[string]bool // messages warnOnce has shown
	// sessionContext is session_start hook output waiting for each
	// session's next prompt.
	hookCtxMu      sync.Mutex
	sessionContext map[string]string
	// inTurn counts the turns running in each session, which a rewind
	// mustn't cut under.
	turnsMu sync.Mutex
	inTurn  map[string]int
	// userEdits are the user's changes to files since the agent's last
	// turn (files.go).
	editsMu   sync.Mutex
	userEdits []userEdit
	// index is the workspace's file list, for FindFiles.
	index fileIndex
}

// Open wires registries, tools, the model and the engine for the workspace
// cfg.Tools.WorkspaceDir names. The workspace owns cfg from then on and
// changes it (the model, pins, settings), so each workspace needs its own
// copy. Open also activates cfg's interface language for the process.
func Open(ctx context.Context, cfg *config.Config, o Options) (*Workspace, error) {
	if o.Warn == nil {
		o.Warn = func(string) {}
	}
	observability.RememberSecrets(cfg) // the process's log and telemetry mask this workspace's keys too
	w := &Workspace{cfg: cfg, locales: SetupLocale(cfg, o.Warn), warn: o.Warn}
	w.reply = i18n.Current()
	w.newVoiceModel = o.NewVoiceModel
	w.newCloudVoice = o.NewCloudVoice
	if w.newModel = o.NewModel; w.newModel == nil {
		w.newModel = runtime.NewModel
	}
	w.runLog = workers.OpenRunLog(config.ExpandHome("~/.blitz/worker-runs"))
	w.evalRuns = evals.OpenRunLog(config.ExpandHome("~/.blitz/eval-runs"))
	w.running = map[string]bool{}
	if w.workerStore = o.Workers; w.workerStore == nil {
		var err error
		if w.workerStore, err = defaultWorkerStore(); err != nil {
			return nil, err
		}
	}
	// Everything relative resolves against the workspace, never the
	// process's working directory: one process can hold several workspaces.
	dir, err := filepath.Abs(config.ExpandHome(cfg.Tools.WorkspaceDir))
	if err != nil {
		return nil, fmt.Errorf("invalid workspace directory: %w", err)
	}
	cfg.Tools.WorkspaceDir = dir
	// One owner per workspace, across processes.
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("invalid workspace directory: %w", err)
	}
	if w.lock, err = lockWorkspace(real); err != nil {
		return nil, err
	}
	// Anything failing from here on must release the lock.
	opened := false
	defer func() {
		if !opened {
			w.lock.release()
		}
	}()

	if err := SetupNetwork(cfg); err != nil {
		o.Warn(err.Error())
	}
	extWS, err := tools.OpenWorkspaceForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize tools: failed to open workspace: %w", err)
	}
	defer func() {
		if extWS != nil {
			extWS.Close()
		}
	}()
	if err := w.openRegistries(cfg, dir, w.externalDirStatesFrom(cfg, extWS), extWS, o.Warn); err != nil {
		return nil, err
	}

	// Before the tools: they start the hooks and MCP servers.
	if cfg.Blitz.TrustWorkspace {
		o.Warn(i18n.T("project.trust_workspace_deprecated"))
	}
	// Skills' scripts on disk run unasked only once reviewed (SK-108).
	cfg.Skills.Policy.Reviewed = skillTrust(cfg).Reviewed
	w.loadProject(cfg, o.TrustProject || cfg.Blitz.TrustWorkspace, o.Warn)
	w.loadPlugins(cfg, extWS, o.Warn)

	// The registry starts the servers as they run; the settings keep them
	// as written (applyMCP).
	written := cfg.MCP.Servers
	w.mcpLive = w.withConnectors(mcpWithSecrets(written, dir), cfg.Dir, dir, o.Warn)
	cfg.MCP.Servers = w.mcpLive
	w.tools, err = tools.NewRegistryWithOptions(cfg, w.agents, w.skills, tools.WithWorkspace(extWS))
	extWS = nil
	cfg.MCP.Servers = written
	if err != nil {
		return nil, fmt.Errorf("failed to initialize tools: %w", err)
	}
	w.tools.SetWarn(o.Warn)
	// A hand-written [health] schedule that can't be read means no check
	// ever runs: said as the workspace opens (N26 engine-top-2#17).
	if why := w.healthScheduleProblem(); why != "" && o.Warn != nil {
		o.Warn(why)
	}
	// Language servers run the workspace's own code (its Bazel driver,
	// its .venv's Python) only once the person trusts it (VE-43a).
	if m := w.tools.LSP(); m != nil {
		m.TrustRepoCode(w.repoCodeTrusted)
	}
	w.tools.Processes().Notice = w.processNotice
	// Search queries a provider bills go in the session's /cost, apart from
	// the tokens (BL-WEB-01).
	w.tools.SetSearchBilling(func(ctx context.Context, session, provider string, queries int) {
		if session != "" && w.engine != nil {
			w.engine.RecordSearch(context.WithoutCancel(ctx), session, queries, float64(queries)*cfg.SearchPriceFor(provider))
		}
	})
	if cfg.Memory.AutoOn() { // the remember tool (PAR-MEM-10), never keeping secrets
		redactor := SecretRedactor(cfg)
		w.tools.SetNoteSaver(func(_ context.Context, kind, text string) (string, error) {
			n, err := memory.SaveNote(memory.NotesDir(w.Dir()), kind, redactor.String(text))
			return n.Name, err
		})
	}
	if cfg.Memory.SummariesOn() { // recall_session (spec_012_memory MEM-36)
		w.tools.SetSessionRecaller(w.recallSession)
	}
	// What went wrong in the sessions, for the agents that improve the
	// harness (spec_048_harness_learning).
	w.tools.SetEvidenceReader(w.readEvidence)
	w.tools.SetProposalSaver(w.saveProposals)
	w.tools.SetJobs(tools.Jobs{
		Draft: w.DraftWorker,
		Preview: func(schedule, tz string) (api.SchedulePreview, error) {
			return PreviewSchedule(schedule, tz, 5, time.Now())
		},
		Create: w.CreateWorker,
		List:   w.ListWorkers,
	})
	w.tools.SetGlobalExperienceSaver(w.saveGlobalExperience)
	w.tools.SetBrowserProfiles(w.browserProfiles)
	w.tools.SetAgentBrowserHost(w.openAgentBrowser)
	w.tools.SetPageOpener(w.openPage)
	w.tools.SetFileOpener(w.openFile)
	w.tools.SetBlitzRunner(w.runBlitzCommand)
	w.setupPluginCLI(cfg, o.PluginBox)
	if note := w.tools.ModeNote(); note != nil {
		o.Warn(i18n.T("mode.bypass_unavailable"))
	}
	for _, p := range tools.ProcessLimitProblems(cfg.Processes) {
		o.Warn(p)
	}
	if err := w.tools.CheckpointsErr(); err != nil {
		o.Warn("checkpoints are kept in memory only, so /undo can't reach earlier sessions' changes or keep this one's: " + err.Error())
	}
	if st := w.tools.Images(); st != nil && cfg.Images.RetainDays > 0 {
		if _, err := st.Prune(time.Duration(cfg.Images.RetainDays) * 24 * time.Hour); err != nil {
			o.Warn("image cleanup: " + err.Error())
		}
	}

	if cfg.Audit.Enabled {
		if w.audit, err = audit.Open(config.ExpandHome(cfg.Audit.Dir), SecretRedactor(cfg)); err != nil {
			o.Warn("audit log disabled: " + err.Error())
		}
		// Every entry names the workspace, whichever session it's in.
		w.audit.SetWorkspace(w.Dir())
		w.tools.SetAudit(w.audit)
	}

	if w.storage, err = session.NewStorage(cfg.Session.StorageDir); err != nil {
		w.Close()
		return nil, fmt.Errorf("failed to initialize session storage: %w", err)
	}
	w.storage.SetWorkspace(w.tools.Workspace().Dir())
	removeEmptyChats.Do(func() {
		if n, err := w.storage.RemoveEmpty(); err != nil {
			slog.Warn("empty chats not removed", "error", err)
		} else if n > 0 {
			slog.Info("empty chats removed", "count", n)
		}
	})
	events, err := session.NewPersistentService(config.ExpandHome(cfg.Session.StorageDir))
	if err != nil {
		w.Close()
		return nil, err
	}

	llm := o.Model
	if llm == nil {
		if llm, err = w.newModel(ctx, cfg, ""); err != nil {
			w.modelErr = err
			llm = unavailable(cfg, err)
		}
	}

	w.loadMemory()
	w.appendPrompt = o.AppendSystemPrompt
	if cfg.UI.Style != "" {
		if _, ok := allStyles()[strings.ToLower(cfg.UI.Style)]; ok {
			w.style = strings.ToLower(cfg.UI.Style)
		} else {
			o.Warn(fmt.Sprintf("ui.style %q: no such output style (default, concise, explanatory, or ~/.blitz/styles/<name>.md)", cfg.UI.Style))
		}
	}
	for _, d := range w.memory.Docs {
		if d.Local && memory.TrackedByGit(d.Path) {
			o.Warn(i18n.T("memory.local_tracked", "path", d.Path))
		}
	}
	opts := []runtime.Option{runtime.WithSessionService(events), runtime.WithScopedRules(w.memory.Rules)}
	if cfg.Session.StorageDir != "" {
		opts = append(opts, runtime.WithObservationDir(filepath.Join(config.ExpandHome(cfg.Session.StorageDir), "observations")))
	}
	if ref := cfg.Permissions.Auto.Model; ref != "" { // the auto mode's reviewer
		if m, err := w.newModel(ctx, cfg, ref); err != nil {
			o.Warn(i18n.T("mode.auto_model_failed", "model", ref, "error", ModelErrorSummary(err, cfg)))
		} else {
			opts = append(opts, runtime.WithReviewModel(m))
			w.ownReviewer = true
		}
	}
	w.setupSpeaker(ctx, o.Warn)
	w.setupPainter(ctx, o.Warn)
	built := map[string]bool{}
	for _, h := range cfg.Hooks.All() { // prompt hooks naming their model
		if h.Kind() != config.HookPrompt || h.Model == "" || built[h.Model] {
			continue
		}
		built[h.Model] = true
		if m, err := w.newModel(ctx, cfg, h.Model); err != nil {
			o.Warn(i18n.T("hooks.model_failed", "model", h.Model, "error", ModelErrorSummary(err, cfg)))
		} else {
			opts = append(opts, runtime.WithHookModel(h.Model, m))
		}
	}
	w.agentRefs = agentModelRefs(cfg, w.agents, o.Warn)
	var failedPins []pinFailure
	for _, agent := range slices.Sorted(maps.Keys(w.agentRefs)) {
		ref := w.agentRefs[agent]
		m, err := w.newModel(ctx, cfg, ref)
		if err != nil {
			failedPins = append(failedPins, pinFailure{agent: agent, modelRef: ref, errSummary: ModelErrorSummary(err, cfg)})
			continue
		}
		opts = append(opts, runtime.WithAgentModel(agent, m))
	}
	warnPinLoadFailures(o.Warn, failedPins)
	w.engine, err = runtime.NewEngine(ctx, cfg, w.agents, w.skills, w.tools, llm, append(opts,
		runtime.WithInstructions(w.instructions()),
		runtime.WithPersonality(w.personalityAtOpen(cfg, o.Warn)),
		runtime.WithStreaming(o.Streaming),
		runtime.WithTurnStore(w.storage),
		runtime.WithUsageStore(w.storage),
		runtime.WithNotice(o.Warn),
		runtime.WithTaskDone(w.taskEnded),
		runtime.WithProjectTrusted(w.project.Loaded || w.forRunTrust),
		runtime.WithOrgLookup(func() config.OrgLayer { return w.settings().Org }),
		runtime.WithPluginAgentDirsLookup(func() []string {
			w.cfgMu.RLock()
			defer w.cfgMu.RUnlock()
			return slices.Clone(w.cfg.PluginAgentDirs)
		}),
		runtime.WithSecrets(w.expandSecrets),
		runtime.WithGuard(guard{w}), // guardrails at every step (spec_041_gates)
		runtime.WithTierBuilder(func(ctx context.Context, ref string) (model.LLM, error) {
			return w.newModel(ctx, w.settings(), ref)
		}),
		runtime.WithListedModels(w.listedModelIDs),
	)...)
	if err != nil {
		w.Close()
		return nil, fmt.Errorf("failed to initialize engine: %w", err)
	}
	w.setupUploader(ctx, o.Warn)
	w.tools.SetMediaCheck(w.checkMedia)
	w.tools.ScriptHooks().Info = func(_ context.Context, session string) tools.HookInfo {
		return tools.HookInfo{TranscriptPath: w.storage.TranscriptPath(session), PermissionMode: string(w.tools.Hooks().Mode()), Agent: w.engine.ActiveAgent()}
	}
	w.bgCtx, w.bgStop = context.WithCancel(context.Background())
	w.refreshGatewayModels()
	w.settingsWatch = w.watchSettings() // its reloads stop with bgCtx
	w.tools.SetSearcher(w.Search)
	w.tools.SetGrapher(w.QueryGraph)
	w.openSearch(ctx)
	w.holdLocalAuto() // APR-14c: a local model doesn't review its own actions
	opened = true
	w.installOrgHooks() // its organization's required workflows' git hooks (EN-90)
	return w, nil
}

// removeEmptyChats clears the empty chats earlier versions saved, once per
// process (the first workspace opened).
var removeEmptyChats sync.Once

// Config returns the workspace's configuration.
func (w *Workspace) Config() *config.Config { return w.cfg }

// Agents returns the agent registry.
func (w *Workspace) Agents() *agents.Registry { return w.agents }

// Skills returns the skills provider.
func (w *Workspace) Skills() *skills.Provider { return w.skills }

// Tools returns the tool registry: workspace, approvals, processes, MCP, hooks.
func (w *Workspace) Tools() *tools.Registry { return w.tools }

// Engine returns the agent engine.
func (w *Workspace) Engine() *runtime.Engine { return w.engine }

// Storage returns the saved-session store, scoped to this workspace.
func (w *Workspace) Storage() *session.Storage { return w.storage }

// Audit returns the audit log (nil when disabled; its methods accept nil).
func (w *Workspace) Audit() *audit.Logger { return w.audit }

// Locales returns the loaded translation catalogs.
func (w *Workspace) Locales() *i18n.Bundle { return w.locales }

// ModelErr is why the configured model failed to initialise (nil if it
// didn't). The workspace then runs on a placeholder model.
func (w *Workspace) ModelErr() error {
	w.modelMu.Lock()
	defer w.modelMu.Unlock()
	return w.modelErr
}

// Close kills background processes and MCP servers, flushes the audit log
// and releases the workspace.
func (w *Workspace) Close() error {
	// Closing takes a while (tasks, tools, MCP servers, processes): one
	// opening the workspace meanwhile, a restarted service say, waits for
	// it rather than calling it open elsewhere.
	w.lock.markClosing()
	var err error
	if w.storage != nil && w.tools != nil {
		if a := w.storage.Active(); a != nil {
			w.sessionEnded(a.ID, "exit") // queued before the hooks drain
		}
	}
	w.settingsWatch.close()
	w.closeTerminals()
	if w.bgStop != nil {
		w.bgStop()
		w.bg.Wait()
	}
	w.closeSearch()
	if w.engine != nil {
		w.engine.StopTasks() // before their tools close
	}
	w.discardAllStagedPlugins()
	if w.tools != nil {
		w.dropUploads(time.Time{})
		err = w.tools.Close()
	}
	if w.storage != nil {
		// Its active session is no longer its to write: a workspace
		// opened after it in this process writes it again, rather than
		// hand its metadata to this one's stale copy.
		w.storage.Release()
	}
	w.lock.release()
	return err
}
