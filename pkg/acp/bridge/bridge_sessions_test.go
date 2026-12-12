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

package bridge

import (
	"context"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func hasUpdate(updates []acp.SessionNotification, pred func(acp.SessionUpdate) bool) bool {
	for _, u := range updates {
		if pred(u.Update) {
			return true
		}
	}
	return false
}

func findSessionByID(sessions []acp.SessionInfo, id acp.SessionId) *acp.SessionInfo {
	for i := range sessions {
		if sessions[i].SessionId == id {
			return &sessions[i]
		}
	}
	return nil
}

// TestACPSessionCreateRenameAndList verifies session/new, available commands,
// session/prompt, session/set_title, and session/list end-to-end
// (Implements: ACP-03, ACP-05).
func TestACPSessionCreateRenameAndList(t *testing.T) {
	h := startACPHarness(t, nil, modelText("Hello from Blitz!"))
	ctx := context.Background()

	created := h.initAndNewSession(t, acp.ClientCapabilities{})
	require.NotEmpty(t, created.SessionId)
	require.NotNil(t, created.Modes)
	assert.NotEmpty(t, created.Modes.AvailableModes)
	assert.NotEmpty(t, created.ConfigOptions)
	assert.True(t, hasUpdate(h.client.snapshotUpdates(), func(u acp.SessionUpdate) bool {
		return u.AvailableCommandsUpdate != nil
	}), "expected available_commands_update after session/new")

	promptResp, err := h.conn.Prompt(ctx, acp.PromptRequest{
		SessionId: created.SessionId,
		Prompt:    []acp.ContentBlock{acp.TextBlock("Say hello")},
	})
	require.NoError(t, err)
	assert.Equal(t, acp.StopReasonEndTurn, promptResp.StopReason)

	titleResp, err := h.conn.UnstableSetSessionTitle(ctx, acp.UnstableSetSessionTitleRequest{
		SessionId: created.SessionId,
		Title:     "Renamed ACP Chat",
	})
	require.NoError(t, err)
	assert.Equal(t, "Renamed ACP Chat", titleResp.Title)

	_, err = h.conn.UnstableSetSessionTitle(ctx, acp.UnstableSetSessionTitleRequest{
		SessionId: created.SessionId,
		Title:     "   ",
	})
	require.Error(t, err)

	listed, err := h.conn.ListSessions(ctx, acp.ListSessionsRequest{Cwd: acp.Ptr(h.workspaceDir)})
	require.NoError(t, err)
	matched := findSessionByID(listed.Sessions, created.SessionId)
	require.NotNil(t, matched)
	require.NotNil(t, matched.Title)
	assert.Equal(t, "Renamed ACP Chat", *matched.Title)

	allListed, err := h.conn.ListSessions(ctx, acp.ListSessionsRequest{})
	require.NoError(t, err)
	assert.NotEmpty(t, allListed.Sessions)
}

// TestACPSessionLoadResumeDeleteAndClose verifies session/load transcript
// replay, session/resume without replay, session/delete, and session/close
// (Implements: ACP-03, ACP-05).
func TestACPSessionLoadResumeDeleteAndClose(t *testing.T) {
	h := startACPHarness(t, nil, modelText("Hello from Blitz!"))
	ctx := context.Background()

	created := h.initAndNewSession(t, acp.ClientCapabilities{})
	_, err := h.conn.Prompt(ctx, acp.PromptRequest{
		SessionId: created.SessionId,
		Prompt:    []acp.ContentBlock{acp.TextBlock("Say hello")},
	})
	require.NoError(t, err)

	h.client.clearUpdates()
	loaded, err := h.conn.LoadSession(ctx, acp.LoadSessionRequest{
		SessionId:  created.SessionId,
		Cwd:        h.workspaceDir,
		McpServers: []acp.McpServer{},
	})
	require.NoError(t, err)
	assert.NotNil(t, loaded.Modes)
	updates := h.client.snapshotUpdates()
	assert.True(t, hasUpdate(updates, func(u acp.SessionUpdate) bool {
		return u.UserMessageChunk != nil && u.UserMessageChunk.Content.Text != nil && u.UserMessageChunk.Content.Text.Text == "Say hello"
	}), "LoadSession must replay user transcript message")
	assert.True(t, hasUpdate(updates, func(u acp.SessionUpdate) bool {
		return u.AgentMessageChunk != nil && u.AgentMessageChunk.Content.Text != nil && u.AgentMessageChunk.Content.Text.Text == "Hello from Blitz!"
	}), "LoadSession must replay agent transcript message")

	h.client.clearUpdates()
	resumed, err := h.conn.ResumeSession(ctx, acp.ResumeSessionRequest{
		SessionId: created.SessionId,
		Cwd:       h.workspaceDir,
	})
	require.NoError(t, err)
	assert.NotNil(t, resumed.Modes)
	assert.False(t, hasUpdate(h.client.snapshotUpdates(), func(u acp.SessionUpdate) bool {
		return u.UserMessageChunk != nil || u.AgentMessageChunk != nil
	}), "ResumeSession must not replay transcript chunks")

	// Create a second session so the first can be deleted (blitzd protects active sessions).
	second, err := h.conn.NewSession(ctx, acp.NewSessionRequest{
		Cwd:        h.workspaceDir,
		McpServers: []acp.McpServer{},
	})
	require.NoError(t, err)

	_, err = h.conn.DeleteSession(ctx, acp.DeleteSessionRequest{SessionId: created.SessionId})
	require.NoError(t, err)
	_, err = h.conn.DeleteSession(ctx, acp.DeleteSessionRequest{SessionId: "does-not-exist"})
	require.Error(t, err)
	_, err = h.conn.CloseSession(ctx, acp.CloseSessionRequest{SessionId: second.SessionId})
	require.NoError(t, err)
}

// TestACPModesAndConfigOptions verifies session/set_mode and
// session/set_config_option for mode, model, and thought_level
// (Implements: ACP-07).
func TestACPModesAndConfigOptions(t *testing.T) {
	h := startACPHarness(t, nil, modelText("ok"))
	ctx := context.Background()
	sess := h.initAndNewSession(t, acp.ClientCapabilities{})
	h.client.clearUpdates()

	_, err := h.conn.SetSessionMode(ctx, acp.SetSessionModeRequest{
		SessionId: sess.SessionId,
		ModeId:    "plan",
	})
	require.NoError(t, err)
	updates := h.client.snapshotUpdates()
	assert.True(t, hasUpdate(updates, func(u acp.SessionUpdate) bool {
		return u.CurrentModeUpdate != nil && u.CurrentModeUpdate.CurrentModeId == "plan"
	}), "expected current_mode_update")
	assert.True(t, hasUpdate(updates, func(u acp.SessionUpdate) bool {
		return u.ConfigOptionUpdate != nil
	}), "expected config_option_update")

	cases := []struct {
		name     string
		configID string
		value    string
		wantErr  bool
	}{
		{name: "mode accept-edits", configID: "mode", value: "accept-edits"},
		{name: "thought_level high", configID: "thought_level", value: "high"},
		{name: "thought_level auto", configID: "thought_level", value: "auto"},
		{name: "model override", configID: "model", value: "anthropic/claude-haiku-4-5"},
		{name: "unknown option rejected", configID: "unknown_option", value: "foo", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := h.conn.SetSessionConfigOption(ctx, acp.SetSessionConfigOptionRequest{
				ValueId: &acp.SetSessionConfigOptionValueId{
					SessionId: sess.SessionId,
					ConfigId:  acp.SessionConfigId(tc.configID),
					Value:     acp.SessionConfigValueId(tc.value),
				},
			})
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.value, findConfigOptionValue(resp.ConfigOptions, tc.configID))
		})
	}
}
