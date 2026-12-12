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

package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// A workspace may carry settings for everyone who works in it, in
// .blitz/settings.toml (committed) and .blitz/settings.local.toml
// (personal). A repository is not trusted, so a project file may set only
// the keys below, in three tiers (spec_031_project_config):
//
//   - tier A only informs or tightens (deny and ask rules, blocked paths,
//     lower limits, stricter skill and worker policy) and applies at once;
//   - tier B runs code or loosens policy (hooks, MCP servers, allow rules,
//     writable paths, models, more worker permissions) and applies only
//     after the person trusts that exact content (Project.Hash);
//   - everything else, credentials and endpoints above all, is ignored
//     with a warning.

// ProjectFiles are a workspace's settings files, relative to it, in the
// order they apply.
var ProjectFiles = []string{".blitz/settings.toml", ".blitz/settings.local.toml"}

// MCPProjectFiles are the MCP server lists other tools keep in a
// repository, read as the project's MCP servers (PAR-MCP-06): Claude
// Code's and Antigravity's.
var MCPProjectFiles = []string{".mcp.json", ".agents/mcp_config.json"}

// maxProjectFileSize bounds a project settings file.
const maxProjectFileSize = 256 << 10

// The kinds of project settings, in ProjectItem.Kind.
const (
	ProjectDeny        = "deny"         // a deny rule (A)
	ProjectAsk         = "ask"          // an ask rule (A)
	ProjectBlockedPath = "blocked_path" // a blocked path (A)
	ProjectHiddenPath  = "hidden_path"  // a path kept from the model (A)
	ProjectLimit       = "limit"        // a lower limit (A)
	ProjectSkillPolicy = "skill_policy" // a stricter skill policy value (A)
	ProjectWorkerLimit = "worker_limit" // a stricter worker policy value (A)
	ProjectHook        = "hook"         // a hook (B)
	ProjectMCP         = "mcp"          // an MCP server (B)
	ProjectAllow       = "allow"        // an allow rule (B)
	ProjectWritable    = "writable"     // a shell-writable path (B)
	ProjectModel       = "model"        // the default model (B)
	ProjectAgentModel  = "agent_model"  // an agent's model (B)
	ProjectWorkerAllow = "worker_allow" // a permission kind workers may get (B)
	ProjectPlugin      = "plugin"       // an installed plugin to enable (B)
	ProjectPluginOff   = "plugin_off"   // an installed plugin to disable (A)
	ProjectSetting     = "setting"      // any other key (ignored)
)

// Why a project setting was ignored, in ProjectItem.Reason.
const (
	ReasonNever       = "never"        // never taken from a project (credentials, endpoints, loosening the sandbox)
	ReasonUnknown     = "unknown"      // not a project setting
	ReasonNotStricter = "not_stricter" // no stricter than the user's own
	ReasonOutside     = "outside"      // a path outside the workspace
	ReasonProvider    = "provider"     // a model of a provider the user hasn't set up
	ReasonUserSet     = "user_set"     // the user's own settings set it
	ReasonOrgPolicy   = "org_policy"   // the organization's policy doesn't allow it (EN-35)
)

// ProjectItem is one setting from a project file.
type ProjectItem struct {
	File string // relative to the workspace
	Kind string // Project*
	// Key names it: the event of a hook, the MCP server, the agent, the
	// setting's key.
	Key string
	// Value is what it says: a rule, a command, a path, a model, a number.
	Value string
	// Reason is why it was ignored (Reason*), for ignored items.
	Reason string
}

// Project is what a workspace's project files say, and what came of it.
type Project struct {
	// Files are the project files found, relative to the workspace.
	Files []string
	// Applied are the tier A settings in force.
	Applied []ProjectItem
	// Pending are the tier B settings, in force only once trusted
	// (ApplyTrusted).
	Pending []ProjectItem
	// Ignored are settings a project may not set, or that change nothing.
	Ignored []ProjectItem
	// Problems are files that couldn't be read.
	Problems []string

	dir     string
	trusted []projectFile // tier B content, one per file
}

