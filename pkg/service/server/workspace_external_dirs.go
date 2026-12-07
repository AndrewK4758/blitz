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
	"log/slog"
	"runtime"
	"strings"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine"
	"github.com/retail-cortex/blitz/pkg/engine/audit"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

func (h workspaceService) ListExternalDirs(_ context.Context, r req[pb.ListExternalDirsRequest]) (*connect.Response[pb.ListExternalDirsResponse], error) {
	ws, err := canonical(r.Msg.Workspace)
	if err != nil {
		return nil, apiError(connect.CodeInvalidArgument, "INVALID_WORKSPACE", err, "workspace", r.Msg.Workspace)
	}
	dirs, needsReopen, warnings, err := h.s.resolveExternalDirsState(ws)
	if err != nil {
		return nil, apiError(connect.CodeInvalidArgument, "INVALID_EXTERNAL_DIR", err, "workspace", ws)
	}
	return ok(&pb.ListExternalDirsResponse{
		Dirs:            dirs,
		NeedsReopen:     needsReopen,
		SandboxWarnings: warnings,
	})
}

func (h workspaceService) AddExternalDir(ctx context.Context, r req[pb.AddExternalDirRequest]) (*connect.Response[pb.AddExternalDirResponse], error) {
	ws, err := canonical(r.Msg.Workspace)
	if err != nil {
		return nil, apiError(connect.CodeInvalidArgument, "INVALID_WORKSPACE", err, "workspace", r.Msg.Workspace)
	}
	mode, okMode := externalDirModeFromProto(r.Msg.Mode)
	if !okMode {
		return nil, apiError(connect.CodeInvalidArgument, "INVALID_EXTERNAL_DIR", fmt.Errorf("invalid external directory mode %v", r.Msg.Mode), "path", r.Msg.Path)
	}

	existing, wasOpen := h.s.lookupOpenWorkspace(ws)
	var openAudit *audit.Logger
	if wasOpen {
		openAudit = existing.Audit()
	}

	_, canonTarget, err := config.AddExternalDir(h.s.configDir, ws, r.Msg.Path, mode)
	targetForAudit := canonTarget
	if targetForAudit == "" {
		targetForAudit = r.Msg.Path
	}
	if err != nil {
		h.s.logExternalDirAudit(ctx, ws, "add", targetForAudit, mode, false, false, openAudit, err)
		return nil, externalDirAPIError(err, r.Msg.Path)
	}

	reopened, needsReopen := h.s.reopenAfterExternalDirChange(ws, wasOpen)
	h.s.logExternalDirAudit(ctx, ws, "add", canonTarget, mode, reopened, needsReopen, openAudit, nil)

	dirs, currentNeedsReopen, _, listErr := h.s.resolveExternalDirsState(ws)
	if listErr != nil {
		return nil, apiError(connect.CodeInvalidArgument, "INVALID_EXTERNAL_DIR", listErr, "workspace", ws)
	}
	return ok(&pb.AddExternalDirResponse{
		Dirs:        dirs,
		Reopened:    reopened,
		NeedsReopen: needsReopen || currentNeedsReopen,
	})
}

func (h workspaceService) UpdateExternalDir(ctx context.Context, r req[pb.UpdateExternalDirRequest]) (*connect.Response[pb.UpdateExternalDirResponse], error) {
	ws, err := canonical(r.Msg.Workspace)
	if err != nil {
		return nil, apiError(connect.CodeInvalidArgument, "INVALID_WORKSPACE", err, "workspace", r.Msg.Workspace)
	}
	mode, okMode := externalDirModeFromProto(r.Msg.Mode)
	if !okMode {
		return nil, apiError(connect.CodeInvalidArgument, "INVALID_EXTERNAL_DIR", fmt.Errorf("invalid external directory mode %v", r.Msg.Mode), "path", r.Msg.Path)
	}

	existing, wasOpen := h.s.lookupOpenWorkspace(ws)
	var openAudit *audit.Logger
	if wasOpen {
		openAudit = existing.Audit()
	}

	_, canonTarget, err := config.UpdateExternalDir(h.s.configDir, ws, r.Msg.Path, mode)
	targetForAudit := canonTarget
	if targetForAudit == "" {
		targetForAudit = r.Msg.Path
	}
	if err != nil {
		h.s.logExternalDirAudit(ctx, ws, "update", targetForAudit, mode, false, false, openAudit, err)
		return nil, externalDirAPIError(err, r.Msg.Path)
	}

	reopened, needsReopen := h.s.reopenAfterExternalDirChange(ws, wasOpen)
	h.s.logExternalDirAudit(ctx, ws, "update", canonTarget, mode, reopened, needsReopen, openAudit, nil)

	dirs, currentNeedsReopen, _, listErr := h.s.resolveExternalDirsState(ws)
	if listErr != nil {
		return nil, apiError(connect.CodeInvalidArgument, "INVALID_EXTERNAL_DIR", listErr, "workspace", ws)
	}
	return ok(&pb.UpdateExternalDirResponse{
		Dirs:        dirs,
		Reopened:    reopened,
		NeedsReopen: needsReopen || currentNeedsReopen,
	})
}

