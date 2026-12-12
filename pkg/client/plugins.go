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
	"fmt"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/api"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// Remote workspace plugin methods implementing api.ExtensionBackend
// (spec_033_plugins PLG-50..PLG-54; .agents/specs/005 SRV-09).
// Implements: SRV-09, PLG-50, PLG-52, PLG-53, PLG-54

// Plugins returns the plugins loaded into the remote workspace
// (WorkspaceService.ListWorkspacePlugins).
// Implements: SRV-09, PLG-50, PLG-52, PLG-54
func (r *Remote) Plugins() []api.PluginStatus {
	res, err := r.workspaces.ListWorkspacePlugins(context.Background(), connect.NewRequest(&pb.ListWorkspacePluginsRequest{
		Workspace: r.dir,
	}))
	if err != nil {
		r.failed("listing workspace plugins", err)
		return nil
	}
	out := make([]api.PluginStatus, 0, len(res.Msg.Plugins))
	for _, p := range res.Msg.Plugins {
		out = append(out, pluginStatusFromProto(p))
	}
	return out
}

// PluginReview returns the live trust audit card for plugin name
// (ConfigService.GetPluginReview).
// Implements: SRV-09, PLG-52
func (r *Remote) PluginReview(name string) (*api.PluginReview, error) {
	res, err := r.config.GetPluginReview(context.Background(), connect.NewRequest(&pb.GetPluginReviewRequest{
		Name:      name,
		Workspace: r.dir,
	}))
	if err != nil {
		return nil, fromAPI(err)
	}
	return pluginReviewFromProto(res.Msg.Review), nil
}

// TrustPlugin records global hash-pinned trust for plugin name at hash
// (ConfigService.TrustPlugin).
// Implements: SRV-09, PLG-52
func (r *Remote) TrustPlugin(name, hash string) error {
	_, err := r.config.TrustPlugin(context.Background(), connect.NewRequest(&pb.TrustPluginRequest{
		Name:      name,
		Hash:      hash,
		Workspace: r.dir,
	}))
	return fromAPI(err)
}

// RevokePluginTrust removes global trust for plugin name
// (ConfigService.RevokePluginTrust).
// Implements: SRV-09, PLG-52
func (r *Remote) RevokePluginTrust(name string) error {
	_, err := r.config.RevokePluginTrust(context.Background(), connect.NewRequest(&pb.RevokePluginTrustRequest{
		Name:      name,
		Workspace: r.dir,
	}))
	return fromAPI(err)
}

// RunPluginCommand runs a declared micro-CLI command on a loaded workspace
// plugin (WorkspaceService.RunPluginCommand). When the plugin is untrusted at
// its live hash, it returns the populated result (NeedsTrust=true, Review)
// alongside api.ErrPluginNotTrusted, matching *engine.Workspace.
// Implements: SRV-09, PLG-50, PLG-52, PLG-53, PLG-54
func (r *Remote) RunPluginCommand(ctx context.Context, in api.RunPluginCommandInput) (*api.RunPluginCommandResult, error) {
	res, err := r.workspaces.RunPluginCommand(ctx, connect.NewRequest(&pb.RunPluginCommandRequest{
		Workspace: r.dir,
		Plugin:    in.Plugin,
		Command:   in.Command,
		Args:      in.Args,
	}))
	if err != nil {
		return nil, fromAPI(err)
	}
	out := runPluginCommandFromProto(res.Msg)
	if out.NeedsTrust {
		return out, fmt.Errorf("%w: %s", api.ErrPluginNotTrusted, out.Plugin)
	}
	return out, nil
}

// ApplyPluginChanges confirms or discards staged plugin micro-CLI workspace
// changes identified by token (WorkspaceService.ApplyPluginChanges).
// Implements: SRV-09, PLG-53
func (r *Remote) ApplyPluginChanges(ctx context.Context, token string, confirm bool) (*api.ApplyPluginChangesResult, error) {
	res, err := r.workspaces.ApplyPluginChanges(ctx, connect.NewRequest(&pb.ApplyPluginChangesRequest{
		Workspace:  r.dir,
		ApplyToken: token,
		Confirm:    confirm,
	}))
	if err != nil {
		return nil, fromAPI(err)
	}
	return &api.ApplyPluginChangesResult{
		Applied:       res.Msg.Applied,
		Changed:       res.Msg.ChangedFiles,
		Deleted:       res.Msg.DeletedFiles,
		Reloaded:      pluginReloadFromProto(res.Msg.Reloaded),
		ReloadSummary: res.Msg.ReloadedSummary,
	}, nil
}

