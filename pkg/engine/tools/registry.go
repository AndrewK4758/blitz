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

// Package tools is everything the agent can do and the rules it does it
// under: file tools through the workspace's sandbox (with checkpoints for
// undo), shell commands under the command policy and the OS sandbox,
// approvals and permission rules, web fetch and search, MCP servers, skill
// scripts, images, the task list and questions to the user
// (spec_006_filetools, spec_007_shell, spec_005_approvals).
package tools

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/agents"
	"github.com/retail-cortex/blitz/pkg/engine/audit"
	"github.com/retail-cortex/blitz/pkg/engine/browser"
	"github.com/retail-cortex/blitz/pkg/engine/lsp"
	"github.com/retail-cortex/blitz/pkg/engine/skills"
	"github.com/retail-cortex/blitz/pkg/images"
	"google.golang.org/adk/v2/tool"
)

// Registry manages initialized ADK tools and the resources they share.
// Tools are registered once at construction and never mutated afterwards.
type Registry struct {
	tools     map[string]tool.Tool
	workspace *Workspace
	// orgActive is whether the settings connect to an organization: unsafe
	// mode isn't offered then (APR-14e).
	orgActive       bool
	hooks           *Hooks
	processes       *ProcessManager
	sharedProcesses bool
	policy          *CommandPolicy
	exec            *ExecEnv
	checkpoints     *Checkpoints
	mcp             *MCPManager
	scripts         *ScriptHooks
	images          *images.Store
	imageOpts       images.Options
	skillScripts    *SkillScripts // nil: skills disabled
	searcher        *webSearcher  // nil: no search provider configured
	searchErr       error         // why the configured provider can't be used
	fetch           bool          // web_fetch is available
	// web is the web settings, for workflows' calls (spec_043_workflows).
	web   WebFetchConfig
	webOn bool
	// modeNote is why the configured permission mode couldn't be used
	// (bypass without the OS sandbox); nil when it was.
	modeNote error
	// checkpointsErr is why the checkpoints on disk couldn't be opened (they
	// are kept in memory only), or nil.
	checkpointsErr error
	rules          *PermissionRules

	browser   *browserTool // nil: no browser tool
	page      pageTool     // open_page (spec_050_agent_browser AB-10)
	file      fileTool     // open_file (spec_060_blitz_tools DRV-31)
	blitz     blitzTool    // blitz, Blitz's own commands (spec_060_blitz_tools DRV-01)
	pluginCLI pluginTool   // run_plugin_command (spec_033_plugins PLG-54)
	speech    *speech      // generate_audio's speech model (SetSpeaker)
	paint     *paint       // generate_image's image model (SetPainter)

	mediaMu    sync.RWMutex
	mediaCheck MediaCheck   // nil: every supported type
	lsp        *lsp.Manager // language servers (nil: none configured)

	notesMu   sync.Mutex
	notes     NoteSaver           // nil: notes off
	recall    SessionRecaller     // nil: session summaries off
	obsRecall ObservationRecaller // nil: observation recall off
	// evidence reads what went wrong in the workspace's sessions
	// (harness_evidence), propose keeps a scheduled reflection's
	// proposals (harness_propose), global adds an entry to the global
	// file (save_global_experience); nil: off.
	evidenceMu sync.Mutex
	evidence   EvidenceReader
	propose    ProposalSaver
	global     GlobalExperienceSaver
	// workspaceSearch searches the workspace (nil: search off); notesMu
	// guards it.
	workspaceSearch Searcher
	workspaceGraph  Grapher
	// jobs makes and lists the workspace's jobs (create_job, list_jobs);
	// nil: off. evidenceMu guards it.
	jobs Jobs
	// agentBrowser opens a view of the desktop app's for
	// the agent's browser (spec_050_agent_browser); nil: none. evidenceMu
	// guards them.
	profiles     func() BrowserProfiles
	agentBrowser AgentBrowserHost

	warnMu        sync.RWMutex
	warnFn        func(string)
	warnedTools   sync.Map // toolName -> true; deduplicates unknown-tool warnings
	skillPolicyMu sync.RWMutex
	skillPolicy   config.SkillPolicy
}

// BrowserProfile is the browser profile a workspace browses with (BP-03):
// its name (the app's partition), its folder (Chrome's), and the sites it
// browses without asking; the zero value is none, a throwaway profile.
type BrowserProfile struct {
	Name, Dir string
	Allow     []string
}

// BrowserProfiles are the person's browser profiles as a workspace sees
// them: the one it browses with (BP-03; the zero value: none), all of
// them, which the agent may ask to browse with (BP-03b), and the
// workspace's own when it isn't used because the project's settings
// aren't trusted (BP-03a; "": it is, or there's none).
type BrowserProfiles struct {
	Current  BrowserProfile
	All      []BrowserProfile
	Withheld string
	// Anonymous says the workspace chose to browse signed out (BP-03e):
	// no profile is offered for a site.
	Anonymous bool
}