func (h workspaceService) RemoveExternalDir(ctx context.Context, r req[pb.RemoveExternalDirRequest]) (*connect.Response[pb.RemoveExternalDirResponse], error) {
	ws, err := canonical(r.Msg.Workspace)
	if err != nil {
		return nil, apiError(connect.CodeInvalidArgument, "INVALID_WORKSPACE", err, "workspace", r.Msg.Workspace)
	}

	existing, wasOpen := h.s.lookupOpenWorkspace(ws)
	var openAudit *audit.Logger
	if wasOpen {
		openAudit = existing.Audit()
	}

	_, canonTarget, err := config.RemoveExternalDir(h.s.configDir, ws, r.Msg.Path)
	targetForAudit := canonTarget
	if targetForAudit == "" {
		targetForAudit = r.Msg.Path
	}
	if err != nil {
		h.s.logExternalDirAudit(ctx, ws, "remove", targetForAudit, "", false, false, openAudit, err)
		return nil, externalDirAPIError(err, r.Msg.Path)
	}

	reopened, needsReopen := h.s.reopenAfterExternalDirChange(ws, wasOpen)
	h.s.logExternalDirAudit(ctx, ws, "remove", canonTarget, "", reopened, needsReopen, openAudit, nil)

	dirs, currentNeedsReopen, _, listErr := h.s.resolveExternalDirsState(ws)
	if listErr != nil {
		return nil, apiError(connect.CodeInvalidArgument, "INVALID_EXTERNAL_DIR", listErr, "workspace", ws)
	}
	return ok(&pb.RemoveExternalDirResponse{
		Dirs:        dirs,
		Reopened:    reopened,
		NeedsReopen: needsReopen || currentNeedsReopen,
	})
}

func (s *Server) reopenAfterExternalDirChange(ws string, wasOpen bool) (reopened, needsReopen bool) {
	if !wasOpen {
		return false, false
	}
	if err := s.closeWorkspace(ws); err != nil {
		return false, true
	}
	return true, false
}

func (s *Server) resolveExternalDirsState(ws string) (dirs []*pb.ExternalDir, needsReopen bool, warnings []string, err error) {
	persisted, err := config.EffectiveExternalDirs(s.configDir, ws)
	if err != nil {
		return nil, false, nil, err
	}
	combined := make([]config.ExternalDirEntry, 0, len(persisted)+len(s.cliAddDirs))
	seen := make(map[string]bool, len(persisted)+len(s.cliAddDirs))
	for _, entry := range persisted {
		combined = append(combined, entry)
		if k := externalDirMatchKey(ws, entry.Path); k != "" {
			seen[k] = true
		}
	}
	for _, rawCLI := range s.cliAddDirs {
		canonCLI := config.CanonicalSandboxPath(ws, rawCLI)
		k := externalDirMatchKey(ws, canonCLI)
		if canonCLI == "" || seen[k] {
			continue
		}
		seen[k] = true
		combined = append(combined, config.ExternalDirEntry{
			Path:    canonCLI,
			RawPath: rawCLI,
			Mode:    config.ModeReadWrite,
			Scope:   config.ScopeCLI,
		})
	}

	w, isOpen := s.lookupOpenWorkspace(ws)
	activeMap := map[string]bool{}
	var runtimeNonCLI []config.ExternalDirState
	cliSet := map[string]bool{}
	for _, rawCLI := range s.cliAddDirs {
		if k := externalDirMatchKey(ws, rawCLI); k != "" {
			cliSet[k] = true
		}
	}
	if isOpen {
		warnings = w.SandboxWarnings()
		for _, root := range w.ExternalRoots() {
			k := externalDirMatchKey(ws, root.Dir)
			activeMap[k] = root.Writable
			if cliSet[k] && !isPersistedKey(persisted, ws, k) {
				continue
			}
			runtimeNonCLI = append(runtimeNonCLI, config.ExternalDirState{
				Dir:      root.Dir,
				Writable: root.Writable,
			})
		}
		needsReopen = !config.ExternalDirsEqual(config.StatesFromEntries(persisted), runtimeNonCLI)
	}

	dirs = make([]*pb.ExternalDir, 0, len(combined))
	for _, entry := range combined {
		active := false
		if isOpen {
			k := externalDirMatchKey(ws, entry.Path)
			if writable, ok := activeMap[k]; ok {
				active = writable == (entry.Mode == config.ModeReadWrite)
			}
		}
		dirs = append(dirs, &pb.ExternalDir{
			Path:   entry.Path,
			Mode:   externalDirModeToProto(entry.Mode),
			Scope:  externalDirScopeToProto(entry.Scope),
			Active: active,
		})
	}
	return dirs, needsReopen, warnings, nil
}

