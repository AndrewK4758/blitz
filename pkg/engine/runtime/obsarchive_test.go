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

package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/config/configtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genai"
)

func TestObsArchivePagingAndUnicode(t *testing.T) {
	dir := t.TempDir()
	a := newObsArchive(dir)
	// Multi-byte Unicode runes (each emoji/CJK rune is 3-4 UTF-8 bytes, 1 rune).
	raw := "αβγ🚀日本語🎉xyz"
	id := a.Archive("s1", raw)
	require.Regexp(t, `^obs_[0-9a-f]{64}$`, id)

	// Verify disk layout and permissions (0700 dir, 0600 file).
	sdir := filepath.Join(dir, obsSessionHash("s1"))
	dinfo, err := os.Lstat(sdir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dinfo.Mode().Perm())
	finfo, err := os.Lstat(filepath.Join(sdir, id))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), finfo.Mode().Perm())

	// Page 1: offset 0, limit 4 -> "αβγ🚀", next_offset = 4
	p1, err := a.Recall("s1", id, 0, 4)
	require.NoError(t, err)
	assert.Equal(t, id, p1.ObservationID)
	assert.Equal(t, 0, p1.Offset)
	require.NotNil(t, p1.NextOffset)
	assert.Equal(t, 4, *p1.NextOffset)
	assert.Equal(t, 11, p1.TotalCharacters)
	assert.Equal(t, obsOffsetUnit, p1.OffsetUnit)
	assert.Equal(t, "αβγ🚀", p1.Text)

	// Page 2: offset 4, limit 5 -> "日本語🎉x", next_offset = 9
	p2, err := a.Recall("s1", id, *p1.NextOffset, 5)
	require.NoError(t, err)
	assert.Equal(t, 4, p2.Offset)
	require.NotNil(t, p2.NextOffset)
	assert.Equal(t, 9, *p2.NextOffset)
	assert.Equal(t, "日本語🎉x", p2.Text)

	// Page 3: offset 9, limit 5 -> "yz", next_offset = nil
	p3, err := a.Recall("s1", id, *p2.NextOffset, 5)
	require.NoError(t, err)
	assert.Nil(t, p3.NextOffset)
	assert.Equal(t, "yz", p3.Text)

	// Boundary offset == len(runes) is valid and returns empty slice.
	atEnd, err := a.Recall("s1", id, 11, 10)
	require.NoError(t, err)
	assert.Empty(t, atEnd.Text)
	assert.Nil(t, atEnd.NextOffset)

	// Offset > len(runes) is rejected.
	_, err = a.Recall("s1", id, 12, 10)
	assert.ErrorContains(t, err, "exceeds")

	// Cross-session isolation.
	_, err = a.Recall("s2", id, 0, 10)
	assert.ErrorContains(t, err, "unknown observation in this session")

	// Fresh archive reading from the same dir succeeds.
	reopened := newObsArchive(dir)
	pFull, err := reopened.Recall("s1", id, 0, 0)
	require.NoError(t, err)
	assert.Equal(t, raw, pFull.Text)
}

