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
	"strings"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/plugins"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// Plugin trust, review, and marketplace RPCs on ConfigService
// (spec_033_plugins PLG-30..PLG-32, PLG-50..PLG-55; .agents/specs/005 SRV-09).
// Implements: SRV-09, PLG-50, PLG-52, PLG-53, PLG-54, PLG-55

func (h configService) GetPluginReview(ctx context.Context, r req[pb.GetPluginReviewRequest]) (*connect.Response[pb.GetPluginReviewResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(msg.Name)
	if name == "" {
		return nil, invalid(errors.New("name is required"))
	}
	if h.s.pluginsOrgOff() {
		return nil, pluginError(config.ErrOrgPlugins)
	}
	store := h.s.pluginStore()
	inst, err := store.Get(name)
	if err != nil {
		if errors.Is(err, plugins.ErrNotInstalled) && strings.TrimSpace(msg.Workspace) != "" {
			w, werr := h.s.workspace(ctx, msg.Workspace)
			if werr != nil {
				return nil, werr
			}
			rev, rerr := w.PluginReview(name)
			if rerr != nil {
				return nil, pluginError(rerr)
			}
			return ok(&pb.GetPluginReviewResponse{Review: pluginReviewToProto(rev)})
		}
		return nil, pluginError(err)
	}
	rev, err := h.installedPluginReview(store, inst)
	if err != nil {
		return nil, pluginError(err)
	}
	return ok(&pb.GetPluginReviewResponse{Review: rev})
}

func (h configService) TrustPlugin(ctx context.Context, r req[pb.TrustPluginRequest]) (*connect.Response[pb.TrustPluginResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(msg.Name)
	if name == "" {
		return nil, invalid(errors.New("name is required"))
	}
	if h.s.pluginsOrgOff() {
		return nil, pluginError(config.ErrOrgPlugins)
	}
	store := h.s.pluginStore()
	inst, err := store.Get(name)
	if err != nil {
		if errors.Is(err, plugins.ErrNotInstalled) && strings.TrimSpace(msg.Workspace) != "" {
			return h.trustWorkspacePlugin(ctx, msg.Workspace, name, msg.Hash)
		}
		return nil, pluginError(err)
	}
	dir := store.PluginDir(inst)
	liveHash, err := verifyInstalledPluginHash(dir, inst, msg.Hash)
	if err != nil {
		return nil, err
	}
	if err := h.s.pluginTrust().Trust(dir, liveHash); err != nil {
		return nil, pluginError(err)
	}
	h.s.refreshOpenWorkspacesPlugins(ctx)
	rev, err := h.installedPluginReview(store, inst)
	if err != nil {
		return nil, pluginError(err)
	}
	return ok(&pb.TrustPluginResponse{Review: rev})
}

func verifyInstalledPluginHash(dir string, inst plugins.Installed, wantHash string) (string, error) {
	if plugins.HasSymlink(dir) {
		return "", apiError(connect.CodeFailedPrecondition, "PLUGIN_HASH_MISMATCH",
			fmt.Errorf("%w: plugin %s contains a symbolic link", api.ErrPluginHashMismatch, inst.Name))
	}
	liveHash, err := plugins.Hash(dir)
	if err != nil {
		return "", pluginError(err)
	}
	if inst.Hash != "" && liveHash != inst.Hash {
		return "", apiError(connect.CodeFailedPrecondition, "PLUGIN_HASH_MISMATCH",
			fmt.Errorf("%w: plugin %s files changed since install", api.ErrPluginHashMismatch, inst.Name))
	}
	if wantHash == "" || liveHash != wantHash {
		return "", apiError(connect.CodeFailedPrecondition, "PLUGIN_HASH_MISMATCH",
			fmt.Errorf("%w: expected %s, got %s", api.ErrPluginHashMismatch, wantHash, liveHash))
	}
	return liveHash, nil
}

func (h configService) trustWorkspacePlugin(ctx context.Context, wsDir, name, hash string) (*connect.Response[pb.TrustPluginResponse], error) {
	if hash == "" {
		return nil, apiError(connect.CodeFailedPrecondition, "PLUGIN_HASH_MISMATCH",
			fmt.Errorf("%w: reviewed hash is required", api.ErrPluginHashMismatch))
	}
	w, err := h.s.workspace(ctx, wsDir)
	if err != nil {
		return nil, err
	}
	if err := w.TrustPlugin(name, hash); err != nil {
		return nil, pluginError(err)
	}
	rev, err := w.PluginReview(name)
	if err != nil {
		return nil, pluginError(err)
	}
	return ok(&pb.TrustPluginResponse{Review: pluginReviewToProto(rev)})
}

func (h configService) RevokePluginTrust(ctx context.Context, r req[pb.RevokePluginTrustRequest]) (*connect.Response[pb.RevokePluginTrustResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(msg.Name)
	if name == "" {
		return nil, invalid(errors.New("name is required"))
	}
	if h.s.pluginsOrgOff() {
		return nil, pluginError(config.ErrOrgPlugins)
	}
	store := h.s.pluginStore()
	inst, err := store.Get(name)
	if err != nil {
		if errors.Is(err, plugins.ErrNotInstalled) && strings.TrimSpace(msg.Workspace) != "" {
			w, werr := h.s.workspace(ctx, msg.Workspace)
			if werr != nil {
				return nil, werr
			}
			if rerr := w.RevokePluginTrust(name); rerr != nil {
				return nil, pluginError(rerr)
			}
			return ok(&pb.RevokePluginTrustResponse{})
		}
		return nil, pluginError(err)
	}
	if err := h.s.pluginTrust().Forget(store.PluginDir(inst)); err != nil {
		return nil, pluginError(err)
	}
	h.s.refreshOpenWorkspacesPlugins(ctx)
	return ok(&pb.RevokePluginTrustResponse{})
}

func (h configService) ListPluginMarketplaces(context.Context, req[pb.ListPluginMarketplacesRequest]) (*connect.Response[pb.ListPluginMarketplacesResponse], error) {
	markets, err := h.s.pluginStore().Marketplaces()
	if err != nil {
		return nil, pluginError(err)
	}
	out := &pb.ListPluginMarketplacesResponse{
		Marketplaces: make([]*pb.PluginMarketplace, 0, len(markets)),
	}
	for _, m := range markets {
		out.Marketplaces = append(out.Marketplaces, &pb.PluginMarketplace{Name: m.Name, Url: m.URL})
	}
	return ok(out)
}

func (h configService) AddPluginMarketplace(ctx context.Context, r req[pb.AddPluginMarketplaceRequest]) (*connect.Response[pb.AddPluginMarketplaceResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	rawURL := strings.TrimSpace(msg.Url)
	if rawURL == "" {
		return nil, invalid(errors.New("url is required"))
	}
	m, err := h.s.pluginStore().AddMarketplace(ctx, rawURL)
	if err != nil {
		return nil, apiError(connect.CodeFailedPrecondition, "FAILED_PRECONDITION", err)
	}
	pm := &pb.PluginMarketplace{
		Name:    m.Name,
		Url:     rawURL,
		Plugins: make([]*pb.PluginMarketplaceEntry, 0, len(m.Plugins)),
	}
	for _, e := range m.Plugins {
		pm.Plugins = append(pm.Plugins, &pb.PluginMarketplaceEntry{
			Name:        e.Name,
			Version:     e.Version,
			Description: e.Description,
			Source:      e.Source,
			Hash:        e.Hash,
		})
	}
	return ok(&pb.AddPluginMarketplaceResponse{Marketplace: pm})
}

func (h configService) RemovePluginMarketplace(_ context.Context, r req[pb.RemovePluginMarketplaceRequest]) (*connect.Response[pb.RemovePluginMarketplaceResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(msg.Name)
	if name == "" {
		return nil, invalid(errors.New("name is required"))
	}
	if err := h.s.pluginStore().RemoveMarketplace(name); err != nil {
		return nil, apiError(connect.CodeNotFound, "PLUGIN_NOT_FOUND", err)
	}
	return ok(&pb.RemovePluginMarketplaceResponse{})
}

func (h configService) installedPluginReview(store *plugins.Store, inst plugins.Installed) (*pb.PluginReview, error) {
	dir := store.PluginDir(inst)
	p, err := plugins.Read(dir)
	if err != nil {
		return nil, err
	}
	hasSym := plugins.HasSymlink(dir)
	liveHash, hashErr := plugins.Hash(dir)
	hashChanged := hashErr != nil || (inst.Hash != "" && liveHash != inst.Hash)
	trusted := !hasSym && !hashChanged && liveHash != "" && h.s.pluginTrust().Reviewed(dir, liveHash)
	return reviewFromPlugin(p, inst.Source, liveHash, trusted, hashChanged, hasSym, inst.ReviewWritesEnabled(), inst.AllowAgentTools), nil
}

func reviewFromPlugin(p *plugins.Plugin, source, hash string, trusted, hashChanged, hasSym, reviewWrites, allowAgent bool) *pb.PluginReview {
	if p == nil {
		return nil
	}
	return &pb.PluginReview{
		Name:            p.Name,
		Version:         p.Version,
		Description:     p.Description,
		Author:          p.Author,
		Homepage:        p.Homepage,
		Dir:             p.Dir,
		Source:          source,
		Hash:            hash,
		Trusted:         trusted,
		HashChanged:     hashChanged,
		HasSymlink:      hasSym,
		RunsCode:        p.RunsCode(),
		ReviewWrites:    reviewWrites,
		AllowAgentTools: allowAgent,
		Summary:         p.Summary(),
		Cli:             pluginSpecCLIToProto(p.CLI),
		Skills:          p.Skills,
		Commands:        p.Commands,
		Agents:          p.Agents,
		Hooks:           p.HookDescriptions(),
		McpServers:      p.MCPDescriptions(),
	}
}