func isPersistedKey(persisted []config.ExternalDirEntry, ws, key string) bool {
	for _, entry := range persisted {
		if externalDirMatchKey(ws, entry.Path) == key {
			return true
		}
	}
	return false
}

func (s *Server) logExternalDirAudit(ctx context.Context, ws, action, target string, mode config.ExternalDirMode, reopened, needsReopen bool, openAudit *audit.Logger, opErr error) {
	caller := callerFromContext(ctx)
	slog.Info("external directory configuration",
		"workspace", ws,
		"action", action,
		"path", target,
		"mode", string(mode),
		"reopened", reopened,
		"needs_reopen", needsReopen,
		"caller", caller,
		"error", opErr,
	)

	aud := openAudit
	if aud == nil {
		if cfg, err := config.LoadWorkspace(s.configDir, ws); err == nil && cfg.Audit.Enabled && strings.TrimSpace(cfg.Audit.Dir) != "" {
			if l, oerr := audit.Open(config.ExpandHome(cfg.Audit.Dir), engine.SecretRedactor(cfg)); oerr == nil {
				l.SetWorkspace(ws)
				aud = l
			}
		}
	}
	if aud == nil {
		return
	}

	args := map[string]any{
		"path":         target,
		"reopened":     reopened,
		"needs_reopen": needsReopen,
	}
	if mode != "" {
		args["mode"] = string(mode)
	}
	entry := audit.Entry{
		Kind:      audit.KindExternalDir,
		Workspace: ws,
		Caller:    caller,
		Tool:      action,
		Detail:    target,
		Decision:  string(mode),
		Args:      args,
	}
	if opErr != nil {
		entry.Error = opErr.Error()
	}
	aud.Log(entry)
}

func externalDirAPIError(err error, target string) error {
	switch {
	case errors.Is(err, config.ErrBlockedExternalDir):
		return apiError(connect.CodePermissionDenied, "BLOCKED_EXTERNAL_DIR", err, "path", target)
	case errors.Is(err, config.ErrExternalDirExists):
		return apiError(connect.CodeAlreadyExists, "EXTERNAL_DIR_EXISTS", err, "path", target)
	case errors.Is(err, config.ErrExternalDirNotFound):
		return apiError(connect.CodeNotFound, "EXTERNAL_DIR_NOT_FOUND", err, "path", target)
	case errors.Is(err, config.ErrExternalDirGlobalReadOnly):
		return apiError(connect.CodeFailedPrecondition, "EXTERNAL_DIR_GLOBAL_READONLY", err, "path", target)
	default:
		return apiError(connect.CodeInvalidArgument, "INVALID_EXTERNAL_DIR", err, "path", target)
	}
}

func externalDirModeFromProto(m pb.ExternalDirMode) (config.ExternalDirMode, bool) {
	switch m {
	case pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_ONLY:
		return config.ModeReadOnly, true
	case pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_WRITE:
		return config.ModeReadWrite, true
	default:
		return "", false
	}
}

func externalDirModeToProto(m config.ExternalDirMode) pb.ExternalDirMode {
	if m == config.ModeReadWrite {
		return pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_WRITE
	}
	return pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_ONLY
}

func externalDirScopeToProto(s config.ExternalDirScope) pb.ExternalDirScope {
	switch s {
	case config.ScopeGlobal:
		return pb.ExternalDirScope_EXTERNAL_DIR_SCOPE_GLOBAL
	case config.ScopeCLI:
		return pb.ExternalDirScope_EXTERNAL_DIR_SCOPE_CLI
	default:
		return pb.ExternalDirScope_EXTERNAL_DIR_SCOPE_WORKSPACE
	}
}

func externalDirMatchKey(ws, raw string) string {
	k := config.CanonicalSandboxPath(ws, raw)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(k)
	}
	return k
}
