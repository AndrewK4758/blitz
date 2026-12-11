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

// Package doctor checks a Blitz setup: configuration, credentials, models,
// the sandbox, permissions and integrations (blitz doctor runs it, through
// blitzd doctor, so the CLI needn't carry the engine).
package doctor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine"
	"github.com/retail-cortex/blitz/pkg/engine/browser"
	"github.com/retail-cortex/blitz/pkg/engine/memory"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/retail-cortex/blitz/pkg/engine/skills"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/retail-cortex/blitz/pkg/guardrails"
	"github.com/retail-cortex/blitz/pkg/i18n"
	"github.com/retail-cortex/blitz/pkg/observability"
	"github.com/retail-cortex/blitz/pkg/plugins"
	"github.com/retail-cortex/blitz/pkg/secrets"
	"google.golang.org/adk/v2/model"
	adksession "google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

type checkStatus int

const (
	statusOK checkStatus = iota
	statusWarn
	statusFail
)

// Check is one line of the report: what was checked, how it went, and
// the detail.
type Check struct {
	name   string
	status checkStatus
	detail string
}

// ollamaURL is the address the ollama provider talks to, as the model's
// factory resolves it (runtime's openAIKey): [llm.ollama] base_url, else
// [llm.openai]'s unless that is OpenAI's own, else Ollama on this machine.
func ollamaURL(llm config.LLMConfig) string {
	u := cmp.Or(llm.Ollama.BaseURL, llm.OpenAI.BaseURL)
	if u == "" || u == "https://api.openai.com/v1" {
		return "http://localhost:11434/v1"
	}
	return u
}

