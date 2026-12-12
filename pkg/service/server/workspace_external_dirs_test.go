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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine"
	"github.com/retail-cortex/blitz/pkg/engine/audit"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genai"
)

func readAuditEntries(t *testing.T, path string) []audit.Entry {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var out []audit.Entry
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e audit.Entry
		require.NoError(t, json.Unmarshal([]byte(line), &e))
		out = append(out, e)
	}
	return out
}

func TestExternalDirsServiceLifecycleAndAudit(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MODENV_PREFIX", "")

	ws := t.TempDir()
	roExt := t.TempDir()
	rwExt := t.TempDir()
	globalExt := t.TempDir()
	cliExt := t.TempDir()
	auditDir := filepath.Join(t.TempDir(), "audit")

	globalCfg := filepath.Join(home, ".blitz")
	require.NoError(t, os.MkdirAll(globalCfg, 0o700))
	globalTOML := strings.Join([]string{
		"[audit]",
		"enabled = true",
		"dir = " + strconv.Quote(auditDir),
		"",
		"[sandbox]",
		"read_only_paths = [" + strconv.Quote(globalExt) + "]",
	}, "\n") + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(globalCfg, ".env.toml"), []byte(globalTOML), 0o600))

	s := New(func(ctx context.Context, dir string) (*engine.Workspace, error) {
		cfg, err := config.LoadWorkspace("", dir)
		if err != nil {
			return nil, err
		}
		cfg.Tools.WorkspaceDir = dir
		cfg.Session.StorageDir = t.TempDir()
		cfg.Images.Dir = t.TempDir()
		cfg.Sandbox.AllowedPaths = append(cfg.Sandbox.AllowedPaths, cliExt)
		return engine.Open(ctx, cfg, engine.Options{
			Model: runtime.NewMockLLM("gemini-3.8-flash", genai.NewContentFromText("ok", genai.RoleModel)),
		})
	}, WithCLIAddDirs([]string{cliExt}))
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(func() { srv.Close(); s.Close() })

	w := pb.NewWorkspaceServiceClient(http.DefaultClient, srv.URL)
	ctx := context.Background()

	// Closed workspace is not opened eagerly when listing or mutating.
	listResp, err := w.ListExternalDirs(ctx, connect.NewRequest(&pb.ListExternalDirsRequest{Workspace: ws}))
	require.NoError(t, err)
	assert.Empty(t, s.openDirs(), "ListExternalDirs must not open a closed workspace")
	assert.False(t, listResp.Msg.NeedsReopen)
	require.Len(t, listResp.Msg.Dirs, 2) // globalExt + cliExt

	addRO, err := w.AddExternalDir(ctx, connect.NewRequest(&pb.AddExternalDirRequest{
		Workspace: ws,
		Path:      roExt,
		Mode:      pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_ONLY,
	}))
	require.NoError(t, err)
	assert.False(t, addRO.Msg.Reopened)
	assert.False(t, addRO.Msg.NeedsReopen)
	assert.Empty(t, s.openDirs(), "AddExternalDir on a closed workspace must keep it closed")

	// Verify closed-workspace audit record was written with "local" fallback.
	auditFiles, err := filepath.Glob(filepath.Join(auditDir, "audit-*.jsonl"))
	require.NoError(t, err)
	require.NotEmpty(t, auditFiles)
	entries := readAuditEntries(t, auditFiles[0])
	require.NotEmpty(t, entries)
	last := entries[len(entries)-1]
	assert.Equal(t, audit.KindExternalDir, last.Kind)
	assert.Equal(t, "local", last.Caller)
	assert.Equal(t, "add", last.Tool)
	assert.Equal(t, config.CanonicalSandboxPath(ws, roExt), last.Detail)
	assert.Equal(t, true, last.Args["include_context"])

	// UpdateExternalDir toggling include_context also records include_context in audit Args.
	_, err = w.UpdateExternalDir(ctx, connect.NewRequest(&pb.UpdateExternalDirRequest{
		Workspace:      ws,
		Path:           roExt,
		Mode:           pb.ExternalDirMode_EXTERNAL_DIR_MODE_UNSPECIFIED,
		IncludeContext: new(false),
	}))
	require.NoError(t, err)
	entries = readAuditEntries(t, auditFiles[0])
	updEntry := entries[len(entries)-1]
	assert.Equal(t, "update", updEntry.Tool)
	assert.Equal(t, false, updEntry.Args["include_context"])
	assert.Equal(t, "include_context=false", updEntry.Decision)

	// Reset back to include_context=true before testing open workspace.
	_, err = w.UpdateExternalDir(ctx, connect.NewRequest(&pb.UpdateExternalDirRequest{
		Workspace:      ws,
		Path:           roExt,
		Mode:           pb.ExternalDirMode_EXTERNAL_DIR_MODE_UNSPECIFIED,
		IncludeContext: new(true),
	}))
	require.NoError(t, err)

	// Open the workspace and inspect active roots + GetSandbox warnings slice.
	sbResp, err := w.GetSandbox(ctx, connect.NewRequest(&pb.GetSandboxRequest{Workspace: ws}))
	require.NoError(t, err)
	assert.NotEmpty(t, sbResp.Msg.Summary)

	listOpen, err := w.ListExternalDirs(ctx, connect.NewRequest(&pb.ListExternalDirsRequest{Workspace: ws}))
	require.NoError(t, err)
	assert.False(t, listOpen.Msg.NeedsReopen)
	for _, d := range listOpen.Msg.Dirs {
		assert.True(t, d.Active, "expected %s to be active after open", d.Path)
	}

	// Mutating an idle open workspace closes it cleanly (reopened=true).
	addRW, err := w.AddExternalDir(ctx, connect.NewRequest(&pb.AddExternalDirRequest{
		Workspace: ws,
		Path:      rwExt,
		Mode:      pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_WRITE,
	}))
	require.NoError(t, err)
	assert.True(t, addRW.Msg.Reopened)
	assert.False(t, addRW.Msg.NeedsReopen)
	assert.Empty(t, s.openDirs())

	// Typed error reason checks.
	_, err = w.AddExternalDir(ctx, connect.NewRequest(&pb.AddExternalDirRequest{
		Workspace: ws,
		Path:      home,
		Mode:      pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_ONLY,
	}))
	code, info := errorReason(t, err)
	assert.Equal(t, connect.CodePermissionDenied, code)
	assert.Equal(t, "BLOCKED_EXTERNAL_DIR", info.Reason)

	_, err = w.AddExternalDir(ctx, connect.NewRequest(&pb.AddExternalDirRequest{
		Workspace: ws,
		Path:      roExt,
		Mode:      pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_ONLY,
	}))
	code, info = errorReason(t, err)
	assert.Equal(t, connect.CodeAlreadyExists, code)
	assert.Equal(t, "EXTERNAL_DIR_EXISTS", info.Reason)

	_, err = w.UpdateExternalDir(ctx, connect.NewRequest(&pb.UpdateExternalDirRequest{
		Workspace: ws,
		Path:      globalExt,
		Mode:      pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_WRITE,
	}))
	code, info = errorReason(t, err)
	assert.Equal(t, connect.CodeFailedPrecondition, code)
	assert.Equal(t, "EXTERNAL_DIR_GLOBAL_READONLY", info.Reason)

	_, err = w.RemoveExternalDir(ctx, connect.NewRequest(&pb.RemoveExternalDirRequest{
		Workspace: ws,
		Path:      filepath.Join(t.TempDir(), "missing"),
	}))
	code, info = errorReason(t, err)
	assert.Equal(t, connect.CodeNotFound, code)
	assert.Equal(t, "EXTERNAL_DIR_NOT_FOUND", info.Reason)

	_, err = w.AddExternalDir(ctx, connect.NewRequest(&pb.AddExternalDirRequest{
		Workspace: ws,
		Path:      ws,
		Mode:      pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_ONLY,
	}))
	code, info = errorReason(t, err)
	assert.Equal(t, connect.CodeInvalidArgument, code)
	assert.Equal(t, "INVALID_EXTERNAL_DIR", info.Reason)
}

