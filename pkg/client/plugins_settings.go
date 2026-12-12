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

package client

import (
	"context"
	"time"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/api"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// Global plugin management wrappers on Settings (ConfigService)
// (spec_033_plugins PLG-30..PLG-32, PLG-50..PLG-55; .agents/specs/005 SRV-09).
// Implements: SRV-09, PLG-50, PLG-52, PLG-53, PLG-54, PLG-55

// InstalledPlugin describes a globally installed plugin returned by ConfigService.
// Implements: SRV-09, PLG-55
type InstalledPlugin struct {
	Name            string
	Version         string
	Description     string
	Author          string
	Homepage        string
	Source          string
	Dir             string
	Hash            string
	Enabled         bool
	Installed       time.Time
	Trusted         bool
	HashChanged     bool
	HasSymlink      bool
	ReviewWrites    bool
	AllowAgentTools bool
	RunsCode        bool
	Skills          []string
	Commands        []string
	Agents          []string
	Hooks           []string
	MCPServers      []string
	Summary         []string
	CLI             *api.PluginCLI
	Problem         string
}

// PluginMarketplaceEntry describes one plugin offered by a marketplace index.
// Implements: SRV-09, PLG-55
type PluginMarketplaceEntry struct {
	Name        string
	Version     string
	Description string
	Source      string
	Hash        string
}

// PluginMarketplace describes a registered plugin marketplace.
// Implements: SRV-09, PLG-55
type PluginMarketplace struct {
	Name    string
	URL     string
	Plugins []PluginMarketplaceEntry
}

// InstalledPluginsList is returned by Settings.ListInstalledPlugins.
// Implements: SRV-09, PLG-55
type InstalledPluginsList struct {
	Plugins       []InstalledPlugin
	OrgPluginsOff bool
	Marketplaces  []PluginMarketplace
}

// InstallPluginOutcome is returned by Settings.InstallPlugin.
// Implements: SRV-09, PLG-55
type InstallPluginOutcome struct {
	NeedsConfirm  bool
	Review        *api.PluginReview
	Plugin        *InstalledPlugin
	OrgPluginsOff bool
}

// UpdatePluginsOutcome is returned by Settings.UpdatePlugins.
// Implements: SRV-09, PLG-55
type UpdatePluginsOutcome struct {
	Updated   []InstalledPlugin
	Available []api.PluginReview
	UpToDate  []string
	Problems  []string
}

// ListInstalledPlugins lists globally installed plugins, org policy state, and
// marketplaces (ConfigService.ListInstalledPlugins).
// Implements: SRV-09, PLG-55
func (s *Settings) ListInstalledPlugins(ctx context.Context) (*InstalledPluginsList, error) {
	res, err := s.c.ListInstalledPlugins(ctx, connect.NewRequest(&pb.ListInstalledPluginsRequest{}))
	if err != nil {
		return nil, fromAPI(err)
	}
	out := &InstalledPluginsList{
		Plugins:       make([]InstalledPlugin, 0, len(res.Msg.Plugins)),
		OrgPluginsOff: res.Msg.OrgPluginsOff,
		Marketplaces:  make([]PluginMarketplace, 0, len(res.Msg.Marketplaces)),
	}
	for _, p := range res.Msg.Plugins {
		out.Plugins = append(out.Plugins, installedPluginFromProto(p))
	}
	for _, m := range res.Msg.Marketplaces {
		out.Marketplaces = append(out.Marketplaces, marketplaceFromProto(m))
	}
	return out, nil
}

// InstallPlugin previews (confirm=false) or installs (confirm=true) a plugin
// from source (ConfigService.InstallPlugin).
// Implements: SRV-09, PLG-55
func (s *Settings) InstallPlugin(ctx context.Context, source string, confirm bool, expectedHash string) (*InstallPluginOutcome, error) {
	res, err := s.c.InstallPlugin(ctx, connect.NewRequest(&pb.InstallPluginRequest{
		Source:       source,
		Confirm:      confirm,
		ExpectedHash: expectedHash,
	}))
	if err != nil {
		return nil, fromAPI(err)
	}
	out := &InstallPluginOutcome{
		NeedsConfirm:  res.Msg.NeedsConfirm,
		Review:        pluginReviewFromProto(res.Msg.Review),
		OrgPluginsOff: res.Msg.OrgPluginsOff,
	}
	if res.Msg.Plugin != nil {
		p := installedPluginFromProto(res.Msg.Plugin)
		out.Plugin = &p
	}
	return out, nil
}

// UpdatePlugins previews (preview=true) or applies updates for all or named
// installed plugins (ConfigService.UpdatePlugins).
// Implements: SRV-09, PLG-55
func (s *Settings) UpdatePlugins(ctx context.Context, names []string, preview bool) (*UpdatePluginsOutcome, error) {
	res, err := s.c.UpdatePlugins(ctx, connect.NewRequest(&pb.UpdatePluginsRequest{
		Names:   names,
		Preview: preview,
	}))
	if err != nil {
		return nil, fromAPI(err)
	}
	out := &UpdatePluginsOutcome{
		Updated:   make([]InstalledPlugin, 0, len(res.Msg.Updated)),
		Available: make([]api.PluginReview, 0, len(res.Msg.Available)),
		UpToDate:  res.Msg.UpToDate,
		Problems:  res.Msg.Problems,
	}
	for _, p := range res.Msg.Updated {
		out.Updated = append(out.Updated, installedPluginFromProto(p))
	}
	for _, rev := range res.Msg.Available {
		if r := pluginReviewFromProto(rev); r != nil {
			out.Available = append(out.Available, *r)
		}
	}
	return out, nil
}

// SetPluginEnabled toggles an installed plugin globally
// (ConfigService.SetPluginEnabled).
// Implements: SRV-09, PLG-55
func (s *Settings) SetPluginEnabled(ctx context.Context, name string, enabled bool) (*InstalledPlugin, error) {
	res, err := s.c.SetPluginEnabled(ctx, connect.NewRequest(&pb.SetPluginEnabledRequest{
		Name:    name,
		Enabled: enabled,
	}))
	if err != nil {
		return nil, fromAPI(err)
	}
	p := installedPluginFromProto(res.Msg.Plugin)
	return &p, nil
}

// RemovePlugin removes an installed plugin and forgets its trust entry
// (ConfigService.RemovePlugin).
// Implements: SRV-09, PLG-55
func (s *Settings) RemovePlugin(ctx context.Context, name string) error {
	_, err := s.c.RemovePlugin(ctx, connect.NewRequest(&pb.RemovePluginRequest{Name: name}))
	return fromAPI(err)
}

// SetPluginPreferences updates per-plugin global review_writes and
// allow_agent_tools preferences (ConfigService.SetPluginPreferences).
// Implements: SRV-09, PLG-52, PLG-53, PLG-54, PLG-55
func (s *Settings) SetPluginPreferences(ctx context.Context, name string, reviewWrites, allowAgentTools *bool) (*InstalledPlugin, error) {
	res, err := s.c.SetPluginPreferences(ctx, connect.NewRequest(&pb.SetPluginPreferencesRequest{
		Name:            name,
		ReviewWrites:    reviewWrites,
		AllowAgentTools: allowAgentTools,
	}))
	if err != nil {
		return nil, fromAPI(err)
	}
	p := installedPluginFromProto(res.Msg.Plugin)
	return &p, nil
}

// GetPluginReview fetches the trust audit card for plugin name
// (ConfigService.GetPluginReview).
// Implements: SRV-09, PLG-52, PLG-55
func (s *Settings) GetPluginReview(ctx context.Context, name, workspace string) (*api.PluginReview, error) {
	res, err := s.c.GetPluginReview(ctx, connect.NewRequest(&pb.GetPluginReviewRequest{
		Name:      name,
		Workspace: workspace,
	}))
	if err != nil {
		return nil, fromAPI(err)
	}
	return pluginReviewFromProto(res.Msg.Review), nil
}

// TrustPlugin records global hash-pinned trust for plugin name
// (ConfigService.TrustPlugin).
// Implements: SRV-09, PLG-52, PLG-55
func (s *Settings) TrustPlugin(ctx context.Context, name, hash, workspace string) (*api.PluginReview, error) {
	res, err := s.c.TrustPlugin(ctx, connect.NewRequest(&pb.TrustPluginRequest{
		Name:      name,
		Hash:      hash,
		Workspace: workspace,
	}))
	if err != nil {
		return nil, fromAPI(err)
	}
	return pluginReviewFromProto(res.Msg.Review), nil
}

// RevokePluginTrust removes global trust for plugin name
// (ConfigService.RevokePluginTrust).
// Implements: SRV-09, PLG-52, PLG-55
func (s *Settings) RevokePluginTrust(ctx context.Context, name, workspace string) error {
	_, err := s.c.RevokePluginTrust(ctx, connect.NewRequest(&pb.RevokePluginTrustRequest{
		Name:      name,
		Workspace: workspace,
	}))
	return fromAPI(err)
}

// ListPluginMarketplaces lists configured plugin marketplaces
// (ConfigService.ListPluginMarketplaces).
// Implements: SRV-09, PLG-55
func (s *Settings) ListPluginMarketplaces(ctx context.Context) ([]PluginMarketplace, error) {
	res, err := s.c.ListPluginMarketplaces(ctx, connect.NewRequest(&pb.ListPluginMarketplacesRequest{}))
	if err != nil {
		return nil, fromAPI(err)
	}
	out := make([]PluginMarketplace, 0, len(res.Msg.Marketplaces))
	for _, m := range res.Msg.Marketplaces {
		out = append(out, marketplaceFromProto(m))
	}
	return out, nil
}

// AddPluginMarketplace registers a plugin marketplace index URL/path
// (ConfigService.AddPluginMarketplace).
// Implements: SRV-09, PLG-55
func (s *Settings) AddPluginMarketplace(ctx context.Context, url string) (*PluginMarketplace, error) {
	res, err := s.c.AddPluginMarketplace(ctx, connect.NewRequest(&pb.AddPluginMarketplaceRequest{Url: url}))
	if err != nil {
		return nil, fromAPI(err)
	}
	m := marketplaceFromProto(res.Msg.Marketplace)
	return &m, nil
}

// RemovePluginMarketplace forgets a plugin marketplace by name
// (ConfigService.RemovePluginMarketplace).
// Implements: SRV-09, PLG-55
func (s *Settings) RemovePluginMarketplace(ctx context.Context, name string) error {
	_, err := s.c.RemovePluginMarketplace(ctx, connect.NewRequest(&pb.RemovePluginMarketplaceRequest{Name: name}))
	return fromAPI(err)
}

func installedPluginFromProto(p *pb.InstalledPlugin) InstalledPlugin {
	if p == nil {
		return InstalledPlugin{}
	}
	var installed time.Time
	if p.Installed != nil {
		installed = p.Installed.AsTime()
	}
	return InstalledPlugin{
		Name:            p.Name,
		Version:         p.Version,
		Description:     p.Description,
		Author:          p.Author,
		Homepage:        p.Homepage,
		Source:          p.Source,
		Dir:             p.Dir,
		Hash:            p.Hash,
		Enabled:         p.Enabled,
		Installed:       installed,
		Trusted:         p.Trusted,
		HashChanged:     p.HashChanged,
		HasSymlink:      p.HasSymlink,
		ReviewWrites:    p.ReviewWrites,
		AllowAgentTools: p.AllowAgentTools,
		RunsCode:        p.RunsCode,
		Skills:          p.Skills,
		Commands:        p.Commands,
		Agents:          p.Agents,
		Hooks:           p.Hooks,
		MCPServers:      p.McpServers,
		Summary:         p.Summary,
		CLI:             pluginCLIFromProto(p.Cli),
		Problem:         p.Problem,
	}
}

func marketplaceFromProto(m *pb.PluginMarketplace) PluginMarketplace {
	if m == nil {
		return PluginMarketplace{}
	}
	entries := make([]PluginMarketplaceEntry, len(m.Plugins))
	for i, e := range m.Plugins {
		entries[i] = PluginMarketplaceEntry{
			Name:        e.Name,
			Version:     e.Version,
			Description: e.Description,
			Source:      e.Source,
			Hash:        e.Hash,
		}
	}
	return PluginMarketplace{
		Name:    m.Name,
		URL:     m.Url,
		Plugins: entries,
	}
}