// Run runs every check, with o's settings.
func Run(ctx context.Context, o Options) []Check {
	online := o.Online
	if ctx == nil {
		ctx = context.Background()
	}
	var checks []Check
	add := func(name string, st checkStatus, format string, a ...any) {
		checks = append(checks, Check{name, st, fmt.Sprintf(format, a...)})
	}

	cfgDir := config.ConfigDir(o.Config)
	cfgFile := filepath.Join(cfgDir, ".env.toml")
	if info, err := os.Stat(cfgFile); err != nil {
		add("config file", statusWarn, "%s not found (defaults in use; run 'blitz config init')", cfgFile)
	} else if info.Mode().Perm()&0o077 != 0 {
		add("config file", statusWarn, "%s is readable by others (mode %v); run chmod 600", cfgFile, info.Mode().Perm())
	} else {
		add("config file", statusOK, "%s", cfgFile)
	}

	cfg, err := o.load()
	if err != nil {
		add("config parse", statusFail, "%v", err)
		return checks
	}
	add("config parse", statusOK, "provider %s, model %s, agent %s", cfg.LLM.Provider, cfg.ModelName(), cfg.Blitz.DefaultAgent)
	for _, w := range cfg.Warnings {
		add("settings", statusWarn, "%s", w)
	}
	checkProject(cfg, add)
	checkSkills(cfg, add)
	checkGuardrails(cfg, add)

	// Offline, credentials are only found, not tried; with --online the
	// model request below tries them.
	confirm := " (use --online to confirm)"
	if online {
		confirm = ""
	}
	switch key := apiKeyFor(cfg); {
	case cfg.Enterprise.URL != "":
		// The organization's models stand in for the person's own.
		st, detail := checkEnterprise(ctx, cfg.Enterprise.URL, secrets.Default(cfgDir), online)
		add("organization", st, "%s", detail)
	case strings.EqualFold(cfg.LLM.Provider, "enterprise"):
		add("organization", statusFail, "no organization URL set: connect with Settings › Providers › Organization or `blitz enterprise connect <url>`")
	case cfg.LLM.Provider == "gemini" && cfg.LLM.Gemini.UsesADC():
		st, detail := checkADC("gemini", cfg.LLM.Gemini.ProjectID, cfg.LLM.Gemini.Location, confirm)
		add("credentials", st, "%s", detail)
	case cfg.LLM.Provider == "anthropic" && cfg.LLM.Anthropic.UsesADC():
		st, detail := checkADC("anthropic", cfg.LLM.Anthropic.ProjectID, cfg.LLM.Anthropic.Location, confirm)
		add("credentials", st, "Claude on Vertex AI, %s", detail)
	case cfg.LLM.Provider == "anthropic" && cfg.LLM.Anthropic.UsesOAuth():
		dir, name := cfg.LLM.Anthropic.OAuthProfile()
		if _, err := os.Stat(filepath.Join(dir, "credentials", name+".json")); err != nil {
			add("credentials", statusFail, "no `ant auth login` profile %q in %s: sign in with `ant auth login`", name, dir)
		} else {
			add("credentials", statusOK, "Anthropic OAuth, `ant auth login` profile %q%s", name, confirm)
		}
	case cfg.LLM.Provider == "anthropic" && key == "":
		if os.Getenv("ANTHROPIC_AUTH_TOKEN") != "" {
			add("credentials", statusOK, "ANTHROPIC_AUTH_TOKEN is set")
		} else {
			add("credentials", statusWarn, "no api_key; relying on an `ant auth login` profile or workload identity%s", confirm)
		}
	case cfg.LLM.Provider == "ollama":
		add("credentials", statusOK, "ollama needs no API key (%s)", ollamaURL(cfg.LLM))
	case cfg.LLM.Provider == "bedrock":
		add("credentials", statusOK, "AWS's credential chain, region %q%s", cfg.LLM.Bedrock.Region, confirm)
	case cfg.LLM.Provider == "azure":
		add("credentials", statusOK, "Azure resource %q, auth %q%s", cfg.LLM.Azure.Resource, cmp.Or(cfg.LLM.Azure.Auth, "api_key"), confirm)
	case cfg.LLM.Provider == "vertex-anthropic":
		st, detail := checkADC("anthropic", cfg.LLM.Anthropic.ProjectID, cfg.LLM.Anthropic.Location, confirm)
		add("credentials", st, "Claude on Vertex AI, %s", detail)
	case cfg.LLM.Provider == "api":
		st, detail := checkAPI(cfg.LLM.API, confirm)
		add("credentials", st, "%s", detail)
	case cfg.LLM.Provider == "antigravity":
		if cfg.LLM.Antigravity.Transport == "socket" && cfg.LLM.Antigravity.SocketPath != "" {
			add("credentials", statusOK, "Google Antigravity via ACP socket (%s)", cfg.LLM.Antigravity.SocketPath)
		} else {
			bin := cmp.Or(cfg.LLM.Antigravity.Path, "agy")
			if p, err := exec.LookPath(bin); err == nil {
				add("credentials", statusOK, "Google Antigravity via ACP (%s), license-backed", p)
			} else {
				add("credentials", statusWarn, "antigravity binary %q not found on PATH; install agy or specify path in settings", bin)
			}
		}
	case key == "" && keyCommandFor(cfg) != "":
		add("credentials", statusOK, "the key comes from api_key_command%s", confirm)
	case key == "":
		add("credentials", statusFail, "no API key for provider %q", cfg.LLM.Provider)
	default:
		add("credentials", statusOK, "API key for %s: %s", cfg.LLM.Provider, maskSecret(key))
	}

	if !runtime.NewUsageTracker(cfg.Pricing).HasPrice(cfg.ModelName()) {
		add("pricing", statusWarn, "no price for %q; /cost will show tokens only (add [pricing.%q])", cfg.ModelName(), cfg.ModelName())
	} else {
		add("pricing", statusOK, "estimates use [pricing] for %s", cfg.ModelName())
	}

	switch _, on, err := observability.ParseLevel(cfg.Log.Level); {
	case err != nil:
		add("log", statusWarn, "%v", err)
	case !on:
		add("log", statusOK, "off")
	default:
		add("log", statusOK, "%s level to %s", cfg.Log.Level, config.ExpandHome(cfg.Log.Dir))
	}
	switch endpoint := cfg.Telemetry.Endpoint; {
	case !cfg.Telemetry.Enabled:
		add("telemetry", statusOK, "off")
	case endpoint == "" && os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" && os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") == "":
		add("telemetry", statusWarn, "on, but no endpoint set; exporting to the OTLP default %s", observability.DefaultEndpoint)
	default:
		if endpoint == "" {
			endpoint = "OTEL_EXPORTER_OTLP_* endpoint"
		}
		content := "names, timings and token counts only"
		if cfg.Telemetry.CaptureContent {
			content = "including prompts and tool content (secrets masked)"
		}
		add("telemetry", statusOK, "OTLP/HTTP to %s; %s", endpoint, content)
	}

	checkModel := func(label string, m model.LLM, err error, ref string) {
		fail := statusFail
		if ref != "" { // a broken fallback is a warning: the session still works
			fail = statusWarn
		}
		if err != nil {
			add(label, fail, "%s%s", refPrefix(ref), engine.ModelErrorSummary(err, cfg))
			return
		}
		add(label, statusOK, "%s%s initialised", refPrefix(ref), m.Name())
		if !online {
			return
		}
		octx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err = pingModel(octx, m)
		cancel()
		if err != nil {
			add(label+" request", fail, "%s", engine.ModelErrorSummary(err, cfg))
		} else {
			add(label+" request", statusOK, "model responded")
		}
	}
	// Each model is checked on its own: through the fallback chain a dead
	// primary would look healthy.
	primaryCfg := *cfg
	primaryCfg.LLM.FallbackModels = nil
	llm, err := runtime.NewModel(ctx, &primaryCfg, "")
	checkModel("model", llm, err, "")
	for i, ref := range cfg.LLM.FallbackModels {
		m, err := runtime.NewModelRef(ctx, cfg, ref)
		checkModel(fmt.Sprintf("fallback %d", i+1), m, err, ref)
	}
	pins := make([]string, 0, len(cfg.AgentModels))
	for agent := range cfg.AgentModels {
		pins = append(pins, agent)
	}
	sort.Strings(pins)
	for _, agent := range pins {
		ref := cfg.AgentModels[agent]
		m, err := runtime.NewModelRef(ctx, cfg, ref)
		checkModel("pin "+agent, m, err, ref)
	}

	for _, bin := range []string{"bash", "git"} {
		if p, err := exec.LookPath(bin); err != nil {
			st := statusWarn
			if bin == "bash" {
				st = statusFail
			}
			add(bin, st, "not found on PATH")
		} else {
			add(bin, statusOK, "%s", p)
		}
	}

	reg, err := tools.NewRegistry(cfg, nil, nil)
	if err != nil {
		add("sandbox", statusFail, "%v", err)
	} else {
		defer reg.Close()
		add("workspace", statusOK, "%s", reg.Workspace().Dir())
		st := statusOK
		if !reg.ShellSandbox().Active() {
			st = statusWarn
		}
		add("shell sandbox", st, "%s", reg.ShellSandbox().Status())
		switch mode := reg.Hooks().Mode(); {
		case reg.ModeNote() != nil:
			add("permissions", statusWarn, "bypass requested (permission_mode or auto_approve) but %v; starting in default mode", reg.ModeNote())
		case cfg.Blitz.AutoApprove && cfg.Blitz.PermissionMode == "":
			add("permissions", statusOK, "bypass (from auto_approve = true; prefer permission_mode = \"bypass\")")
		default:
			add("permissions", statusOK, "%s", mode)
		}
		if rules := reg.Rules().List(); len(rules) > 0 {
			counts := map[tools.Effect]int{}
			for _, r := range rules {
				counts[r.Effect]++
			}
			add("permission rules", statusOK, "%d deny, %d ask, %d allow (/permissions lists them)", counts[tools.EffectDeny], counts[tools.EffectAsk], counts[tools.EffectAllow])
		}

		// A provider that can't be used fails the registry, above.
		switch {
		case cfg.Web.SearchProvider == "":
		case !online:
			add("web search", statusOK, "%s (use --online to run a test search)", reg.SearchProvider())
		default:
			if out, err := reg.WebSearch(ctx, "Go programming language", 3); err != nil {
				add("web search", statusFail, "%s: %v", reg.SearchProvider(), err)
			} else {
				add("web search", statusOK, "%s: %d results", reg.SearchProvider(), len(out.Results))
			}
		}

		if cfg.Web.Enabled && cfg.Browser.Enabled {
			if path, err := browser.Find(cfg.Browser.Path); err != nil {
				add("browser", statusWarn, "%v (the browser tool can't run)", err)
			} else {
				add("browser", statusOK, "%s", path)
			}
		}

		if list, err := plugins.Default().List(); err != nil {
			add("plugins", statusFail, "%v", err)
		} else {
			for _, i := range list {
				switch h, err := plugins.Hash(plugins.Default().PluginDir(i)); {
				case err != nil || h != i.Hash:
					add("plugin "+i.Name, statusWarn, "%s: its files changed since it was installed, so it isn't loaded (blitz plugin update %s)", i.Version, i.Name)
				case !i.Enabled:
					add("plugin "+i.Name, statusOK, "%s, disabled", i.Version)
				default:
					add("plugin "+i.Name, statusOK, "%s", i.Version)
				}
			}
		}

		for _, s := range cfg.MCP.Servers {
			switch {
			case s.Disabled: // not started, so not connected to either
				add("mcp "+s.Name, statusOK, "disabled")
				continue
			case s.Command != "":
				if _, err := exec.LookPath(s.Command); err != nil {
					add("mcp "+s.Name, statusFail, "command %q not found", s.Command)
					continue
				}
			}
			if !online {
				add("mcp "+s.Name, statusOK, "configured (use --online to connect)")
				continue
			}
			n, err := countMCPTools(ctx, reg, s)
			if err != nil {
				add("mcp "+s.Name, statusFail, "%v", err)
			} else {
				add("mcp "+s.Name, statusOK, "%d tools", n)
			}
		}
	}

	for _, h := range cfg.Hooks.All() {
		first := strings.Fields(h.Command)
		if len(h.Args) > 0 {
			first = h.Args
		}
		if h.Kind() == config.HookCommand && len(first) > 0 && !strings.ContainsAny(first[0], "$;|&") {
			if _, err := exec.LookPath(first[0]); err != nil && !fileExists(first[0]) {
				add("hook", statusWarn, "%q: %s not found", h.Describe(), first[0])
				continue
			}
		}
		add("hook", statusOK, "%s", h.Describe())
	}

	sessDir := config.ExpandHome(cfg.Session.StorageDir)
	if info, err := os.Stat(sessDir); err == nil && info.Mode().Perm()&0o077 != 0 {
		add("sessions", statusWarn, "%s is accessible by others (mode %v)", sessDir, info.Mode().Perm())
	} else {
		add("sessions", statusOK, "%s", sessDir)
	}
	if cfg.Audit.Enabled {
		add("audit log", statusOK, "%s", config.ExpandHome(cfg.Audit.Dir))
	} else {
		add("audit log", statusWarn, "disabled")
	}

	mem := memory.LoadAll(config.ExpandHome(cfg.Tools.WorkspaceDir), cfg.Memory)
	for _, p := range mem.Problems {
		add("rule", statusWarn, "%s", p)
	}
	if len(mem.Docs)+len(mem.Rules) > 0 {
		var paths []string
		for _, d := range mem.Docs {
			paths = append(paths, d.Path)
		}
		detail := strings.Join(paths, ", ")
		if len(mem.Rules) > 0 {
			detail += fmt.Sprintf(" (+%d path-scoped rules)", len(mem.Rules))
		}
		add("project memory", statusOK, "%s", detail)
	} else {
		add("project memory", statusOK, "none found (%s)", strings.Join(cfg.Memory.Files, ", "))
	}
	return checks
}