func TestExternalDirsBusyReopenAndSaveConfigFile(t *testing.T) {
	c, s := serveEvery(t, nil, call("create_file", map[string]any{"path": "a.txt", "content": "a"}), genai.NewContentFromText("done", genai.RoleModel))
	ws := t.TempDir()
	ext := t.TempDir()
	ext2 := t.TempDir()
	ctx := context.Background()

	sess, err := c.sessions.NewSession(ctx, connect.NewRequest(&pb.NewSessionRequest{Workspace: ws}))
	require.NoError(t, err)
	stream, err := c.sessions.RunTurn(ctx, connect.NewRequest(&pb.RunTurnRequest{
		Workspace: ws,
		SessionId: sess.Msg.Session.Id,
		Turn:      &pb.Turn{Text: "go"},
	}))
	require.NoError(t, err)

	for stream.Receive() {
		if ar := stream.Msg().Event.GetApprovalRequest(); ar != nil {
			// While turn runs: AddExternalDir persists and sets needs_reopen=true.
			res, aerr := c.workspaces.AddExternalDir(ctx, connect.NewRequest(&pb.AddExternalDirRequest{
				Workspace: ws,
				Path:      ext,
				Mode:      pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_ONLY,
			}))
			require.NoError(t, aerr)
			assert.False(t, res.Msg.Reopened)
			assert.True(t, res.Msg.NeedsReopen)

			listRes, lerr := c.workspaces.ListExternalDirs(ctx, connect.NewRequest(&pb.ListExternalDirsRequest{Workspace: ws}))
			require.NoError(t, lerr)
			assert.True(t, listRes.Msg.NeedsReopen)
			require.Len(t, listRes.Msg.Dirs, 1)
			assert.False(t, listRes.Msg.Dirs[0].Active, "new dir is not mounted until reopen")

			// SaveConfigFile mutating sandbox.read_only_paths also reports busy problem instead of tearing down active turn.
			saveRes, serr := c.config.SaveConfigFile(ctx, connect.NewRequest(&pb.SaveConfigFileRequest{
				Workspace: ws,
				Text:      fmt.Sprintf("[sandbox]\nread_only_paths = [%s, %s]\n", strconv.Quote(ext), strconv.Quote(ext2)),
			}))
			require.NoError(t, serr)
			require.NotEmpty(t, saveRes.Msg.Change.Problems)
			assert.Contains(t, saveRes.Msg.Change.Problems[0], "reopening the workspace when idle")

			_, err = c.sessions.Approve(ctx, connect.NewRequest(&pb.ApproveRequest{
				Workspace: ws,
				RequestId: ar.RequestId,
				Decision:  pb.Decision_DECISION_DENY,
			}))
			require.NoError(t, err)
		}
	}

	// Once turn finishes, UpdateExternalDir closes the now-idle workspace cleanly.
	updRes, err := c.workspaces.UpdateExternalDir(ctx, connect.NewRequest(&pb.UpdateExternalDirRequest{
		Workspace: ws,
		Path:      ext,
		Mode:      pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_WRITE,
	}))
	require.NoError(t, err)
	assert.True(t, updRes.Msg.Reopened)
	assert.False(t, updRes.Msg.NeedsReopen)
	assert.Empty(t, s.openDirs())

	// SaveConfigFile on workspace scope removing sandbox path closes idle reopened workspace cleanly.
	_, err = c.workspaces.GetSandbox(ctx, connect.NewRequest(&pb.GetSandboxRequest{Workspace: ws}))
	require.NoError(t, err)
	assert.NotEmpty(t, s.openDirs())

	saveIdle, err := c.config.SaveConfigFile(ctx, connect.NewRequest(&pb.SaveConfigFileRequest{
		Workspace: ws,
		Text:      "[ui]\ntheme = \"dark\"\n",
	}))
	require.NoError(t, err)
	assert.Empty(t, saveIdle.Msg.Change.Problems)
	assert.Empty(t, s.openDirs(), "SaveConfigFile changing sandbox.* must close idle open workspace")
}