// projectFile is what a project file may hold. Keys it lacks are
// reported as ignored.
type projectFile struct {
	file        string
	Permissions struct {
		Allow []string `toml:"allow" json:"allow,omitempty"`
		Ask   []string `toml:"ask" json:"-"`
		Deny  []string `toml:"deny" json:"-"`
	} `toml:"permissions" json:"permissions"`
	Sandbox struct {
		BlockedPaths       []string `toml:"blocked_paths" json:"-"`
		HiddenPaths        []string `toml:"hidden_paths" json:"-"`
		ShellWritablePaths []string `toml:"shell_writable_paths" json:"shell_writable_paths,omitempty"`
	} `toml:"sandbox" json:"sandbox"`
	Tools struct {
		ShellTimeoutSeconds int   `toml:"shell_timeout_seconds" json:"-"`
		MaxFileSizeBytes    int64 `toml:"max_file_size_bytes" json:"-"`
		MaxParallel         int   `toml:"max_parallel" json:"-"`
	} `toml:"tools" json:"-"`
	Skills struct {
		Policy struct {
			MinHITLTier       int      `toml:"min_hitl_tier"`
			MaxTimeoutSeconds int      `toml:"max_timeout_seconds"`
			DenyTools         []string `toml:"deny_tools"`
		} `toml:"policy"`
	} `toml:"skills" json:"-"`
	Workers struct {
		Policy struct {
			Allow      []string `toml:"allow" json:"allow,omitempty"`
			MaxTurns   int      `toml:"max_turns" json:"-"`
			MaxCostUSD float64  `toml:"max_cost_usd" json:"-"`
		} `toml:"policy" json:"policy"`
	} `toml:"workers" json:"workers"`
	Blitz struct {
		DefaultModel string `toml:"default_model" json:"default_model,omitempty"`
	} `toml:"blitz" json:"blitz"`
	AgentModels map[string]string `toml:"agent_models" json:"agent_models,omitempty"`
	Plugins     struct {
		Enable  []string `toml:"enable" json:"enable,omitempty"`
		Disable []string `toml:"disable" json:"-"`
	} `toml:"plugins" json:"plugins"`
	Hooks HooksConfig `toml:"hooks" json:"hooks"`
	// Worktree holds optional worktree lifecycle hooks gated by project trust
	// (PAR-CFG-03; Implements: DESK-07, SRV-06).
	Worktree WorktreeConfig `toml:"worktree" json:"worktree,omitzero"`
	MCP      struct {
		Servers []projectMCPServer `toml:"servers" json:"servers,omitempty"`
	} `toml:"mcp" json:"mcp"`
	// Referenced are the workspace files the hooks and MCP servers name
	// (their scripts), by path, with a hash of their content: editing
	// one asks for trust again.
	Referenced map[string]string `toml:"-" json:"referenced,omitempty"`
}

// projectMCPServer is an MCP server a project may define: without
// auto_approve, and always sandboxed.
type projectMCPServer struct {
	Name           string            `toml:"name" json:"name"`
	Command        string            `toml:"command" json:"command,omitempty"`
	Args           []string          `toml:"args" json:"args,omitempty"`
	Env            map[string]string `toml:"env" json:"env,omitempty"`
	URL            string            `toml:"url" json:"url,omitempty"`
	Headers        map[string]string `toml:"headers" json:"headers,omitempty"`
	Tools          []string          `toml:"tools" json:"tools,omitempty"`
	Prefix         string            `toml:"prefix" json:"prefix,omitempty"`
	Agents         []string          `toml:"agents" json:"agents,omitempty"`
	TimeoutSeconds int               `toml:"timeout_seconds" json:"timeout_seconds,omitempty"`
}

