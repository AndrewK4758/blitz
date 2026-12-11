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

package server

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"connectrpc.com/connect"
	"github.com/BurntSushi/toml"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/retail-cortex/blitz/pkg/i18n"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// configService implements ConfigService over pkg/config: the settings
// files and the keychain. Changes reload the open workspaces they touch.
type configService struct{ s *Server }

// WithConfigDir is the settings directory the service loads from ("" for
// the usual one, ~/.blitz), as the --config flag.
func WithConfigDir(dir string) Option { return func(s *Server) { s.configDir = dir } }

// scope checks a request's scope: "" (global) or an absolute directory,
// returned canonical.
func scope(workspace string) (string, error) {
	if workspace == "" {
		return "", nil
	}
	dir, err := canonical(workspace)
	if err != nil {
		return "", apiError(connect.CodeInvalidArgument, "INVALID_WORKSPACE", err, "workspace", workspace)
	}
	return dir, nil
}

// invalid is err as a request the service can't take, with no reason of
// its own: INVALID_ARGUMENT.
func invalid(err error) error {
	if err == nil {
		return nil
	}
	return apiError(connect.CodeInvalidArgument, "INVALID_ARGUMENT", err)
}

var keySources = map[config.KeySource]pb.KeySource{
	config.KeyNone:        pb.KeySource_KEY_SOURCE_NONE,
	config.KeyKeychain:    pb.KeySource_KEY_SOURCE_KEYCHAIN,
	config.KeyPlain:       pb.KeySource_KEY_SOURCE_PLAIN,
	config.KeyObfuscated:  pb.KeySource_KEY_SOURCE_OBFUSCATED,
	config.KeyEnvironment: pb.KeySource_KEY_SOURCE_ENVIRONMENT,
	config.KeyInherited:   pb.KeySource_KEY_SOURCE_INHERITED,
}