func TestExternalDirAuditWithCaller(t *testing.T) {
	_, s := serve(t, nil, genai.NewContentFromText("ok", genai.RoleModel))
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	auditDir := filepath.Join(t.TempDir(), "audit")
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".blitz"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".blitz", ".env.toml"), []byte(fmt.Sprintf("[audit]\nenabled = true\ndir = %s\n", strconv.Quote(auditDir))), 0o600))

	ws := t.TempDir()
	ext := t.TempDir()
	h := workspaceService{s: s}

	ctx := WithCaller(context.Background(), "principal-99")
	_, err = h.AddExternalDir(ctx, connect.NewRequest(&pb.AddExternalDirRequest{
		Workspace: ws,
		Path:      ext,
		Mode:      pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_ONLY,
	}))
	require.NoError(t, err)

	auditFiles, err := filepath.Glob(filepath.Join(auditDir, "audit-*.jsonl"))
	require.NoError(t, err)
	require.NotEmpty(t, auditFiles)
	entries := readAuditEntries(t, auditFiles[0])
	require.NotEmpty(t, entries)
	assert.Equal(t, "principal-99", entries[len(entries)-1].Caller)
}

func TestExternalDirsErrorAndCLIDedupPaths(t *testing.T) {
	c, s := serve(t, nil, genai.NewContentFromText("ok", genai.RoleModel))
	ctx := context.Background()
	ws := t.TempDir()
	ext := t.TempDir()
	cliOnly := t.TempDir()
	h := workspaceService{s: s}

	// Unspecified mode returns INVALID_EXTERNAL_DIR.
	_, err := h.AddExternalDir(ctx, connect.NewRequest(&pb.AddExternalDirRequest{
		Workspace: ws,
		Path:      ext,
		Mode:      pb.ExternalDirMode_EXTERNAL_DIR_MODE_UNSPECIFIED,
	}))
	require.Error(t, err)
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))

	_, err = h.UpdateExternalDir(ctx, connect.NewRequest(&pb.UpdateExternalDirRequest{
		Workspace: ws,
		Path:      ext,
		Mode:      pb.ExternalDirMode_EXTERNAL_DIR_MODE_UNSPECIFIED,
	}))
	require.Error(t, err)
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))

	// Add then open workspace so RemoveExternalDir captures openAudit and reopens.
	_, err = h.AddExternalDir(ctx, connect.NewRequest(&pb.AddExternalDirRequest{
		Workspace: ws,
		Path:      ext,
		Mode:      pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_ONLY,
	}))
	require.NoError(t, err)
	_, err = c.workspaces.GetSandbox(ctx, connect.NewRequest(&pb.GetSandboxRequest{Workspace: ws}))
	require.NoError(t, err)
	s.cliAddDirs = []string{ext, cliOnly}

	listed, err := h.ListExternalDirs(ctx, connect.NewRequest(&pb.ListExternalDirsRequest{Workspace: ws}))
	require.NoError(t, err)
	require.Len(t, listed.Msg.Dirs, 2)

	remRes, err := h.RemoveExternalDir(ctx, connect.NewRequest(&pb.RemoveExternalDirRequest{
		Workspace: ws,
		Path:      ext,
	}))
	require.NoError(t, err)
	assert.True(t, remRes.Msg.Reopened)

	// Malformed workspace TOML surfaces INVALID_EXTERNAL_DIR on ListExternalDirs.
	wsToml := filepath.Join(config.WorkspaceSettingsDir(s.configDir, ws), ".env.toml")
	require.NoError(t, os.WriteFile(wsToml, []byte("[sandbox\nbad"), 0o600))
	_, err = h.ListExternalDirs(ctx, connect.NewRequest(&pb.ListExternalDirsRequest{Workspace: ws}))
	require.Error(t, err)
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
}

