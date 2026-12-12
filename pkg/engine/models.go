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

package engine

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/retail-cortex/blitz/pkg/observability"
)

// Agents, models, pins, model settings and settings. Operations return data
// and typed errors, never text for the user: front ends word and localise
// the results.

// ListAgents returns every agent, in registry order.
func (w *Workspace) ListAgents() []api.AgentInfo {
	w.RefreshAgents(context.Background())
	var out []api.AgentInfo
	for _, a := range w.agents.List() {
		out = append(out, w.agentInfo(a.Name))
	}
	return out
}

// ActiveAgent describes the agent that answers prompts.
func (w *Workspace) ActiveAgent() api.AgentInfo { return w.agentInfo(w.engine.ActiveAgent()) }

// SetAgent makes name the active agent.
func (w *Workspace) SetAgent(ctx context.Context, name string) (api.AgentInfo, error) {
	w.RefreshAgents(ctx)
	if err := w.engine.SetActiveAgent(ctx, name); err != nil {
		return api.AgentInfo{}, err
	}
	return w.agentInfo(name), nil
}

func (w *Workspace) agentInfo(name string) api.AgentInfo {
	info := api.AgentInfo{Name: name, Active: name == w.engine.ActiveAgent()}
	if spec, ok := w.agents.Get(name); ok {
		info.DisplayName, info.Description = spec.DisplayName, spec.Description
		info.OrgLock = w.settings().Org.LockOf(spec.Path)
	}
	if m, pinned := w.engine.AgentModel(name); pinned {
		info.PinnedModel = m
	}
	return info
}

// Model returns the model the active agent runs on.
func (w *Workspace) Model() api.ModelInfo {
	return api.ModelInfo{Name: w.engine.ModelName(), Provider: w.settings().LLM.Provider}
}

// SetModel switches every unpinned agent to ref (a name or "provider/model").
// It returns the active agent's pin when there is one, since that still
// decides what the active agent runs on.
func (w *Workspace) SetModel(ctx context.Context, ref string) (activePin string, err error) {
	llm, err := w.newModel(ctx, w.settings(), ref)
	if err == nil {
		err = w.engine.SetModel(ctx, llm)
	}
	if err != nil {
		return "", err
	}
	w.setSettings(func(c *config.Config) { c.Blitz.DefaultModel = ref })
	w.holdLocalAuto()
	if m, pinned := w.engine.AgentModel(w.engine.ActiveAgent()); pinned {
		return m, nil
	}
	return "", nil
}

// PinModel runs agent on ref from now on and saves the pin in the
// workspace's own settings (over any global pin).
func (w *Workspace) PinModel(ctx context.Context, agent, ref string) (api.PinResult, error) {
	if _, ok := w.agents.Get(agent); !ok {
		return api.PinResult{}, &api.UnknownAgentError{Name: agent}
	}
	llm, err := w.newModel(ctx, w.settings(), ref)
	if err == nil {
		err = w.engine.PinModel(ctx, agent, llm)
	}
	if err != nil {
		return api.PinResult{}, err
	}
	return api.PinResult{Agent: agent, Model: llm.Name(), Saved: w.saveAgentModel(agent, ref)}, nil
}

// Unpin returns agent to the configured model, or to its own default_model
// if it declares one, and removes the pin from the workspace's settings.
func (w *Workspace) Unpin(ctx context.Context, agent string) (api.PinResult, error) {
	spec, ok := w.agents.Get(agent)
	if !ok {
		return api.PinResult{}, &api.UnknownAgentError{Name: agent}
	}
	err := w.engine.Unpin(ctx, agent)
	if err == nil && spec.DefaultModel != "" {
		llm, merr := w.newModel(ctx, w.settings(), spec.DefaultModel)
		if err = merr; err == nil {
			err = w.engine.PinModel(ctx, agent, llm)
		}
	}
	if err != nil {
		return api.PinResult{}, err
	}
	m, _ := w.engine.AgentModel(agent)
	return api.PinResult{Agent: agent, Model: m, Saved: w.saveAgentModel(agent, "")}, nil
}

// saveAgentModel records (or with ref "" removes) a pin in the workspace's
// own settings, which overlay the global ones: a pin is the workspace's.
// Removing one the global settings also set records agent = "" there, so
// the global pin doesn't come back when the workspace next opens.
func (w *Workspace) saveAgentModel(agent, ref string) api.Saved {
	w.setSettings(func(c *config.Config) {
		// A new map: a copy taken by settings shares the old one.
		pins := maps.Clone(c.AgentModels)
		if pins == nil {
			pins = map[string]string{}
		}
		pins[agent] = ref // "" is "not pinned here"
		c.AgentModels = pins
	})
	dir := config.WorkspaceSettingsDir("", w.Dir())
	if ref != "" {
		path, err := config.SaveAgentModel(dir, agent, ref)
		return api.Saved{Path: path, Err: err}
	}
	global, err := config.Load("")
	if err != nil {
		// Unknown whether a global pin needs masking: unpinning blind could
		// let it come back at the next open.
		return api.Saved{Err: fmt.Errorf("reading the global settings: %w", err)}
	}
	masking := global.AgentModels[agent] != ""
	path, err := config.UnpinAgentModel(dir, agent, masking)
	return api.Saved{Path: path, Err: err}
}