func (h configService) DescribeConfig(_ context.Context, r req[pb.DescribeConfigRequest]) (*connect.Response[pb.DescribeConfigResponse], error) {
	dir, err := scope(r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	info, err := config.Describe(h.s.configDir, dir)
	if err != nil {
		return nil, invalid(err)
	}
	res := &pb.DescribeConfigResponse{Path: info.Path, Provider: info.Provider, DefaultModel: info.DefaultModel, SecretStore: info.SecretStore, Models: info.Models, ActiveProviders: info.Active}
	for _, p := range slices.Sorted(maps.Keys(info.MenuModels)) {
		res.MenuModels = append(res.MenuModels, &pb.ProviderModelList{Provider: p, Models: info.MenuModels[p]})
	}
	for _, p := range info.Providers {
		res.Providers = append(res.Providers, &pb.ProviderConfig{
			Name: p.Name, KeySource: keySources[p.KeySource], KeyMissing: p.KeyMissing, BaseUrl: p.BaseURL, Model: p.Model,
			Auth: p.Auth, ProjectId: p.ProjectID, Location: p.Location, Profile: p.Profile,
		})
	}
	res.Api = apiSettingsToProto(info.API)
	return ok(res)
}

// apiSettingsToProto is the api provider's settings for DescribeConfig;
// config.Describe has already withheld the header values.
func apiSettingsToProto(a config.APIProviderInfo) *pb.ApiProviderSettings {
	out := &pb.ApiProviderSettings{BaseUrl: a.BaseURL, TokenScript: a.TokenScript, TokenScriptLanguage: a.TokenScriptLanguage, ModelsPath: a.ModelsPath, Apis: a.APIs, Paths: a.Paths}
	for _, h := range a.Headers {
		out.Headers = append(out.Headers, &pb.ApiHeader{Name: h.Name, Value: h.Value, HasValue: h.HasValue})
	}
	for _, h := range a.ModelsHeaders {
		out.ModelsHeaders = append(out.ModelsHeaders, &pb.ApiHeader{Name: h.Name, Value: h.Value, HasValue: h.HasValue})
	}
	return out
}

// apiSettingsFromProto is the api provider's settings SetProvider saves.
func apiSettingsFromProto(a *pb.ApiProviderSettings) *config.APIProviderSettings {
	out := &config.APIProviderSettings{BaseURL: a.BaseUrl, TokenScript: a.TokenScript, TokenScriptLanguage: a.TokenScriptLanguage, ModelsPath: a.ModelsPath, APIs: a.Apis, Paths: a.Paths}
	for _, h := range a.Headers {
		out.Headers = append(out.Headers, config.APIHeader{Name: h.Name, Value: h.Value})
	}
	for _, h := range a.ModelsHeaders {
		out.ModelsHeaders = append(out.ModelsHeaders, config.APIHeader{Name: h.Name, Value: h.Value})
	}
	return out
}

// changed reloads the open workspaces a change in scope dir touches (all of
// them for the global settings) and reports the scope's model error, and
// what any of them couldn't take up (spec_021 SVC-55b).
func (h configService) changed(ctx context.Context, dir, path string) *pb.ConfigChange {
	change := &pb.ConfigChange{Path: path}
	h.s.models.forget() // keys or providers may differ now
	if dir == "" {
		if cfg, err := config.Load(h.s.configDir); err == nil && !cfg.Voice.Enabled {
			h.s.endVoices() // off at once (spec_063_voice VOX-02)
		}
	}
	h.s.mu.Lock()
	var ws []*workspace
	for d, w := range h.s.workspaces {
		if dir == "" || d == dir {
			ws = append(ws, w)
		}
	}
	h.s.mu.Unlock()
	problem := func(w *workspace, what string, err error) {
		slog.Warn(what, "workspace", w.Dir(), "error", err)
		change.Problems = append(change.Problems, fmt.Sprintf("%s: %s: %v", w.Dir(), what, err))
	}
	for _, w := range ws {
		cfg, err := config.LoadWorkspace(h.s.configDir, w.Dir())
		if err != nil {
			problem(w, "settings not loaded", err)
		} else {
			// Rules first: a model error mustn't hide a rule change.
			if perr := w.ReloadPermissions(cfg); perr != nil {
				problem(w, "permission rules not reloaded", perr)
			}
			w.ReloadSearch(cfg)
			w.ReloadPersonality(ctx, cfg)
			w.ReloadWorkerPolicy(cfg)
			if merr := w.ReloadMCP(ctx, cfg); merr != nil {
				problem(w, "MCP servers not reloaded", merr)
			}
			err = w.ReloadProviders(ctx, cfg)
		}
		if dir != "" && err != nil {
			change.ModelError = err.Error()
		}
	}
	slices.Sort(change.Problems)
	return change
}

func (h configService) SetApiKey(ctx context.Context, r req[pb.SetApiKeyRequest]) (*connect.Response[pb.SetApiKeyResponse], error) {
	dir, err := scope(r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	path, err := config.SetAPIKey(h.s.configDir, dir, r.Msg.Provider, r.Msg.Key)
	if err != nil {
		return nil, invalid(err)
	}
	return ok(&pb.SetApiKeyResponse{Change: h.changed(ctx, dir, path)})
}

func (h configService) RemoveApiKey(ctx context.Context, r req[pb.RemoveApiKeyRequest]) (*connect.Response[pb.RemoveApiKeyResponse], error) {
	dir, err := scope(r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	path, err := config.RemoveAPIKey(h.s.configDir, dir, r.Msg.Provider)
	if err != nil {
		return nil, invalid(err)
	}
	return ok(&pb.RemoveApiKeyResponse{Change: h.changed(ctx, dir, path)})
}

func (h configService) SecureApiKey(ctx context.Context, r req[pb.SecureApiKeyRequest]) (*connect.Response[pb.SecureApiKeyResponse], error) {
	dir, err := scope(r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	path, err := config.SecureAPIKey(h.s.configDir, dir, r.Msg.Provider)
	if err != nil {
		return nil, invalid(err)
	}
	return ok(&pb.SecureApiKeyResponse{Change: h.changed(ctx, dir, path)})
}

func (h configService) SetConfigValue(ctx context.Context, r req[pb.SetConfigValueRequest]) (*connect.Response[pb.SetConfigValueResponse], error) {
	dir, err := scope(r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	path, err := config.SetValue(h.s.configDir, dir, r.Msg.Key, r.Msg.Value)
	if err != nil {
		return nil, invalid(err)
	}
	return ok(&pb.SetConfigValueResponse{Change: h.changed(ctx, dir, path)})
}

func (h configService) SetProvider(ctx context.Context, r req[pb.SetProviderRequest]) (*connect.Response[pb.SetProviderResponse], error) {
	dir, err := scope(r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	choice := config.ProviderChoice{Provider: r.Msg.Provider, Model: r.Msg.DefaultModel, Key: r.Msg.Key, KeepDefault: r.Msg.KeepDefault}
	if a := r.Msg.Auth; a != nil {
		choice.Auth = &config.ProviderAuth{Method: a.Method, ProjectID: a.ProjectId, Location: a.Location, Profile: a.Profile}
	}
	if a := r.Msg.Api; a != nil {
		choice.API = apiSettingsFromProto(a)
	}
	path, err := config.SetProvider(h.s.configDir, dir, choice)
	if err != nil {
		return nil, invalid(err)
	}
	if choice.KeepDefault { // set up is active, where the scope lists the active ones (MOD-40)
		if info, err := config.Describe(h.s.configDir, dir); err == nil && len(info.Active) > 0 && !slices.Contains(info.Active, choice.Provider) {
			if path, err = config.SetValue(h.s.configDir, dir, "llm.providers", strings.Join(append(info.Active, choice.Provider), ",")); err != nil {
				return nil, invalid(err)
			}
		}
	}
	return ok(&pb.SetProviderResponse{Change: h.changed(ctx, dir, path)})
}

func entries(p config.PermissionsConfig) []*pb.PermissionEntry {
	var out []*pb.PermissionEntry
	for _, e := range []struct {
		effect string
		rules  []string
	}{{"deny", p.Deny}, {"ask", p.Ask}, {"allow", p.Allow}} {
		for _, r := range e.rules {
			out = append(out, &pb.PermissionEntry{Effect: e.effect, Rule: r})
		}
	}
	return out
}

func (h configService) DescribePermissions(_ context.Context, r req[pb.DescribePermissionsRequest]) (*connect.Response[pb.DescribePermissionsResponse], error) {
	dir, err := scope(r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	own, path, err := config.ScopePermissions(h.s.configDir, dir)
	if err != nil {
		return nil, invalid(err)
	}
	effective := own
	res := &pb.DescribePermissionsResponse{Path: path, Rules: entries(own), ReadOnlyCommands: config.ReadOnlyCommands, ReadOnlyGuards: config.ReadOnlyGuardLabels}
	if own.ReadOnlyDefaults != nil {
		res.ReadOnlyDefaults = map[bool]string{true: "on", false: "off"}[*own.ReadOnlyDefaults]
	}
	if dir != "" {
		global, _, err := config.ScopePermissions(h.s.configDir, "")
		if err != nil {
			return nil, invalid(err)
		}
		res.Inherited = entries(global)
		effective = global.Merge(own)
	}
	res.ReadOnlyDefaultsOn = effective.DefaultsOn()
	return ok(res)
}

func (h configService) AddPermission(ctx context.Context, r req[pb.AddPermissionRequest]) (*connect.Response[pb.AddPermissionResponse], error) {
	dir, err := scope(r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	path, rule, err := config.AddPermissionRule(h.s.configDir, dir, r.Msg.Effect, r.Msg.Rule)
	if err != nil {
		return nil, invalid(err)
	}
	return ok(&pb.AddPermissionResponse{Change: h.changed(ctx, dir, path), Rule: rule})
}

func (h configService) RemovePermission(ctx context.Context, r req[pb.RemovePermissionRequest]) (*connect.Response[pb.RemovePermissionResponse], error) {
	dir, err := scope(r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	path, n, err := config.RemovePermissionRuleFrom(h.s.configDir, dir, r.Msg.Rule, r.Msg.Effect)
	if err != nil {
		return nil, invalid(err)
	}
	return ok(&pb.RemovePermissionResponse{Change: h.changed(ctx, dir, path), Removed: int32(n)})
}

func (h configService) CheckPermission(_ context.Context, r req[pb.CheckPermissionRequest]) (*connect.Response[pb.CheckPermissionResponse], error) {
	c, err := tools.CheckPermissionRule(tools.Effect(r.Msg.Effect), r.Msg.Rule, r.Msg.Sample)
	if err != nil {
		return ok(&pb.CheckPermissionResponse{Error: err.Error()})
	}
	return ok(&pb.CheckPermissionResponse{Rule: c.Rule, Kind: c.Kind, Pattern: c.Pattern, Form: c.Form, Tested: c.Tested, Matches: c.Matches, Redirect: c.Redirect})
}

func (h configService) SetReadOnlyDefaults(ctx context.Context, r req[pb.SetReadOnlyDefaultsRequest]) (*connect.Response[pb.SetReadOnlyDefaultsResponse], error) {
	dir, err := scope(r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	var on *bool
	switch r.Msg.Value {
	case "on", "off":
		v := r.Msg.Value == "on"
		on = &v
	case "":
	default:
		return nil, invalid(fmt.Errorf("read_only_defaults %q: on, off or \"\"", r.Msg.Value))
	}
	path, err := config.SetReadOnlyDefaults(h.s.configDir, dir, on)
	if err != nil {
		return nil, invalid(err)
	}
	return ok(&pb.SetReadOnlyDefaultsResponse{Change: h.changed(ctx, dir, path)})
}

func (h configService) GetConfigFile(_ context.Context, r req[pb.GetConfigFileRequest]) (*connect.Response[pb.GetConfigFileResponse], error) {
	dir, err := scope(r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	path, text, err := config.ReadSettingsFile(h.s.configDir, dir)
	if err != nil {
		return nil, invalid(err)
	}
	return ok(&pb.GetConfigFileResponse{Path: path, Text: text})
}

func (h configService) SaveConfigFile(ctx context.Context, r req[pb.SaveConfigFileRequest]) (*connect.Response[pb.SaveConfigFileResponse], error) {
	dir, err := scope(r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	before := map[string][]config.ExternalDirState{}
	for _, w := range h.s.openWorkspacesForScope(dir) {
		if snap, err := config.SnapshotExternalDirs(h.s.configDir, w.Dir()); err == nil {
			before[w.Dir()] = snap
		}
	}
	path, warnings, err := config.WriteSettingsFile(h.s.configDir, dir, r.Msg.Text)
	if err != nil {
		return nil, invalid(err)
	}
	var busyProblems []string
	openByDir := map[string]*workspace{}
	for _, w := range h.s.openWorkspacesForScope(dir) {
		openByDir[w.Dir()] = w
	}
	for wsDir, prev := range before {
		afterEntries, aerr := config.EffectiveExternalDirs(h.s.configDir, wsDir)
		after := config.StatesFromEntries(afterEntries)
		w := openByDir[wsDir]
		_, runtimeNonCLI := h.s.collectRuntimeExternalStates(wsDir, w, afterEntries)
		if aerr == nil && config.ExternalDirsEqual(prev, after) && config.ExternalDirsEqual(after, runtimeNonCLI) {
			continue
		}
		if aerr == nil && config.ExternalMountsEqual(prev, after) && config.ExternalMountsEqual(after, runtimeNonCLI) {
			if w != nil {
				needsReopen, rerr := w.ReloadExternalContext(ctx)
				if rerr == nil && !needsReopen {
					continue
				}
				if rerr != nil {
					busyProblems = append(busyProblems, fmt.Sprintf("%s: external directory changes require reopening the workspace when idle (%v)", wsDir, rerr))
					continue
				}
				busyProblems = append(busyProblems, fmt.Sprintf("%s: external directory changes require reopening the workspace when idle", wsDir))
				continue
			}
		}
		if cerr := h.s.closeWorkspace(wsDir); cerr != nil {
			busyProblems = append(busyProblems, fmt.Sprintf("%s: external directory changes require reopening the workspace when idle (%v)", wsDir, cerr))
		}
	}
	change := h.changed(ctx, dir, path)
	if len(busyProblems) > 0 {
		change.Problems = append(change.Problems, busyProblems...)
		slices.Sort(change.Problems)
	}
	return ok(&pb.SaveConfigFileResponse{Change: change, Warnings: warnings})
}

func (h configService) CheckConfigFile(_ context.Context, r req[pb.CheckConfigFileRequest]) (*connect.Response[pb.CheckConfigFileResponse], error) {
	var out []*pb.ConfigProblem
	for _, p := range config.CheckSettings(r.Msg.Text) {
		out = append(out, &pb.ConfigProblem{Line: int32(p.Line), Column: int32(p.Col), Error: p.Error, Message: p.Message})
	}
	return ok(&pb.CheckConfigFileResponse{Problems: out})
}

func (h configService) GetSettingsReference(context.Context, req[pb.GetSettingsReferenceRequest]) (*connect.Response[pb.GetSettingsReferenceResponse], error) {
	var out []*pb.SettingInfo
	for _, s := range config.Reference() {
		out = append(out, &pb.SettingInfo{Key: s.Key, Type: s.Type, Default: s.Default, Doc: s.Doc})
	}
	return ok(&pb.GetSettingsReferenceResponse{Settings: out})
}

// userCatalogLimit bounds a user catalog sent to the page, and
// userCatalogs how many are.
const (
	userCatalogLimit = 1 << 20
	userCatalogs     = 20
)

// GetInterfaceLanguage gives the desktop app the terminal's language
// setting and the user's catalogs (BL-DSK-41).
func (h configService) GetInterfaceLanguage(_ context.Context, _ req[pb.GetInterfaceLanguageRequest]) (*connect.Response[pb.GetInterfaceLanguageResponse], error) {
	cfg, err := config.Load(h.s.configDir)
	if err != nil {
		return nil, invalid(err)
	}
	res := &pb.GetInterfaceLanguageResponse{}
	var set struct {
		UI struct {
			Locale *string `toml:"locale"`
		} `toml:"ui"`
	}
	if _, err := toml.DecodeFile(filepath.Join(config.ConfigDir(h.s.configDir), ".env.toml"), &set); err == nil && set.UI.Locale != nil {
		res.Locale = strings.TrimSpace(*set.UI.Locale)
	}
	dir := config.ExpandHome(cfg.UI.LocalesDir)
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		if len(res.Catalogs) == userCatalogs {
			break
		}
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil || len(data) > userCatalogLimit || i18n.CheckCatalog(data) != nil {
			continue // the terminal warns about it
		}
		res.Catalogs = append(res.Catalogs, string(data))
	}
	return ok(res)
}
