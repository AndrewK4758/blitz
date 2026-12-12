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

// Command blitz is Blitz's command line: an interactive session (the REPL)
// in the current directory, a one-shot run with a prompt (`blitz "…"`,
// `blitz exec`), and the commands around them: doctor, config, service,
// workers and license. It attaches to the Blitz service when one is
// running, so the terminal and the desktop app share workspaces; --local
// runs the workspace in a private service instead (spec_020_cli;
// .agents/specs/001 OVER-01; .agents/specs/006 CLI-01, CLI-03).
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/retail-cortex/blitz/pkg/activity"
	"github.com/retail-cortex/blitz/pkg/pdftext"
	"github.com/retail-cortex/blitz/pkg/socket"

	"github.com/retail-cortex/blitz/pkg/api"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/apps/cli/internal/tui"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/i18n"
	"github.com/retail-cortex/blitz/pkg/observability"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// version is set when a release is built (the git tag).
var version = "dev"

// rootOptions are the flags of the main (prompt/REPL) command.
type rootOptions struct {
	global      globalFlags
	prompt      string
	interactive bool
	quiet       bool // --quiet: no banner (CLP-02)
	// ask is blitz help's question: the run answers it from the docs, as
	// an aside (spec_067_cli_parity CLP-22).
	ask          string
	version      bool
	resume       string
	cont         bool
	outputFormat string
	inputFormat  string
	jsonSchema   string
	noPersist    bool   // --no-session-persistence
	fork         bool   // --fork: continue a copy of the resumed session
	name         string // --name: the new session's title
	bg           bool   // --bg: start the prompt in the service and return
	attachRun    string // blitz attach: the background run to follow first
	// appendPrompt and appendPromptFile add to the agent's instructions
	// for the run (--append-system-prompt[-file]).
	appendPrompt, appendPromptFile string
	maxTurns                       int
	maxCostUSD                     float64
	timeout                        time.Duration
	plan                           bool
	images                         []string
	local                          bool
	mode                           string // --permission-mode
	effort                         string // --effort
	allowRules                     []string
	denyRules                      []string
	// requirePrompt means a run without a prompt is a usage error (exec),
	// rather than the interactive session.
	requirePrompt bool
	// command means the prompt is a slash command, expanded by the engine
	// (blitz init runs /setup).
	command bool
}

func main() {
	// A PDF's text is read in a child, this program run again, as the
	// service does: a parser looping on a file ends with the child, not
	// spinning on in this process after its deadline (N26 pkg-small-2#9).
	pdftext.MaybeServe()
	pdftext.UseHelper()
	// Until observability.StartProcess installs the log file, slog's default would
	// print to stderr and duplicate the terminal warnings.
	slog.SetDefault(slog.New(slog.DiscardHandler))
	socket.Front = activity.CLI // on each request to the service (spec_054_active_installs AI-02)
	root := newRootCommand()
	err := root.Execute()
	stopPrivate() // a run's own service stops with it
	waitForPing()
	if err != nil {
		fmt.Fprintln(os.Stderr, i18n.T("repl.error", "error", errorText(err, os.Getenv("BLITZ_DEBUG") != "")))
	}
	os.Exit(exitCodeFor(err))
}

func newRootCommand() *cobra.Command {
	o := &rootOptions{}
	root := &cobra.Command{
		Use:   "blitz [flags] [prompt...]",
		Short: "Blitz - an autonomous AI agent for your workspace",
		Long: `Blitz is an AI agent for your workspace: code, documents, research and
data. Run it with no arguments for an interactive session, or pass a
prompt to run once and exit.

Exit codes: 0 success, 1 error, 2 usage, 3 a limit stopped the run
(--max-turns, --max-cost-usd, --timeout), 4 prompt blocked by a hook,
130 interrupted.`,
		Example: `  blitz                          # interactive
  blitz -d ~/src/app "fix the failing test"
  git diff | blitz -p - --output-format json
  blitz --continue "now add docs"`,
		Args:          cobra.ArbitraryArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runRoot(cmd, o, args)
		},
		// Any command counts the day's use (spec_054_active_installs
		// AI-01, AI-03), but --version (this root's own flag) and help
		// (Cobra's, a command like any other); --help doesn't run this.
		PersistentPreRun: func(cmd *cobra.Command, _ []string) {
			tui.SetColor(tui.ColorWanted(o.global.color, stdoutIsTerminal(), nil), nil) // CLP-03
			if v, err := cmd.Flags().GetBool("version"); (err == nil && v) || cmd.Name() == "help" {
				return
			}
			markUse()
			setupInterface(&o.global)
		},
	}
	root.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		return withCode(exitUsage, fmt.Errorf("%w\nRun '%s --help' for usage", err, c.CommandPath()))
	})

	pf := root.PersistentFlags()
	pf.StringVarP(&o.global.config, "config", "c", "", "Directory containing .env.toml config (default ~/.blitz)")
	pf.StringVarP(&o.global.dir, "dir", "d", "", "Workspace directory to start in (default: current directory)")
	pf.StringVar(&o.global.color, "color", "auto", "Colour the output: auto (on a terminal, unless NO_COLOR is set), always or never")

	f := root.Flags()
	f.BoolVarP(&o.interactive, "interactive", "i", false, "Start the interactive REPL even when a prompt is given")
	f.BoolVarP(&o.quiet, "quiet", "q", false, "Start the interactive REPL without the banner")
	f.BoolVarP(&o.version, "version", "v", false, "Print Blitz version")
	addRunFlags(f, o)

	root.AddCommand(newACPCommand(&o.global), newExecCommand(o), newInitCommand(o), newConfigureCommand(o), newDoctorCommand(&o.global), newConfigCommand(&o.global), newServeCommand(), newWorkersCommand(&o.global), newServiceCommand(&o.global), newLicenseCommand(), newTrustCommand(&o.global), newMCPCommand(&o.global), newWorktreesCommand(&o.global), newMemoryCommand(&o.global), newSpecCommand(&o.global), newPictureCommand(&o.global), newDoCommand(&o.global), newPluginCommand(&o.global), newSkillsCommand(&o.global), newModelsCommand(&o.global), newUpdateCommand(), newSessionsCommand(&o.global), newThreadCommand(&o.global), newRunsCommand(o), agentsForNow(), movedToRuns(newAttachCommand(o)), movedToRuns(newLogsCommand()), movedToRuns(newStopCommand()), newSecurityCommand(), newSearchCommand(&o.global), newGraphCommand(&o.global), newDataCommand(&o.global), newEvalCommand(&o.global), newAuthCommand(&o.global), newEnterpriseCommand(&o.global), newHookCommand(&o.global), newPkgCommand(&o.global), newGitCredentialCommand(), newDocsCommand(&o.global), newProvidersCommand(&o.global))
	root.SetHelpCommand(newHelpCommand(root, o))
	addShellCompletion(root, &o.global)
	groupHelp(root)
	return root
}

