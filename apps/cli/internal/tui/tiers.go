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
	"strings"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/i18n"
)

// cmdTiers shows or changes the conversation's complexity-based model tiering
// settings (/tiers; .agents/specs/009 TIER-10).
func cmdTiers(ctx context.Context, args []string, app *App) {
	cur, ok := app.Workspace.ActiveSession()
	if !ok {
		fmt.Printf("%s%s%s\n", Yellow, i18n.T("tiers.no_session"), Reset)
		return
	}
	t, err := app.Workspace.SessionTiers(ctx, cur.ID)
	if err != nil {
		fmt.Printf("%s✗ %s%s\n", Red, i18n.T("tiers.failed", "error", safe(err.Error())), Reset)
		return
	}
	next, changed, valid := parseTiers(args, t)
	if !valid {
		fmt.Printf("%s%s%s\n", Yellow, i18n.T("tiers.usage"), Reset)
		return
	}
	color := ""
	if changed {
		if t, err = app.Workspace.SetSessionTiers(ctx, cur.ID, next); err != nil {
			fmt.Printf("%s✗ %s%s\n", Red, i18n.T("tiers.failed", "error", safe(err.Error())), Reset)
			return
		}
		color = Green
	}
	fmt.Printf("%s%s%s\n", color, tiersStatus(t), Reset)
}

// parseTiers applies /tiers args onto cur, reporting whether anything changed
// and whether the arguments were valid (Implements: TIER-10).
func parseTiers(args []string, cur api.TierSettings) (api.TierSettings, bool, bool) {
	next := cur
	clearOrValue := func(v string) string {
		switch strings.ToLower(v) {
		case "auto", "default", "clear":
			return ""
		default:
			return v
		}
	}
	for i := 0; i < len(args); i++ {
		switch strings.ToLower(args[i]) {
		case "status":
		case "on":
			next.Enabled = true
		case "off":
			next.Enabled = false
		case "lightweight":
			if i+1 >= len(args) {
				return cur, false, false
			}
			i++
			next.Lightweight = clearOrValue(args[i])
		case "mid":
			if i+1 >= len(args) {
				return cur, false, false
			}
			i++
			next.Mid = clearOrValue(args[i])
		case "frontier":
			if i+1 >= len(args) {
				return cur, false, false
			}
			i++
			next.Frontier = clearOrValue(args[i])
		case "escalate":
			if i+1 >= len(args) || (args[i+1] != "on" && args[i+1] != "off") {
				return cur, false, false
			}
			i++
			next.Escalate = args[i] == "on"
		case "compress":
			if i+1 >= len(args) || (args[i+1] != "on" && args[i+1] != "off") {
				return cur, false, false
			}
			i++
			next.EdgeCompress = args[i] == "on"
		case "verify":
			if i+1 >= len(args) || (args[i+1] != "on" && args[i+1] != "off") {
				return cur, false, false
			}
			i++
			next.VerifyDiff = args[i] == "on"
		case "effort":
			if i+1 >= len(args) || (args[i+1] != "on" && args[i+1] != "off") {
				return cur, false, false
			}
			i++
			next.DynamicEffort = args[i] == "on"
		default:
			return cur, false, false
		}
	}
	return next, next != cur, true
}

// tiersStatus formats t in one line (Implements: TIER-10, TIER-12).
func tiersStatus(t api.TierSettings) string {
	onOff := func(b bool) string {
		if b {
			return i18n.T("tiers.on")
		}
		return i18n.T("tiers.off")
	}
	modelOrAuto := func(m string) string {
		if m == "" {
			return i18n.T("tiers.auto")
		}
		return safe(m)
	}
	return i18n.T("tiers.status",
		"state", onOff(t.Enabled),
		"lightweight", modelOrAuto(t.Lightweight),
		"mid", modelOrAuto(t.Mid),
		"frontier", modelOrAuto(t.Frontier),
		"escalate", onOff(t.Escalate),
		"compress", onOff(t.EdgeCompress),
		"verify", onOff(t.VerifyDiff),
		"effort", onOff(t.DynamicEffort),
	)
}