// AllModelSettings returns every model's settings, by model name.
func (w *Workspace) AllModelSettings() map[string]config.ModelSettings {
	return w.engine.AllModelSettings()
}

// ModelSettings returns ref's settings ("provider/" optional).
func (w *Workspace) ModelSettings(ref string) (api.ModelSettingsInfo, error) {
	provider, name := runtime.ParseModelRef(ref, w.cfg.LLM.Provider)
	if strings.Contains(ref, "=") || name == "" {
		return api.ModelSettingsInfo{}, api.ErrBadModelRef
	}
	return api.ModelSettingsInfo{
		Model: name, Provider: provider, Settings: w.engine.ModelSettings(name),
		GlobalTemperature: w.cfg.Blitz.Temperature, GlobalMaxTokens: w.cfg.Blitz.MaxTokens,
	}, nil
}

// UpdateModelSettings applies changes to ref's settings (reset clears them
// all first). They apply from the next model call and are saved in the
// config file, under the key it already uses for the model if any.
func (w *Workspace) UpdateModelSettings(ref string, reset bool, changes []api.Setting) (api.ModelSettingsChange, error) {
	info, err := w.ModelSettings(ref)
	if err != nil {
		return api.ModelSettingsChange{}, err
	}
	s := info.Settings
	if reset {
		s = config.ModelSettings{}
	}
	for _, c := range changes {
		if err := s.Set(strings.TrimSpace(c.Key), c.Value); err != nil {
			return api.ModelSettingsChange{}, &api.InvalidSettingError{Err: err}
		}
	}
	w.engine.SetModelSettings(info.Model, s)
	info.Settings = s
	out := api.ModelSettingsChange{ModelSettingsInfo: info}
	for _, key := range config.ModelSettingKeys {
		if _, set := s.Get(key); set && !runtime.SettingApplies(info.Provider, info.Model, key, s) {
			out.Unsupported = append(out.Unsupported, key)
		}
	}
	path, err := config.SaveModelSettings(config.ConfigDir(""), settingsKey(w.cfg, info.Model), s)
	out.Saved = api.Saved{Path: path, Err: err}
	return out, nil
}

// settingsKey returns the [model_settings] key the config file already uses
// for model name, e.g. a hand-written "openai/gpt-5", so a change edits that
// table instead of adding a second one; otherwise name itself.
func settingsKey(cfg *config.Config, name string) string {
	if _, ok := cfg.ModelSettings[name]; ok {
		return name
	}
	for _, key := range slices.Sorted(maps.Keys(cfg.ModelSettings)) {
		if _, n := runtime.ParseModelRef(key, ""); n == name {
			return key
		}
	}
	return name
}