// addRunFlags adds the flags of a run, shared by the root command and exec.
func addRunFlags(f *pflag.FlagSet, o *rootOptions) {
	f.StringVarP(&o.prompt, "prompt", "p", "", `One-shot prompt; "-" reads it from stdin`)
	f.StringVarP(&o.global.agent, "agent", "a", "", "Agent to activate (blitz, helios, qa, ...)")
	_ = f.MarkShorthandDeprecated("agent", "use --agent; -a will mean --all, as it does elsewhere")
	f.StringVarP(&o.global.model, "model", "m", "", "Model identifier to use")
	f.StringVar(&o.global.agency, "agency", "", "Agency level (low, medium, high, extreme)")
	f.BoolVar(&o.global.trustProject, "trust-project", false, "Trust the workspace's project settings (.blitz/settings.toml) for this run, without recording it")
	f.BoolVar(&o.global.trustProject, "trust-workspace", false, "Deprecated since v0.2.0: --trust-project")
	_ = f.MarkHidden("trust-workspace")
	f.StringVarP(&o.global.worktree, "worktree", "w", "", "Start in a new git worktree (.blitz/worktrees/<name>, branch blitz/<name>); no name: one is made up")
	// -w means --workspace on every other command, -a --all (CLP-51):
	// these two work for a release, saying so.
	_ = f.MarkShorthandDeprecated("worktree", "use --worktree; -w will mean --workspace, as it does elsewhere")
	f.Lookup("worktree").NoOptDefVal = "new"
	f.StringArrayVar(&o.global.addDirs, "add-dir", nil, "Let the agent read and write this directory too, for this run, as sandbox.allowed_paths does (repeatable; runs in a private service)")
	f.StringArrayVar(&o.global.pluginDirs, "plugin-dir", nil, "Load the plugin in this directory for the run (repeatable; runs in a private service)")
	f.StringVar(&o.global.ref, "ref", "", "With --worktree: the commit or branch to start from (default HEAD)")
	f.StringVarP(&o.resume, "resume", "r", "", "Resume a saved session by ID (no ID: the most recent), or start a new one from a snapshot by name")
	f.Lookup("resume").NoOptDefVal = "latest"
	f.BoolVarP(&o.cont, "continue", "C", false, "Continue the most recent session")
	f.StringVar(&o.outputFormat, "output-format", formatText, "Output for one-shot runs: text, json, or stream-json")
	f.StringVar(&o.inputFormat, "input-format", inputText, "Input: text, or stream-json (JSON lines on stdin: prompts, approval answers and question answers; needs --output-format stream-json)")
	f.StringVar(&o.jsonSchema, "json-schema", "", "One-shot runs answer with JSON valid against this schema (a file, or inline JSON), as structured_result")
	f.StringVar(&o.appendPrompt, "append-system-prompt", "", "Add this to the agent's instructions for the run (runs in a private service)")
	f.StringVar(&o.appendPromptFile, "append-system-prompt-file", "", "Add this file's text to the agent's instructions for the run (runs in a private service)")
	f.BoolVar(&o.fork, "fork", false, "With --resume or --continue: continue in a copy of the session, leaving it as it was")
	f.StringVar(&o.name, "name", "", "Name the new session")
	f.BoolVar(&o.noPersist, "no-session-persistence", false, "Don't keep the run's session (one-shot runs; the audit log is still written)")
	f.IntVar(&o.maxTurns, "max-turns", 0, "Stop after this many model calls in a one-shot run (0 = unlimited)")
	f.Float64Var(&o.maxCostUSD, "max-cost-usd", 0, "Stop a one-shot run once it has cost more than this, in USD (0 = unlimited)")
	f.DurationVar(&o.timeout, "timeout", 0, "Stop a one-shot run after this long, e.g. 10m (0 = unlimited)")
	f.BoolVar(&o.plan, "plan", false, "One-shot plan: the agent may read and search but not edit or run commands")
	f.BoolVar(&o.bg, "bg", false, "Start the prompt as a background run in the Blitz service and return ('blitz agents' lists them)")
	f.BoolVar(&o.local, "local", false, "Run in a private Blitz service of this run's own, even when the shared one is running")
	f.StringArrayVar(&o.allowRules, "allow", nil, `Allow an action without asking, for this run: a rule such as "shell(go test *)" or "write(docs/**)" (repeatable)`)
	f.StringArrayVar(&o.denyRules, "deny", nil, `Refuse an action, for this run: a rule such as "shell(git push *)" or "web(*.internal)" (repeatable)`)
	f.StringVar(&o.effort, "effort", "", "Reasoning effort for this run: minimal, low, medium, high, or max (where the model supports it)")
	f.StringVar(&o.mode, "permission-mode", "", "Start in a permission mode: auto (the default), default, accept-edits, plan, dont-ask, or bypass (needs the OS sandbox)")
	f.StringArrayVar(&o.images, "image", nil, "Attach an image to the first prompt (repeatable); @file.png in a prompt also works")
}

