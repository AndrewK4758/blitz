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

package bridge

import (
	"context"
	"fmt"
	"strings"

	"connectrpc.com/connect"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// ModeOption describes a Blitz permission mode exposed as an ACP session mode
// (Implements: ACP-07).
type ModeOption struct {
	ID          string
	Name        string
	Description string
}

// ModelOption describes an available LLM model selectable via session config
// options (Implements: ACP-07).
type ModelOption struct {
	ID            string
	Name          string
	Provider      string
	ContextWindow int64
}

// EffortOption describes a reasoning effort level selectable via thought_level
// (Implements: ACP-07).
type EffortOption struct {
	ID          string
	Name        string
	Description string
}

// SessionOptions captures the active and available permission modes, models,
// and reasoning effort levels for a session (Implements: ACP-03, ACP-07).
type SessionOptions struct {
	CurrentMode   string
	Modes         []ModeOption
	CurrentModel  string
	Models        []ModelOption
	CurrentEffort string
	Efforts       []EffortOption
	ContextWindow int64
}

var defaultModeOptions = []ModeOption{
	{ID: "default", Name: "Default", Description: "Ask before modifying files or running shell commands"},
	{ID: "accept-edits", Name: "Accept Edits", Description: "Allow file edits automatically; ask before running commands"},
	{ID: "auto", Name: "Auto", Description: "Review actions with a model reviewer before prompting"},
	{ID: "plan", Name: "Plan", Description: "Read-only planning mode; block mutating tools"},
	{ID: "dont-ask", Name: "Don't Ask", Description: "Deny actions that would require prompting without asking"},
	{ID: "bypass", Name: "Bypass", Description: "Run sandboxed actions without prompting"},
}

var defaultEffortOptions = []EffortOption{
	{ID: "auto", Name: "Auto", Description: "Use the model's default reasoning effort"},
	{ID: "minimal", Name: "Minimal", Description: "Minimal reasoning effort"},
	{ID: "low", Name: "Low", Description: "Low reasoning effort"},
	{ID: "medium", Name: "Medium", Description: "Balanced reasoning effort"},
	{ID: "high", Name: "High", Description: "High reasoning effort"},
	{ID: "xhigh", Name: "Extra High", Description: "Extra-high reasoning effort"},
	{ID: "max", Name: "Max", Description: "Maximum reasoning effort"},
}

// SessionOptions returns the current and available permission modes, models,
// and reasoning effort levels for sessionID in cwd (Implements: ACP-03, ACP-07).
func (c *Core) SessionOptions(ctx context.Context, sessionID, cwd string) (SessionOptions, error) {
	if c == nil {
		return SessionOptions{}, ErrInvalidParams
	}
	dir, err := c.resolveCwd(cwd)
	if err != nil {
		return SessionOptions{}, err
	}
	opts := SessionOptions{
		CurrentMode:   "default",
		Modes:         append([]ModeOption(nil), defaultModeOptions...),
		CurrentEffort: "auto",
		Efforts:       append([]EffortOption(nil), defaultEffortOptions...),
	}

	settingsResp, err := c.clients.Workspaces.GetSettings(ctx, connect.NewRequest(&pb.GetSettingsRequest{
		Workspace: dir,
	}))
	if err != nil {
		return opts, fmt.Errorf("get settings: %w", err)
	}
	st := settingsResp.Msg
	if mode := strings.TrimSpace(st.GetPermissionMode()); mode != "" {
		opts.CurrentMode = mode
	}
	if effort := strings.TrimSpace(st.GetEffort()); effort != "" {
		opts.CurrentEffort = effort
	}

	currentModel := c.currentSessionModel(sessionID, st.GetProvider(), st.GetModel())
	opts.CurrentModel = currentModel

	models, ctxWindow := c.listModelOptions(ctx, dir, currentModel)
	opts.Models = models
	opts.ContextWindow = ctxWindow
	return opts, nil
}

// SetConfigOption updates one session configuration option ("mode", "model", or
// "thought_level") in blitzd and returns the refreshed SessionOptions
// (Implements: ACP-07).
func (c *Core) SetConfigOption(ctx context.Context, sessionID, configID, value string) (SessionOptions, error) {
	if c == nil {
		return SessionOptions{}, ErrInvalidParams
	}
	sessionID = strings.TrimSpace(sessionID)
	configID = strings.TrimSpace(configID)
	value = strings.TrimSpace(value)
	if sessionID == "" || configID == "" || value == "" {
		return SessionOptions{}, fmt.Errorf("%w: sessionId, configId, and value are required", ErrInvalidParams)
	}
	dir, err := c.sessionCwd(sessionID)
	if err != nil {
		return SessionOptions{}, err
	}
	if err := c.applyConfigOption(ctx, dir, sessionID, configID, value); err != nil {
		return SessionOptions{}, err
	}
	return c.SessionOptions(ctx, sessionID, dir)
}

func (c *Core) applyConfigOption(ctx context.Context, dir, sessionID, configID, value string) error {
	switch configID {
	case "mode":
		return c.setModeOption(ctx, dir, value)
	case "model":
		return c.setModelOption(ctx, dir, sessionID, value)
	case "thought_level":
		return c.setThoughtOption(ctx, dir, value)
	default:
		return fmt.Errorf("%w: unknown config option %q", ErrInvalidParams, configID)
	}
}

func (c *Core) setModeOption(ctx context.Context, dir, value string) error {
	if _, err := c.clients.Workspaces.SetPermissionMode(ctx, connect.NewRequest(&pb.SetPermissionModeRequest{
		Workspace: dir,
		Mode:      value,
	})); err != nil {
		return fmt.Errorf("set permission mode %q: %w", value, err)
	}
	return nil
}

func (c *Core) setModelOption(ctx context.Context, dir, sessionID, value string) error {
	if _, err := c.clients.Sessions.SetSessionModel(ctx, connect.NewRequest(&pb.SetSessionModelRequest{
		Workspace: dir,
		SessionId: sessionID,
		Model:     value,
	})); err != nil {
		if isSessionNotFound(err) {
			return fmt.Errorf("%w: %s", ErrSessionNotFound, sessionID)
		}
		return fmt.Errorf("set session model %q: %w", value, err)
	}
	c.trackSession(sessionID, dir, value)
	return nil
}

func (c *Core) setThoughtOption(ctx context.Context, dir, value string) error {
	if _, err := c.clients.Workspaces.SetSetting(ctx, connect.NewRequest(&pb.SetSettingRequest{
		Workspace: dir,
		Key:       "effort",
		Value:     value,
	})); err != nil {
		return fmt.Errorf("set reasoning effort %q: %w", value, err)
	}
	return nil
}

func (c *Core) currentSessionModel(sessionID, provider, modelName string) string {
	c.mu.Lock()
	st := c.sessions[sessionID]
	var override string
	if st != nil {
		override = st.model
	}
	c.mu.Unlock()
	if override != "" {
		return override
	}
	return formatModelRef(provider, modelName)
}

func formatModelRef(provider, modelName string) string {
	provider = strings.TrimSpace(provider)
	modelName = strings.TrimSpace(modelName)
	if modelName == "" {
		return ""
	}
	if strings.Contains(modelName, "/") || provider == "" {
		return modelName
	}
	return provider + "/" + modelName
}

func (c *Core) listModelOptions(ctx context.Context, dir, currentModel string) ([]ModelOption, int64) {
	var out []ModelOption
	var ctxWindow int64
	seen := make(map[string]bool)

	if c.clients.Config != nil {
		resp, err := c.clients.Config.ListModels(ctx, connect.NewRequest(&pb.ListModelsRequest{
			Workspace: dir,
			ChatOnly:  true,
			Menu:      true,
		}))
		if err == nil && resp.Msg != nil {
			for _, pm := range resp.Msg.GetProviders() {
				out, ctxWindow = appendProviderModels(pm, currentModel, seen, out, ctxWindow)
			}
		}
	}

	if currentModel != "" && !seen[currentModel] {
		out = append([]ModelOption{{ID: currentModel, Name: currentModel}}, out...)
	}
	return out, ctxWindow
}

func appendProviderModels(pm *pb.ProviderModels, currentModel string, seen map[string]bool, out []ModelOption, ctxWindow int64) ([]ModelOption, int64) {
	if pm == nil {
		return out, ctxWindow
	}
	prov := pm.GetProvider()
	if len(pm.GetModels()) > 0 {
		return appendListedModels(prov, pm.GetModels(), currentModel, seen, out, ctxWindow)
	}
	return appendModelIDs(prov, pm.GetIds(), seen, out), ctxWindow
}

func appendListedModels(prov string, listed []*pb.ListedModel, currentModel string, seen map[string]bool, out []ModelOption, ctxWindow int64) ([]ModelOption, int64) {
	for _, lm := range listed {
		if lm == nil || lm.GetId() == "" {
			continue
		}
		id := formatModelRef(prov, lm.GetId())
		if seen[id] {
			continue
		}
		seen[id] = true
		name := firstNonEmpty(lm.GetDisplayName(), id)
		cw := int64(lm.GetCapabilities().GetContext())
		out = append(out, ModelOption{ID: id, Name: name, Provider: prov, ContextWindow: cw})
		if id == currentModel && cw > 0 {
			ctxWindow = cw
		}
	}
	return out, ctxWindow
}

func appendModelIDs(prov string, ids []string, seen map[string]bool, out []ModelOption) []ModelOption {
	for _, rawID := range ids {
		if rawID == "" {
			continue
		}
		id := formatModelRef(prov, rawID)
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, ModelOption{ID: id, Name: id, Provider: prov})
	}
	return out
}