// Print writes the checks, a line each with its mark, and returns how
// many failed.
func Print(w io.Writer, checks []Check) (failed int) {
	icons := map[checkStatus]string{statusOK: green + "✓" + reset, statusWarn: yellow + "!" + reset, statusFail: red + "✗" + reset}
	for _, c := range checks {
		fmt.Fprintf(w, " %s %-16s %s\n", icons[c.status], c.name, c.detail)
		if c.status == statusFail {
			failed++
		}
	}
	return failed
}

// checkADC says whether provider on Vertex AI has a project and
// Application Default Credentials: a key file, gcloud's login, or (unseen
// from here) a Google Cloud machine's metadata server. confirm ends a line
// saying credentials were found (how to try them, or nothing).
func checkADC(provider, project, location, confirm string) (checkStatus, string) {
	project = cmp.Or(project, os.Getenv("GOOGLE_CLOUD_PROJECT"))
	if project == "" {
		return statusFail, fmt.Sprintf("Google Cloud ADC needs a project: set [llm.%s] project_id or GOOGLE_CLOUD_PROJECT", provider)
	}
	where := fmt.Sprintf("Google Cloud ADC, project %s, location %s: ", project, cmp.Or(location, os.Getenv("GOOGLE_CLOUD_LOCATION"), "global"))
	if os.Getenv("GOOGLE_APPLICATION_CREDENTIALS") != "" {
		return statusOK, where + "GOOGLE_APPLICATION_CREDENTIALS" + confirm
	}
	if config.ADCFile() != "" {
		return statusOK, where + "gcloud's application-default login" + confirm
	}
	return statusWarn, where + "no credentials file; run `gcloud auth application-default login` unless this is a Google Cloud machine"
}