// newInitCommand is `blitz init`: the guided setup of the project's agent
// harness (/setup), as /init does in a session; unattended, the agent
// writes what the files show and lists its assumptions.
func newInitCommand(root *rootOptions) *cobra.Command {
	o := &rootOptions{requirePrompt: true, outputFormat: formatText}
	return &cobra.Command{
		Use:   "init",
		Short: "Set up the project's agent harness: .agents/AGENTS.md, the files importing it, skills and agents (/setup)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			o.global = root.global // persistent flags (--dir, --config)
			o.prompt, o.command = "/setup", true
			return runRoot(cmd, o, nil)
		},
	}
}

// newConfigureCommand is blitz configure: Blitz set up by asking its
// agent (/configure, spec_067_cli_parity CLP-30), every change asked in
// this terminal.
func newConfigureCommand(root *rootOptions) *cobra.Command {
	o := &rootOptions{requirePrompt: true, outputFormat: formatText}
	return &cobra.Command{
		Use:   "configure <what to set up>",
		Short: "Set Blitz up by asking: an MCP server from its docs page, a model or setting, a connection (/configure)",
		Long: "Blitz's agent reads the page you name, finds what the setup needs and makes the change with Blitz's own commands. " +
			"Each change is shown and asked first; secrets are asked of you, hidden, and kept as Blitz secrets.",
		Example: "  blitz configure the MCP server described at https://github.com/github/github-mcp-server\n" +
			"  blitz configure use the dracula theme and turn workspace search on",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			o.global = root.global // persistent flags (--dir, --config)
			o.prompt, o.command = "/configure "+strings.Join(args, " "), true
			return runRoot(cmd, o, nil)
		},
	}
}

// newExecCommand is `blitz exec <prompt>`: one run, then exit, as
// `blitz <prompt>` does, but never the interactive session.
func newExecCommand(root *rootOptions) *cobra.Command {
	o := &rootOptions{requirePrompt: true}
	cmd := &cobra.Command{
		Use:   "exec [flags] <prompt...>",
		Short: "Run one prompt and exit",
		Example: `  blitz exec "add unit tests for user_service.go covering edge cases"
  git diff | blitz exec -p - --output-format json`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			o.global.config, o.global.dir = root.global.config, root.global.dir // persistent flags
			return runRoot(cmd, o, args)
		},
		Annotations: map[string]string{groupedFlagsKey: "yes"}, // the run's flags, in groups
	}
	addRunFlags(cmd.Flags(), o)
	return cmd
}

