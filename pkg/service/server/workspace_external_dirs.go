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
	includeContext := true
	if r.Msg.IncludeContext != nil {
		includeContext = *r.Msg.IncludeContext
	}
	res, err := h.s.mutateExternalDir(ctx, r.Msg.Workspace, r.Msg.Path, "add", r.Msg.Mode, true, &includeContext, func(ws string, mode config.ExternalDirMode) (string, error) {
		_, canonTarget, err := config.AddExternalDirWithContext(h.s.configDir, ws, r.Msg.Path, mode, includeContext)
		return canonTarget, err
	})
	if err != nil {
		return nil, err
	}
	return ok(&pb.AddExternalDirResponse{
		Dirs:        res.dirs,
		Reopened:    res.reopened,
		NeedsReopen: res.needsReopen,
	})
}

func (h workspaceService) UpdateExternalDir(ctx context.Context, r req[pb.UpdateExternalDirRequest]) (*connect.Response[pb.UpdateExternalDirResponse], error) {
	requireMode := r.Msg.IncludeContext == nil
	res, err := h.s.mutateExternalDir(ctx, r.Msg.Workspace, r.Msg.Path, "update", r.Msg.Mode, requireMode, r.Msg.IncludeContext, func(ws string, mode config.ExternalDirMode) (string, error) {
		_, canonTarget, err := config.UpdateExternalDirWithOptions(h.s.configDir, ws, r.Msg.Path, config.ExternalDirUpdate{
			Mode:           mode,
			IncludeContext: r.Msg.IncludeContext,
		})
		return canonTarget, err
	})
	if err != nil {
		return nil, err
	}
	return ok(&pb.UpdateExternalDirResponse{
		Dirs:        res.dirs,
		Reopened:    res.reopened,
		NeedsReopen: res.needsReopen,
	})
}

func (h workspaceService) RemoveExternalDir(ctx context.Context, r req[pb.RemoveExternalDirRequest]) (*connect.Response[pb.RemoveExternalDirResponse], error) {
	res, err := h.s.mutateExternalDir(ctx, r.Msg.Workspace, r.Msg.Path, "remove", 0, false, nil, func(ws string, _ config.ExternalDirMode) (string, error) {
		_, canonTarget, err := config.RemoveExternalDir(h.s.configDir, ws, r.Msg.Path)
		return canonTarget, err
	})
	if err != nil {
		return nil, err
	}
	return ok(&pb.RemoveExternalDirResponse{
		Dirs:        res.dirs,
		Reopened:    res.reopened,
		NeedsReopen: res.needsReopen,
	})
}

type externalDirMutationResult struct {
	dirs        []*pb.ExternalDir
	reopened    bool
	needsReopen bool
}

func (s *Server) mutateExternalDir(
	ctx context.Context,
	rawWorkspace, rawPath, action string,
	protoMode pb.ExternalDirMode,
	requireMode bool,
	includeContext *bool,
	mutate func(ws string, mode config.ExternalDirMode) (string, error),
) (externalDirMutationResult, error) {
	ws, err := canonical(rawWorkspace)
	if err != nil {
		return externalDirMutationResult{}, apiError(connect.CodeInvalidArgument, "INVALID_WORKSPACE", err, "workspace", rawWorkspace)
	}
	var mode config.ExternalDirMode
	if protoMode != pb.ExternalDirMode_EXTERNAL_DIR_MODE_UNSPECIFIED || requireMode {
		var okMode bool
		mode, okMode = externalDirModeFromProto(protoMode)
		if !okMode {
			return externalDirMutationResult{}, apiError(connect.CodeInvalidArgument, "INVALID_EXTERNAL_DIR", fmt.Errorf("invalid external directory mode %v", protoMode), "path", rawPath)
		}
	}

	existing, wasOpen := s.lookupOpenWorkspace(ws)
	var openAudit *audit.Logger
	if wasOpen {
		openAudit = existing.Audit()
	}
	prevPersisted, prevErr := config.EffectiveExternalDirs(s.configDir, ws)

	canonTarget, err := mutate(ws, mode)
	targetForAudit := canonTarget
	if targetForAudit == "" {
		targetForAudit = rawPath
	}
	if err != nil {
		s.logExternalDirAudit(ctx, ws, action, targetForAudit, mode, includeContext, false, false, openAudit, err)
		return externalDirMutationResult{}, externalDirAPIError(err, rawPath)
	}

	var reopened, needsReopen bool
	if wasOpen {
		persisted, perr := config.EffectiveExternalDirs(s.configDir, ws)
		_, runtimeNonCLI := s.collectRuntimeExternalStates(ws, existing, persisted)
		prevStates := config.StatesFromEntries(prevPersisted)
		nextStates := config.StatesFromEntries(persisted)
		switch {
		case prevErr == nil && perr == nil && config.ExternalDirsEqual(prevStates, nextStates) && config.ExternalDirsEqual(nextStates, runtimeNonCLI):
			// No-op: persisted and runtime external dir states already match.
		case action == "update" && prevErr == nil && perr == nil && config.ExternalMountsEqual(prevStates, nextStates) && config.ExternalMountsEqual(nextStates, runtimeNonCLI):
			var rerr error
			needsReopen, rerr = existing.ReloadExternalContext(ctx)
			if rerr != nil {
				needsReopen = true
			}
		default:
			reopened, needsReopen = s.reopenAfterExternalDirChange(ws)
		}
	}
	s.logExternalDirAudit(ctx, ws, action, canonTarget, mode, includeContext, reopened, needsReopen, openAudit, nil)

	dirs, currentNeedsReopen, _, listErr := s.resolveExternalDirsState(ws)
	if listErr != nil {
		return externalDirMutationResult{}, apiError(connect.CodeInvalidArgument, "INVALID_EXTERNAL_DIR", listErr, "workspace", ws)
	}
	return externalDirMutationResult{
		dirs:        dirs,
		reopened:    reopened,
		needsReopen: needsReopen || currentNeedsReopen,
	}, nil
}

