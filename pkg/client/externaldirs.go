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
	"path/filepath"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/socket"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// ExternalDir describes a configured or launch-time external directory attached
// to a workspace alongside its effective mode, scope, and active runtime state.
type ExternalDir struct {
	Path   string                  `json:"path"`
	Mode   config.ExternalDirMode  `json:"mode"`
	Scope  config.ExternalDirScope `json:"scope"`
	Active bool                    `json:"active"`
}

// ExternalDirsList holds the response of WorkspaceService.ListExternalDirs.
type ExternalDirsList struct {
	Dirs            []ExternalDir `json:"dirs"`
	NeedsReopen     bool          `json:"needs_reopen"`
	SandboxWarnings []string      `json:"sandbox_warnings,omitempty"`
}

// ExternalDirMutation holds the updated directories and reopen status returned
// after adding, changing mode on, or removing an external directory.
type ExternalDirMutation struct {
	Dirs        []ExternalDir `json:"dirs"`
	Reopened    bool          `json:"reopened"`
	NeedsReopen bool          `json:"needs_reopen"`
}

// ListExternalDirs inspects effective external directories for dir on the
// daemon at sock without opening a closed workspace.
func ListExternalDirs(ctx context.Context, sock, dir string) (ExternalDirsList, error) {
	return ListExternalDirsHTTP(ctx, socket.Client(sock), socket.BaseURL, dir)
}

// ListExternalDirsHTTP inspects effective external directories for dir over hc
// without opening a closed workspace.
func ListExternalDirsHTTP(ctx context.Context, hc connect.HTTPClient, baseURL, dir string) (ExternalDirsList, error) {
	abs, err := normalizeClientWorkspace(dir)
	if err != nil {
		return ExternalDirsList{}, err
	}
	return listExternalDirsClient(ctx, pb.NewWorkspaceServiceClient(hc, baseURL), abs)
}

// AddExternalDir validates and adds path under mode to dir's workspace
// settings via sock without opening a closed workspace.
func AddExternalDir(ctx context.Context, sock, dir, path string, mode config.ExternalDirMode) (ExternalDirMutation, error) {
	return AddExternalDirHTTP(ctx, socket.Client(sock), socket.BaseURL, dir, path, mode)
}

// AddExternalDirHTTP validates and adds path under mode to dir's workspace
// settings over hc without opening a closed workspace.
func AddExternalDirHTTP(ctx context.Context, hc connect.HTTPClient, baseURL, dir, path string, mode config.ExternalDirMode) (ExternalDirMutation, error) {
	abs, err := normalizeClientWorkspace(dir)
	if err != nil {
		return ExternalDirMutation{}, err
	}
	return addExternalDirClient(ctx, pb.NewWorkspaceServiceClient(hc, baseURL), abs, path, mode)
}

// UpdateExternalDir changes an existing workspace-scoped external directory
// between read-only and read-write via sock without opening a closed workspace.
func UpdateExternalDir(ctx context.Context, sock, dir, path string, mode config.ExternalDirMode) (ExternalDirMutation, error) {
	return UpdateExternalDirHTTP(ctx, socket.Client(sock), socket.BaseURL, dir, path, mode)
}

// UpdateExternalDirHTTP changes an existing workspace-scoped external
// directory between read-only and read-write over hc without opening a closed
// workspace.
func UpdateExternalDirHTTP(ctx context.Context, hc connect.HTTPClient, baseURL, dir, path string, mode config.ExternalDirMode) (ExternalDirMutation, error) {
	abs, err := normalizeClientWorkspace(dir)
	if err != nil {
		return ExternalDirMutation{}, err
	}
	return updateExternalDirClient(ctx, pb.NewWorkspaceServiceClient(hc, baseURL), abs, path, mode)
}

// RemoveExternalDir removes a workspace-scoped external directory from dir via
// sock without opening a closed workspace.
func RemoveExternalDir(ctx context.Context, sock, dir, path string) (ExternalDirMutation, error) {
	return RemoveExternalDirHTTP(ctx, socket.Client(sock), socket.BaseURL, dir, path)
}

// RemoveExternalDirHTTP removes a workspace-scoped external directory from dir
// over hc without opening a closed workspace.
func RemoveExternalDirHTTP(ctx context.Context, hc connect.HTTPClient, baseURL, dir, path string) (ExternalDirMutation, error) {
	abs, err := normalizeClientWorkspace(dir)
	if err != nil {
		return ExternalDirMutation{}, err
	}
	return removeExternalDirClient(ctx, pb.NewWorkspaceServiceClient(hc, baseURL), abs, path)
}

// ExternalDirs returns the attached workspace's configured and CLI external
// directories alongside sandbox warnings and reopen status.
func (r *Remote) ExternalDirs(ctx context.Context) (ExternalDirsList, error) {
	return listExternalDirsClient(ctx, r.workspaces, r.dir)
}