// neverFromProject are the keys (and their subkeys) a project may never
// set: credentials, endpoints, where logs go, and anything that loosens
// the sandbox or skips approvals.
var neverFromProject = []string{
	"llm", "web", "browser", "network", "lsp", "telemetry", "log", "audit", "checkpoints", "session", "images.dir", "pricing", "search_pricing", "ui.status_line",
	"blitz.auto_approve", "blitz.permission_mode", "blitz.trust_workspace", "permissions.auto",
	"sandbox.shell", "sandbox.allow_network", "sandbox.allowed_paths", "sandbox.read_only_paths", "sandbox.files_only_paths",
	"sandbox.scrub_env", "sandbox.commands", "sandbox.share_adc",
	"tools.auto_approve_commands", "tools.approvals_file", "tools.uc_tools_dir", "tools.workspace_dir",
	"mcp.servers.auto_approve", "mcp.servers.sandbox",
	"skills.policy.trusted_hashes", "skills.policy.allow_hitl_bypass", "skills.policy.network",
	"skills.policy.network_allow", "skills.policy.env_passthrough", "skills.policy.sandbox",
	// Plugin trust and installed.toml global preferences are never settable from a project (PAR-CFG-03; Implements: PLG-52).
	"plugins.review_writes", "plugins.allow_agent_tools", "plugins.trusted_hashes", "plugins.trust", "plugins.dirs",
	"workers.policy.max_concurrent", "workers.paths", "workers.notify", "workers.notify_on", "skills.paths",
	"health", "harness", "suggestions.model", "search.embedding_model", "search.enrich", "search.enrich_model", "search.enrich_daily_limit",
}

