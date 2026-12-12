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
	"errors"
	"fmt"
	"slices"
	"strings"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/plugins"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// Global plugin management RPCs on ConfigService powering Settings › Resources › Plugins
// and CLI management commands (spec_033_plugins PLG-30..PLG-32, PLG-50..PLG-55;
// .agents/specs/005 SRV-09).
// Implements: SRV-09, PLG-50, PLG-52, PLG-53, PLG-54, PLG-55

func (h configService) ListInstalledPlugins(context.Context, req[pb.ListInstalledPluginsRequest]) (*connect.Response[pb.ListInstalledPluginsResponse], error) {
	store := h.s.pluginStore()
	list, err := store.List()
	if err != nil {
		return nil, pluginError(err)
	}
	markets, err := store.Marketplaces()
	if err != nil {
		return nil, pluginError(err)
	}
	out := &pb.ListInstalledPluginsResponse{
		Plugins:       make([]*pb.InstalledPlugin, 0, len(list)),
		OrgPluginsOff: h.s.pluginsOrgOff(),
		Marketplaces:  make([]*pb.PluginMarketplace, 0, len(markets)),
	}
	for _, inst := range list {
		out.Plugins = append(out.Plugins, h.installedPluginMsg(store, inst))
	}
	for _, m := range markets {
		out.Marketplaces = append(out.Marketplaces, &pb.PluginMarketplace{Name: m.Name, Url: m.URL})
	}
	return ok(out)
}

