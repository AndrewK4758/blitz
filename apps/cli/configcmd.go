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

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/i18n"
	"github.com/spf13/cobra"
)

func newConfigCommand(g *globalFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Create, locate, or inspect configuration",
	}
	var force bool
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Write a commented config template to ~/.blitz/.env.toml",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			path := filepath.Join(config.ConfigDir(g.config), ".env.toml")
			if err := writeTemplate(path, force); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), i18n.T("config.wrote", "path", path))
			return nil
		},
	}
	initCmd.Flags().BoolVar(&force, "force", false, "Overwrite an existing file")

	pathCmd := &cobra.Command{
		Use:   "path",
		Short: "Print the config file location",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintln(cmd.OutOrStdout(), filepath.Join(config.ConfigDir(g.config), ".env.toml"))
		},
	}
	showCmd := &cobra.Command{
		Use:   "show",
		Short: "Print the effective configuration (secrets masked)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig(g)
			if err != nil {
				return err
			}
			masked := maskConfig(cfg)
			return toml.NewEncoder(cmd.OutOrStdout()).Encode(masked)
		},
	}
	cmd.AddCommand(initCmd, pathCmd, showCmd)
	cmd.AddCommand(configValueCommands(g)...)
	cmd.AddCommand(keyCommands(g)...)
	cmd.AddCommand(permissionsCommand(g))
	cmd.AddCommand(externalDirsCommand(g))
	return cmd
}

// maskConfig returns a copy of cfg with every credential masked
// (config.EachSecret, the list the log redactor uses too).
func maskConfig(cfg *config.Config) config.Config {
	c := *cfg
	c.EachSecret(maskSecret)
	return c
}