// SetBrowserProfiles supplies the person's browser profiles (BP-03).
func (r *Registry) SetBrowserProfiles(p func() BrowserProfiles) {
	r.evidenceMu.Lock()
	defer r.evidenceMu.Unlock()
	r.profiles = p
}

func (r *Registry) browserProfiles() BrowserProfiles {
	r.evidenceMu.Lock()
	f := r.profiles
	r.evidenceMu.Unlock()
	if f == nil {
		return BrowserProfiles{}
	}
	return f()
}

// AgentBrowserOptions are what a view of the app's for the agent opens
// with (spec_050_agent_browser).
type AgentBrowserOptions struct {
	// Show is "watch" or "silent".
	Show        string
	Profile     string
	AllowLocal  bool
	DenyDomains []string
	// PrivateSites are the profile's own sites: names among them may
	// resolve to private addresses (BP-04a).
	PrivateSites []string
}

// AgentBrowserHost opens a view of the desktop app's for the agent's
// browser and returns its DevTools connection; an error when no window
// can (the headless browser is used then).
type AgentBrowserHost func(ctx context.Context, o AgentBrowserOptions) (browser.Transport, error)

// SetAgentBrowserHost supplies the desktop app's views (AB-01).
func (r *Registry) SetAgentBrowserHost(h AgentBrowserHost) {
	r.evidenceMu.Lock()
	defer r.evidenceMu.Unlock()
	r.agentBrowser = h
}

func (r *Registry) agentBrowserHost() AgentBrowserHost {
	r.evidenceMu.Lock()
	defer r.evidenceMu.Unlock()
	return r.agentBrowser
}

// Rules are the permission rules in force; they can change while a
// session runs (read rules only take effect at the next start).
func (r *Registry) Rules() *PermissionRules { return r.rules }

// CommandPolicy is the policy shell commands are checked against, with the
// permission rules' shell patterns.
func (r *Registry) CommandPolicy() *CommandPolicy { return r.policy }

// lspDriverDirs is the language servers' scripts folder, made when it
// isn't there (a read-only bind needs its target), for the sandbox to
// keep read-only (VE-43a; security review tools#3).
func lspDriverDirs() []string {
	dir := lsp.DriverDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil
	}
	return []string{dir}
}

// settingsBlocked are the blocked-path patterns for Blitz's own settings
// files in dir (the folder the settings were read from), as
// config.DefaultBlockedPaths has them for ~/.blitz.
func settingsBlocked(dir string) []string {
	if dir == "" {
		return nil
	}
	dir = filepath.ToSlash(dir)
	return []string{dir + "/.env.toml", dir + "/.env.*.toml", dir + "/workspaces/*/.env.toml", dir + "/workspaces/*/.env.*.toml"}
}

// ModeNote is why the configured permission mode wasn't used, or nil.
func (r *Registry) ModeNote() error { return r.modeNote }

// CheckpointsErr is why the checkpoints /undo uses couldn't be opened on
// disk, so they last only as long as this process, or nil.
func (r *Registry) CheckpointsErr() error { return r.checkpointsErr }

// RegistryOption configures optional behavior when building a Registry.
type RegistryOption func(*registryOptions)

type registryOptions struct {
	sharedProcesses *ProcessManager
	workspace       *Workspace
	pluginRunner    *PluginCLI
	pluginProvider  PluginCommandProvider
}

// WithSharedProcesses shares pm with the constructed Registry (e.g. for an
// isolated worktree sub-agent) instead of creating a private ProcessManager;
// Registry.Close will not shut pm down.
func WithSharedProcesses(pm *ProcessManager) RegistryOption {
	return func(o *registryOptions) {
		o.sharedProcesses = pm
	}
}

// WithWorkspace supplies a pre-opened sandbox Workspace whose ownership
// transfers to Registry (closed on construction error or Registry.Close).
func WithWorkspace(ws *Workspace) RegistryOption {
	return func(o *registryOptions) {
		o.workspace = ws
	}
}

// NewRegistry initializes all standard Blitz tools. Call Close when done
// to stop background processes and release the workspace handle.
func NewRegistry(cfg *config.Config, agentReg *agents.Registry, skillProv *skills.Provider) (*Registry, error) {
	return NewRegistryWithOptions(cfg, agentReg, skillProv)
}