// Settings returns the current settings.
func (w *Workspace) Settings() api.Settings {
	return api.Settings{
		Agency: w.cfg.Blitz.AgencyLevel,
		Model:  w.Model(), Agent: w.engine.ActiveAgent(), Locale: w.replyIn().Tag().String(),
		PermissionMode: string(w.tools.Hooks().Mode()),
		ModeNote:       w.modeNote(),
		Effort:         w.engine.Effort(),
		Style:          w.styleName(),
		SpeechModel:    w.cfg.Audio.Model,
		SpeechError:    errText(w.tools.SpeakerErr()),
		ImageModel:     w.cfg.Images.Model,
		ImageError:     errText(w.tools.PainterErr()),
		ReadOnly:       w.files().ReadOnly(),
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// SetPermissionMode changes which actions run without asking, for every
// session of the workspace, and returns the mode's canonical name. Bypass
// needs the OS sandbox (ErrBypassNeedsSandbox). Auto, while a local model
// would review its own actions, is default instead (APR-14c): the name
// returned says so, and Settings' ModeNote why.
func (w *Workspace) SetPermissionMode(mode string) (string, error) {
	m, err := api.ParsePermissionMode(mode)
	if err != nil {
		return "", err
	}
	// The agent acts only while it works here: a switch to unsafe then
	// could be its own (a command reaching the service), never the
	// person's (APR-14e).
	if m == api.ModeUnsafe && w.tools.Hooks().Mode() != api.ModeUnsafe && w.agentAtWork() {
		return "", api.ErrUnsafeWhileAgentWorks
	}
	if err := w.tools.SetPermissionMode(m); err != nil {
		return "", err
	}
	w.autoHeld.Store(false) // the person's choice from here on
	w.holdLocalAuto()
	return string(w.tools.Hooks().Mode()), nil
}

// Set changes a setting for this session ("agency" or "agency_level") and
// returns the key in canonical form. The agents' instructions embed it, so
// they are rebuilt.
func (w *Workspace) Set(ctx context.Context, key, value string) (string, error) {
	key = strings.ToLower(strings.TrimSpace(key))
	switch key {
	case "effort", "reasoning_effort":
		v := strings.ToLower(strings.TrimSpace(value))
		if v == "" || v == "auto" || v == "default" {
			w.engine.SetEffort("")
			return "effort", nil
		}
		effort, err := config.ParseEffort(v)
		if err != nil {
			return "effort", &api.InvalidSettingError{Err: err}
		}
		w.engine.SetEffort(effort)
		return "effort", nil
	case "style", "output_style":
		return "style", w.setStyle(ctx, value)
	case "personality":
		return "personality", w.setPersonality(ctx, value)
	case "agency", "agency_level":
		switch strings.ToLower(value) {
		case "low", "medium", "high", "extreme":
		default:
			return key, api.ErrInvalidAgency
		}
		w.setSettings(func(c *config.Config) { c.Blitz.AgencyLevel = strings.ToLower(value) })
		w.engine.SetAgency(strings.ToLower(value))
	default:
		return key, &api.UnknownSettingError{Key: key}
	}
	return key, w.engine.Rebuild(ctx)
}

// ReloadProviders applies the provider settings (keys, endpoints, provider)
// of cfg, a fresh load of this workspace's settings, and rebuilds the model:
// a key set in the settings takes effect without reopening the workspace.
// It returns why the model still can't be built, if it can't.
func (w *Workspace) ReloadProviders(ctx context.Context, cfg *config.Config) error {
	observability.RememberSecrets(cfg) // a key set in Settings is masked in the process's log and telemetry too
	w.setSettings(func(c *config.Config) {
		c.LLM = cfg.LLM
		c.Blitz.DefaultModel = cfg.Blitz.DefaultModel
		c.Audio = cfg.Audio
		c.Images.Model = cfg.Images.Model
		c.Health = cfg.Health         // the dashboard's judge and schedule, set from it
		c.Harness = cfg.Harness       // and the reflector's
		c.Enterprise = cfg.Enterprise // the organization whose models these are
	})
	w.setupSpeaker(ctx, func(string) {}) // before the rebuild, which lists generate_audio once there's a speaker
	w.setupPainter(ctx, func(string) {}) // and generate_image once there's a painter
	w.setupUploader(ctx, func(string) {})
	w.modelsMu.Lock()
	w.models = nil // the providers may have changed (MOD-04)
	w.modelsMu.Unlock()
	err := w.rebuildModels(ctx)
	w.refreshGatewayModels()
	w.holdLocalAuto()
	return err
}

// RetryModel builds the models again when the configured one couldn't be
// built: what it lacked may have appeared since, above all a sign-in made
// outside Blitz (gcloud's Application Default Credentials, an `ant auth
// login` profile), which no settings change announces. It does nothing
// while the model works.
func (w *Workspace) RetryModel(ctx context.Context) error {
	if w.ModelErr() == nil {
		return nil
	}
	return w.rebuildModels(ctx)
}

// rebuildModels builds the configured model, and each agent's pinned one,
// with the providers' current settings, recording whether the configured
// one works. A pin that can't be built keeps the model it had.
func (w *Workspace) rebuildModels(ctx context.Context) error {
	w.rebuildMu.Lock()
	defer w.rebuildMu.Unlock()
	llm, err := w.newModel(ctx, w.settings(), "")
	if err == nil {
		err = w.engine.SetModel(ctx, llm)
	} else {
		// Not the previous model, which the settings no longer describe.
		w.engine.SetModel(ctx, unavailable(w.cfg, err))
	}
	w.modelMu.Lock()
	w.modelErr = err
	w.modelMu.Unlock()
	w.agentRefs = agentModelRefs(w.settings(), w.agents, func(string) {})
	for agent, ref := range w.agentRefs {
		pin, perr := w.newModel(ctx, w.settings(), ref)
		if perr == nil {
			perr = w.engine.PinModel(ctx, agent, pin)
		}
		if perr != nil {
			slog.WarnContext(ctx, "pinned model unavailable", "agent", agent, "model", ref, "error", perr)
		}
	}
	return err
}

// modelsFresh is how long a model list is kept (spec_061_models MOD-04).
const modelsFresh = 10 * time.Minute

// listModels is runtime.ListModels; a variable so tests needn't reach the
// providers.
var listModels = runtime.ListModels

// ListModels is every chat model of every provider the workspace's
// settings set up, grouped by provider (spec_061_models MOD-01..06), kept
// for modelsFresh unless refresh.
func (w *Workspace) ListModels(ctx context.Context, refresh bool) (api.ModelList, error) {
	w.modelsMu.Lock()
	if !refresh && w.models != nil && time.Now().Before(w.modelsUntil) {
		l := *w.models
		w.modelsMu.Unlock()
		return l, nil
	}
	w.modelsMu.Unlock()
	cfg := w.settings()
	listed := runtime.ChatModels(listModels(ctx, cfg))
	out := api.ModelList{DefaultProvider: strings.ToLower(cfg.LLM.Provider), NotSetUp: runtime.NotSetUp(cfg, listed)}
	listed = runtime.MenuModels(cfg, listed, cfg.ModelName()) // what the menus list (MOD-44)
	if cfg.Enterprise.URL != "" {
		out.DefaultProvider = "enterprise"
	}
	fresh := modelsFresh
	for _, pm := range listed {
		p := api.ProviderModels{Provider: pm.Provider, Note: pm.Note}
		if pm.Err != nil {
			p.Error, fresh = pm.Err.Error(), time.Minute // a key may be added meanwhile
		}
		for _, m := range pm.Models {
			lm := api.ListedModel{ID: m.ID, DisplayName: m.DisplayName, Default: m.Default}
			if m.Price != nil {
				lm.HasPrice, lm.InputPerMTok, lm.OutputPerMTok = true, m.Price.InputPerMTok, m.Price.OutputPerMTok
			}
			if c := m.Caps; c != nil {
				lm.Tools, lm.Images, lm.Thinking, lm.Context = c.Tools, c.Images, c.Thinking, c.Context
			}
			p.Models = append(p.Models, lm)
		}
		out.Providers = append(out.Providers, p)
	}
	w.modelsMu.Lock()
	w.models, w.modelsUntil = &out, time.Now().Add(fresh)
	w.modelsMu.Unlock()
	if out.DefaultProvider == "api" || out.DefaultProvider == "enterprise" {
		var ids []string
		for _, p := range out.Providers {
			if strings.EqualFold(p.Provider, out.DefaultProvider) {
				for _, m := range p.Models {
					if m.ID != "" {
						ids = append(ids, m.ID)
					}
				}
			}
		}
		if len(ids) > 0 {
			w.setListedModels(ids)
		}
	}
	return out, nil
}

// listedModelIDs returns a snapshot of cached gateway model IDs (api or
// enterprise) for complexity-tier auto-matching (Implements: TIER-04, TIER-11).
func (w *Workspace) listedModelIDs() []string {
	w.listedMu.RLock()
	defer w.listedMu.RUnlock()
	if len(w.listedModels) == 0 {
		return nil
	}
	return slices.Clone(w.listedModels)
}

func (w *Workspace) setListedModels(ids []string) {
	w.listedMu.Lock()
	w.listedModels = slices.Clone(ids)
	w.listedMu.Unlock()
}

// refreshGatewayModels seeds cached gateway model IDs from config and, when
// api or enterprise is the active provider, asynchronously fetches the
// gateway's model list so ResolveTierRef can auto-match tiers without
// blocking startup or turns (Implements: TIER-04, TIER-11).
func (w *Workspace) refreshGatewayModels() {
	cfg := w.settings()
	if cfg == nil {
		return
	}
	prov := ""
	switch {
	case cfg.Enterprise.URL != "":
		prov = "enterprise"
	case strings.EqualFold(cfg.LLM.Provider, "api"):
		prov = "api"
		w.setListedModels(cfg.LLM.API.Models)
		if strings.EqualFold(strings.TrimSpace(cfg.LLM.API.ModelsPath), config.NoModelsList) {
			return
		}
	default:
		w.setListedModels(nil)
		return
	}
	if w.bgCtx == nil || w.bgCtx.Err() != nil {
		return
	}
	w.bg.Go("refresh-gateway-models", func() {
		rctx, cancel := context.WithTimeout(w.bgCtx, 10*time.Second)
		defer cancel()
		listed := runtime.ChatModels(listModels(rctx, cfg, prov))
		var ids []string
		for _, pm := range listed {
			if !strings.EqualFold(pm.Provider, prov) {
				continue
			}
			for _, m := range pm.Models {
				if m.ID != "" {
					ids = append(ids, m.ID)
				}
			}
		}
		if len(ids) > 0 {
			w.setListedModels(ids)
		}
	})
}

// agentAtWork reports whether the agent is acting in the workspace: a
// turn, a background task, or a background process it started.
func (w *Workspace) agentAtWork() bool {
	if w.Busy() || len(w.RunningProcesses()) > 0 {
		return true
	}
	return slices.ContainsFunc(w.engine.ListTasks(nil), api.TaskInfo.Active)
}