func writeSrvFile(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
}

func TestExternalContextLiveReloadExternalAgentsSkillsSpecsAndTrust(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MODENV_PREFIX", "")

	ws := t.TempDir()
	extDir := t.TempDir()
	extReal, err := filepath.EvalSymlinks(extDir)
	require.NoError(t, err)

	writeSrvFile(t, extDir, ".agents/skills/ext-check/SKILL.md", "---\nname: ext-check\ndescription: check script\nscripts:\n  - name: check\n    language: python\n    relative_path: scripts/check.py\n  - name: hidden_env\n    language: python\n    relative_path: .env\n---\nRun check.\n")
	writeSrvFile(t, extDir, ".agents/skills/ext-check/scripts/check.py", "print(\"ok\")\n")
	writeSrvFile(t, extDir, ".agents/skills/ext-check/.env", "API_TOKEN=secret\n")
	writeSrvFile(t, extDir, ".agents/skills/ext-check/.git/config", "[core]\n\trepositoryformatversion = 0\n")
	writeSrvFile(t, extDir, ".agents/skills/.git/hidden-skill/SKILL.md", "---\nname: hidden-skill\ndescription: git skill\nscripts:\n  - name: bad\n    language: python\n    relative_path: scripts/bad.py\n---\nHidden.\n")
	writeSrvFile(t, extDir, ".agents/skills/.git/hidden-skill/scripts/bad.py", "print('bad')\n")
	writeSrvFile(t, extDir, "extra-skills/ext-blocked-only/SKILL.md", "---\nname: ext-blocked-only\ndescription: only blocked script\nscripts:\n  - name: hidden_env\n    language: python\n    relative_path: .env\n---\nOnly blocked.\n")
	writeSrvFile(t, extDir, "extra-skills/ext-blocked-only/.env", "SECRET=1\n")
	writeSrvFile(t, extDir, ".agents/agents/ext-reviewer.md", "---\nname: ext-reviewer\ndescription: reviewer\ntools: [read_file]\n---\nReview carefully.\n")
	writeSrvFile(t, extDir, ".blitz/commands/ext-cmd.md", "---\ndescription: ext command\n---\nDo work $ARGUMENTS\n")
	writeSrvFile(t, extDir, ".agents/specs/001-ext.md", "# 001 External\n\nStatus: draft\n\n- EXT-1 Requirement.\n\nDone when tested.\n")

	s := New(func(ctx context.Context, dir string) (*engine.Workspace, error) {
		cfg, err := config.LoadWorkspace("", dir)
		if err != nil {
			return nil, err
		}
		cfg.Tools.WorkspaceDir = dir
		cfg.Session.StorageDir = t.TempDir()
		cfg.Images.Dir = t.TempDir()
		return engine.Open(ctx, cfg, engine.Options{
			Model: runtime.NewMockLLM("gemini-3.8-flash", genai.NewContentFromText("ok", genai.RoleModel)),
		})
	})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(func() { srv.Close(); s.Close() })

	w := pb.NewWorkspaceServiceClient(http.DefaultClient, srv.URL)
	cfgCli := pb.NewConfigServiceClient(http.DefaultClient, srv.URL)
	ctx := context.Background()

	_, err = w.AddExternalDir(ctx, connect.NewRequest(&pb.AddExternalDirRequest{
		Workspace: ws,
		Path:      extDir,
		Mode:      pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_ONLY,
	}))
	require.NoError(t, err)
	_, err = w.GetSandbox(ctx, connect.NewRequest(&pb.GetSandboxRequest{Workspace: ws}))
	require.NoError(t, err)
	openBefore := s.openDirs()
	require.NotEmpty(t, openBefore)

	listed, err := w.ListExternalDirs(ctx, connect.NewRequest(&pb.ListExternalDirsRequest{Workspace: ws}))
	require.NoError(t, err)
	require.Len(t, listed.Msg.Dirs, 1)
	require.NotNil(t, listed.Msg.Dirs[0].IncludeContext)
	assert.True(t, *listed.Msg.Dirs[0].IncludeContext)
	assert.True(t, listed.Msg.Dirs[0].Active)

	// External attribution fields + SK-108 initial block on unreviewed script skill.
	skRes, err := w.ListSkills(ctx, connect.NewRequest(&pb.ListSkillsRequest{Workspace: ws}))
	require.NoError(t, err)
	var extSkill *pb.SkillInfo
	for _, sk := range skRes.Msg.Skills {
		if sk.Name == "ext-check" {
			extSkill = sk
		}
	}
	require.NotNil(t, extSkill)
	assert.Equal(t, extReal, extSkill.OriginRoot)
	assert.True(t, extSkill.ReadOnly)
	assert.NotEmpty(t, extSkill.Blocked)

	cmdRes, err := w.ListCommands(ctx, connect.NewRequest(&pb.ListCommandsRequest{Workspace: ws}))
	require.NoError(t, err)
	var extCmd *pb.Command
	for _, cmd := range cmdRes.Msg.Commands {
		if cmd.Name == "ext-cmd" {
			extCmd = cmd
		}
	}
	require.NotNil(t, extCmd)
	assert.Equal(t, extReal, extCmd.OriginRoot)
	assert.True(t, extCmd.ReadOnly)

	specRes, err := w.ListSpecs(ctx, connect.NewRequest(&pb.ListSpecsRequest{Workspace: ws}))
	require.NoError(t, err)
	require.Len(t, specRes.Msg.Specs, 1)
	assert.Equal(t, extReal, specRes.Msg.Specs[0].SourceRoot)
	assert.True(t, specRes.Msg.Specs[0].ReadOnly)
	assert.True(t, specRes.Msg.Specs[0].External)

	// AGENT_SCOPE_EXTERNAL lists read-only external agents and rejects writes/deletes.
	agRes, err := w.ListAgentFiles(ctx, connect.NewRequest(&pb.ListAgentFilesRequest{Workspace: ws, Scope: pb.AgentScope_AGENT_SCOPE_EXTERNAL}))
	require.NoError(t, err)
	require.Len(t, agRes.Msg.Files, 1)
	assert.Equal(t, "ext-reviewer", agRes.Msg.Files[0].Agent.Name)
	assert.Equal(t, extReal, agRes.Msg.Files[0].SourceRoot)
	assert.True(t, agRes.Msg.Files[0].ReadOnly)

	_, err = w.SaveAgentFile(ctx, connect.NewRequest(&pb.SaveAgentFileRequest{
		Workspace: ws,
		Scope:     pb.AgentScope_AGENT_SCOPE_EXTERNAL,
		Agent:     agRes.Msg.Files[0].Agent,
	}))
	require.Error(t, err)
	assert.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	assert.Equal(t, "READ_ONLY", reasonOf(err))

	_, err = w.DeleteAgentFile(ctx, connect.NewRequest(&pb.DeleteAgentFileRequest{
		Workspace: ws,
		Scope:     pb.AgentScope_AGENT_SCOPE_EXTERNAL,
		Name:      "ext-reviewer",
	}))
	require.Error(t, err)
	assert.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	assert.Equal(t, "READ_ONLY", reasonOf(err))

	// GetSkillReview & TrustSkillScripts compute confined ContentHash (ignoring .env/.git),
	// exclude blocked scripts, fail closed on .git external skills, and refresh live SK-108 policy.
	revRes, err := cfgCli.GetSkillReview(ctx, connect.NewRequest(&pb.GetSkillReviewRequest{Dir: extSkill.Dir}))
	require.NoError(t, err)
	require.NotNil(t, revRes.Msg.Review)
	assert.Equal(t, extSkill.Hash, revRes.Msg.Review.Hash)
	require.Len(t, revRes.Msg.Review.Scripts, 1, "blocked .env frontmatter script must be omitted from SkillReview")
	assert.Equal(t, "check", revRes.Msg.Review.Scripts[0].Name)

	_, err = cfgCli.GetSkillReview(ctx, connect.NewRequest(&pb.GetSkillReviewRequest{
		Dir: filepath.Join(extDir, ".agents", "skills", ".git", "hidden-skill"),
	}))
	require.Error(t, err)
	assert.Equal(t, "SKILL_NOT_FOUND", reasonOf(err))

	linkExt := filepath.Join(t.TempDir(), "link-ext")
	if err := os.Symlink(extDir, linkExt); err == nil {
		_ = os.Symlink(filepath.Join("..", ".agents", "skills", "ext-check"), filepath.Join(extDir, ".git", "sym-check"))
		_ = os.Symlink("..", filepath.Join(extDir, ".git", "loop"))
		for _, rej := range []string{
			filepath.Join(linkExt, ".git", "sym-check"),
			filepath.Join(extDir, ".git", "loop", ".agents", "skills", "ext-check"),
		} {
			_, err = cfgCli.GetSkillReview(ctx, connect.NewRequest(&pb.GetSkillReviewRequest{Dir: rej}))
			require.Error(t, err)
			assert.Equal(t, "SKILL_NOT_FOUND", reasonOf(err))
		}
	}

	blockedOnlyRev, err := cfgCli.GetSkillReview(ctx, connect.NewRequest(&pb.GetSkillReviewRequest{
		Dir: filepath.Join(extDir, "extra-skills", "ext-blocked-only"),
	}))
	require.NoError(t, err)
	assert.Nil(t, blockedOnlyRev.Msg.Review, "external skill with only blocked scripts needs no review")

	_, err = cfgCli.TrustSkillScripts(ctx, connect.NewRequest(&pb.TrustSkillScriptsRequest{
		Dir:  extSkill.Dir,
		Hash: "sha256:stale",
	}))
	require.Error(t, err)
	assert.Equal(t, "HASH_MISMATCH", reasonOf(err))

	_, err = cfgCli.TrustSkillScripts(ctx, connect.NewRequest(&pb.TrustSkillScriptsRequest{
		Dir:  extSkill.Dir,
		Hash: extSkill.Hash,
	}))
	require.NoError(t, err)
	assert.Equal(t, openBefore, s.openDirs())

	skAfterTrust, err := w.ListSkills(ctx, connect.NewRequest(&pb.ListSkillsRequest{Workspace: ws}))
	require.NoError(t, err)
	var extSkillAfter *pb.SkillInfo
	for _, sk := range skAfterTrust.Msg.Skills {
		if sk.Name == "ext-check" {
			extSkillAfter = sk
		}
	}
	require.NotNil(t, extSkillAfter)
	assert.Empty(t, extSkillAfter.Blocked)

	// Toggle include_context=false via UpdateExternalDir -> live reload without closing workspace.
	updOff, err := w.UpdateExternalDir(ctx, connect.NewRequest(&pb.UpdateExternalDirRequest{
		Workspace:      ws,
		Path:           extDir,
		Mode:           pb.ExternalDirMode_EXTERNAL_DIR_MODE_UNSPECIFIED,
		IncludeContext: new(false),
	}))
	require.NoError(t, err)
	assert.False(t, updOff.Msg.Reopened)
	assert.False(t, updOff.Msg.NeedsReopen)
	assert.Equal(t, openBefore, s.openDirs(), "context toggle must reload live without closing workspace")
	require.Len(t, updOff.Msg.Dirs, 1)
	assert.False(t, *updOff.Msg.Dirs[0].IncludeContext)
	assert.True(t, updOff.Msg.Dirs[0].Active)

	agOff, err := w.ListAgentFiles(ctx, connect.NewRequest(&pb.ListAgentFilesRequest{Workspace: ws, Scope: pb.AgentScope_AGENT_SCOPE_EXTERNAL}))
	require.NoError(t, err)
	assert.Empty(t, agOff.Msg.Files)

	specOff, err := w.ListSpecs(ctx, connect.NewRequest(&pb.ListSpecsRequest{Workspace: ws}))
	require.NoError(t, err)
	assert.Empty(t, specOff.Msg.Specs)

	// Files-only attached external dirs must fail closed in GetSkillReview instead of falling back to unconfined LoadFolder.
	for _, foDir := range []string{
		extSkill.Dir,
		filepath.Join(extDir, ".agents", "skills", ".git", "hidden-skill"),
	} {
		_, err = cfgCli.GetSkillReview(ctx, connect.NewRequest(&pb.GetSkillReviewRequest{Dir: foDir}))
		require.Error(t, err)
		assert.Equal(t, "SKILL_NOT_FOUND", reasonOf(err))
	}

	// SaveConfigFile clearing files_only_paths while preserving mounts reloads live without closing workspace.
	saveOn, err := cfgCli.SaveConfigFile(ctx, connect.NewRequest(&pb.SaveConfigFileRequest{
		Workspace: ws,
		Text:      "[sandbox]\nread_only_paths = [" + strconv.Quote(extReal) + "]\nfiles_only_paths = []\n",
	}))
	require.NoError(t, err)
	assert.Empty(t, saveOn.Msg.Change.Problems)
	assert.Equal(t, openBefore, s.openDirs(), "files_only_paths change in SaveConfigFile must reload live")

	agRestored, err := w.ListAgentFiles(ctx, connect.NewRequest(&pb.ListAgentFilesRequest{Workspace: ws, Scope: pb.AgentScope_AGENT_SCOPE_EXTERNAL}))
	require.NoError(t, err)
	require.Len(t, agRestored.Msg.Files, 1)

	// Validation guards on external agent RPCs.
	_, err = w.ListAgentFiles(ctx, connect.NewRequest(&pb.ListAgentFilesRequest{Scope: pb.AgentScope_AGENT_SCOPE_EXTERNAL}))
	require.Error(t, err)
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))

	_, err = w.SaveAgentFile(ctx, connect.NewRequest(&pb.SaveAgentFileRequest{Workspace: ws, Scope: pb.AgentScope_AGENT_SCOPE_WORKSPACE}))
	require.Error(t, err)
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))

	// Idempotent UpdateExternalDir when persisted & runtime already match keeps workspace open cleanly.
	idem, err := w.UpdateExternalDir(ctx, connect.NewRequest(&pb.UpdateExternalDirRequest{
		Workspace:      ws,
		Path:           extDir,
		Mode:           pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_ONLY,
		IncludeContext: new(true),
	}))
	require.NoError(t, err)
	assert.False(t, idem.Msg.Reopened)
	assert.Equal(t, openBefore, s.openDirs())

	// SaveAgentFile/ListAgentFiles with ThinkingBudget and error checks.
	tb := int32(128)
	savedBudget, err := w.SaveAgentFile(ctx, connect.NewRequest(&pb.SaveAgentFileRequest{
		Workspace: ws,
		Scope:     pb.AgentScope_AGENT_SCOPE_WORKSPACE,
		Agent:     &pb.AgentDefinition{Name: "budget-agent", Description: "d", Prompt: "p", ThinkingBudget: &tb},
	}))
	require.NoError(t, err)
	require.NotNil(t, savedBudget.Msg.File.Agent.ThinkingBudget)
	assert.Equal(t, int32(128), *savedBudget.Msg.File.Agent.ThinkingBudget)

	_, err = w.ListAgentFiles(ctx, connect.NewRequest(&pb.ListAgentFilesRequest{Workspace: "relative/ws", Scope: pb.AgentScope_AGENT_SCOPE_EXTERNAL}))
	require.Error(t, err)
	_, err = w.SetAgentEnabled(ctx, connect.NewRequest(&pb.SetAgentEnabledRequest{Workspace: "relative/ws", Name: "x", Enabled: false}))
	require.Error(t, err)

	// Marking CLI external dir files-only reflects on ListExternalDirs.
	cliOnly := t.TempDir()
	s.cliAddDirs = []string{cliOnly}
	_, err = cfgCli.SaveConfigFile(ctx, connect.NewRequest(&pb.SaveConfigFileRequest{
		Workspace: ws,
		Text:      "[sandbox]\nfiles_only_paths = [" + strconv.Quote(cliOnly) + "]\n",
	}))
	require.NoError(t, err)
	listAfterCLIFO, err := w.ListExternalDirs(ctx, connect.NewRequest(&pb.ListExternalDirsRequest{Workspace: ws}))
	require.NoError(t, err)
	var cliItem *pb.ExternalDir
	for _, d := range listAfterCLIFO.Msg.Dirs {
		if d.Scope == pb.ExternalDirScope_EXTERNAL_DIR_SCOPE_CLI {
			cliItem = d
		}
	}
	require.NotNil(t, cliItem)
	assert.False(t, *cliItem.IncludeContext)
}