// NewRegistryWithOptions initializes all standard Blitz tools with optional
// overrides such as a shared ProcessManager.
func NewRegistryWithOptions(cfg *config.Config, agentReg *agents.Registry, skillProv *skills.Provider, opts ...RegistryOption) (*Registry, error) {
	var o registryOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	sb := cfg.Sandbox
	ws := o.workspace
	rules, err := buildPermissionRules(cfg)
	if err != nil {
		if ws != nil {
			ws.Close()
		}
		return nil, err
	}
	blocked := blockedPatternsFromConfig(cfg, rules)
	if ws == nil {
		ws, err = OpenWorkspace(WorkspaceOptions{
			Dir:            cfg.Tools.WorkspaceDir,
			AllowedPaths:   sb.AllowedPaths,
			ReadOnlyPaths:  sb.ReadOnlyPaths,
			FilesOnlyPaths: sb.FilesOnlyPaths,
			BlockedPaths:   blocked,
			HiddenPaths:    sb.HiddenPaths,
			MaxFileSize:    cfg.Tools.MaxFileSizeBytes,
			ReadOnly:       cfg.Tools.ReadOnly,
			SystemTrash:    cfg.Tools.SystemTrash(),
		})
		if err != nil {
			return nil, fmt.Errorf("failed to open workspace: %w", err)
		}
	}
	rules.SetWorkspace(ws.Dir())

	shell, err := ResolveCommandShell(cfg.Tools.CommandShell)
	if err != nil {
		ws.Close()
		return nil, err
	}
	policy, err := NewCommandPolicy(CommandPolicyConfig{
		Allow:       sb.Commands.Allow,
		Deny:        sb.Commands.Deny,
		AutoApprove: sb.Commands.AutoApprove,
		Shell:       shell.Kind,
	})
	if err != nil {
		ws.Close()
		return nil, err
	}

	if err := checkScrubEnv(sb.ScrubEnv); err != nil {
		ws.Close()
		return nil, err
	}
	// Shell-only writable dirs are optional; missing ones are skipped.
	writable := append(ws.WritableDirs(), DefaultShellWritableDirs()...)
	for _, d := range sb.ShellWritablePaths {
		if real, err := canonicalDir(resolveIn(ws.Dir(), d)); err == nil {
			writable = append(writable, real)
		}
	}
	osb, err := NewOSSandbox(OSSandboxSpec{
		Mode:         ShellSandboxMode(sb.Shell),
		WritableDirs: writable,
		ReadOnlyDirs: append(ws.ReadOnlyDirs(), lspDriverDirs()...),
		ScanDirs:     ws.RootDirs(),
		Blocked:      ws.Blocked(),
		AllowNetwork: sb.AllowNetwork,
	})
	if err != nil {
		ws.Close()
		return nil, err
	}
	if cfg.Tools.ShellTimeoutSeconds > int(maxShellTimeout/time.Second) {
		slog.Warn("tools.shell_timeout_seconds is over the limit", "set", cfg.Tools.ShellTimeoutSeconds, "used", int(maxShellTimeout/time.Second))
	}
	env := &ExecEnv{Sandbox: osb, ScrubEnv: sb.ScrubEnv, Dir: ws.Dir(), Shell: shell}
	// Signed in with Google's ADC, and sharing it (sandbox.share_adc): the
	// model's commands get a copy of it (gcloud's directory stays blocked,
	// and the variable scrubbed).
	if cfg.UsesADC() && sb.ShareADC {
		env.Credentials = []Credential{{Env: "GOOGLE_APPLICATION_CREDENTIALS", Path: config.ADCFile}}
		go sweepCredentials()
	}

	// The starting permission mode: [blitz] permission_mode, else bypass
	// for the older auto_approve = true, else auto (the reviewer decides;
	// the user restricts it per workspace). Bypass needs the OS sandbox;
	// without it the session starts in default mode and says why.
	mode, err := StartingMode(cfg)
	if err != nil {
		ws.Close()
		return nil, err
	}
	var modeNote error
	if mode == api.ModeBypass && !osb.Active() {
		mode, modeNote = api.ModeDefault, api.ErrBypassNeedsSandbox
	}
	orgActive := cfg.Enterprise.URL != ""
	// Unsafe is never where a workspace starts, whatever a settings file
	// says (one the agent's command could have written): the person
	// chooses it each time (APR-14e).
	if mode == api.ModeUnsafe {
		mode, modeNote = api.ModeDefault, api.ErrUnsafeChosenEachTime
		if orgActive {
			modeNote = api.ErrUnsafeNotHere
		}
	}

	pm := o.sharedProcesses
	sharedPM := pm != nil
	if pm == nil {
		pm = NewProcessManager(0, cfg.Tools.BackgroundProcessDuration())
		pm.exec = env
		pm.SetLimits(ProcessLimitsFrom(cfg.Processes))
	}
	r := &Registry{
		tools:     make(map[string]tool.Tool),
		workspace: ws,
		hooks: NewHooks(Policy{
			Mode:                mode,
			AutoApproveCommands: cfg.Tools.AutoApproveCommands,
		}),
		modeNote:        modeNote,
		orgActive:       orgActive,
		rules:           rules,
		processes:       pm,
		sharedProcesses: sharedPM,
		policy:          policy,
		exec:            env,
	}
	r.hooks.SetRules(rules)
	policy.SetRules(rules)

	if cfg.Tools.ApprovalsFile != "" {
		store, err := OpenApprovalStore(cfg.Tools.ApprovalsFile)
		if err != nil {
			ws.Close()
			return nil, err
		}
		r.hooks.SetStore(store)
	}
	if cfg.Checkpoints.Enabled {
		opts := CheckpointOptions{MaxBytes: cfg.Checkpoints.MaxBytes, MaxAge: time.Duration(cfg.Checkpoints.MaxAgeDays) * 24 * time.Hour}
		if cfg.Checkpoints.Dir != "" {
			// One directory per workspace, named after its path.
			sum := sha256.Sum256([]byte(ws.Dir()))
			opts.Dir = filepath.Join(config.ExpandHome(cfg.Checkpoints.Dir), hex.EncodeToString(sum[:12]))
		}
		if r.checkpoints, r.checkpointsErr = OpenCheckpoints(ws, opts); r.checkpointsErr != nil {
			slog.Warn("checkpoints", "error", r.checkpointsErr)
		}
	}
	if cfg.Images.Enabled {
		r.imageOpts = images.Options{MaxDimension: cfg.Images.MaxDimension, MaxInput: int64(cfg.Images.MaxInputMB) << 20}
		if r.images, err = images.OpenStore(config.ExpandHome(cfg.Images.Dir)); err != nil {
			ws.Close()
			return nil, fmt.Errorf("image store: %w", err)
		}
	}

	type entry struct {
		names []string
		build func() (tool.Tool, error)
	}
	entries := []entry{
		{[]string{"read_file"}, func() (tool.Tool, error) { return NewReadFileTool(ws) }},
		{[]string{"list_files"}, func() (tool.Tool, error) { return NewListFilesTool(ws) }},
		{[]string{"glob"}, func() (tool.Tool, error) { return NewGlobTool(ws) }},
		{[]string{"create_file"}, func() (tool.Tool, error) { return NewCreateFileTool(ws, r.hooks) }},
		{[]string{"export_pdf"}, func() (tool.Tool, error) { return NewExportPDFTool(ws, r.hooks, cfg.PDF.PageSize) }},
		{[]string{"export_docx"}, func() (tool.Tool, error) { return NewExportDocxTool(ws, r.hooks, cfg.PDF.PageSize) }},
		{[]string{"delete_file"}, func() (tool.Tool, error) { return NewDeleteFileTool(ws, r.hooks) }},
		{[]string{"replace_in_file", "edit"}, func() (tool.Tool, error) { return NewReplaceInFileTool(ws, r.hooks) }},
		{[]string{"notebook_edit"}, func() (tool.Tool, error) { return NewNotebookEditTool(ws, r.hooks) }},
		{[]string{"delete_snippet"}, func() (tool.Tool, error) { return NewDeleteSnippetTool(ws, r.hooks) }},
		{[]string{"apply_patch"}, func() (tool.Tool, error) { return NewApplyPatchTool(ws, r.hooks) }},
		{[]string{"grep"}, func() (tool.Tool, error) { return NewGrepTool(ws) }},
		{[]string{"run_shell_command", "agent_run_shell_command"}, func() (tool.Tool, error) {
			return NewRunShellCommandTool(ShellConfig{
				Workspace:      ws,
				Hooks:          r.hooks,
				Processes:      r.processes,
				Policy:         policy,
				Exec:           env,
				DefaultTimeout: time.Duration(cfg.Tools.ShellTimeoutSeconds) * time.Second,
			})
		}},
		{[]string{"manage_background_process"}, func() (tool.Tool, error) { return NewManageBackgroundTool(r.processes) }},
		{[]string{"ask_user_question"}, func() (tool.Tool, error) { return NewAskUserQuestionTool(r.hooks) }},
		{[]string{"todo"}, func() (tool.Tool, error) { return NewTodoTool() }},
		{[]string{"exit_plan_mode"}, func() (tool.Tool, error) { return NewExitPlanModeTool(ws, r.hooks) }},
		{[]string{"view_image"}, func() (tool.Tool, error) {
			if r.images == nil {
				return nil, nil
			}
			return NewViewImageTool(r)
		}},
		{[]string{"view_media"}, func() (tool.Tool, error) {
			if r.images == nil {
				return nil, nil
			}
			return NewViewMediaTool(r)
		}},
		{[]string{"view_document"}, func() (tool.Tool, error) {
			if r.images == nil {
				return nil, nil
			}
			return NewViewDocumentTool(r)
		}},
		{[]string{"universal_constructor"}, func() (tool.Tool, error) {
			return NewUniversalConstructorTool(cfg.Tools.UCToolsDir, r.hooks, env, policy)
		}},
	}
	if cfg.Blitz.PlanReview == config.PlanReviewAgent {
		entries = append(entries, entry{[]string{"enter_plan_mode"}, func() (tool.Tool, error) { return NewEnterPlanModeTool(r.hooks) }})
	}
	// The web settings, once: web_fetch, the browser and skill scripts'
	// fetches start from them.
	r.web = WebFetchConfig{
		AllowDomains: cfg.Web.AllowDomains, DenyDomains: cfg.Web.DenyDomains, AllowPrivate: cfg.Web.AllowPrivate,
		AllowNetwork: sb.AllowNetwork, MaxBytes: cfg.Web.MaxBytes, Rules: rules, Timeout: time.Duration(cfg.Web.TimeoutSeconds) * time.Second,
	}
	if cfg.Web.Enabled {
		entries = append(entries, entry{[]string{"web_fetch"}, func() (tool.Tool, error) {
			wc := r.web
			// The browser is made below, before this runs.
			if cfg.Web.BrowserFallback && r.browser != nil {
				wc.Browser = r.browser.pageText
			}
			// A page of a site the profile in use signs in to loads in the
			// browser, signed in (BP-07).
			if r.browser != nil {
				wc.SignedInAs, wc.Page = r.browser.signedInAs, r.browser.pageText
			}
			return NewWebFetchTool(wc, r.hooks)
		}})
	}
	r.fetch = cfg.Web.Enabled
	r.webOn = cfg.Web.Enabled
	r.page.open = cfg.Browser.Open
	if cfg.Web.Enabled && cfg.Browser.Enabled {
		timeout := time.Duration(cfg.Web.TimeoutSeconds) * time.Second
		if timeout < 30*time.Second {
			timeout = 30 * time.Second // a page with scripts takes longer than a fetch
		}
		// The browser goes by the domains, the rules and the network
		// setting; local pages are its own setting (browser.allow_local).
		bw := r.web
		bw.AllowPrivate, bw.MaxBytes, bw.Timeout = false, 0, 0
		r.browser = newBrowserTool(r, cfg.Browser, bw, timeout, config.ExpandHome("~/.blitz/walkthroughs"))
		entries = append(entries, entry{[]string{"browser"}, func() (tool.Tool, error) { return NewBrowserTool(r.browser) }})
	}
	// Always there, for a speech model set later; agents have it only while
	// there's one (hidden).
	r.speech = &speech{speechState: speechState{cfg: cfg.Audio}}
	entries = append(entries, entry{[]string{"generate_audio"}, func() (tool.Tool, error) {
		var load func(string) (*images.Image, error)
		if r.images != nil {
			load = r.LoadImage
		}
		return NewGenerateAudioTool(ws, r.hooks, r.speech, sb.AllowNetwork, load)
	}})
	// The same for an image model.
	r.paint = &paint{}
	entries = append(entries, entry{[]string{"generate_image"}, func() (tool.Tool, error) {
		var load func(string) (*images.Image, error)
		if r.images != nil {
			load = r.LoadImage
		}
		return NewGenerateImageTool(ws, r.hooks, r.paint, sb.AllowNetwork, load)
	}})
	if cfg.Web.Enabled && cfg.Web.SearchProvider != "" {
		sc := WebSearchConfig{
			Provider:     cfg.Web.SearchProvider,
			APIKey:       cfg.Web.SearchAPIKey,
			BaseURL:      cfg.Web.SearchURL,
			MaxResults:   cfg.Web.SearchMaxResults,
			DenyDomains:  cfg.Web.DenyDomains,
			AllowNetwork: sb.AllowNetwork,
			Timeout:      time.Duration(cfg.Web.TimeoutSeconds) * time.Second,
		}
		if strings.EqualFold(sc.Provider, "google") {
			sc.APIKey = cmp.Or(sc.APIKey, cfg.LLM.Gemini.APIKey)
			sc.Model = cmp.Or(cfg.Web.SearchModel, cfg.LLM.Gemini.Model)
		}
		r.searcher, r.searchErr = newWebSearcher(sc)
		entries = append(entries, entry{[]string{"web_search"}, func() (tool.Tool, error) {
			if r.searchErr != nil {
				return nil, r.searchErr
			}
			return newWebSearchTool(r.searcher, r.hooks)
		}})
	}
	if skillProv != nil && cfg.Skills.Enabled {
		r.skillScripts = NewSkillScripts(skillProv, cfg.Skills.Policy, ws, r.hooks,
			NewPyEnvs("", cfg.Skills.Policy.Packages),
			ScriptBoxConfig{Mode: cfg.Skills.Policy.Sandbox, Blocked: ws.Blocked()})
		if cfg.Web.Enabled {
			r.skillScripts.SetWeb(r.web)
		}
		entries = append(entries, entry{[]string{"run_skill_script"}, func() (tool.Tool, error) { return NewRunSkillScriptTool(r.skillScripts) }})
	}
	r.skillPolicy = cfg.Skills.Policy
	if skillProv != nil {
		entries = append(entries,
			entry{[]string{"list_or_search_skills"}, func() (tool.Tool, error) { return NewListSkillsTool(skillProv) }},
			entry{[]string{"activate_skill"}, func() (tool.Tool, error) {
				return newActivateSkillToolWithPolicy(skillProv, r.currentSkillPolicy, r.rules)
			}},
			entry{[]string{"read_skill_file"}, func() (tool.Tool, error) { return NewReadSkillFileTool(skillProv) }},
		)
	}
	if agentReg != nil {
		entries = append(entries,
			entry{[]string{"list_agents"}, func() (tool.Tool, error) { return NewListAgentsTool(agentReg) }},
			entry{[]string{"invoke_agent"}, func() (tool.Tool, error) { return NewInvokeAgentTool(agentReg, r.hooks) }},
		)
	}

	for _, e := range entries {
		t, err := e.build()
		if err != nil {
			r.Close()
			return nil, fmt.Errorf("failed to create %s tool: %w", e.names[0], err)
		}
		if t == nil { // feature disabled
			continue
		}
		for _, name := range e.names {
			r.tools[name] = t
		}
	}

	if agentReg != nil {
		taskTools, err := NewTaskTools(r.hooks)
		if err != nil {
			r.Close()
			return nil, fmt.Errorf("failed to create the task tools: %w", err)
		}
		for _, t := range taskTools {
			r.tools[t.Name()] = t
		}
	}

	if servers := lspServers(cfg); len(servers) > 0 {
		r.lsp = lsp.NewManager(ws.Dir(), servers, lspLauncher(env))
		if r.tools["lsp"], err = NewLSPTool(ws, r.lsp); err != nil {
			r.Close()
			return nil, fmt.Errorf("failed to create the lsp tool: %w", err)
		}
	}
	if r.tools["search_workspace"], err = NewSearchWorkspaceTool(r); err != nil {
		r.Close()
		return nil, fmt.Errorf("failed to create the search_workspace tool: %w", err)
	}
	if r.tools["graph_workspace"], err = NewGraphWorkspaceTool(r); err != nil {
		r.Close()
		return nil, fmt.Errorf("failed to create the graph_workspace tool: %w", err)
	}
	r.tools["remember"], err = NewRememberTool(r)
	if err != nil {
		r.Close()
		return nil, fmt.Errorf("failed to create the remember tool: %w", err)
	}
	if r.tools["recall_session"], err = NewRecallSessionTool(r); err != nil {
		r.Close()
		return nil, fmt.Errorf("failed to create the recall_session tool: %w", err)
	}
	if r.tools["recall_observation"], err = NewRecallObservationTool(r); err != nil {
		r.Close()
		return nil, fmt.Errorf("failed to create the recall_observation tool: %w", err)
	}
	if r.tools["harness_evidence"], err = NewHarnessEvidenceTool(r); err != nil {
		r.Close()
		return nil, fmt.Errorf("failed to create the harness_evidence tool: %w", err)
	}
	if r.tools["harness_propose"], err = NewHarnessProposeTool(r); err != nil {
		r.Close()
		return nil, fmt.Errorf("failed to create the harness_propose tool: %w", err)
	}
	if r.tools["save_global_experience"], err = NewSaveGlobalExperienceTool(r); err != nil {
		r.Close()
		return nil, fmt.Errorf("failed to create the save_global_experience tool: %w", err)
	}
	if r.tools["create_job"], err = NewCreateJobTool(r); err != nil {
		r.Close()
		return nil, fmt.Errorf("failed to create the create_job tool: %w", err)
	}
	if r.tools["list_jobs"], err = NewListJobsTool(r); err != nil {
		r.Close()
		return nil, fmt.Errorf("failed to create the list_jobs tool: %w", err)
	}
	if r.tools["open_page"], err = NewOpenPageTool(r); err != nil {
		r.Close()
		return nil, fmt.Errorf("failed to create the open_page tool: %w", err)
	}
	if r.tools["open_file"], err = NewOpenFileTool(r); err != nil {
		r.Close()
		return nil, fmt.Errorf("failed to create the open_file tool: %w", err)
	}
	if r.tools["blitz"], err = NewBlitzTool(r); err != nil {
		r.Close()
		return nil, fmt.Errorf("failed to create the blitz tool: %w", err)
	}
	if r.tools["install_secret_hook"], err = NewInstallSecretHookTool(r); err != nil {
		r.Close()
		return nil, fmt.Errorf("failed to create the install_secret_hook tool: %w", err)
	}
	if o.pluginRunner != nil && o.pluginProvider != nil {
		r.SetPluginCLI(o.pluginRunner, o.pluginProvider)
	}
	if r.tools["run_plugin_command"], err = newRunPluginCommandTool(r.pluginCLI.get); err != nil {
		r.Close()
		return nil, fmt.Errorf("failed to create the run_plugin_command tool: %w", err)
	}
	resourceTools, err := NewMCPResourceTools(r)
	if err != nil {
		r.Close()
		return nil, fmt.Errorf("failed to create the MCP resource tools: %w", err)
	}
	for _, t := range resourceTools {
		r.tools[t.Name()] = t
	}

	reserved := make([]string, 0, len(r.tools))
	for name := range r.tools {
		reserved = append(reserved, name)
	}
	// Global servers run once for every workspace this process opens,
	// outside any of them (newSharedMCPEnv); the others in this one.
	if r.mcp, err = newMCPManager(cfg.MCP.Servers, env, newSharedMCPEnv(sb, blocked, env.Credentials), reserved); err != nil {
		r.Close()
		return nil, err
	}
	r.mcp.Ask = r.hooks.askUser
	// Hooks are the user's own trusted scripts from config: they keep the
	// process guard but run outside the OS sandbox with the full environment.
	if r.scripts, err = NewScriptHooks(cfg.Hooks, &ExecEnv{Shell: shell}, ws.Dir(), nil); err != nil {
		r.Close()
		return nil, err
	}
	// What commands aren't given, an HTTP hook's headers don't carry
	// either (N26 api-client-config#2).
	r.scripts.HeaderScrub = sb.ScrubEnv
	scripts := r.scripts
	r.hooks.SetEventHooks(
		func(ctx context.Context, req api.ApprovalRequest) Outcome {
			return scripts.Run(ctx, "permission_request", req.Tool, HookEvent{
				Tool: req.Tool, Kind: string(req.Kind), Detail: req.Detail, Targets: req.Targets,
			})
		},
		func(ctx context.Context, typ, message string) {
			scripts.Async(ctx, "notification", "", HookEvent{Type: typ, Message: message})
		})
	return r, nil
}

