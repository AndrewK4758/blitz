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
	"path/filepath"
	"strings"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
	"github.com/retail-cortex/blitz/pkg/plugins"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// Workspace plugin execution RPCs and shared plugin store/trust helpers
// (spec_033_plugins PLG-50..PLG-55; .agents/specs/005 SRV-09).
// Implements: SRV-09, PLG-50, PLG-52, PLG-53, PLG-54, PLG-55

// reqMsg extracts r.Msg or returns INVALID_ARGUMENT when r or r.Msg is nil.
func reqMsg[T any](r req[T]) (*T, error) {
	if r == nil || r.Msg == nil {
		return nil, invalid(errors.New("request is required"))
	}
	return r.Msg, nil
}

// pluginStore returns the global plugin store rooted in the server's settings
// directory so tests using WithConfigDir never touch ~/.blitz/plugins.
func (s *Server) pluginStore() *plugins.Store {
	if s == nil {
		return plugins.Default()
	}
	dir := config.ConfigDir(s.configDir)
	if dir == "" {
		return plugins.Default()
	}
	return &plugins.Store{Dir: filepath.Join(dir, "plugins")}
}

// pluginTrust returns the global hash-pinned plugin trust store rooted in the
// server's settings directory (PLG-52).
func (s *Server) pluginTrust() *config.HashTrust {
	var cfgDir string
	if s != nil {
		cfgDir = s.configDir
	}
	return config.OpenPluginTrust(config.ConfigDir(cfgDir))
}

// pluginsOrgOff reports whether organization policy disables personal plugins
// for the server's settings directory (PLG-48).
func (s *Server) pluginsOrgOff() bool {
	if s == nil {
		return false
	}
	cfg, err := config.Load(s.configDir)
	return err == nil && cfg.Org.PluginsOff()
}

// refreshOpenWorkspacesPlugins reloads plugins and rebuilds agent tools on
// every open workspace after global plugin install, enable, update, remove,
// trust, or preference changes (PLG-54).
func (s *Server) refreshOpenWorkspacesPlugins(ctx context.Context) {
	if s == nil {
		return
	}
	for _, w := range s.openWorkspacesForScope("") {
		w.ReloadPlugins(ctx)
	}
}

// pluginError maps plugin store, sandbox, and engine errors to the registered
// Connect codes and reasons (spec_021_service SVC-30a).
// Implements: SRV-09, PLG-50, PLG-52, PLG-53, PLG-54
func pluginError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, plugins.ErrNotInstalled):
		return apiError(connect.CodeNotFound, "PLUGIN_NOT_FOUND", err)
	case errors.Is(err, tools.ErrNoScriptBox), errors.Is(err, api.ErrSandboxUnavailable):
		return apiError(connect.CodeFailedPrecondition, "PLUGIN_SANDBOX_UNAVAILABLE", err)
	}
	return toAPI(err)
}