func TestExternalContextBusyReopenAndSaveConfigWarnings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MODENV_PREFIX", "")

	ws := t.TempDir()
	ext := t.TempDir()
	cfgDir := filepath.Join(home, ".blitz")
	_, _, err := config.AddExternalDirWithContext(cfgDir, ws, ext, config.ModeReadOnly, true)
	require.NoError(t, err)

	s := New(func(ctx context.Context, dir string) (*engine.Workspace, error) {
		cfg, err := config.LoadWorkspace(cfgDir, dir)
		if err != nil {
			return nil, err
		}
		cfg.Tools.WorkspaceDir = dir
		cfg.Session.StorageDir = t.TempDir()
		cfg.Images.Dir = t.TempDir()
		return engine.Open(ctx, cfg, engine.Options{Model: hangingLLM{}})
	})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(func() { srv.Close(); s.Close() })

	sessions := pb.NewSessionServiceClient(http.DefaultClient, srv.URL)
	workspaces := pb.NewWorkspaceServiceClient(http.DefaultClient, srv.URL)
	cfgCli := pb.NewConfigServiceClient(http.DefaultClient, srv.URL)
	ctx := context.Background()

	opened, err := sessions.OpenSession(ctx, connect.NewRequest(&pb.OpenSessionRequest{Workspace: ws}))
	require.NoError(t, err)

	turnCtx, cancelTurn := context.WithCancel(ctx)
	turnDone := make(chan struct{})
	go func() {
		defer close(turnDone)
		stream, serr := sessions.RunTurn(turnCtx, connect.NewRequest(&pb.RunTurnRequest{
			Workspace: ws,
			SessionId: opened.Msg.Session.Id,
			Turn:      &pb.Turn{Text: "hold busy"},
		}))
		if serr == nil {
			for stream.Receive() {
			}
			_ = stream.Close()
		}
	}()
	t.Cleanup(func() { cancelTurn(); <-turnDone })

	require.Eventually(t, func() bool {
		openW, oerr := s.workspace(ctx, ws)
		return oerr == nil && openW.ContextBusy()
	}, 5*time.Second, 20*time.Millisecond)

	// UpdateExternalDir on a busy workspace sets NeedsReopen=true without closing.
	updBusy, err := workspaces.UpdateExternalDir(ctx, connect.NewRequest(&pb.UpdateExternalDirRequest{
		Workspace:      ws,
		Path:           ext,
		Mode:           pb.ExternalDirMode_EXTERNAL_DIR_MODE_UNSPECIFIED,
		IncludeContext: new(false),
	}))
	require.NoError(t, err)
	assert.False(t, updBusy.Msg.Reopened)
	assert.True(t, updBusy.Msg.NeedsReopen)

	// ListExternalDirs surfaces NeedsReopen=true while workspace has diverged mounts/flags.
	listBusy, err := workspaces.ListExternalDirs(ctx, connect.NewRequest(&pb.ListExternalDirsRequest{Workspace: ws}))
	require.NoError(t, err)
	assert.True(t, listBusy.Msg.NeedsReopen)

	// SaveConfigFile toggling files_only_paths while busy reports busyProblems warning.
	saveBusy, err := cfgCli.SaveConfigFile(ctx, connect.NewRequest(&pb.SaveConfigFileRequest{
		Workspace: ws,
		Text:      "[sandbox]\nread_only_paths = [" + strconv.Quote(ext) + "]\n",
	}))
	require.NoError(t, err)
	assert.Contains(t, strings.Join(saveBusy.Msg.Change.Problems, "\n"), "reopening the workspace when idle")

	// Also add a second mount while busy so persisted mounts diverge from runtime.
	ext2 := t.TempDir()
	addDeferred, err := workspaces.AddExternalDir(ctx, connect.NewRequest(&pb.AddExternalDirRequest{
		Workspace: ws,
		Path:      ext2,
		Mode:      pb.ExternalDirMode_EXTERNAL_DIR_MODE_READ_ONLY,
	}))
	require.NoError(t, err)
	assert.True(t, addDeferred.Msg.NeedsReopen)

	cancelTurn()
	<-turnDone

	// Once idle, SaveConfigFile editing only files_only_paths must detect runtime mount divergence
	// and close the workspace rather than taking the live context-reload shortcut.
	saveIdle, err := cfgCli.SaveConfigFile(ctx, connect.NewRequest(&pb.SaveConfigFileRequest{
		Workspace: ws,
		Text: "[sandbox]\nread_only_paths = [" + strconv.Quote(ext) + ", " + strconv.Quote(ext2) +
			"]\nfiles_only_paths = [" + strconv.Quote(ext) + "]\n",
	}))
	require.NoError(t, err)
	assert.Empty(t, saveIdle.Msg.Change.Problems)

	listAfterSave, err := workspaces.ListExternalDirs(ctx, connect.NewRequest(&pb.ListExternalDirsRequest{Workspace: ws}))
	require.NoError(t, err)
	assert.False(t, listAfterSave.Msg.NeedsReopen)
}