// SetAudit attaches the audit log to approvals and hooks.
func (r *Registry) SetAudit(l *audit.Logger) {
	r.hooks.SetAudit(l)
	r.scripts.audit = l
}

// SetWarn routes non-fatal warnings (MCP server failures, hook errors).
func (r *Registry) SetWarn(warn func(string)) {
	r.warnMu.Lock()
	r.warnFn = warn
	r.warnMu.Unlock()
	r.mcp.Warn = warn
	r.scripts.Warn = warn
}

func (r *Registry) warnUnknownToolOnce(raw string) {
	if r == nil || strings.TrimSpace(raw) == "" {
		return
	}
	r.warnMu.RLock()
	fn := r.warnFn
	r.warnMu.RUnlock()
	if fn == nil {
		return
	}
	if _, loaded := r.warnedTools.LoadOrStore(raw, true); !loaded {
		fn(fmt.Sprintf("unknown agent tool %q", raw))
	}
}

// SetMCP replaces the MCP server manager (e.g. with in-process toolsets).
func (r *Registry) SetMCP(m *MCPManager) {
	r.mcp.Close()
	r.mcp = m
}

// CommandShell is the shell the workspace's commands run in.
func (r *Registry) CommandShell() CommandShell { return shellOf(r.exec) }

// RunSandboxed runs command in dir (the workspace root when "") inside the
// registry's OS sandbox and process guard, with environment scrubbing and a
// timeout (Implements: DESK-07, SRV-06).
func (r *Registry) RunSandboxed(ctx context.Context, dir, command string) (string, error) {
	if strings.TrimSpace(command) == "" {
		return "", nil
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultShellTimeout)
	defer cancel()
	cmd, err := r.exec.shellCommand(cmdCtx, command)
	if err != nil {
		return "", fmt.Errorf("preparing sandboxed command: %w", err)
	}
	if dir != "" {
		cmd.Dir = dir
	}
	out := newCappedBuffer(shellOutputLimit)
	cmd.Stdout = out
	cmd.Stderr = out
	runErr := cmd.Run()
	text := hideKeys(out.String())
	if runErr != nil {
		if msg := strings.TrimSpace(text); msg != "" {
			return text, fmt.Errorf("%w: %s", runErr, msg)
		}
		return text, runErr
	}
	return text, nil
}