func (h configService) InstallPlugin(ctx context.Context, r req[pb.InstallPluginRequest]) (*connect.Response[pb.InstallPluginResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	src := strings.TrimSpace(msg.Source)
	if src == "" {
		return nil, invalid(errors.New("source is required"))
	}
	store := h.s.pluginStore()
	st, err := fetchPluginSource(ctx, store, src)
	if err != nil {
		return nil, apiError(connect.CodeFailedPrecondition, "FAILED_PRECONDITION", err)
	}
	defer st.Discard()

	if plugins.HasSymlink(st.Dir) {
		return nil, apiError(connect.CodeFailedPrecondition, "PLUGIN_HASH_MISMATCH", fmt.Errorf("plugin %s contains a symbolic link", st.Name))
	}
	liveHash, err := plugins.Hash(st.Dir)
	if err != nil {
		return nil, pluginError(err)
	}
	orgOff := h.s.pluginsOrgOff()
	review := reviewFromPlugin(st.Plugin, st.Source, liveHash, false, false, false, true, false)

	if !msg.Confirm {
		return ok(&pb.InstallPluginResponse{
			NeedsConfirm:  true,
			Review:        review,
			OrgPluginsOff: orgOff,
		})
	}
	if msg.ExpectedHash != "" && liveHash != msg.ExpectedHash {
		return nil, apiError(connect.CodeFailedPrecondition, "PLUGIN_HASH_MISMATCH",
			fmt.Errorf("%w: expected %s, got %s", api.ErrPluginHashMismatch, msg.ExpectedHash, liveHash))
	}
	inst, err := store.Install(st)
	if err != nil {
		return nil, pluginError(err)
	}
	h.s.refreshOpenWorkspacesPlugins(ctx)
	installedMsg := h.installedPluginMsg(store, inst)
	if review != nil {
		review.Dir = installedMsg.Dir
		review.Hash = installedMsg.Hash
		review.Trusted = installedMsg.Trusted
		review.ReviewWrites = installedMsg.ReviewWrites
		review.AllowAgentTools = installedMsg.AllowAgentTools
	}
	return ok(&pb.InstallPluginResponse{
		NeedsConfirm:  false,
		Review:        review,
		Plugin:        installedMsg,
		OrgPluginsOff: orgOff,
	})
}

func (h configService) UpdatePlugins(ctx context.Context, r req[pb.UpdatePluginsRequest]) (*connect.Response[pb.UpdatePluginsResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	store := h.s.pluginStore()
	list, err := store.List()
	if err != nil {
		return nil, pluginError(err)
	}
	out := &pb.UpdatePluginsResponse{}
	names := msg.Names
	for _, inst := range list {
		if len(names) > 0 && !slices.Contains(names, inst.Name) {
			continue
		}
		h.updateOnePlugin(ctx, store, inst, msg.Preview, out)
	}
	for _, name := range names {
		if _, err := store.Get(name); err != nil {
			out.Problems = append(out.Problems, err.Error())
		}
	}
	if len(out.Updated) > 0 {
		h.s.refreshOpenWorkspacesPlugins(ctx)
	}
	return ok(out)
}

func (h configService) updateOnePlugin(ctx context.Context, store *plugins.Store, inst plugins.Installed, preview bool, out *pb.UpdatePluginsResponse) {
	st, err := fetchPluginSource(ctx, store, inst.Source)
	if err != nil {
		out.Problems = append(out.Problems, fmt.Sprintf("%s: %v", inst.Name, err))
		return
	}
	defer st.Discard()

	if plugins.HasSymlink(st.Dir) {
		out.Problems = append(out.Problems, fmt.Sprintf("%s: plugin contains a symbolic link", inst.Name))
		return
	}
	liveHash, err := plugins.Hash(st.Dir)
	if err != nil {
		out.Problems = append(out.Problems, fmt.Sprintf("%s: %v", inst.Name, err))
		return
	}
	if st.Version == inst.Version && liveHash == inst.Hash {
		out.UpToDate = append(out.UpToDate, inst.Name)
		return
	}
	if preview {
		out.Available = append(out.Available, reviewFromPlugin(
			st.Plugin, st.Source, liveHash, false, false, false, inst.ReviewWritesEnabled(), inst.AllowAgentTools,
		))
		return
	}
	updated, err := store.Install(st)
	if err != nil {
		out.Problems = append(out.Problems, fmt.Sprintf("%s: %v", inst.Name, err))
		return
	}
	out.Updated = append(out.Updated, h.installedPluginMsg(store, updated))
}

func (h configService) SetPluginEnabled(ctx context.Context, r req[pb.SetPluginEnabledRequest]) (*connect.Response[pb.SetPluginEnabledResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(msg.Name)
	if name == "" {
		return nil, invalid(errors.New("name is required"))
	}
	store := h.s.pluginStore()
	if err := store.SetEnabled(name, msg.Enabled); err != nil {
		return nil, pluginError(err)
	}
	h.s.refreshOpenWorkspacesPlugins(ctx)
	inst, err := store.Get(name)
	if err != nil {
		return nil, pluginError(err)
	}
	return ok(&pb.SetPluginEnabledResponse{Plugin: h.installedPluginMsg(store, inst)})
}

func (h configService) RemovePlugin(ctx context.Context, r req[pb.RemovePluginRequest]) (*connect.Response[pb.RemovePluginResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(msg.Name)
	if name == "" {
		return nil, invalid(errors.New("name is required"))
	}
	store := h.s.pluginStore()
	inst, err := store.Get(name)
	if err != nil {
		return nil, pluginError(err)
	}
	dir := store.PluginDir(inst)
	if err := store.Remove(name); err != nil {
		return nil, pluginError(err)
	}
	_ = h.s.pluginTrust().Forget(dir)
	h.s.refreshOpenWorkspacesPlugins(ctx)
	return ok(&pb.RemovePluginResponse{})
}

func (h configService) SetPluginPreferences(ctx context.Context, r req[pb.SetPluginPreferencesRequest]) (*connect.Response[pb.SetPluginPreferencesResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(msg.Name)
	if name == "" {
		return nil, invalid(errors.New("name is required"))
	}
	store := h.s.pluginStore()
	inst, err := store.SetPreferences(name, msg.ReviewWrites, msg.AllowAgentTools)
	if err != nil {
		return nil, pluginError(err)
	}
	h.s.refreshOpenWorkspacesPlugins(ctx)
	return ok(&pb.SetPluginPreferencesResponse{Plugin: h.installedPluginMsg(store, inst)})
}

func fetchPluginSource(ctx context.Context, store *plugins.Store, src string) (*plugins.Staged, error) {
	st, ok, err := store.FromMarketplace(ctx, src)
	if ok || err != nil {
		return st, err
	}
	return plugins.Fetch(ctx, src)
}

func (h configService) installedPluginMsg(store *plugins.Store, inst plugins.Installed) *pb.InstalledPlugin {
	dir := store.PluginDir(inst)
	hasSym := plugins.HasSymlink(dir)
	liveHash, hashErr := plugins.Hash(dir)
	hashChanged := hashErr != nil || (inst.Hash != "" && liveHash != inst.Hash)
	trusted := !hasSym && !hashChanged && liveHash != "" && h.s.pluginTrust().Reviewed(dir, liveHash)
	hash := liveHash
	if hash == "" {
		hash = inst.Hash
	}
	msg := &pb.InstalledPlugin{
		Name:            inst.Name,
		Version:         inst.Version,
		Source:          inst.Source,
		Dir:             dir,
		Hash:            hash,
		Enabled:         inst.Enabled,
		Installed:       timestamp(inst.Time),
		Trusted:         trusted,
		HashChanged:     hashChanged,
		HasSymlink:      hasSym,
		ReviewWrites:    inst.ReviewWritesEnabled(),
		AllowAgentTools: inst.AllowAgentTools,
	}
	p, err := plugins.Read(dir)
	if err != nil {
		msg.Problem = err.Error()
		return msg
	}
	msg.Description = p.Description
	msg.Author = p.Author
	msg.Homepage = p.Homepage
	msg.RunsCode = p.RunsCode()
	msg.Skills = p.Skills
	msg.Commands = p.Commands
	msg.Agents = p.Agents
	msg.Hooks = p.HookDescriptions()
	msg.McpServers = p.MCPDescriptions()
	msg.Summary = p.Summary()
	msg.Cli = pluginSpecCLIToProto(p.CLI)
	return msg
}