func (h workspaceService) ListWorkspacePlugins(ctx context.Context, r req[pb.ListWorkspacePluginsRequest]) (*connect.Response[pb.ListWorkspacePluginsResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	list := w.Plugins()
	out := &pb.ListWorkspacePluginsResponse{
		Plugins:       make([]*pb.WorkspacePlugin, 0, len(list)),
		OrgPluginsOff: w.PluginsOrgOff(),
	}
	for _, p := range list {
		out.Plugins = append(out.Plugins, workspacePluginToProto(p))
	}
	return ok(out)
}

func (h workspaceService) RunPluginCommand(ctx context.Context, r req[pb.RunPluginCommandRequest]) (*connect.Response[pb.RunPluginCommandResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	pluginName := strings.TrimSpace(msg.Plugin)
	command := strings.TrimSpace(msg.Command)
	if pluginName == "" {
		return nil, invalid(errors.New("plugin is required"))
	}
	if command == "" {
		return nil, invalid(errors.New("command is required"))
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	res, err := w.RunPluginCommand(ctx, engine.RunPluginCommandInput{
		Plugin:  pluginName,
		Command: command,
		Args:    msg.Args,
	})
	if errors.Is(err, engine.ErrPluginNotTrusted) && res != nil && res.NeedsTrust {
		return ok(&pb.RunPluginCommandResponse{
			Plugin:     res.Plugin,
			Command:    res.Command,
			NeedsTrust: true,
			Review:     pluginReviewToProto(res.Review),
		})
	}
	if err != nil {
		return nil, pluginError(err)
	}
	return ok(runPluginCommandResultToProto(res))
}

func (h workspaceService) ApplyPluginChanges(ctx context.Context, r req[pb.ApplyPluginChangesRequest]) (*connect.Response[pb.ApplyPluginChangesResponse], error) {
	msg, err := reqMsg(r)
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(msg.ApplyToken)
	if token == "" {
		return nil, invalid(errors.New("apply_token is required"))
	}
	w, err := h.s.workspace(ctx, msg.Workspace)
	if err != nil {
		return nil, err
	}
	res, err := w.ApplyPluginChanges(ctx, token, msg.Confirm)
	if err != nil {
		return nil, pluginError(err)
	}
	return ok(&pb.ApplyPluginChangesResponse{
		Applied:         res.Applied,
		ChangedFiles:    res.Changed,
		DeletedFiles:    res.Deleted,
		ReloadedSummary: res.ReloadSummary,
		Reloaded:        pluginReloadToProto(res.Reloaded),
	})
}

func runPluginCommandResultToProto(res *api.RunPluginCommandResult) *pb.RunPluginCommandResponse {
	if res == nil {
		return &pb.RunPluginCommandResponse{}
	}
	return &pb.RunPluginCommandResponse{
		Plugin:          res.Plugin,
		Command:         res.Command,
		ExitCode:        int32(res.ExitCode),
		Stdout:          res.Stdout,
		Stderr:          res.Stderr,
		TimedOut:        res.TimedOut,
		Sandbox:         res.Sandbox,
		Status:          res.Status,
		Message:         res.Message,
		Artifacts:       res.Artifacts,
		NextPrompt:      res.NextPrompt,
		NeedsTrust:      res.NeedsTrust,
		Review:          pluginReviewToProto(res.Review),
		Staged:          res.Staged,
		ApplyToken:      res.ApplyToken,
		Diff:            res.Diff,
		ChangedFiles:    res.Changed,
		DeletedFiles:    res.Deleted,
		ReloadedSummary: res.ReloadSummary,
		Reloaded:        pluginReloadToProto(res.Reloaded),
	}
}

func workspacePluginToProto(p api.PluginStatus) *pb.WorkspacePlugin {
	return &pb.WorkspacePlugin{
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
		McpServers:      p.MCPServers,
		Summary:         p.Summary,
		Cli:             pluginCLIToProto(p.CLI),
	}
}

func pluginReviewToProto(r *api.PluginReview) *pb.PluginReview {
	if r == nil {
		return nil
	}
	return &pb.PluginReview{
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
		Cli:             pluginCLIToProto(r.CLI),
		Skills:          r.Skills,
		Commands:        r.Commands,
		Agents:          r.Agents,
		Hooks:           r.Hooks,
		McpServers:      r.MCPServers,
	}
}

func pluginCLIToProto(c *api.PluginCLI) *pb.PluginCLI {
	if c == nil {
		return nil
	}
	cmds := make([]*pb.PluginCLICommand, len(c.Commands))
	for i, cmd := range c.Commands {
		cmds[i] = &pb.PluginCLICommand{
			Name:            cmd.Name,
			Summary:         cmd.Summary,
			Usage:           cmd.Usage,
			WritesWorkspace: cmd.WritesWorkspace,
			WriteScope:      cmd.WriteScope,
			Network:         cmd.Network,
			ReloadWorkspace: cmd.ReloadWorkspace,
		}
	}
	return &pb.PluginCLI{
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

func pluginSpecCLIToProto(c *plugins.CLISpec) *pb.PluginCLI {
	if c == nil {
		return nil
	}
	cmds := make([]*pb.PluginCLICommand, len(c.Commands))
	for i, cmd := range c.Commands {
		cmds[i] = &pb.PluginCLICommand{
			Name:            cmd.Name,
			Summary:         cmd.Summary,
			Usage:           cmd.Usage,
			WritesWorkspace: cmd.WritesWorkspace,
			WriteScope:      cmd.WriteScope,
			Network:         cmd.Network,
			ReloadWorkspace: cmd.ReloadWorkspace,
		}
	}
	return &pb.PluginCLI{
		Protocol:     c.Protocol,
		Runtime:      string(c.Runtime),
		Entrypoint:   c.Entrypoint,
		Python:       c.Python,
		Dependencies: c.Dependencies,
		Binary:       c.Binary,
		Source:       c.Source,
		Timeout:      c.Timeout,
		Commands:     cmds,
	}
}

func pluginReloadToProto(r *api.ReloadResult) *pb.PluginReloadResult {
	if r == nil {
		return nil
	}
	return &pb.PluginReloadResult{
		Agents:   int32(r.Agents),
		Skills:   int32(r.Skills),
		Files:    r.Files,
		Problems: r.Problems,
	}
}