func TestObsArchiveLimitClampingAndValidation(t *testing.T) {
	a := newObsArchive("")
	// > maxObservationLimit (8000) runes
	long := strings.Repeat("a", 9000)
	id := a.Archive("s1", long)

	// Default limit (0 -> 4000)
	def, err := a.Recall("s1", id, 0, 0)
	require.NoError(t, err)
	assert.Len(t, def.Text, defaultObservationLimit)
	require.NotNil(t, def.NextOffset)
	assert.Equal(t, defaultObservationLimit, *def.NextOffset)

	// Clamped max limit (20000 -> 8000)
	clamped, err := a.Recall("s1", id, 0, 20000)
	require.NoError(t, err)
	assert.Len(t, clamped.Text, maxObservationLimit)
	require.NotNil(t, clamped.NextOffset)
	assert.Equal(t, maxObservationLimit, *clamped.NextOffset)

	for _, tc := range []struct {
		name    string
		session string
		id      string
		offset  int
		wantErr string
	}{
		{"invalid id prefix", "s1", "bad_" + strings.Repeat("a", 64), 0, "invalid observation_id"},
		{"invalid id length", "s1", "obs_abc", 0, "invalid observation_id"},
		{"uppercase hex rejected", "s1", "obs_" + strings.Repeat("A", 64), 0, "invalid observation_id"},
		{"negative offset", "s1", id, -1, "invalid offset"},
		{"empty session", "", id, 0, "unknown observation in this session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := a.Recall(tc.session, tc.id, tc.offset, 10)
			assert.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestObsArchiveChecksumTamperAndSymlinkRejection(t *testing.T) {
	dir := t.TempDir()
	a := newObsArchive(dir)
	id := a.Archive("s1", "original observation content")
	path := filepath.Join(dir, obsSessionHash("s1"), id)

	// Tamper with the persisted file -> Recall must fail checksum verification.
	require.NoError(t, os.WriteFile(path, []byte("tampered content"), 0o600))
	_, err := a.Recall("s1", id, 0, 100)
	assert.ErrorContains(t, err, "checksum mismatch")

	// Replace with a symlink -> os.Lstat check must reject non-regular files.
	target := filepath.Join(dir, "elsewhere.txt")
	require.NoError(t, os.WriteFile(target, []byte("original observation content"), 0o600))
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.Symlink(target, path))
	_, err = a.Recall("s1", id, 0, 100)
	assert.ErrorContains(t, err, "not a regular file")
}

func TestObsArchiveForgetSession(t *testing.T) {
	obsDir := t.TempDir()
	f := newEngineWith(t, fixtureOpts{opts: []Option{WithObservationDir(obsDir)}}, textContent("ok"))
	id := f.eng.obs.Archive("sess-forget", "archived shell output")

	out, err := f.eng.RecallObservation(context.Background(), "sess-forget", id, 0, 100)
	require.NoError(t, err)
	assert.Equal(t, "archived shell output", out.Text)

	sdir := filepath.Join(obsDir, obsSessionHash("sess-forget"))
	_, err = os.Stat(sdir)
	require.NoError(t, err)

	f.eng.ForgetSession(context.Background(), "sess-forget")
	_, err = os.Stat(sdir)
	assert.True(t, os.IsNotExist(err), "ForgetSession must delete session observation dir")
	_, err = f.eng.RecallObservation(context.Background(), "sess-forget", id, 0, 100)
	assert.ErrorContains(t, err, "unknown observation in this session")
}

func TestPruneRequestContentsWithArchive(t *testing.T) {
	bigOKShell := strings.Repeat("O", 5000)
	bigFailExit := strings.Repeat("F", 5000)
	bigFailErr := strings.Repeat("E", 5000)
	bigFetchOK := strings.Repeat("W", 5000)
	bigFetchErr := strings.Repeat("X", 5000)

	history := []*genai.Content{
		genai.NewContentFromText("turn 1", genai.RoleUser),
		{Role: genai.RoleUser, Parts: []*genai.Part{
			{FunctionResponse: &genai.FunctionResponse{ID: "s-ok", Name: "run_shell_command", Response: map[string]any{
				"exit_code": 0, "output": bigOKShell,
			}}},
			{FunctionResponse: &genai.FunctionResponse{ID: "s-exit", Name: "run_shell_command", Response: map[string]any{
				"exit_code": 1, "output": bigFailExit,
			}}},
			{FunctionResponse: &genai.FunctionResponse{ID: "s-err", Name: "run_shell_command", Response: map[string]any{
				"exit_code": 0, "error": "timed out", "output": bigFailErr,
			}}},
			{FunctionResponse: &genai.FunctionResponse{ID: "w-ok", Name: "web_fetch", Response: map[string]any{
				"url": "https://example.com", "content": bigFetchOK,
			}}},
			{FunctionResponse: &genai.FunctionResponse{ID: "w-err", Name: "web_fetch", Response: map[string]any{
				"url": "https://example.com/404", "error": "HTTP 404", "content": bigFetchErr,
			}}},
		}},
		genai.NewContentFromText("turn 2", genai.RoleUser),
		genai.NewContentFromText("turn 3", genai.RoleUser),
		genai.NewContentFromText("turn 4", genai.RoleUser),
	}

	arch := newObsArchive("")
	archivedCalls := 0
	pruned := pruneRequestContentsWithArchive(history, len(history), func(_, _, raw string) string {
		archivedCalls++
		return arch.Archive("s1", raw)
	})
	assert.Equal(t, 2, archivedCalls, "only successful shell + successful web_fetch are archived")

	parts := pruned[1].Parts
	// Successful shell output stubbed with observation_id and recall_observation guidance.
	sOK := parts[0].FunctionResponse.Response
	obsShellID, _ := sOK["observation_id"].(string)
	require.Regexp(t, `^obs_[0-9a-f]{64}$`, obsShellID)
	assert.Contains(t, sOK["status"], "output pruned from earlier turn")
	assert.Contains(t, sOK["status"], obsShellID)
	assert.Contains(t, sOK["status"], "5000 chars")
	assert.Contains(t, sOK["status"], "recall_observation")
	assert.Contains(t, sOK["output"], "… [pruned] …")
	recalled, err := arch.Recall("s1", obsShellID, 0, 8000)
	require.NoError(t, err)
	assert.Equal(t, bigOKShell, recalled.Text)

	// Failed shell outputs (exit_code != 0 and error != nil) preserved unpruned.
	assert.Equal(t, bigFailExit, parts[1].FunctionResponse.Response["output"])
	assert.Nil(t, parts[1].FunctionResponse.Response["observation_id"])
	assert.Equal(t, bigFailErr, parts[2].FunctionResponse.Response["output"])
	assert.Nil(t, parts[2].FunctionResponse.Response["observation_id"])

	// Successful web_fetch stubbed with observation_id.
	wOK := parts[3].FunctionResponse.Response
	obsFetchID, _ := wOK["observation_id"].(string)
	require.Regexp(t, `^obs_[0-9a-f]{64}$`, obsFetchID)
	assert.Contains(t, wOK["status"], "content pruned from earlier turn")
	assert.Contains(t, wOK["status"], obsFetchID)
	assert.Contains(t, wOK["status"], "recall_observation")
	recalledFetch, err := arch.Recall("s1", obsFetchID, 0, 8000)
	require.NoError(t, err)
	assert.Equal(t, bigFetchOK, recalledFetch.Text)

	// Failed web_fetch preserved unpruned.
	assert.Equal(t, bigFetchErr, parts[4].FunctionResponse.Response["content"])
	assert.Nil(t, parts[4].FunctionResponse.Response["observation_id"])
}

func TestEngineObservationArchiveWarmCachePrefixStability(t *testing.T) {
	f := newEngineWith(t, fixtureOpts{
		cfg: func(c *config.Config) {
			configtest.RunTools(c)
		},
		opts: []Option{WithObservationDir(t.TempDir())},
	},
		toolCall("run_shell_command", map[string]any{"command": "cat big.txt"}),
		textContent("ran shell"),
		textContent("turn 2"),
		textContent("turn 3"),
		textContent("turn 4"),
		textContent("cold turn"),
		textContent("warm after cold"),
	)
	require.NoError(t, os.WriteFile(filepath.Join(f.cfg.Tools.WorkspaceDir, "big.txt"), []byte(strings.Repeat("Z", 5000)+"\n"), 0o644))

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	f.eng.now = func() time.Time { return now }

	// Turns 1..4 within warmCacheWindow: output remains unpruned while warm.
	for _, prompt := range []string{"run cmd", "t2", "t3", "t4"} {
		now = now.Add(20 * time.Second)
		_, err := collect(t, f.eng, "s-cache", prompt)
		require.NoError(t, err)
	}
	warmReq := f.llm.Requests[len(f.llm.Requests)-1]
	findShellResp := func(contents []*genai.Content) map[string]any {
		for _, c := range contents {
			if c == nil {
				continue
			}
			for _, p := range c.Parts {
				if p != nil && p.FunctionResponse != nil && p.FunctionResponse.Name == "run_shell_command" {
					return p.FunctionResponse.Response
				}
			}
		}
		return nil
	}
	rWarm := findShellResp(warmReq.Contents)
	require.NotNil(t, rWarm)
	assert.Nil(t, rWarm["observation_id"], "warm turns must not prune earlier shell output")

	// Cold turn (+6m): pruneCut advances and archives+stubs the aged shell output.
	now = now.Add(6 * time.Minute)
	_, err := collect(t, f.eng, "s-cache", "after idle")
	require.NoError(t, err)
	coldReq := f.llm.Requests[len(f.llm.Requests)-1]
	rCold := findShellResp(coldReq.Contents)
	require.NotNil(t, rCold)
	obsID, _ := rCold["observation_id"].(string)
	require.Regexp(t, `^obs_[0-9a-f]{64}$`, obsID)
	assert.Contains(t, rCold["status"], "recall_observation")

	// Recall via Engine.RecallObservation returns full 5000+ char output.
	recalled, err := f.eng.RecallObservation(context.Background(), "s-cache", obsID, 0, 8000)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, recalled.TotalCharacters, 5000)
	assert.Contains(t, recalled.Text, strings.Repeat("Z", 100))

	// Warm turn after cold (+30s): prefix [:coldCut] must remain byte-for-byte identical.
	coldCut := len(coldReq.Contents)
	coldPrefix, err := json.Marshal(coldReq.Contents[:coldCut])
	require.NoError(t, err)

	now = now.Add(30 * time.Second)
	_, err = collect(t, f.eng, "s-cache", "warm after cold")
	require.NoError(t, err)
	afterWarmReq := f.llm.Requests[len(f.llm.Requests)-1]
	require.Greater(t, len(afterWarmReq.Contents), coldCut)
	warmPrefix, err := json.Marshal(afterWarmReq.Contents[:coldCut])
	require.NoError(t, err)
	assert.Equal(t, string(coldPrefix), string(warmPrefix))
}
