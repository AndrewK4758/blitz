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

package tui

import (
	"context"
	"fmt"
	"strconv"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/i18n"
)

// cmdOptimize shows or changes the conversation's prompt and context
// optimizer (/optimize; .agents/specs/008 OPT-09), warning when it turns
// on that it is experimental (OPT-10).
func cmdOptimize(ctx context.Context, args []string, app *App) {
	cur, ok := app.Workspace.ActiveSession()
	if !ok {
		fmt.Printf("%s%s%s\n", Yellow, i18n.T("optimize.no_session"), Reset)
		return
	}
	o, err := app.Workspace.SessionOptimizer(ctx, cur.ID)
	if err != nil {
		fmt.Printf("%s✗ %s%s\n", Red, i18n.T("optimize.failed", "error", safe(err.Error())), Reset)
		return
	}
	was := o.Enabled
	next, changed, valid := parseOptimize(args, o)
	if !valid {
		fmt.Printf("%s%s%s\n", Yellow, i18n.T("optimize.usage"), Reset)
		return
	}
	color := ""
	if changed {
		if o, err = app.Workspace.SetSessionOptimizer(ctx, cur.ID, next); err != nil {
			fmt.Printf("%s✗ %s%s\n", Red, i18n.T("optimize.failed", "error", safe(err.Error())), Reset)
			return
		}
		color = Green
	}
	fmt.Printf("%s%s%s\n", color, optimizerStatus(o), Reset)
	if changed && o.Enabled && !was {
		// Turning it on changes what the agent reads: say so at once.
		fmt.Printf("%s%s%s\n", Yellow, i18n.T("optimize.experimental"), Reset)
	}
}

// parseOptimize is o as /optimize's args change it, whether they change
// anything, and whether they are valid: on, off, coding or general (which
// also turn it on), tokens N, filler on|off, and status (nothing).
func parseOptimize(args []string, o api.OptimizerSettings) (api.OptimizerSettings, bool, bool) {
	next := o
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "status":
		case "on":
			next.Enabled = true
		case "off":
			next.Enabled = false
		case "coding", "general":
			next.Enabled, next.Mode = true, args[i]
		case "tokens":
			if i+1 >= len(args) {
				return o, false, false
			}
			n, err := strconv.Atoi(args[i+1])
			if err != nil || n <= 0 {
				return o, false, false
			}
			next.MaxToolTokens = n
			i++
		case "filler":
			if i+1 >= len(args) || (args[i+1] != "on" && args[i+1] != "off") {
				return o, false, false
			}
			next.StripFiller = args[i+1] == "on"
			i++
		default:
			return o, false, false
		}
	}
	return next, next != o, true
}

// optimizerStatus is o in one line.
func optimizerStatus(o api.OptimizerSettings) string {
	onOff := func(b bool) string {
		if b {
			return i18n.T("optimize.on")
		}
		return i18n.T("optimize.off")
	}
	return i18n.T("optimize.status", "state", onOff(o.Enabled), "mode", o.Mode, "tokens", strconv.Itoa(o.MaxToolTokens), "filler", onOff(o.StripFiller))
}