func writeTemplate(path string, force bool) error {
	if _, err := os.Stat(path); err == nil && !force {
		return withCode(exitUsage, fmt.Errorf("%s already exists (use --force to overwrite)", path))
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// Validate the template parses before writing it.
	var probe map[string]any
	if _, err := toml.Decode(configTemplate, &probe); err != nil {
		return fmt.Errorf("internal error: template does not parse: %w", err)
	}
	return os.WriteFile(path, []byte(strings.TrimLeft(configTemplate, "\n")), 0o600)
}

const configTemplate = `
# Blitz configuration. Loaded from ~/.blitz/.env.toml (or --config DIR).
# A .env.toml inside a project is ignored unless you pass --config explicitly.

[blitz]
default_agent = "blitz"
# default_model = "gemini-4-argon"  # overrides llm.<provider>.model for every provider
agency_level  = "high"      # low | medium | high | extreme
temperature   = 0.2
max_tokens    = 65536
permission_mode = "auto"    # auto | default | accept-edits | plan | dont-ask | bypass (bypass needs the OS sandbox)
auto_approve  = false       # older spelling of permission_mode = "bypass"
plan_review = "agent-decides" # always | agent-decides | never: when the agent plans for approval first
trust_workspace = false     # deprecated since v0.2.0: trust the project's settings for each run

[llm]
provider = "gemini"         # gemini | anthropic | openai | ollama
max_retries = 3             # retries for rate limits, overload, 5xx and dropped connections
stall_timeout_seconds = 600 # fail a model request that sends nothing for this long
# fallback_models = ["anthropic/claude-sonnet-5", "gemini-3.5-flash-lite"]  # tried in order if the model fails

[llm.gemini]
# api_key = "..."           # or export GEMINI_API_KEY
# auth = "adc"              # instead of a key: Vertex AI with Google Cloud's Application Default
#                           # Credentials (gcloud auth application-default login)
# project_id = "..."        # adc: or GOOGLE_CLOUD_PROJECT
# location = "global"       # adc: or GOOGLE_CLOUD_LOCATION
model = "gemini-4-argon"

[llm.anthropic]
# api_key   = "..."         # or ANTHROPIC_API_KEY, ANTHROPIC_AUTH_TOKEN, or an "ant auth login" profile
# auth    = "oauth"         # instead of a key: an Anthropic Console sign-in (ant auth login)
# profile = "..."           # oauth: the profile, else ant's active one
# auth    = "adc"           # or Claude on Vertex AI with Google Cloud's Application Default
#                           # Credentials (gcloud auth application-default login)
# project_id = "..."        # adc: or GOOGLE_CLOUD_PROJECT
# location = "global"       # adc: or GOOGLE_CLOUD_LOCATION
model     = "claude-opus-5"
fallbacks = "default"       # server-side refusal fallback: "default", a model ID, or "off"
# base_url = "https://..."  # gateway/proxy

[llm.openai]
# api_key  = "..."          # or export OPENAI_API_KEY
# base_url = "https://api.openai.com/v1"
# model    = "gpt-4o"

[tools]
shell_timeout_seconds = 120
auto_approve_commands = false
max_parallel = 8   # tool calls from one model response that run at once
# trash = "workspace"   # deleted files: "system" (the system's Trash, the default) or the workspace's .blitz/trash

[sandbox]
# allowed_paths   = ["~/src/shared"]     # extra read-write roots for file tools
# read_only_paths = ["~/docs"]           # extra read-only roots
# blocked_paths   = ["~/.ssh", "~/.aws"]   # nothing reads or writes them, commands neither; replaces the defaults
# hidden_paths    = [".env", "*.pem", "*.key"]   # the model never reads them, commands use them; replaces the defaults
# shell_writable_paths = ["~/.npm", "~/.cargo"]   # caches the shell may write
# shell       = "required"  # auto | required | off  (OS sandbox for shell commands; unset: required on Linux)
allow_network = true

[sandbox.commands]
# allow        = ["git *", "go *", "make *"]   # if set, ONLY these may run
# deny         = ["git push *"]                # replaces the default deny list
# auto_approve = ["git status", "go test *"]   # run without prompting

[ui]
markdown  = true
spinner   = true
terminal_title = true   # show the session's name in the terminal window title
diff_lines = 120
locale    = "en-US"   # interface language; change with /locale (e.g. /locale es)
# locales_dir = "~/.blitz/locales"   # extra or corrected translations (*.json)
# personality = "mentor"   # how the agent sounds: friendly, direct, mentor, cheerful, calm, reviewer, or ~/.blitz/personalities/<name>.md

[images]
enabled       = true    # @shot.png, @paper.pdf, /attach, /paste, --image, view_image and view_document
max_dimension = 1568    # longest edge sent to the model (pixels)
retain_days   = 30      # delete stored images and PDFs unused for this long

[pdf]
page_size = "auto"   # export_pdf's paper: a4, letter, or auto (from the locale)

[audio]
# model = "gemini/gemini-2.5-flash-preview-tts"   # generate_audio's speech model (or openai/gpt-4o-mini-tts); none: off
# voice = "Kore"
# speakers = [{ name = "Ana", voice = "Kore" }, { name = "Ben", voice = "Puck" }]   # a two-host overview
max_chars = 9000   # about ten minutes

[profile]
# How Blitz addresses you and refers to you (Settings › Personality › About you); empty: gender-neutral words, never guessed.
# name = "Sam"
# gender = ""
# pronouns = "they/them"

[voice]
# Talking to Blitz in the desktop app, with Google's Gemini Live (Settings › Personality › Voice sets these too).
enabled = false   # off: no microphone, nothing sent to Google
# model = "gemini/<a live model>"   # none: the best live model that answers for your key or project
# voice = "Puck"        # none: the personality's, else Kore
# listen = "tap"        # or "hold": heard only while held
# summaries = "voice"   # finished work said aloud: voice, always, off
# idle_minutes = 5      # a quiet conversation ends after this long
# noise = "normal"      # or "noisy": clearer speech needed to start (tap to talk)
# pause_ms = 1200       # the silence that ends your turn, 200-5000 (none: Gemini's own)
# start_ms = 200        # the speech that starts it, 20-2000 (none: Gemini's own)
# buffer_ms = 20        # a reply held before it plays, 20-2000: more smooths choppy audio

[memory]
enabled = true
files   = ["AGENTS.md", "CLAUDE.md", "GEMINI.md", "BLITZ.md"]   # from the repository root down to the workspace
# local_files = ["CLAUDE.local.md", "BLITZ.local.md"]            # personal, not committed
# rule_dirs   = [".blitz/rules", ".agents/rules", ".claude/rules"]   # *.md; frontmatter "paths" scopes a rule

[context]
compaction      = true
token_threshold = 120000
retain_events   = 20

[audit]
enabled = true

[log]
level = "info"   # debug | info | warn | error | off; ~/.blitz/logs, secrets masked
# [log.levels]   # a level per logger, the most specific name winning
# gateway = "debug"   # each call to the custom gateway ([llm.api])

[telemetry]
enabled = false   # export OpenTelemetry traces and logs over OTLP/HTTP (or BLITZ_TELEMETRY=1)
# endpoint = "http://localhost:4318"   # default: OTEL_EXPORTER_OTLP_ENDPOINT
# capture_content = false              # true adds prompts, replies, tool args and results (secrets masked)

[usage]
count = true   # once a day Blitz is used, a ping counts the install as active (a random ID, version, platform, front end); false: none

[checkpoints]
enabled = true
# dir = "~/.blitz/checkpoints"   # kept between runs for /undo and /rewind ("" = memory only)
# max_age_days = 30

[web]
enabled = true
# allow_domains = ["*.go.dev", "docs.python.org"]   # fetched without approval
# deny_domains  = ["*.internal.example.com"]
# search_provider = "google"              # google | brave | tavily | searxng; enables web_search and /search web
# search_api_key  = "..."                 # google: defaults to the Gemini key; or BRAVE_API_KEY / TAVILY_API_KEY
# search_url      = "http://localhost:8888" # searxng instance
# search_model    = "gemini-4-argon"        # google: the Gemini model that searches

# [skills.policy]                                  # caps what skills' scripts may do; skills can only be stricter
# min_hitl_tier = 2                                # 1 auto + audit, 2 also checkpoint, 3 always ask
# allow_hitl_bypass = false                        # honour a skill's TIER_0_BYPASS_ALL (e.g. in CI)
# languages = ["python"]
# sandbox = "auto"                                 # auto | gvisor (Linux, needs runsc) | os; scripts never run unsandboxed
# network = "none"                                 # none | allowlist
# network_allow = []                               # skills allowed the network (with network = "allowlist")
# env_passthrough = []                             # host variables skills may receive, e.g. ["GITHUB_TOKEN"]
# max_timeout_seconds = 300
# trusted_hashes = []                              # only these skill contents may run scripts (see /skills show)
# deny_tools = []                                  # e.g. ["Bash:sudo*"]
# [skills.policy.packages]
# index = "https://pypi.org/simple"
# wheels_only = true
# require_hashes = false
# allow = []
# deny = []

# [agent_models]                                   # run agents on their own model (/pin_model, /unpin)
# qa = "anthropic/claude-haiku-4-5"

# [tiers]                                          # opt-in complexity-based model tiering (/tiers)
# enabled = false                                  # route unpinned agents and auxiliary steps by tier
# lightweight = "claude-haiku-4-5"                 # optional override ("model" or "provider/model")
# mid = "claude-sonnet-5"                          # optional override
# frontier = "claude-opus-5"                       # optional override
# escalate_after_failures = 2                      # deterministic failures before escalating to frontier
# escalate_budget_pct = 60                         # % of max_turns/cost burned with failures before escalating
# edge_compress = false                            # compress oversized noisy tool output via lightweight tier
# edge_compress_bytes = 16384                      # raw byte threshold for edge compression
# verify_diff = false                              # short frontier diff critique after mid-tier coder edits
# dynamic_effort = true                            # dial reasoning_effort by tier, failures, and prompt size

# [model_settings."gpt-5"]                         # per-model generation settings (/model_settings)
# temperature = 0.3                                # also top_p, max_tokens, seed, reasoning_effort, thinking_budget; wins over the global ones

# [pricing."gemini-3.8-flash"]
# input_per_mtok = 0.75
# output_per_mtok = 3.75
# cached_input_per_mtok = 0.075

# [[mcp.servers]]
# name    = "github"
# command = "npx"
# args    = ["-y", "@modelcontextprotocol/server-github"]
# env     = { GITHUB_PERSONAL_ACCESS_TOKEN = "..." }
# auto_approve = false

# [[hooks.pre_tool]]
# match   = "run_shell_command"
# command = "~/.blitz/hooks/check-command.sh"   # exit 2 to block; stderr is the reason
`

// maskSecret shows a secret's ends only.
func maskSecret(s string) string {
	if len(s) <= 8 {
		return strings.Repeat("*", len(s))
	}
	return s[:3] + "…" + s[len(s)-4:]
}