// AddExternalDir adds path under mode to the attached workspace.
func (r *Remote) AddExternalDir(ctx context.Context, path string, mode config.ExternalDirMode) (ExternalDirMutation, error) {
	return addExternalDirClient(ctx, r.workspaces, r.dir, path, mode)
}

// UpdateExternalDir updates an existing workspace-scoped external directory on
// the attached workspace to mode.
func (r *Remote) UpdateExternalDir(ctx context.Context, path string, mode config.ExternalDirMode) (ExternalDirMutation, error) {
	return updateExternalDirClient(ctx, r.workspaces, r.dir, path, mode)
}

// RemoveExternalDir removes a workspace-scoped external directory from the
// attached workspace.
func (r *Remote) RemoveExternalDir(ctx context.Context, path string) (ExternalDirMutation, error) {
	return removeExternalDirClient(ctx, r.workspaces, r.dir, path)
}

func normalizeClientWorkspace(dir string) (string, error) {
	return filepath.Abs(config.ExpandHome(dir))
}

func listExternalDirsClient(ctx context.Context, ws pb.WorkspaceServiceClient, dir string) (ExternalDirsList, error) {
	res, err := ws.ListExternalDirs(ctx, connect.NewRequest(&pb.ListExternalDirsRequest{Workspace: dir}))
	if err != nil {
		return ExternalDirsList{}, fromAPI(err)
	}
	return ExternalDirsList{
		Dirs:            externalDirsFromProto(res.Msg.Dirs),
		NeedsReopen:     res.Msg.NeedsReopen,
		SandboxWarnings: append([]string(nil), res.Msg.SandboxWarnings...),
	}, nil
}

func addExternalDirClient(ctx context.Context, ws pb.WorkspaceServiceClient, dir, path string, mode config.ExternalDirMode) (ExternalDirMutation, error) {
	res, err := ws.AddExternalDir(ctx, connect.NewRequest(&pb.AddExternalDirRequest{
		Workspace: dir,
		Path:      path,
		Mode:      externalDirModeToPB(mode),
	}))
	if err != nil {
		return ExternalDirMutation{}, fromAPI(err)
	}
	return ExternalDirMutation{
		Dirs:        externalDirsFromProto(res.Msg.Dirs),
		Reopened:    res.Msg.Reopened,
		NeedsReopen: res.Msg.NeedsReopen,
	}, nil
}

func updateExternalDirClient(ctx context.Context, ws pb.WorkspaceServiceClient, dir, path string, mode config.ExternalDirMode) (ExternalDirMutation, error) {
	res, err := ws.UpdateExternalDir(ctx, connect.NewRequest(&pb.UpdateExternalDirRequest{
		Workspace: dir,
		Path:      path,
		Mode:      externalDirModeToPB(mode),
	}))
	if err != nil {
		return ExternalDirMutation{}, fromAPI(err)
	}
	return ExternalDirMutation{
		Dirs:        externalDirsFromProto(res.Msg.Dirs),
		Reopened:    res.Msg.Reopened,
		NeedsReopen: res.Msg.NeedsReopen,
	}, nil
}

func removeExternalDirClient(ctx context.Context, ws pb.WorkspaceServiceClient, dir, path string) (ExternalDirMutation, error) {
	res, err := ws.RemoveExternalDir(ctx, connect.NewRequest(&pb.RemoveExternalDirRequest{
		Workspace: dir,
		Path:      path,
	}))
	if err != nil {
		return ExternalDirMutation{}, fromAPI(err)
	}
	return ExternalDirMutation{
		Dirs:        externalDirsFromProto(res.Msg.Dirs),
		Reopened:    res.Msg.Reopened,
		NeedsReopen: res.Msg.NeedsReopen,
	}, nil
}

func externalDirsFromProto(in []*pb.ExternalDir) []ExternalDir {
	out := make([]ExternalDir, 0, len(in))
	for _, d := range in {
		out = append(out, ExternalDir{
			Path:   d.Path,
			Mode:   externalDirModeFromPB(d.Mode),
			Scope:  externalDirScopeFromPB(d.Scope),
			Active: d.Active,
		})
	}
	return out
}

func externalDirModeToPB(m config.ExternalDirMode) pb.ExternalDirMode {
	switch m {
	case config.ModeReadOnly:
		return pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_ONLY
	case config.ModeReadWrite:
		return pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_WRITE
	default:
		return pb.ExternalDirMode_EXTERNAL_DIR_MODE_UNSPECIFIED
	}
}

func externalDirModeFromPB(m pb.ExternalDirMode) config.ExternalDirMode {
	if m == pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_WRITE {
		return config.ModeReadWrite
	}
	return config.ModeReadOnly
}

func externalDirScopeFromPB(s pb.ExternalDirScope) config.ExternalDirScope {
	switch s {
	case pb.ExternalDirScope_EXTERNAL_DIR_SCOPE_GLOBAL:
		return config.ScopeGlobal
	case pb.ExternalDirScope_EXTERNAL_DIR_SCOPE_CLI:
		return config.ScopeCLI
	default:
		return config.ScopeWorkspace
	}
}