// MCP returns the MCP server manager.
func (r *Registry) MCP() *MCPManager { return r.mcp }

// LSP is the workspace's language servers (nil when the registry has
// none), which the editor shares with the agent's lsp tool.
func (r *Registry) LSP() *lsp.Manager { return r.lsp }

// ErrLSPNeedsRestart means language servers were configured where none
// were at the start: they start when the workspace opens again.
var ErrLSPNeedsRestart = errors.New("language servers were added where none were configured; they start when the workspace opens again")

// ReloadLSP applies cfg's language servers (the settings changed):
// changed ones start again as configured on their next request.
func (r *Registry) ReloadLSP(cfg *config.Config) error {
	servers := lspServers(cfg)
	if r.lsp == nil {
		if len(servers) > 0 {
			return ErrLSPNeedsRestart
		}
		return nil
	}
	r.lsp.SetServers(servers)
	return nil
}

// ScriptHooks returns the configured lifecycle hooks.
func (r *Registry) ScriptHooks() *ScriptHooks { return r.scripts }

// Hooks returns the callbacks the host uses to wire approvals, prompts and sub-agents.
func (r *Registry) Hooks() *Hooks { return r.hooks }

// Workspace returns the confined workspace the file tools operate in.
func (r *Registry) Workspace() *Workspace { return r.workspace }