// checkAPI says whether the api provider's settings can build a model
// (spec_015_models MDL-109): its endpoint and the headers it sends, by name
// only (a value can be a credential), and where its token comes from. The
// script runs only with --online, in the model's request, so a token isn't
// spent on a look at the settings.
func checkAPI(c config.APIConfig, confirm string) (checkStatus, string) {
	if err := c.Check(); err != nil {
		return statusFail, err.Error()
	}
	detail := fmt.Sprintf("API at %s, %s", c.BaseURL, headerList(c.Headers))
	if c.Model != "" {
		// What the model's requests are written in, and where they go
		// (spec_015_models MDL-112, MDL-113).
		api := c.APIOf(c.Model)
		detail += fmt.Sprintf("; %s speaks %s at %s", c.Model, api, c.PathOf(api))
	}
	if path := c.ModelsURLPath(); path != "" {
		detail += "; models listed at " + path
		// The list's own headers, as another server's list has (MDL-115).
		if list, _ := c.ModelsList(); len(c.ModelsHeaders) > 0 || len(list.Headers) == 0 {
			detail += " with " + headerList(list.Headers)
		}
	}
	if c.UsesToken() {
		return statusOK, detail + "; the token from a " + c.Language() + " token_script" + confirm
	}
	return statusOK, detail + confirm
}

