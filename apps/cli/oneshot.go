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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"

	"github.com/retail-cortex/blitz/apps/cli/internal/tui"
	"github.com/retail-cortex/blitz/pkg/images"
	"golang.org/x/term"
)

// Output formats for non-interactive runs (.agents/specs/006 CLI-04).
const (
	formatText       = "text"
	formatJSON       = "json"        // one result object at the end
	formatStreamJSON = "stream-json" // one JSON object per event, then the result
)

type usageJSON struct {
	InputTokens  int64 `json:"input_tokens"`
	CachedTokens int64 `json:"cached_input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	ModelCalls   int   `json:"model_calls"`
}

type toolCallJSON struct {
	Name   string         `json:"name"`
	Args   map[string]any `json:"args,omitempty"`
	Result map[string]any `json:"result,omitempty"`
}

// runResult is the final JSON object for json and stream-json output.
type runResult struct {
	Type       string         `json:"type"`
	SessionID  string         `json:"session_id"`
	Result     string         `json:"result"`
	IsError    bool           `json:"is_error"`
	Error      string         `json:"error,omitempty"`
	ExitCode   int            `json:"exit_code"`
	DurationMs int64          `json:"duration_ms"`
	Usage      usageJSON      `json:"usage"`
	CostUSD    *float64       `json:"cost_usd,omitempty"`
	ToolCalls  []toolCallJSON `json:"tool_calls,omitempty"`
	// Structured is the answer as JSON valid against --json-schema.
	Structured json.RawMessage `json:"structured_result,omitempty"`
}

type oneShotOptions struct {
	prompt     string
	sessionID  string
	format     string
	maxTurns   int
	command    bool          // prompt is a slash command (blitz init: /setup)
	maxCostUSD float64       // --max-cost-usd (0: unlimited)
	timeout    time.Duration // --timeout (0: unlimited)
	plan       bool          // --plan: read-only tools, answer with a plan
	aside      bool          // blitz help's question: recorded nowhere, read-only tools
	// send, when set, goes to the model instead of prompt (blitz help: the
	// docs and the question, the prompt being the question).
	send       string
	input      tui.Input
	stdinTTY   bool
	stdout     io.Writer
	markdown   bool
	spinner    bool
	width      int
	usageLines bool
	images     []*images.Image
	theme      string // Markdown theme
	// schema is --json-schema: the answer must be JSON valid against it.
	schema *answerSchema
	// keepGoing means more turns follow (stream-json input), so background
	// processes are left for the last.
	keepGoing bool
}

// runOneShot executes a single prompt and exits. Background processes are
// never left behind: the user is asked (text mode on a terminal) or they are
// killed.
func runOneShot(ctx context.Context, w api.Backend, o oneShotOptions) error {
	start := time.Now()
	out := o.stdout
	sid := o.sessionID

	var handler func(api.Event)
	var printer *tui.Printer
	var calls []toolCallJSON
	var enc *json.Encoder
	switch o.format {
	case formatText:
		printer = tui.NewPrinter(tui.PrinterOptions{Out: out, Markdown: o.markdown, Theme: o.theme, Width: o.width, Spinner: o.spinner})
		handler = printer.Handle
	case formatStreamJSON:
		enc = json.NewEncoder(out)
		handler = streamJSONHandler(enc)
	default:
		handler = collectHandler(&calls)
	}
	send := o.send
	if o.schema != nil {
		send = o.prompt + o.schema.instruction()
	}
	turn, runErr := w.Run(ctx, sid, api.Turn{
		Text: o.prompt, Prompt: send, Command: o.command, Plan: o.plan, Aside: o.aside, Images: o.images, MaxTurns: o.maxTurns, MaxCostUSD: o.maxCostUSD, Timeout: o.timeout,
		OnAccepted: func() {
			if printer != nil {
				printer.Begin()
			}
			if enc != nil {
				_ = enc.Encode(map[string]any{"type": "session", "session_id": sid, "model": w.Model().Name, "agent": w.ActiveAgent().Name})
			}
		},
	}, handler)
	var blocked *api.BlockedError
	if errors.As(runErr, &blocked) {
		runErr = withCode(exitBlocked, runErr)
	} else if printer != nil {
		printer.End()
		fmt.Fprintln(out)
	}
	if ctx.Err() != nil && runErr != nil && !api.IsLimit(runErr) {
		runErr = withCode(exitInterrupted, runErr)
	}
	var structured json.RawMessage
	if o.schema != nil && runErr == nil {
		var serr error
		if structured, serr = o.schema.check(turn.Output); serr != nil {
			// Once more, with what was wrong.
			if printer != nil {
				printer.Begin()
			}
			retry, err := api.TurnResult{}, error(nil)
			maxTurns, maxCost, timeout, lerr := retryLimits(o, turn, time.Since(start))
			if lerr != nil {
				err = lerr
			} else {
				retry, err = w.Run(ctx, sid, api.Turn{
					Text:   "(json-schema) the answer again, valid against the schema",
					Prompt: "Your final answer isn't valid against the JSON schema: " + serr.Error() + "\nAnswer again with only the JSON value." + o.schema.instruction(),
					Plan:   o.plan, MaxTurns: maxTurns, MaxCostUSD: maxCost, Timeout: timeout,
				}, handler)
			}
			if printer != nil {
				printer.End()
				fmt.Fprintln(out)
			}
			if err == nil {
				turn.Output = retry.Output
				structured, serr = o.schema.check(retry.Output)
			}
			switch {
			case err != nil:
				runErr = err
			case serr != nil:
				runErr = withCode(exitFailure, fmt.Errorf("the answer isn't valid against --json-schema: %w", serr))
			}
		}
	}

	usage, _ := w.SessionUsage() // sid is the active session
	if o.format == formatText {
		if o.usageLines {
			if line := tui.UsageLine(api.Usage{}, usage); line != "" {
				fmt.Fprintf(os.Stderr, "%s%s%s\n", tui.Dim, line, tui.Reset)
			}
		}
	} else {
		res := runResult{
			Type: "result", SessionID: sid, Result: turn.Output,
			DurationMs: time.Since(start).Milliseconds(),
			Usage:      usageJSON{InputTokens: usage.Input, CachedTokens: usage.Cached, OutputTokens: usage.Output, ModelCalls: usage.Calls},
			ToolCalls:  calls,
			Structured: structured,
		}
		if usage.Priced && usage.Calls > 0 {
			cost := usage.CostUSD
			res.CostUSD = &cost
		}
		if runErr != nil {
			res.IsError, res.Error = true, runErr.Error()
		}
		res.ExitCode = exitCodeFor(runErr)
		_ = json.NewEncoder(out).Encode(res)
	}
	if !o.keepGoing {
		endRun(ctx, w, o)
	}
	return runErr
}

// endRun deals with background processes and tasks the run leaves: asked
// about on a terminal in text mode, else stopped.
func endRun(ctx context.Context, w api.Backend, o oneShotOptions) {
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	tui.ConfirmExit(context.Background(), o.input, w.Processes(), interrupts, tui.ExitPrompt{
		CanPrompt: o.format == formatText && ctx.Err() == nil && o.stdinTTY && o.input != nil,
		Tasks:     w,
	})
}

// streamJSONHandler writes one JSON line per event (spec_020_cli CLI-21):
// text, tool calls and results, and (CLI-21a) Blitz's notices, workflow
// steps and the agent's task list, each a type of its own with every key
// always present, so a reader that knows only the first three skips them.
func streamJSONHandler(enc *json.Encoder) func(api.Event) {
	return func(ev api.Event) {
		switch {
		case ev.Text != nil && !ev.Text.Thought:
			_ = enc.Encode(map[string]any{"type": "text", "text": ev.Text.Text, "partial": ev.Text.Partial, "author": ev.Author})
		case ev.ToolCall != nil && !ev.ToolCall.Partial: // a streamed call's final event repeats its chunk
			_ = enc.Encode(map[string]any{"type": "tool_call", "name": ev.ToolCall.Name, "args": ev.ToolCall.Args})
		case ev.ToolResult != nil:
			_ = enc.Encode(map[string]any{"type": "tool_result", "name": ev.ToolResult.Name, "result": ev.ToolResult.Result})
		}
		if f := ev.File; f != nil {
			_ = enc.Encode(map[string]any{"type": "file", "name": f.Name, "mime_type": f.MIME, "path": f.Path, "uri": f.URI, "author": ev.Author})
		}
		if n := ev.Notice; n != nil {
			_ = enc.Encode(map[string]any{"type": "notice", "text": n.Text, "error": n.Error, "transient": n.Transient, "author": ev.Author})
		}
		if st := ev.Step; st != nil {
			_ = enc.Encode(map[string]any{"type": "workflow_step", "workflow": st.Workflow, "id": st.ID, "title": st.Title, "step_type": st.Type,
				"index": st.Index, "count": st.Count, "status": st.Status, "output": st.Output, "error": st.Error, "run": st.Run})
		}
		if ev.Tasks != nil {
			tasks := make([]map[string]string, len(ev.Tasks))
			for i, t := range ev.Tasks {
				tasks[i] = map[string]string{"content": t.Content, "status": t.Status}
			}
			_ = enc.Encode(map[string]any{"type": "tasks", "tasks": tasks, "author": ev.Author})
		}
	}
}

// collectHandler gathers tool calls for json output.
func collectHandler(calls *[]toolCallJSON) func(api.Event) {
	pending := map[string]int{}
	return func(ev api.Event) {
		switch {
		case ev.ToolCall != nil && !ev.ToolCall.Partial:
			pending[ev.ToolCall.ID+ev.ToolCall.Name] = len(*calls)
			*calls = append(*calls, toolCallJSON{Name: ev.ToolCall.Name, Args: ev.ToolCall.Args})
		case ev.ToolResult != nil:
			if i, ok := pending[ev.ToolResult.ID+ev.ToolResult.Name]; ok {
				(*calls)[i].Result = ev.ToolResult.Result
			}
		}
	}
}

// stdoutIsTerminal reports whether standard output is a terminal (a
// variable for tests).
var stdoutIsTerminal = func() bool { return term.IsTerminal(int(os.Stdout.Fd())) }

func terminalWidth() int {
	if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil {
		return w
	}
	return 100
}

// retryLimits are the run's limits left for the --json-schema retry: the
// first turn's model calls, cost and time count against --max-turns,
// --max-cost-usd and --timeout, so the two turns together keep to them
// (N26 cli-2#7). A limit already used up is its limit error (exit 3).
func retryLimits(o oneShotOptions, first api.TurnResult, elapsed time.Duration) (maxTurns int, maxCost float64, timeout time.Duration, err error) {
	if o.maxTurns > 0 {
		if maxTurns = o.maxTurns - (first.After.Calls - first.Before.Calls); maxTurns <= 0 {
			return 0, 0, 0, fmt.Errorf("%w (%d)", api.ErrMaxTurns, o.maxTurns)
		}
	}
	if o.maxCostUSD > 0 {
		if maxCost = o.maxCostUSD - (first.After.CostUSD - first.Before.CostUSD); maxCost <= 0 {
			return 0, 0, 0, fmt.Errorf("%w ($%.2f)", api.ErrCostLimit, o.maxCostUSD)
		}
	}
	if o.timeout > 0 {
		if timeout = o.timeout - elapsed; timeout <= 0 {
			return 0, 0, 0, fmt.Errorf("%w (%s)", api.ErrTimeLimit, o.timeout)
		}
	}
	return maxTurns, maxCost, timeout, nil
}
