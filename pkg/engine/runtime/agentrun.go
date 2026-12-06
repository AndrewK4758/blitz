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

package runtime

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/engine/agents"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
)

// agentRun gives a sub-agent's run its agent's own permission mode and
// model-call budget, from its frontmatter (spec_032_background_agents
// BGA-50), within the calling run's budget. A mode looser than the workspace's applies only to built-in
// agents, the user's own, and a trusted project's; bypass also needs the
// OS sandbox. Otherwise the workspace's mode stays, and the log says why.
func (e *Engine) agentRun(ctx context.Context, spec *agents.AgentSpec) context.Context {
	// The mode as written may be an alias (acceptEdits, bypassPermissions):
	// rank and apply its canonical form, so one can't slip past the checks.
	m, err := api.ParsePermissionMode(spec.PermissionMode)
	if err != nil {
		slog.WarnContext(ctx, "agent permission_mode not applied", "agent", spec.Name, "error", err)
		m = ""
	}
	if spec.PermissionMode != "" && m != "" {
		current := e.toolReg.Hooks().Mode()
		switch {
		case api.Looser(m, current) && !e.mayLoosen(spec):
			slog.WarnContext(ctx, "agent permission_mode not applied: a project's agent can't loosen the mode until the project is trusted", "agent", spec.Name, "mode", m)
		case m == api.ModeBypass && !e.toolReg.ShellSandbox().Active():
			slog.WarnContext(ctx, "agent permission_mode not applied: bypass needs the OS sandbox", "agent", spec.Name)
		case m == api.ModeUnsafe:
			// Only the person chooses to run outside the sandbox (APR-14e).
			slog.WarnContext(ctx, "agent permission_mode not applied: unsafe is the person's choice alone", "agent", spec.Name)
		case m == api.ModePlan:
			ctx = tools.WithPlanGate(ctx, tools.NewPlanGate(true))
		default:
			ctx = tools.WithMode(ctx, m)
		}
	}
	// Every sub-agent gets its own child runState so failure counters,
	// escalation flags, and file-write tracking stay isolated from the
	// caller while still counting turns toward the caller's budget.
	st := stateFrom(ctx)
	own := st.child(spec.MaxTurns)
	own.parent = st
	ctx = context.WithValue(ctx, runStateKey{}, own)
	return ctx
}

// mayLoosen reports whether spec may run in a looser mode than the
// workspace's: it isn't the project's, or the project is trusted.
func (e *Engine) mayLoosen(spec *agents.AgentSpec) bool {
	if spec.Path == "" || e.projectTrusted {
		return true
	}
	ws := e.cfg.Tools.WorkspaceDir
	if ws == "" {
		return true
	}
	rel, err := filepath.Rel(ws, spec.Path)
	return err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