// Checkpoints returns the file snapshot store (nil when disabled).
func (r *Registry) Checkpoints() *Checkpoints { return r.checkpoints }

// Processes returns the background process manager.
func (r *Registry) Processes() *ProcessManager { return r.processes }

// SandboxSummary describes the active file, command, and OS sandbox policy.
func (r *Registry) SandboxSummary() []string {
	lines := r.workspace.Describe()
	lines = append(lines, r.policy.Describe()...)
	lines = append(lines, "shell OS sandbox: "+r.exec.Sandbox.Status())
	return lines
}

// SandboxWarnings returns active warnings surfaced by the shell sandbox (for
// example, Linux blocked-path scan truncation caps once tripped).
func (r *Registry) SandboxWarnings() []string {
	if r == nil || r.exec == nil || r.exec.Sandbox == nil {
		return nil
	}
	if w := r.exec.Sandbox.LimitWarning(); w != "" {
		return []string{w}
	}
	return nil
}

// ShellSandbox returns the OS sandbox used for commands.
func (r *Registry) ShellSandbox() *OSSandbox { return r.exec.Sandbox }

// Close kills background processes and MCP servers and releases the workspace root.
func (r *Registry) Close() error {
	r.scripts.Close() // let queued post_tool hooks finish first
	if !r.sharedProcesses {
		r.processes.Shutdown()
	}
	r.mcp.Close()
	r.browser.close()
	if r.lsp != nil {
		r.lsp.Close()
	}
	return r.workspace.Close()
}