// keyCommandFor is the provider's api_key_command.
func keyCommandFor(cfg *config.Config) string {
	switch cfg.LLM.Provider {
	case "openai":
		return cfg.LLM.OpenAI.APIKeyCommand
	case "anthropic":
		return cfg.LLM.Anthropic.APIKeyCommand
	case "gemini", "":
		return cfg.LLM.Gemini.APIKeyCommand
	}
	return ""
}

func apiKeyFor(cfg *config.Config) string {
	switch cfg.LLM.Provider {
	case "openai", "ollama":
		return cfg.LLM.OpenAI.APIKey
	case "anthropic":
		return cfg.LLM.Anthropic.APIKey
	default:
		return cfg.LLM.Gemini.APIKey
	}
}

// maskSecret shows only enough of a secret to recognise it.
func maskSecret(s string) string {
	if len(s) <= 8 {
		return strings.Repeat("*", len(s))
	}
	return s[:3] + "…" + s[len(s)-4:]
}

// pingModel sends a minimal request to verify credentials and connectivity.
func pingModel(ctx context.Context, llm model.LLM) error {
	req := &model.LLMRequest{
		Model:    llm.Name(),
		Contents: []*genai.Content{genai.NewContentFromText("Reply with the single word: ok", genai.RoleUser)},
		Config:   &genai.GenerateContentConfig{MaxOutputTokens: 16},
	}
	for resp, err := range llm.GenerateContent(ctx, req, false) {
		if err != nil {
			return err
		}
		if resp != nil {
			return nil
		}
	}
	return errors.New("no response")
}