func pluginCLIFromProto(c *pb.PluginCLI) *api.PluginCLI {
	if c == nil {
		return nil
	}
	cmds := make([]api.PluginCLICommand, len(c.Commands))
	for i, cmd := range c.Commands {
		cmds[i] = api.PluginCLICommand{
			Name:            cmd.Name,
			Summary:         cmd.Summary,
			Usage:           cmd.Usage,
			WritesWorkspace: cmd.WritesWorkspace,
			WriteScope:      cmd.WriteScope,
			Network:         cmd.Network,
			ReloadWorkspace: cmd.ReloadWorkspace,
		}
	}
	return &api.PluginCLI{
		Protocol:     c.Protocol,
		Runtime:      c.Runtime,
		Entrypoint:   c.Entrypoint,
		Python:       c.Python,
		Dependencies: c.Dependencies,
		Binary:       c.Binary,
		Source:       c.Source,
		Timeout:      c.Timeout,
		Commands:     cmds,
	}
}

func pluginReviewFromProto(r *pb.PluginReview) *api.PluginReview {
	if r == nil {
		return nil
	}
	return &api.PluginReview{
		Name:            r.Name,
		Version:         r.Version,
		Description:     r.Description,
		Author:          r.Author,
		Homepage:        r.Homepage,
		Dir:             r.Dir,
		Source:          r.Source,
		Hash:            r.Hash,
		Trusted:         r.Trusted,
		HashChanged:     r.HashChanged,
		HasSymlink:      r.HasSymlink,
		RunsCode:        r.RunsCode,
		ReviewWrites:    r.ReviewWrites,
		AllowAgentTools: r.AllowAgentTools,
		Summary:         r.Summary,
		CLI:             pluginCLIFromProto(r.Cli),
		Skills:          r.Skills,
		Commands:        r.Commands,
		Agents:          r.Agents,
		Hooks:           r.Hooks,
		MCPServers:      r.McpServers,
	}
}

func pluginStatusFromProto(p *pb.WorkspacePlugin) api.PluginStatus {
	if p == nil {
		return api.PluginStatus{}
	}
	return api.PluginStatus{
		Name:            p.Name,
		Version:         p.Version,
		Description:     p.Description,
		Author:          p.Author,
		Homepage:        p.Homepage,
		Dir:             p.Dir,
		Source:          p.Source,
		Hash:            p.Hash,
		Trusted:         p.Trusted,
		HasSymlink:      p.HasSymlink,
		HashChanged:     p.HashChanged,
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
	}
}

func runPluginCommandFromProto(m *pb.RunPluginCommandResponse) *api.RunPluginCommandResult {
	if m == nil {
		return &api.RunPluginCommandResult{}
	}
	return &api.RunPluginCommandResult{
		Plugin:        m.Plugin,
		Command:       m.Command,
		ExitCode:      int(m.ExitCode),
		Stdout:        m.Stdout,
		Stderr:        m.Stderr,
		TimedOut:      m.TimedOut,
		Sandbox:       m.Sandbox,
		Status:        m.Status,
		Message:       m.Message,
		Artifacts:     m.Artifacts,
		NeedsTrust:    m.NeedsTrust,
		Review:        pluginReviewFromProto(m.Review),
		Staged:        m.Staged,
		ApplyToken:    m.ApplyToken,
		Diff:          m.Diff,
		Changed:       m.ChangedFiles,
		Deleted:       m.DeletedFiles,
		Reloaded:      pluginReloadFromProto(m.Reloaded),
		ReloadSummary: m.ReloadedSummary,
		NextPrompt:    m.NextPrompt,
	}
}

func pluginReloadFromProto(r *pb.PluginReloadResult) *api.ReloadResult {
	if r == nil {
		return nil
	}
	return &api.ReloadResult{
		Agents:   int(r.Agents),
		Skills:   int(r.Skills),
		Files:    r.Files,
		Problems: r.Problems,
	}
}