// LoadProject reads workspace's project files. A file that can't be read
// is a problem, not an error: the workspace opens without it.
func LoadProject(workspace string) *Project {
	p := &Project{dir: workspace}
	for _, name := range ProjectFiles {
		pf, ignored, err := readProjectFile(workspace, name)
		switch {
		case errors.Is(err, os.ErrNotExist):
			continue
		case err != nil:
			p.Problems = append(p.Problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		p.Files = append(p.Files, name)
		p.Ignored = append(p.Ignored, ignored...)
		pf.Referenced = referencedFiles(workspace, pf)
		p.trusted = append(p.trusted, *pf)
		p.Pending = append(p.Pending, pendingItems(workspace, pf)...)
	}
	for _, name := range MCPProjectFiles {
		pf, skipped, err := readMCPJSON(workspace, name)
		switch {
		case errors.Is(err, os.ErrNotExist):
			continue
		case err != nil:
			p.Problems = append(p.Problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		for _, why := range skipped {
			p.Problems = append(p.Problems, fmt.Sprintf("%s: %s", name, why))
		}
		p.Files = append(p.Files, name)
		pf.Referenced = referencedFiles(workspace, pf)
		p.trusted = append(p.trusted, *pf)
		p.Pending = append(p.Pending, pendingItems(workspace, pf)...)
	}
	return p
}

// readMCPJSON reads an MCP server list in the shape Claude Code and
// Antigravity write: {"mcpServers": {"name": {"command", "args", "env"}
// or {"url"/"httpUrl"/"serverUrl", "headers"}}}. Its servers need trust
// like any project MCP server. An entry Blitz can't start (SSE, which it
// doesn't speak; neither or both of a command and a URL) is skipped, and
// skipped says why.
func readMCPJSON(workspace, name string) (pf *projectFile, skipped []string, err error) {
	path := filepath.Join(workspace, name)
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("not a regular file (a link is not followed)")
	}
	if info.Size() > maxProjectFileSize {
		return nil, nil, fmt.Errorf("larger than %d KB", maxProjectFileSize>>10)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var doc struct {
		MCPServers map[string]struct {
			Command   string            `json:"command"`
			Args      []string          `json:"args"`
			Env       map[string]string `json:"env"`
			URL       string            `json:"url"`
			HTTPURL   string            `json:"httpUrl"`
			ServerURL string            `json:"serverUrl"`
			Headers   map[string]string `json:"headers"`
			Type      string            `json:"type"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, nil, err
	}
	pf = &projectFile{file: name}
	for _, n := range sortedKeysOf(doc.MCPServers) {
		s := doc.MCPServers[n]
		url := s.URL
		if url == "" {
			url = s.HTTPURL
		}
		if url == "" {
			url = s.ServerURL
		}
		switch {
		case strings.EqualFold(s.Type, "sse"):
			skipped = append(skipped, fmt.Sprintf("MCP server %q uses SSE, which Blitz doesn't speak (stdio and streamable HTTP only); skipped", n))
			continue
		case (s.Command == "") == (url == ""):
			skipped = append(skipped, fmt.Sprintf("MCP server %q needs a command or a URL, not both or neither; skipped", n))
			continue
		}
		pf.MCP.Servers = append(pf.MCP.Servers, projectMCPServer{Name: n, Command: s.Command, Args: s.Args, Env: s.Env, URL: url, Headers: s.Headers})
	}
	return pf, skipped, nil
}

func sortedKeysOf[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// readProjectFile decodes one project file: a regular file (not a link),
// TOML and nothing else.
func readProjectFile(workspace, name string) (*projectFile, []ProjectItem, error) {
	path := filepath.Join(workspace, name)
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("not a regular file (a link is not followed)")
	}
	if info.Size() > maxProjectFileSize {
		return nil, nil, fmt.Errorf("larger than %d KB", maxProjectFileSize>>10)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	pf := &projectFile{file: name}
	md, err := toml.Decode(string(data), pf)
	if err != nil {
		return nil, nil, err
	}
	var ignored []ProjectItem
	for _, k := range md.Undecoded() {
		key := k.String()
		if md.Type(k...) == "Hash" || md.Type(k...) == "ArrayHash" {
			continue // a table: its keys are reported
		}
		ignored = append(ignored, ProjectItem{File: name, Kind: ProjectSetting, Key: key, Reason: undecodedReason(key)})
	}
	return pf, ignored, nil
}

func undecodedReason(key string) string {
	for _, n := range neverFromProject {
		if key == n || strings.HasPrefix(key, n+".") {
			return ReasonNever
		}
	}
	return ReasonUnknown
}

// pendingItems are pf's tier B settings, one item each.
func pendingItems(workspace string, pf *projectFile) []ProjectItem {
	var out []ProjectItem
	add := func(kind, key, value string) {
		out = append(out, ProjectItem{File: pf.file, Kind: kind, Key: key, Value: value})
	}
	events := pf.Hooks.ByEvent()
	names := make([]string, 0, len(events))
	for e := range events {
		names = append(names, e)
	}
	sort.Strings(names)
	for _, e := range names {
		for _, h := range events[e] {
			add(ProjectHook, e, h.Describe())
		}
	}
	if cmd := strings.TrimSpace(pf.Worktree.SetupCommand); cmd != "" {
		add(ProjectHook, "worktree.setup_command", cmd)
	}
	if cmd := strings.TrimSpace(pf.Worktree.SettleCommand); cmd != "" {
		add(ProjectHook, "worktree.settle_command", cmd)
	}
	for _, s := range pf.MCP.Servers {
		v := s.URL
		if s.Command != "" {
			v = strings.TrimSpace(s.Command + " " + strings.Join(s.Args, " "))
		}
		add(ProjectMCP, s.Name, v)
	}
	for _, r := range pf.Permissions.Allow {
		add(ProjectAllow, "", r)
	}
	for _, name := range pf.Plugins.Enable {
		add(ProjectPlugin, name, "")
	}
	for _, d := range pf.Sandbox.ShellWritablePaths {
		add(ProjectWritable, "", d)
	}
	if pf.Blitz.DefaultModel != "" {
		add(ProjectModel, "", pf.Blitz.DefaultModel)
	}
	for _, agent := range sortedKeys(pf.AgentModels) {
		add(ProjectAgentModel, agent, pf.AgentModels[agent])
	}
	for _, k := range pf.Workers.Policy.Allow {
		add(ProjectWorkerAllow, "", k)
	}
	return out
}

// Hash identifies the tier B content: the settings that need trust, each
// tagged with its file, the content of the workspace files they run, and
// extra (the hashes of the project's skills with scripts, which the
// engine adds). "" when there is nothing to trust.
func (p *Project) Hash(extra ...string) string {
	if len(p.Pending) == 0 && len(extra) == 0 {
		return ""
	}
	h := sha256.New()
	for _, pf := range p.trusted {
		data, _ := json.Marshal(struct {
			File string `json:"file"`
			*projectFile
		}{pf.file, &pf})
		h.Write(data)
		h.Write([]byte{0})
	}
	extra = slices.Clone(extra)
	sort.Strings(extra)
	for _, e := range extra {
		io.WriteString(h, e)
		h.Write([]byte{0})
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// maxHashedBytes is how much of a referenced file is read for its hash.
var maxHashedBytes int64 = 64 << 20

// referencedFiles are the workspace files that pf's hooks and MCP servers
// name (a script they run), with the SHA-256 of each.
func referencedFiles(workspace string, pf *projectFile) map[string]string {
	var words []string
	for _, hooks := range pf.Hooks.ByEvent() {
		for _, h := range hooks {
			words = append(append(words, strings.Fields(h.Command)...), h.Args...)
		}
	}
	if pf.Worktree.SetupCommand != "" {
		words = append(words, strings.Fields(pf.Worktree.SetupCommand)...)
	}
	if pf.Worktree.SettleCommand != "" {
		words = append(words, strings.Fields(pf.Worktree.SettleCommand)...)
	}
	for _, s := range pf.MCP.Servers {
		words = append(append(words, strings.Fields(s.Command)...), s.Args...)
	}
	out := map[string]string{}
	for _, w := range words {
		rel, ok := inWorkspace(workspace, strings.Trim(w, `"'`))
		if !ok {
			continue
		}
		f, err := os.Open(filepath.Join(workspace, rel))
		if err != nil {
			continue
		}
		info, err := f.Stat()
		if err == nil && info.Mode().IsRegular() {
			sum := sha256.New()
			if _, err := io.Copy(sum, io.LimitReader(f, maxHashedBytes)); err == nil {
				if info.Size() > maxHashedBytes {
					// Past what's read, its size and time stand in for the
					// rest, so a change there asks again too.
					fmt.Fprintf(sum, "\x00%d\x00%d", info.Size(), info.ModTime().UnixNano())
				}
				out[filepath.ToSlash(rel)] = hex.EncodeToString(sum.Sum(nil))
			}
		}
		f.Close()
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// inWorkspace is p (relative to workspace, or absolute) as a path
// relative to workspace, when it lies inside it (symbolic links
// resolved).
func inWorkspace(workspace, p string) (string, bool) {
	if p == "" || strings.HasPrefix(p, "-") {
		return "", false
	}
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return "", false
	}
	abs := p
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(workspace, p)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	} else if real, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		abs = filepath.Join(real, filepath.Base(abs))
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

// ApplyTightening puts the project's tier A settings in cfg: rules and
// blocked paths add, limits and policy apply only when stricter. Those
// that change nothing are reported as ignored.
func (p *Project) ApplyTightening(cfg *Config) {
	for _, pf := range p.trusted {
		applied := func(kind, key, value string) {
			p.Applied = append(p.Applied, ProjectItem{File: pf.file, Kind: kind, Key: key, Value: value})
		}
		notStricter := func(kind, key, value string) {
			p.Ignored = append(p.Ignored, ProjectItem{File: pf.file, Kind: kind, Key: key, Value: value, Reason: ReasonNotStricter})
		}
		for _, r := range pf.Permissions.Deny {
			cfg.ProjectPermissions.Deny = appendNew(cfg.ProjectPermissions.Deny, r)
			applied(ProjectDeny, "", r)
		}
		for _, name := range pf.Plugins.Disable {
			cfg.Plugins.Disable = appendNew(cfg.Plugins.Disable, name)
			applied(ProjectPluginOff, name, "")
		}
		for _, r := range pf.Permissions.Ask {
			cfg.ProjectPermissions.Ask = appendNew(cfg.ProjectPermissions.Ask, r)
			applied(ProjectAsk, "", r)
		}
		for _, b := range pf.Sandbox.BlockedPaths {
			cfg.Sandbox.BlockedPaths = appendNew(cfg.Sandbox.BlockedPaths, b)
			applied(ProjectBlockedPath, "", b)
		}
		for _, h := range pf.Sandbox.HiddenPaths {
			cfg.Sandbox.HiddenPaths = appendNew(cfg.Sandbox.HiddenPaths, h)
			applied(ProjectHiddenPath, "", h)
		}
		// Lower limits; 0 in the user's settings means none.
		lower := func(key string, v int64, cur *int64) {
			switch {
			case v <= 0:
			case *cur == 0 || v < *cur:
				*cur = v
				applied(ProjectLimit, key, fmt.Sprint(v))
			default:
				notStricter(ProjectLimit, key, fmt.Sprint(v))
			}
		}
		lowerInt := func(key string, v int, cur *int) {
			c := int64(*cur)
			lower(key, int64(v), &c)
			*cur = int(c)
		}
		lowerInt("tools.shell_timeout_seconds", pf.Tools.ShellTimeoutSeconds, &cfg.Tools.ShellTimeoutSeconds)
		lower("tools.max_file_size_bytes", pf.Tools.MaxFileSizeBytes, &cfg.Tools.MaxFileSizeBytes)
		lowerInt("tools.max_parallel", pf.Tools.MaxParallel, &cfg.Tools.MaxParallel)

		sp := pf.Skills.Policy
		switch {
		case sp.MinHITLTier == 0:
		case sp.MinHITLTier > cfg.Skills.Policy.MinHITLTier && sp.MinHITLTier <= 3:
			cfg.Skills.Policy.MinHITLTier = sp.MinHITLTier
			applied(ProjectSkillPolicy, "skills.policy.min_hitl_tier", fmt.Sprint(sp.MinHITLTier))
		default:
			notStricter(ProjectSkillPolicy, "skills.policy.min_hitl_tier", fmt.Sprint(sp.MinHITLTier))
		}
		lowerInt("skills.policy.max_timeout_seconds", sp.MaxTimeoutSeconds, &cfg.Skills.Policy.MaxTimeoutSeconds)
		for _, d := range sp.DenyTools {
			cfg.Skills.Policy.DenyTools = appendNew(cfg.Skills.Policy.DenyTools, d)
			applied(ProjectSkillPolicy, "skills.policy.deny_tools", d)
		}

		wp := pf.Workers.Policy
		lowerInt("workers.policy.max_turns", wp.MaxTurns, &cfg.Workers.Policy.MaxTurns)
		switch {
		case wp.MaxCostUSD <= 0:
		case cfg.Workers.Policy.MaxCostUSD == 0 || wp.MaxCostUSD < cfg.Workers.Policy.MaxCostUSD:
			cfg.Workers.Policy.MaxCostUSD = wp.MaxCostUSD
			applied(ProjectWorkerLimit, "workers.policy.max_cost_usd", fmt.Sprint(wp.MaxCostUSD))
		default:
			notStricter(ProjectWorkerLimit, "workers.policy.max_cost_usd", fmt.Sprint(wp.MaxCostUSD))
		}
	}
}

// ApplyTrusted puts the project's tier B settings in cfg, once the person
// has trusted them. The user's own settings win: their hooks run first,
// their MCP server of the same name and their model choices stay.
// Writable paths outside the workspace, and models of providers the user
// hasn't set up, are ignored.
func (p *Project) ApplyTrusted(cfg *Config) {
	ignore := func(pf projectFile, kind, key, value, reason string) {
		p.Ignored = append(p.Ignored, ProjectItem{File: pf.file, Kind: kind, Key: key, Value: value, Reason: reason})
	}
	userModel := cfg.Blitz.DefaultModel
	userPins := cfg.AgentModels
	userWorktreeSetup := cfg.Worktree.SetupCommand
	userWorktreeSettle := cfg.Worktree.SettleCommand
	for _, pf := range p.trusted {
		cfg.Hooks = AppendHooks(cfg.Hooks, WithSource(pf.Hooks, pf.file))
		if cmd := strings.TrimSpace(pf.Worktree.SetupCommand); cmd != "" {
			if userWorktreeSetup != "" {
				ignore(pf, ProjectHook, "worktree.setup_command", cmd, ReasonUserSet)
			} else {
				cfg.Worktree.SetupCommand = cmd
			}
		}
		if cmd := strings.TrimSpace(pf.Worktree.SettleCommand); cmd != "" {
			if userWorktreeSettle != "" {
				ignore(pf, ProjectHook, "worktree.settle_command", cmd, ReasonUserSet)
			} else {
				cfg.Worktree.SettleCommand = cmd
			}
		}
		for _, s := range pf.MCP.Servers {
			err := cfg.AddMCPServer(MCPServerConfig{
				Name: s.Name, Command: s.Command, Args: s.Args, Env: s.Env, URL: s.URL, Headers: s.Headers, Tools: s.Tools,
				Prefix: s.Prefix, Agents: s.Agents, TimeoutSeconds: s.TimeoutSeconds, Scope: MCPScopeProject,
			})
			switch {
			case errors.Is(err, ErrOrgMCP):
				ignore(pf, ProjectMCP, s.Name, "", ReasonOrgPolicy)
			case err != nil:
				ignore(pf, ProjectMCP, s.Name, "", ReasonUserSet)
			}
		}
		for _, r := range pf.Permissions.Allow {
			cfg.ProjectPermissions.Allow = appendNew(cfg.ProjectPermissions.Allow, r)
		}
		for _, name := range pf.Plugins.Enable {
			cfg.Plugins.Enable = appendNew(cfg.Plugins.Enable, name)
		}
		for _, d := range pf.Sandbox.ShellWritablePaths {
			if _, ok := inWorkspace(p.dir, d); !ok {
				ignore(pf, ProjectWritable, "", d, ReasonOutside)
				continue
			}
			cfg.Sandbox.ShellWritablePaths = appendNew(cfg.Sandbox.ShellWritablePaths, d)
		}
		if m := pf.Blitz.DefaultModel; m != "" {
			switch {
			case userModel != "":
				ignore(pf, ProjectModel, "", m, ReasonUserSet)
			case !cfg.providerReady(m):
				ignore(pf, ProjectModel, "", m, ReasonProvider)
			default:
				cfg.Blitz.DefaultModel = m
			}
		}
		for _, agent := range sortedKeys(pf.AgentModels) {
			m := pf.AgentModels[agent]
			switch {
			case userPins[agent] != "":
				ignore(pf, ProjectAgentModel, agent, m, ReasonUserSet)
			case !cfg.providerReady(m):
				ignore(pf, ProjectAgentModel, agent, m, ReasonProvider)
			default:
				if cfg.AgentModels == nil {
					cfg.AgentModels = map[string]string{}
				}
				cfg.AgentModels[agent] = m
			}
		}
		for _, k := range pf.Workers.Policy.Allow {
			cfg.Workers.Policy.Allow = appendNew(cfg.Workers.Policy.Allow, k)
		}
	}
}

// providerReady reports whether ref ("provider/model", or a model of the
// configured provider) names a provider the user has set up: the one
// configured, or one with an API key or a sign-in (OAuth, Application
// Default Credentials).
func (c *Config) providerReady(ref string) bool {
	provider, _, ok := strings.Cut(ref, "/")
	if !ok || strings.EqualFold(provider, c.LLM.Provider) {
		return true
	}
	switch strings.ToLower(provider) {
	case "gemini", "google":
		return c.LLM.Gemini.APIKey != "" || c.LLM.Gemini.APIKeyCommand != "" || c.LLM.Gemini.UsesADC()
	case "anthropic":
		return c.LLM.Anthropic.APIKey != "" || c.LLM.Anthropic.APIKeyCommand != "" || c.LLM.Anthropic.UsesOAuth() || c.LLM.Anthropic.UsesADC()
	case "openai":
		return c.LLM.OpenAI.APIKey != "" || c.LLM.OpenAI.APIKeyCommand != ""
	case "bedrock":
		return c.LLM.Bedrock.Model != "" || c.LLM.Bedrock.Region != "" || c.LLM.Bedrock.Auth != ""
	case "azure":
		return c.LLM.Azure.Resource != "" || c.LLM.Azure.BaseURL != "" || c.LLM.Azure.AnthropicBaseURL != "" || c.LLM.Azure.Auth != ""
	case "api":
		return c.LLM.API.BaseURL != ""
	case "enterprise":
		return c.Enterprise.URL != ""
	}
	return false
}

// WithSource marks each of h's hooks as coming from file.
func WithSource(h HooksConfig, file string) HooksConfig {
	mark := func(list []HookConfig) []HookConfig {
		out := slices.Clone(list)
		for i := range out {
			out[i].Source = file
		}
		return out
	}
	return h.Map(mark)
}

// AppendHooks adds add's hooks after h's, event by event.
func AppendHooks(h, add HooksConfig) HooksConfig {
	more := add.Events()
	for event, list := range h.Events() {
		*list = append(*list, *more[event]...)
	}
	return h
}

func appendNew(list []string, v string) []string {
	if slices.Contains(list, v) {
		return list
	}
	return append(list, v)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