func (s *Server) reopenAfterExternalDirChange(ws string) (reopened, needsReopen bool) {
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
		if k := config.CanonicalSandboxKey(ws, entry.Path); k != "" {
			seen[k] = true
		}
	}
	var cliFilesOnly map[string]bool
	if len(s.cliAddDirs) > 0 {
		cliFilesOnly = map[string]bool{}
		if cfg, lerr := config.LoadWorkspace(s.configDir, ws); lerr == nil {
			for _, p := range cfg.Sandbox.FilesOnlyPaths {
				if k := config.CanonicalSandboxKey(ws, p); k != "" {
					cliFilesOnly[k] = true
				}
			}
		}
	}
	for _, rawCLI := range s.cliAddDirs {
		canonCLI := config.CanonicalSandboxPath(ws, rawCLI)
		k := config.CanonicalSandboxKey(ws, canonCLI)
		if canonCLI == "" || seen[k] {
			continue
		}
		seen[k] = true
		combined = append(combined, config.ExternalDirEntry{
			Path:           canonCLI,
			RawPath:        rawCLI,
			Mode:           config.ModeReadWrite,
			IncludeContext: !cliFilesOnly[k],
			Scope:          config.ScopeCLI,
		})
	}

	w, isOpen := s.lookupOpenWorkspace(ws)
	if isOpen {
		warnings = w.SandboxWarnings()
	}
	activeMap, runtimeNonCLI := s.collectRuntimeExternalStates(ws, w, persisted)
	if isOpen {
		needsReopen = !config.ExternalDirsEqual(config.StatesFromEntries(persisted), runtimeNonCLI)
	}

	dirs = make([]*pb.ExternalDir, 0, len(combined))
	for _, entry := range combined {
		active := false
		if isOpen {
			k := config.CanonicalSandboxKey(ws, entry.Path)
			if st, ok := activeMap[k]; ok {
				active = st.Writable == (entry.Mode == config.ModeReadWrite) && st.FilesOnly == !entry.IncludeContext
			}
		}
		dirs = append(dirs, &pb.ExternalDir{
			Path:           entry.Path,
			Mode:           externalDirModeToProto(entry.Mode),
			Scope:          externalDirScopeToProto(entry.Scope),
			Active:         active,
			IncludeContext: new(entry.IncludeContext),
		})
	}
	return dirs, needsReopen, warnings, nil
}

func (s *Server) collectRuntimeExternalStates(ws string, w *workspace, persisted []config.ExternalDirEntry) (map[string]config.ExternalDirState, []config.ExternalDirState) {
	activeMap := map[string]config.ExternalDirState{}
	if w == nil {
		return activeMap, nil
	}
	cliSet := map[string]bool{}
	for _, rawCLI := range s.cliAddDirs {
		if k := config.CanonicalSandboxKey(ws, rawCLI); k != "" {
			cliSet[k] = true
		}
	}
	var runtimeNonCLI []config.ExternalDirState
	for _, r := range w.ExternalRoots() {
		st := config.ExternalDirState{
			Dir:       r.Dir,
			Writable:  r.Writable,
			FilesOnly: r.FilesOnly,
		}
		k := config.CanonicalSandboxKey(ws, st.Dir)
		activeMap[k] = st
		if cliSet[k] && !isPersistedKey(persisted, ws, k) {
			continue
		}
		runtimeNonCLI = append(runtimeNonCLI, st)
	}
	return activeMap, runtimeNonCLI
}

func isPersistedKey(persisted []config.ExternalDirEntry, ws, key string) bool {
	for _, entry := range persisted {
		if config.CanonicalSandboxKey(ws, entry.Path) == key {
			return true
		}
	}
	return false
}

func (s *Server) logExternalDirAudit(ctx context.Context, ws, action, target string, mode config.ExternalDirMode, includeContext *bool, reopened, needsReopen bool, openAudit *audit.Logger, opErr error) {
	caller := callerFromContext(ctx)
	logArgs := []any{
		"workspace", ws,
		"action", action,
		"path", target,
		"mode", string(mode),
		"reopened", reopened,
		"needs_reopen", needsReopen,
		"caller", caller,
		"error", opErr,
	}
	if includeContext != nil {
		logArgs = append(logArgs, "include_context", *includeContext)
	}
	slog.Info("external directory configuration", logArgs...)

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
	if includeContext != nil {
		args["include_context"] = *includeContext
	}
	decision := string(mode)
	if decision == "" && includeContext != nil {
		decision = fmt.Sprintf("include_context=%t", *includeContext)
	}
	entry := audit.Entry{
		Kind:      audit.KindExternalDir,
		Workspace: ws,
		Caller:    caller,
		Tool:      action,
		Detail:    target,
		Decision:  decision,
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