func runRoot(cmd *cobra.Command, o *rootOptions, args []string) (err error) {
	if o.version {
		fmt.Printf("Blitz version %s\n", version)
		return nil
	}
	// --resume's value is optional, so "--resume <id>" parses as --resume
	// alone with the ID as the prompt's first word: a session ID there is
	// the value (snapshot names can't look like one).
	if o.resume == "latest" && len(args) > 0 && strings.HasPrefix(args[0], "session-") {
		o.resume, args = args[0], args[1:]
	}
	switch o.outputFormat {
	case formatText, formatJSON, formatStreamJSON:
	default:
		return withCode(exitUsage, fmt.Errorf("invalid --output-format %q (use text, json, or stream-json)", o.outputFormat))
	}
	if o.maxTurns < 0 {
		return withCode(exitUsage, errors.New("--max-turns must be >= 0"))
	}
	if _, err := api.ParsePermissionMode(o.mode); err != nil {
		return withCode(exitUsage, fmt.Errorf("--permission-mode: %w", err))
	}
	if o.effort != "" {
		if _, err := config.ParseEffort(o.effort); err != nil {
			return withCode(exitUsage, fmt.Errorf("--effort: %w", err))
		}
	}
	if o.maxCostUSD < 0 || o.timeout < 0 {
		return withCode(exitUsage, errors.New("--max-cost-usd and --timeout must be >= 0"))
	}

	streamIn := false
	switch o.inputFormat {
	case inputText, "":
	case inputStreamJSON:
		if o.outputFormat != formatStreamJSON || o.interactive {
			return withCode(exitUsage, errors.New("--input-format stream-json needs --output-format stream-json (and no -i)"))
		}
		streamIn = true
	default:
		return withCode(exitUsage, fmt.Errorf("invalid --input-format %q (use text or stream-json)", o.inputFormat))
	}
	var schema *answerSchema
	if o.jsonSchema != "" {
		var err error
		if schema, err = loadSchema(o.jsonSchema); err != nil {
			return withCode(exitUsage, fmt.Errorf("--json-schema: %w", err))
		}
	}

	stdinTTY := tui.StdinIsTerminal()
	// stream-json input keeps stdin for its lines.
	prompt, stdinUsed, err := resolvePrompt(o.prompt, args, stdinTTY || streamIn, o.interactive, os.Stdin)
	if err != nil {
		return err
	}
	if o.requirePrompt && prompt == "" && !streamIn {
		return withCode(exitUsage, errors.New("no prompt: give one as arguments, with -p, or on stdin"))
	}
	oneShot := (prompt != "" || streamIn) && !o.interactive
	if !oneShot && (schema != nil || o.noPersist) {
		return withCode(exitUsage, errors.New("--json-schema and --no-session-persistence are for one-shot runs and require a prompt"))
	}
	if o.fork && o.resume == "" && !o.cont {
		return withCode(exitUsage, errors.New("--fork copies the session --resume or --continue picks"))
	}
	if o.name != "" && (o.resume != "" || o.cont) && !o.fork {
		return withCode(exitUsage, errors.New("--name names a new session: not with --resume or --continue (unless --fork)"))
	}
	if o.noPersist && (o.resume != "" || o.cont) {
		return withCode(exitUsage, errors.New("--no-session-persistence starts a new session: not with --resume or --continue"))
	}
	if o.bg && (prompt == "" || streamIn || o.interactive || o.local || o.resume != "" || o.cont || o.outputFormat != formatText) {
		return withCode(exitUsage, errors.New("--bg starts a prompt in a new session of the service: it needs a prompt, and not -i, --local, --resume, --continue or --output-format"))
	}
	if o.bg {
		if names := bgRefusedFlags(cmd.Flags()); len(names) > 0 {
			return withCode(exitUsage, fmt.Errorf("--bg can't carry %s: a background run takes the workspace's own settings (run without --bg to use them)", strings.Join(names, ", ")))
		}
	}
	if !oneShot && o.plan {
		return withCode(exitUsage, errors.New("--plan requires a prompt (in a session, use /plan <goal>)"))
	}
	if !oneShot && (o.maxTurns > 0 || o.maxCostUSD > 0 || o.timeout > 0) {
		return withCode(exitUsage, errors.New("--max-turns, --max-cost-usd and --timeout limit a one-shot run and require a prompt"))
	}
	if !oneShot && o.outputFormat != formatText {
		return withCode(exitUsage, errors.New("--output-format json/stream-json requires a prompt"))
	}

	// SIGTERM (and Ctrl+C in one-shot mode) cancels in-flight model calls and
	// tool processes so deferred cleanup runs. The REPL handles Ctrl+C itself.
	sigs := []os.Signal{syscall.SIGTERM}
	if oneShot {
		sigs = append(sigs, os.Interrupt)
	}
	ctx, stop := signal.NotifyContext(context.Background(), sigs...)
	defer stop()

	if o.global.worktree != "" {
		if err := enterWorktree(&o.global); err != nil {
			return err
		}
	}
	cfg, err := loadConfig(&o.global)
	if err != nil {
		return err
	}
	if o.bg {
		return startBackground(ctx, cmd.OutOrStdout(), cfg, api.Turn{
			Text: prompt, Plan: o.plan, MaxTurns: o.maxTurns, MaxCostUSD: o.maxCostUSD, Timeout: o.timeout,
		}, o.images)
	}
	appendPrompt := o.appendPrompt
	if o.appendPromptFile != "" {
		data, err := os.ReadFile(config.ExpandHome(o.appendPromptFile))
		if err != nil {
			return withCode(exitUsage, fmt.Errorf("--append-system-prompt-file: %w", err))
		}
		appendPrompt = strings.TrimSpace(appendPrompt + "\n\n" + string(data))
	}
	if appendPrompt != "" {
		o.local = true // the service's workspace has its own instructions
	}
	if len(o.global.addDirs) > 0 {
		o.local = true // and its own sandbox
	}
	sessionDir := ""
	if o.noPersist { // sessions in a folder removed at exit, in a service of the run's own
		tmp, err := os.MkdirTemp("", "blitz-sessions-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		sessionDir = tmp
		o.local = true
	}

	textMode := o.outputFormat == formatText
	pretty := textMode && stdoutIsTerminal()
	warnOut := os.Stderr
	warnFn := func(msg string) {
		slog.Warn(msg)
		fmt.Fprintf(warnOut, "%s!  %s%s\n", tui.Yellow, msg, tui.Reset)
	}
	defer startLog(cfg, warnFn)()
	defer func() { // runs before the log closes
		if err != nil {
			slog.Error("exit", "code", exitCodeFor(err), "error", err)
		}
	}()

	// With nobody to ask (a prompt, a pipe), project settings that need
	// trust stay off, and a line says so.
	askTrust := func(dir string) func(api.ProjectSettings) string {
		if !stdinTTY || oneShot || stdinUsed {
			return nil
		}
		return func(p api.ProjectSettings) string {
			return tui.AskTrust(ctx, tui.NewLineReader(os.Stdin, os.Stdout), os.Stdout, dir, p)
		}
	}
	w, locales, remote, err := openBackend(ctx, cfg, backendOptions{local: o.local, streaming: pretty, trustProject: o.global.trustProject, appendPrompt: appendPrompt, sessionDir: sessionDir, flags: &o.global, askTrust: askTrust(cfg.Tools.WorkspaceDir)}, warnFn)
	if err != nil {
		return err
	}
	if notice := tui.ProjectNotice(w.ProjectSettings()); notice != "" {
		if tui.NeedsTrustDecision(w.ProjectSettings()) || oneShot {
			warnFn(notice)
		} else {
			fmt.Fprintf(os.Stderr, "%s%s%s\n", tui.Dim, notice, tui.Reset)
		}
	}
	if _, ok := tui.ParseNotifyMode(cfg.UI.Notify); !ok && pretty && !oneShot {
		warnFn(i18n.T("startup.notify_unknown", "value", cfg.UI.Notify))
	}
	if remote && !oneShot {
		fmt.Fprintf(os.Stderr, "%s%s%s\n", tui.Dim, i18n.T("startup.attached", "socket", socket.DefaultSocket()), tui.Reset)
	}
	defer func() {
		if cerr := w.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()
	if o.mode != "" {
		if err := tui.UnsafeFromAgent(o.mode); err != nil {
			return withCode(exitUsage, fmt.Errorf("--permission-mode: %w", err))
		}
		if _, err := w.SetPermissionMode(o.mode); err != nil {
			return withCode(exitUsage, fmt.Errorf("--permission-mode: %w", err))
		}
	}
	if o.effort != "" {
		if _, err := w.Set(ctx, "effort", o.effort); err != nil {
			return withCode(exitUsage, fmt.Errorf("--effort: %w", err))
		}
	}
	for effect, rules := range map[string][]string{"allow": o.allowRules, "deny": o.denyRules} {
		for _, rule := range rules {
			if _, err := w.AddPermissionRule(effect, rule, api.ScopeSession); err != nil {
				return withCode(exitUsage, fmt.Errorf("--%s %q: %w", effect, rule, err))
			}
		}
	}
	if merr := w.ModelErr(); merr != nil {
		msg := i18n.T("startup.model_failed", "error", modelErrorText(merr, cfg))
		if o.ask != "" { // blitz help "<question>" without a model: the docs answer (CLP-23)
			tui.AnswerOffline(cmd.OutOrStdout(), o.ask, i18n.T("ask.no_model"))
			return nil
		}
		if oneShot {
			// Every turn would fail; say why at once, with an exit code.
			return withCode(exitFailure, fmt.Errorf("%s (run 'blitz doctor')", msg))
		}
		warnFn(msg)
		warnFn(i18n.T("startup.placeholder_model"))
	}

	var completer *tui.Completer
	// One input source for everything read from the terminal.
	var input tui.Input
	switch {
	case stdinUsed, streamIn:
		// stdin carried the prompt, or carries stream-json lines (their
		// answers are set up with the run).
	case stdinTTY && !oneShot:
		completer = newCompleter(w)
		keys, kerr := tui.LoadKeyBindings(config.ExpandHome(cfg.UI.Keybindings))
		if kerr != nil {
			warnFn(kerr.Error())
		}
		ti, terr := tui.NewTerminalInput(tui.TerminalOptions{
			HistoryFile: config.ExpandHome(cfg.UI.HistoryFile),
			HistorySize: cfg.UI.HistorySize,
			Completer:   completer,
			Vim:         cfg.UI.Editor == "vim",
			Keys:        &keys,
		})
		if terr != nil {
			warnFn(i18n.T("startup.line_editor", "error", terr.Error()))
			input = tui.NewLineReader(os.Stdin, os.Stdout)
		} else {
			defer ti.Close()
			input = ti
		}
	default:
		promptOut := io.Writer(os.Stdout)
		if !textMode {
			promptOut = os.Stderr // keep stdout pure JSON
		}
		input = tui.NewLineReader(os.Stdin, promptOut)
	}
	if input != nil {
		n := notifier(cfg, pretty)
		w.SetUI(n.Approving(tui.NewApprover(input, cfg.UI.DiffLines)), n.Asking(tui.NewUserPrompter(input)))
	}

	attachPrompt := ""
	if oneShot {
		attachPrompt = prompt
	}
	attached, err := w.LoadAttachments(o.images, attachPrompt, warnFn)
	if err != nil {
		return withCode(exitUsage, fmt.Errorf("--image %w", err))
	}

	sess, resumed, err := w.OpenSession(o.resume, o.cont)
	if err != nil {
		var re *api.ResumeError
		if errors.As(err, &re) {
			return withCode(exitUsage, err)
		}
		return err
	}
	if o.fork && resumed {
		if sess, err = w.ForkSession(ctx, 0); err != nil {
			return fmt.Errorf("--fork: %w", err)
		}
	}
	if o.name != "" {
		if sess, err = w.RenameSession(o.name); err != nil {
			return withCode(exitUsage, fmt.Errorf("--name: %w", err))
		}
	}

	if oneShot {
		if model := w.Model().Name; o.maxCostUSD > 0 && !hasPrice(cfg, model) {
			warnFn(i18n.T("startup.cost_unpriced", "model", model))
		}
		run := oneShotOptions{
			prompt: prompt, sessionID: sess.ID, format: o.outputFormat, maxTurns: o.maxTurns, plan: o.plan, aside: o.ask != "", send: askPrompt(o.ask),
			maxCostUSD: o.maxCostUSD, timeout: o.timeout, command: o.command,
			input: input, stdinTTY: stdinTTY && !stdinUsed && !streamIn, stdout: os.Stdout,
			markdown: pretty && cfg.UI.Markdown, spinner: pretty && cfg.UI.Spinner, width: terminalWidth(),
			usageLines: pretty, images: attached, theme: themeFor(cfg.UI.Theme), schema: schema,
		}
		if streamIn {
			return runStreamInput(ctx, w, run, os.Stdin)
		}
		return runOneShot(ctx, w, run)
	}

	if resumed && sess.Workspace != "" && sess.Workspace != w.Dir() {
		warnFn(i18n.T("resume.other_workspace_id", "id", sess.ID, "workspace", sess.Workspace))
	}
	banner := cfg.UI.Banner
	var recap func()
	if o.quiet {
		banner = tui.BannerOff
	}
	if resumed {
		if banner != tui.BannerOff {
			banner = tui.BannerCompact // then the recap (CLP-02)
		}
		msg := i18n.T("resume.starting", "id", sess.ID, "messages", i18n.N("session.messages", sess.MessageCount))
		if o.resume != "" && o.resume != "latest" && o.resume != sess.ID { // a snapshot name
			msg = i18n.T("snapshot.branched", "id", sess.ID, "name", o.resume, "messages", i18n.N("session.messages", sess.MessageCount))
		}
		recap = func() {
			fmt.Printf("%s%s%s\n", tui.Green, msg, tui.Reset)
			tui.PrintRecap(sess.Messages, 3)
			fmt.Println()
		}
	}
	return tui.RunREPL(ctx, &tui.App{
		Workspace:     w,
		Locales:       locales,
		Version:       version,
		Input:         input,
		Attachments:   attached,
		TerminalTitle: pretty && cfg.UI.TerminalTitle,
		DiffLines:     cfg.UI.DiffLines,
		Attached:      remote,
		ConfigDir:     o.global.config,
		Notify:        notifier(cfg, pretty),
		StatusLine:    statusLine(cfg, pretty),
		Banner:        banner,
		Width:         terminalWidth(),
		StateDir:      config.Dir(),
		AfterBanner:   recap,
		Follow:        follower(w, o.attachRun),
		FollowID:      o.attachRun,
		FirstPrompt:   prompt, // -i with a prompt: sent first (N26 cli-2#4)
		// /cd: the target opens as a workspace does at start (its
		// settings, the trust question, the service when it runs); the
		// REPL switches to it once the session has moved, and the old one
		// closes.
		Cd: func(ctx context.Context, dir string) (api.Backend, *i18n.Bundle, func(), error) {
			g := o.global
			g.dir = dir
			next, err := loadConfig(&g)
			if err != nil {
				return nil, nil, nil, err
			}
			nb, loc, _, err := openBackend(ctx, next, backendOptions{local: o.local, streaming: pretty, trustProject: o.global.trustProject, appendPrompt: appendPrompt, sessionDir: sessionDir, flags: &g, askTrust: askTrust(next.Tools.WorkspaceDir)}, warnFn)
			if err != nil {
				return nil, nil, nil, err
			}
			if input != nil {
				n := notifier(next, pretty)
				nb.SetUI(n.Approving(tui.NewApprover(input, next.UI.DiffLines)), n.Asking(tui.NewUserPrompter(input)))
			}
			return nb, loc, func() {
				w, cfg = nb, next // what closes at exit, and prices the rest
				if completer != nil {
					completer.SetWorkspace(nb.Dir())
				}
			}, nil
		},
		Printer: tui.PrinterOptions{
			Out: os.Stdout, Markdown: pretty && cfg.UI.Markdown, Theme: themeFor(cfg.UI.Theme),
			Width: terminalWidth(), Spinner: pretty && cfg.UI.Spinner,
		},
	})
}

// bgRefused are the run flags a background run can't carry: it runs with
// the workspace's settings in the shared service, so a rule, mode, model or
// agent given for the run would be dropped (N26 cli-2#1, BGA-60).
var bgRefused = []string{
	"agent", "model", "agency", "effort", "permission-mode", "allow", "deny",
	"trust-project", "trust-workspace", "add-dir", "plugin-dir",
	"append-system-prompt", "append-system-prompt-file", "json-schema",
	"name", "fork", "no-session-persistence", "input-format",
}

// bgRefusedFlags names the flags in bgRefused that fs was given.
func bgRefusedFlags(fs *pflag.FlagSet) []string {
	var names []string
	for _, name := range bgRefused {
		if f := fs.Lookup(name); f != nil && f.Changed {
			names = append(names, "--"+name)
		}
	}
	return names
}

// resolvePrompt returns the prompt from -p, arguments, or stdin. stdin is
// read when -p is "-" or when it is piped and no prompt was given.
func resolvePrompt(flag string, args []string, stdinTTY, interactive bool, stdin io.Reader) (prompt string, stdinUsed bool, err error) {
	switch {
	case flag == "-" || (flag == "" && !stdinTTY && !interactive):
		data, err := io.ReadAll(io.LimitReader(stdin, 10<<20))
		if err != nil {
			return "", false, fmt.Errorf("read prompt from stdin: %w", err)
		}
		piped := strings.TrimSpace(string(data))
		// Arguments frame the piped content: `git diff | blitz review this`.
		switch {
		case len(args) > 0 && piped != "":
			prompt = strings.Join(args, " ") + "\n\n" + piped
		case len(args) > 0:
			prompt = strings.Join(args, " ")
		default:
			prompt = piped
		}
		if prompt == "" {
			// stdin is consumed, so there is nothing left to drive a REPL.
			return "", true, withCode(exitUsage, errors.New("no prompt: stdin was empty (use -i for an interactive session)"))
		}
		return prompt, true, nil
	case flag != "":
		if len(args) > 0 {
			return "", false, withCode(exitUsage, errors.New("give the prompt either with -p or as arguments, not both"))
		}
		return flag, false, nil
	default:
		return strings.Join(args, " "), false, nil
	}
}

// newCompleter completes the REPL's command tree (spec_067_cli_parity
// CLP-10, CLP-11), asking w for what the arguments can be.
func newCompleter(w api.Backend) *tui.Completer {
	c := tui.NewCompleter(w.Dir())
	c.Mentions(func() []string { // @db:shop, @db:shop/top_customers (DAT-45)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conns, _ := w.DataConnections(ctx)
		return tui.DataMentions(conns)
	})
	c.Custom(func() []string { // as they are now, not as they were at start-up
		var names []string
		for _, cmd := range w.ListCommands() {
			names = append(names, cmd.Name)
		}
		return names
	})
	c.Source(tui.SrcAgents, func() []string {
		var names []string
		for _, a := range w.ListAgents() {
			names = append(names, a.Name)
		}
		return names
	})
	c.Source(tui.SrcPinned, func() []string {
		var names []string
		for _, a := range w.ListAgents() {
			if a.PinnedModel != "" {
				names = append(names, a.Name)
			}
		}
		return names
	})
	c.Source(tui.SrcModels, func() []string { // every provider's (spec_061_models)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		names := []string{w.Model().Name} // in use, whatever the providers list
		for _, a := range w.ListAgents() {
			if a.PinnedModel != "" {
				names = append(names, a.PinnedModel)
			}
		}
		list, err := w.ListModels(ctx, false)
		if err != nil {
			return names
		}
		for _, p := range list.Providers {
			for _, m := range p.Models {
				if p.Provider == list.DefaultProvider {
					names = append(names, m.ID)
				}
				names = append(names, p.Provider+"/"+m.ID)
			}
		}
		return names
	})
	// Models in use (the main one and any agent's) and those with settings.
	c.Source(tui.SrcModelSettings, func() []string {
		names := []string{w.Model().Name}
		for _, a := range w.ListAgents() {
			if a.PinnedModel != "" {
				names = append(names, a.PinnedModel)
			}
		}
		for m := range w.AllModelSettings() {
			names = append(names, m)
		}
		return names
	})
	c.Source(tui.SrcLocales, func() []string {
		var tags []string
		list, _ := w.AvailableLocales()
		for _, m := range list {
			tags = append(tags, m.Tag)
		}
		return tags
	})
	c.Source(tui.SrcStyles, func() []string {
		var names []string
		for _, st := range w.ListStyles() {
			names = append(names, st.Name)
		}
		return names
	})
	c.Source(tui.SrcPersonalities, func() []string {
		var names []string
		for _, p := range w.ListPersonalities() {
			names = append(names, p.Name)
		}
		return names
	})
	c.Source(tui.SrcSkills, func() []string {
		var names []string
		for _, sk := range w.ListSkills() {
			names = append(names, sk.Name)
		}
		return names
	})
	// Implements: CLI-07, PLG-54
	c.PluginCommands(func() map[string][]string {
		out := map[string][]string{}
		for _, p := range w.Plugins() {
			var cmds []string
			if p.CLI != nil {
				for _, sub := range p.CLI.Commands {
					cmds = append(cmds, sub.Name)
				}
			}
			out[p.Name] = cmds
		}
		return out
	})
	c.Source(tui.SrcTasks, func() []string {
		var ids []string
		for _, t := range w.ListTasks() {
			ids = append(ids, t.ID)
		}
		return ids
	})
	c.Source(tui.SrcProcesses, func() []string {
		var ids []string
		if p := w.Processes(); p != nil {
			for _, r := range p.Running() {
				ids = append(ids, strconv.Itoa(r.ID))
			}
		}
		return ids
	})
	c.Source(tui.SrcSessions, func() []string {
		var ids []string
		if list, err := w.ListSessions(false); err == nil {
			for i, s := range list {
				if i == 20 {
					break
				}
				ids = append(ids, s.ID)
			}
		}
		if all, err := w.ListSessions(true); err == nil {
			for _, s := range all {
				if s.Snapshot != "" {
					ids = append(ids, s.Snapshot)
				}
			}
		}
		return ids
	})
	return c
}

// notifier is how the REPL tells you a long turn ended or waits
// (ui.notify_after, ui.notify); only on a terminal.
func notifier(cfg *config.Config, terminal bool) tui.Notifier {
	if !terminal {
		return tui.Notifier{Mode: "off"}
	}
	mode, _ := tui.ParseNotifyMode(cfg.UI.Notify)
	return tui.Notifier{After: time.Duration(cfg.UI.NotifyAfter) * time.Second, Mode: mode}
}

// statusLine is ui.status_line on a terminal ("" elsewhere).
func statusLine(cfg *config.Config, terminal bool) string {
	if !terminal {
		return ""
	}
	return cfg.UI.StatusLine
}

// follower follows the background run id through w, attached to the
// service (blitz attach); nil without one.
func follower(w api.Backend, id string) func(context.Context, func(api.Event)) (api.TurnResult, error) {
	r, ok := w.(interface {
		FollowBackground(context.Context, string, func(api.Event)) (api.TurnResult, error)
	})
	if id == "" || !ok {
		return nil
	}
	return func(ctx context.Context, on func(api.Event)) (api.TurnResult, error) {
		return r.FollowBackground(ctx, id, on)
	}
}

// modelErrorText is why the model is unavailable, as the service reports
// it (already short and safe), on one line, with any configured
// credential masked all the same.
func modelErrorText(err error, cfg *config.Config) string {
	msg, _, _ := strings.Cut(err.Error(), "\n")
	return observability.SecretRedactor(cfg).String(msg)
}

// hasPrice reports whether Blitz knows model's price (for --max-cost-usd).
func hasPrice(cfg *config.Config, model string) bool {
	_, ok := config.PriceFor(cfg.Pricing, model)
	return ok
}

// startLog opens the diagnostic log and makes it slog's default; the
// returned func closes it. The CLI exports no telemetry: the service,
// which runs the turns, does.
func startLog(cfg *config.Config, warn func(string)) func() {
	logger, f, err := observability.OpenLog(cfg.Log, observability.SecretRedactor(cfg))
	if err != nil {
		warn("diagnostic log disabled: " + err.Error())
		logger, f, _ = observability.OpenLog(config.LogConfig{Level: "off"}, observability.SecretRedactor(cfg))
	}
	slog.SetDefault(logger)
	slog.Info("start", "version", version, "socket", socket.DefaultSocket())
	return func() { f.Close() }
}

// themeFor is the Markdown style to render with: notty, without colour,
// when colour is off (NO_COLOR, --color=never; CLP-03).
func themeFor(theme string) string {
	if !tui.ColorOn() {
		return "notty"
	}
	return theme
}

// askPrompt is what blitz help sends the model for a question ("" for none).
func askPrompt(question string) string {
	if question == "" {
		return ""
	}
	return tui.HelpPrompt(question)
}

// newHelpCommand is blitz help: a command's help, or, for words that name
// no command, Blitz's answer to them from its docs (spec_067_cli_parity
// CLP-22), or the docs' and commands' matches without a model (CLP-23).
func newHelpCommand(root *cobra.Command, o *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "help [command | question]",
		Short: "Help about any command, or ask Blitz how to do something",
		Long: "With a command, its help. With a question, Blitz answers it from its docs using your model, in a session kept nowhere; " +
			"without a model set up, it shows the docs' sections and the commands that match.",
		Example: "  blitz help mcp add\n  blitz help \"how do I add an MCP server that needs a token?\"",
		ValidArgsFunction: func(c *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			cmd, _, err := root.Find(args)
			if err != nil {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			var names []string
			for _, sub := range cmd.Commands() {
				if sub.IsAvailableCommand() && strings.HasPrefix(sub.Name(), toComplete) {
					names = append(names, sub.Name())
				}
			}
			return names, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 0 {
				return root.Help()
			}
			if target, rest, err := root.Find(args); err == nil && target != root && len(rest) == 0 {
				return target.Help()
			}
			o.ask = strings.Join(args, " ")
			o.noPersist = true // the question's session is kept nowhere
			err := runRoot(c, o, []string{"? " + o.ask})
			if err != nil && exitCodeFor(err) != exitUsage { // the model failed: the docs answer (CLP-23)
				tui.AnswerOffline(c.OutOrStdout(), o.ask, i18n.T("ask.model_failed", "error", tui.FirstLine(err.Error())))
				return nil
			}
			return err
		},
	}
}

// rpcPrefix is how a gRPC status reads in an error's text.
var rpcPrefix = regexp.MustCompile(`rpc error: code = \w+ desc = `)

// errorText is what the person reads for err (spec_067_cli_parity
// CLP-24): the service's own message, without the RPC's code ("not_found:
// …", "rpc error: code = …"), which BLITZ_DEBUG=1 keeps, with the rest of
// the chain.
func errorText(err error, debug bool) string {
	if debug {
		return err.Error()
	}
	var ce *connect.Error
	if errors.As(err, &ce) && ce.Message() != "" {
		text := err.Error()
		if i := strings.Index(text, ce.Error()); i > 0 { // what wraps it, then its message
			return text[:i] + ce.Message()
		}
		return ce.Message()
	}
	return rpcPrefix.ReplaceAllString(err.Error(), "")
}