// standaloneContext satisfies agent.ReadonlyContext outside an agent run,
// e.g. to list MCP tools from the doctor command.
type standaloneContext struct{ context.Context }

func (standaloneContext) UserContent() *genai.Content             { return nil }
func (standaloneContext) InvocationID() string                    { return "doctor" }
func (standaloneContext) AgentName() string                       { return "doctor" }
func (standaloneContext) ReadonlyState() adksession.ReadonlyState { return nil }
func (standaloneContext) UserID() string                          { return "user" }
func (standaloneContext) AppName() string                         { return "blitz" }
func (standaloneContext) SessionID() string                       { return "doctor" }
func (standaloneContext) Branch() string                          { return "" }

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// countMCPTools connects to one server and lists its tools. A failing
// server's toolset lists no tools rather than fail (a turn goes on without
// it) and warns instead: that warning is the error here.
func countMCPTools(ctx context.Context, reg *tools.Registry, s config.MCPServerConfig) (int, error) {
	mgr := reg.MCP()
	var warnings []string
	mgr.Warn = func(msg string) { warnings = append(warnings, msg) }
	agent := "" // the primary agent's servers, else one of the agents it's for
	if len(s.Agents) > 0 {
		agent = s.Agents[0]
	}
	for _, ts := range mgr.ToolsetsFor(agent, agent == "") {
		if ts.Name() != "mcp:"+s.Name {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		list, err := ts.Tools(standaloneContext{cctx})
		if err == nil && len(list) == 0 && len(warnings) > 0 {
			err = errors.New(strings.Join(warnings, "; "))
		}
		if err != nil {
			return 0, err
		}
		return len(list), nil
	}
	return 0, fmt.Errorf("not found")
}

func refPrefix(ref string) string {
	if ref == "" {
		return ""
	}
	return ref + ": "
}

// checkSkills reports the jobs policy's durations that can't be read,
// skills that don't load, the skills policy's own problems, and skills
// whose scripts the policy blocks.
func checkSkills(cfg *config.Config, add func(name string, st checkStatus, format string, args ...any)) {
	for _, p := range cfg.Workers.Policy.Problems() {
		add("jobs policy", statusWarn, "%s", p)
	}
	if !cfg.Skills.Enabled {
		return
	}
	for _, p := range cfg.Skills.Policy.Problems() {
		add("skills policy", statusWarn, "%s", p)
	}
	prov, err := skills.NewProvider()
	if err != nil {
		add("skills", statusFail, "%v", err)
		return
	}
	if err := prov.DiscoverExternal(cfg.SkillSearchPaths(config.ExpandHome(cfg.Tools.WorkspaceDir))); err != nil {
		for _, line := range strings.Split(err.Error(), "\n") {
			add("skills", statusWarn, "%s", line)
		}
	}
	all := prov.List()
	withScripts, blocked := 0, 0
	for _, s := range all {
		if len(s.Scripts) == 0 {
			continue
		}
		withScripts++
		ev := skills.Evaluate(s, cfg.Skills.Policy)
		if ev.Runnable() {
			continue
		}
		blocked++
		reason := "no script may run"
		if len(ev.Blocked) > 0 {
			reason = ev.Blocked[0]
		} else if len(ev.Scripts[0].Reasons) > 0 {
			reason = ev.Scripts[0].Reasons[0]
		}
		add("skill "+s.Name, statusWarn, "scripts blocked: %s (/skills show %s)", reason, s.Name)
	}
	add("skills", statusOK, "%d loaded, %d with scripts, %d blocked by skills.policy", len(all), withScripts, blocked)

	switch box, note, err := tools.NewScriptBox(tools.ScriptBoxConfig{Mode: cfg.Skills.Policy.Sandbox}); {
	case err != nil:
		add("script sandbox", statusWarn, "%v; skill scripts won't run", err)
	case note != "":
		add("script sandbox", statusOK, "%s (%s)", box.Name(), note)
	default:
		add("script sandbox", statusOK, "%s", box.Name())
	}
}

// checkGuardrails reports each guardrail file with a problem: a custom one
// is skipped, a built-in one runs with its defaults, and either way the
// file doesn't do what it says (spec_041_gates).
func checkGuardrails(cfg *config.Config, add func(string, checkStatus, string, ...any)) {
	for _, g := range guardrails.Load(engine.GuardrailDirs(cfg, config.ExpandHome(cfg.Tools.WorkspaceDir))...) {
		if g.Problem != "" {
			add("guardrails", statusWarn, "%s: %s", cmp.Or(g.Path, g.Name), g.Problem)
		}
	}
}

// checkProject lists the workspace's project settings: what applies, what
// waits for trust, and what a project may not set.
func checkProject(cfg *config.Config, add func(string, checkStatus, string, ...any)) {
	p, err := engine.ReviewProject(cfg)
	if err != nil || len(p.Files) == 0 && len(p.Problems) == 0 && len(p.Pending) == 0 {
		return
	}
	for _, prob := range p.Problems {
		add("project settings", statusWarn, "%s", prob)
	}
	if len(p.Files) > 0 || len(p.Pending) > 0 {
		st, trust := statusOK, "nothing needs trust"
		switch p.State {
		case api.TrustTrusted:
			trust = "trusted"
		case api.TrustDeclined:
			trust = "declined, not loaded ('blitz trust' to review)"
		case api.TrustNew, api.TrustChanged:
			st = statusWarn
			trust = p.State + ", not loaded ('blitz trust' to review)"
		}
		add("project settings", st, "%s: %d applied; %d need trust: %s", strings.Join(p.Files, ", "), len(p.Applied), len(p.Pending), trust)
	}
	for _, it := range p.Ignored {
		if it.Reason == config.ReasonNever || it.Reason == config.ReasonUnknown {
			add("project setting", statusWarn, "%s: %s ignored (%s)", it.File, it.Key, i18n.T("project.reason."+it.Reason))
		}
	}
}

// The marks' colours.
const (
	reset  = "\033[0m"
	red    = "\033[31m"
	green  = "\033[32m"
	yellow = "\033[33m"
)

// Options are what to check: the settings (Config, the configuration
// file; Dir, the workspace, else the current directory) with the CLI's
// overrides, and whether to reach the model and MCP servers (Online).
type Options struct {
	Config, Dir, Model, Agent, Agency string
	PluginDirs, AddDirs               []string
	Online                            bool
}

// load loads the workspace's configuration with o's overrides, as the CLI
// does for a run.
func (o Options) load() (*config.Config, error) {
	dir := o.Dir
	if dir != "" {
		abs, err := filepath.Abs(config.ExpandHome(dir))
		if err != nil {
			return nil, err
		}
		if info, err := os.Stat(abs); err != nil {
			return nil, err
		} else if !info.IsDir() {
			return nil, fmt.Errorf("%s is not a directory", abs)
		}
		dir = abs
	}
	ws := dir
	if ws == "" {
		ws, _ = os.Getwd()
	}
	cfg, err := config.LoadWorkspace(o.Config, ws)
	if err != nil {
		return nil, fmt.Errorf("failed to load configuration: %w", err)
	}
	if o.Model != "" {
		cfg.Blitz.DefaultModel = o.Model
	}
	if o.Agent != "" {
		cfg.Blitz.DefaultAgent = o.Agent
	}
	if o.Agency != "" {
		cfg.Blitz.AgencyLevel = strings.ToLower(o.Agency)
	}
	if dir != "" {
		cfg.Tools.WorkspaceDir = dir
	}
	cfg.Plugins.Dirs = append(cfg.Plugins.Dirs, o.PluginDirs...)
	for _, d := range o.AddDirs {
		abs, err := filepath.Abs(config.ExpandHome(d))
		if err != nil {
			return nil, err
		}
		cfg.Sandbox.AllowedPaths = append(cfg.Sandbox.AllowedPaths, abs)
	}
	return cfg, nil
}

// headerList names headers for a check's detail ("headers A, B"), never
// their values.
func headerList(headers map[string]string) string {
	if len(headers) == 0 {
		return "no headers"
	}
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	sort.Strings(names)
	return "headers " + strings.Join(names, ", ")
}