// editTools are the tools after which an edited file's diagnostics are
// reported.
var editTools = map[string]bool{"create_file": true, "replace_in_file": true, "edit": true, "delete_snippet": true, "notebook_edit": true}

// EditDiagnostics are the problems a language server reports in the file
// an edit tool call changed, when that language's server runs.
func (r *Registry) EditDiagnostics(ctx context.Context, tool string, args, result map[string]any) []lsp.Diagnostic {
	if !editTools[tool] || r.lsp == nil {
		return nil
	}
	if msg, _ := result["error"].(string); msg != "" {
		return nil
	}
	path, _ := args["path"].(string)
	rel, err := r.workspace.Rel(path)
	if err != nil {
		return nil
	}
	return editDiagnostics(ctx, r.lsp, r.workspace, rel)
}

// GetToolsForAgent returns the subset of tools configured for a given agent,
// resolving cross-CLI aliases (when no exact native tool matches) and emitting
// a one-time warning per unknown tool.
func (r *Registry) GetToolsForAgent(toolNames []string) []tool.Tool {
	var result []tool.Tool
	seen := make(map[string]bool)
	for _, raw := range toolNames {
		exact, isDefaultAPI := cleanToolSpecWithNS(raw)
		if !isDefaultAPI && exact != "" {
			if t, ok := r.tools[exact]; ok {
				if !seen[t.Name()] && !r.hidden(exact) {
					result = append(result, t)
					seen[t.Name()] = true
				}
				continue
			}
		}
		matched := false
		for _, name := range ResolveToolAliases(raw) {
			if t, ok := r.tools[name]; ok {
				matched = true
				if !seen[t.Name()] && !r.hidden(name) {
					result = append(result, t)
					seen[t.Name()] = true
				}
			}
		}
		if !matched && !KnownToolName(raw) {
			r.warnUnknownToolOnce(raw)
		}
	}
	return result
}

