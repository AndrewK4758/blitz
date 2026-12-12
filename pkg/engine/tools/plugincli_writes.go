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

package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
)

// StagedPluginChanges holds pending workspace writes produced by a plugin
// micro-CLI until the user confirms or discards them (PLG-53).
// Implements: PLG-53
type StagedPluginChanges struct {
	ApplyToken  string
	PluginName  string
	Command     string
	Diff        string
	Changed     []string
	Deleted     []string
	NeedsReload bool
	Result      *PluginCLIResult
	CreatedAt   time.Time

	ws      *Workspace
	cp      *wsCopy
	changes []wsChange
	scope   *writeScopeMatcher
	mu      sync.Mutex
	done    bool
}

// Dir returns the temporary wsCopy directory backing these staged changes.
func (s *StagedPluginChanges) Dir() string {
	if s == nil || s.cp == nil {
		return ""
	}
	return s.cp.dir
}

// Apply verifies TOCTOU unchanged, write_scope, and blocked-path rules, then
// atomically writes all staged changes to the workspace with a /undo checkpoint.
// Implements: PLG-53
func (s *StagedPluginChanges) Apply(ctx context.Context) (changed, deleted []string, err error) {
	if s == nil || s.ws == nil || s.cp == nil || !s.claim() {
		return nil, nil, ErrPluginApplyExpired
	}
	defer s.cp.remove()

	paths := make([]string, len(s.changes))
	for i, ch := range s.changes {
		paths[i] = filepath.FromSlash(ch.path)
	}
	unlock, err := s.ws.lockPaths(ctx, paths...)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	label := fmt.Sprintf("/plugin %s %s", s.PluginName, s.Command)
	if _, err := s.cp.applyLocked(ctx, s.ws, s.changes, s.scope, label); err != nil {
		return nil, nil, err
	}
	return append([]string(nil), s.Changed...), append([]string(nil), s.Deleted...), nil
}

// Discard removes the temporary wsCopy directory without modifying the workspace.
// Implements: PLG-53
func (s *StagedPluginChanges) Discard() {
	if s == nil || !s.claim() {
		return
	}
	if s.cp != nil {
		s.cp.remove()
	}
}

func (s *StagedPluginChanges) claim() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return false
	}
	s.done = true
	return true
}

func (p *PluginCLI) finishWorkspaceWrites(ctx context.Context, cp *wsCopy, scope *writeScopeMatcher, req PluginCLIRequest, out *PluginCLIResult) (*StagedPluginChanges, error) {
	changes, err := cp.changes()
	if err != nil {
		return nil, fmt.Errorf("reading plugin workspace changes: %w", err)
	}
	if len(changes) == 0 {
		return nil, nil
	}
	if err := validateChanges(p.ws, changes, scope); err != nil {
		return nil, err
	}
	changedFiles, deletedFiles, lockPaths := splitChangePaths(changes)
	out.Changed, out.Deleted, out.Diff = changedFiles, deletedFiles, cp.diff(p.ws, changes)

	if req.ReviewWrites && !req.FromAgent {
		return p.stagePluginWrites(cp, scope, changes, req, out)
	}
	if err := p.applyPluginWrites(ctx, cp, scope, changes, lockPaths, req, out); err != nil {
		out.Changed, out.Deleted = nil, nil
		return nil, err
	}
	return nil, nil
}

func splitChangePaths(changes []wsChange) (changed, deleted, lockPaths []string) {
	for _, ch := range changes {
		lockPaths = append(lockPaths, filepath.FromSlash(ch.path))
		if ch.deleted {
			deleted = append(deleted, ch.path)
		} else {
			changed = append(changed, ch.path)
		}
	}
	return changed, deleted, lockPaths
}

func (p *PluginCLI) stagePluginWrites(cp *wsCopy, scope *writeScopeMatcher, changes []wsChange, req PluginCLIRequest, out *PluginCLIResult) (*StagedPluginChanges, error) {
	token, err := randomApplyToken()
	if err != nil {
		return nil, err
	}
	return &StagedPluginChanges{
		ApplyToken:  token,
		PluginName:  req.Plugin.Name,
		Command:     req.Command,
		Diff:        out.Diff,
		Changed:     append([]string(nil), out.Changed...),
		Deleted:     append([]string(nil), out.Deleted...),
		NeedsReload: out.NeedsReload,
		Result:      out,
		CreatedAt:   time.Now().UTC(),
		ws:          p.ws,
		cp:          cp,
		changes:     changes,
		scope:       scope,
	}, nil
}

func (p *PluginCLI) applyPluginWrites(ctx context.Context, cp *wsCopy, scope *writeScopeMatcher, changes []wsChange, lockPaths []string, req PluginCLIRequest, out *PluginCLIResult) error {
	unlock, err := p.ws.lockPaths(ctx, lockPaths...)
	if err != nil {
		return err
	}
	defer unlock()

	if req.FromAgent && req.ReviewWrites {
		if p.hooks == nil {
			return errors.New("approval hooks unavailable for plugin workspace writes")
		}
		targets := append(append([]string(nil), out.Changed...), out.Deleted...)
		if err := p.hooks.Approve(ctx, api.ApprovalRequest{
			Tool:    "run_plugin_command",
			Kind:    api.ActionWrite,
			MustAsk: true,
			Detail:  fmt.Sprintf("Keep the changes plugin %s (%s) made: %s", req.Plugin.Name, req.Command, strings.Join(targets, ", ")),
			Diff:    out.Diff,
			Targets: targets,
			Deletes: out.Deleted,
		}); err != nil {
			return err
		}
	}
	label := ""
	if !req.FromAgent {
		label = fmt.Sprintf("/plugin %s %s", req.Plugin.Name, req.Command)
	}
	_, err = cp.applyLocked(ctx, p.ws, changes, scope, label)
	return err
}

func randomApplyToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