// workflowTools are the tools every primary agent has, whatever its tool
// list: they organise the work (a task list, plans for approval) rather
// than act on anything.
var workflowTools = WorkflowToolNames

// WorkflowTools returns the workflow tools that are registered.
func (r *Registry) WorkflowTools() []tool.Tool { return r.GetToolsForAgent(workflowTools) }

// GetAllTools returns all registered tools (aliases de-duplicated), sorted
// deterministically by name for stable prompt-cache tool declarations.
func (r *Registry) GetAllTools() []tool.Tool {
	var list []tool.Tool
	seen := make(map[string]bool)
	for _, t := range r.tools {
		if !seen[t.Name()] && !r.hidden(t.Name()) {
			list = append(list, t)
			seen[t.Name()] = true
		}
	}
	slices.SortFunc(list, func(a, b tool.Tool) int { return cmp.Compare(a.Name(), b.Name()) })
	return list
}

// SkillScripts runs skills' scripts; nil when skills are disabled.
func (r *Registry) SkillScripts() *SkillScripts { return r.skillScripts }

// SetSkillPolicy updates the live SkillPolicy for both run_skill_script and activate_skill.
func (r *Registry) SetSkillPolicy(policy config.SkillPolicy) {
	if r == nil {
		return
	}
	cp := cloneSkillPolicy(policy)
	r.skillPolicyMu.Lock()
	r.skillPolicy = cp
	r.skillPolicyMu.Unlock()
	if r.skillScripts != nil {
		r.skillScripts.SetPolicy(cp)
	}
}

func (r *Registry) currentSkillPolicy() config.SkillPolicy {
	r.skillPolicyMu.RLock()
	defer r.skillPolicyMu.RUnlock()
	return r.skillPolicy
}
