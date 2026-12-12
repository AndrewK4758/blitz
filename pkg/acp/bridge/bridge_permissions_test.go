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
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func selectPermOutcome(optionID acp.PermissionOptionId) func(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return func(_ context.Context, _ acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
		return acp.RequestPermissionResponse{
			Outcome: acp.NewRequestPermissionOutcomeSelected(optionID),
		}, nil
	}
}

func requireFileExists(t *testing.T, err error) {
	t.Helper()
	assert.NoError(t, err, "approved write should create file")
}

func requireFileMissing(t *testing.T, err error) {
	t.Helper()
	assert.ErrorIs(t, err, os.ErrNotExist, "denied/failed permission must not create file")
}

// TestACPPermissionsAndFailClosed verifies session/request_permission for allow,
// deny, cancelled, and client error outcomes—enforcing strict fail-closed
// DECISION_DENY semantics (Implements: ACP-06).
func TestACPPermissionsAndFailClosed(t *testing.T) {
	cases := []struct {
		name      string
		onPerm    func(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error)
		checkFile func(*testing.T, error)
	}{
		{name: "allow_once permits write", onPerm: selectPermOutcome("allow_once"), checkFile: requireFileExists},
		{name: "allow_session permits write", onPerm: selectPermOutcome("allow_session"), checkFile: requireFileExists},
		{name: "allow_always permits write", onPerm: selectPermOutcome("allow_always"), checkFile: requireFileExists},
		{name: "reject_once denies write", onPerm: selectPermOutcome("reject_once"), checkFile: requireFileMissing},
		{
			name: "cancelled outcome fails closed",
			onPerm: func(_ context.Context, _ acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
				return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeCancelled()}, nil
			},
			checkFile: requireFileMissing,
		},
		{
			name: "client error fails closed",
			onPerm: func(_ context.Context, _ acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
				return acp.RequestPermissionResponse{}, errors.New("editor dialog failed")
			},
			checkFile: requireFileMissing,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := startACPHarness(t,
				func(c *config.Config) {
					c.Blitz.AutoApprove = false
					c.Blitz.PermissionMode = "default"
				},
				modelToolCall("create_file", map[string]any{"path": "guarded.txt", "content": "secret\n"}),
				modelText("done"),
			)
			h.client.onPerm = tc.onPerm
			sess := h.initAndNewSession(t, acp.ClientCapabilities{})

			resp, err := h.conn.Prompt(context.Background(), acp.PromptRequest{
				SessionId: sess.SessionId,
				Prompt:    []acp.ContentBlock{acp.TextBlock("create guarded.txt")},
			})
			require.NoError(t, err)
			assert.Equal(t, acp.StopReasonEndTurn, resp.StopReason)
			require.NotEmpty(t, h.client.snapshotPermRequests())

			_, statErr := os.Stat(filepath.Join(h.workspaceDir, "guarded.txt"))
			tc.checkFile(t, statErr)
		})
	}
}

// TestACPPermissionDisconnectFailsClosed verifies that disconnecting while a
// permission prompt is pending fails closed without leaking goroutines
// (Implements: ACP-06, ACP-08).
func TestACPPermissionDisconnectFailsClosed(t *testing.T) {
	h := startACPHarness(t,
		func(c *config.Config) {
			c.Blitz.AutoApprove = false
			c.Blitz.PermissionMode = "default"
		},
		modelToolCall("create_file", map[string]any{"path": "never.txt", "content": "nope\n"}),
		modelText("done"),
	)
	permArrived := make(chan struct{})
	h.client.onPerm = func(ctx context.Context, _ acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
		close(permArrived)
		<-ctx.Done()
		return acp.RequestPermissionResponse{}, ctx.Err()
	}

	sess := h.initAndNewSession(t, acp.ClientCapabilities{})
	promptErrCh := make(chan error, 1)
	go func() {
		_, err := h.conn.Prompt(context.Background(), acp.PromptRequest{
			SessionId: sess.SessionId,
			Prompt:    []acp.ContentBlock{acp.TextBlock("create never.txt")},
		})
		promptErrCh <- err
	}()

	select {
	case <-permArrived:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for permission request")
	}

	h.disconnect()

	select {
	case <-promptErrCh:
	case <-time.After(10 * time.Second):
		t.Fatal("Prompt did not unblock after disconnect")
	}

	_, statErr := os.Stat(filepath.Join(h.workspaceDir, "never.txt"))
	assert.ErrorIs(t, statErr, os.ErrNotExist, "disconnected permission must fail closed")
}

// TestACPElicitationQuestion verifies elicitation/create bridging when the
// client supports form elicitation and graceful fallback when unsupported
// (Implements: ACP-06).
func TestACPElicitationQuestion(t *testing.T) {
	cases := []struct {
		name           string
		questionArgs   map[string]any
		caps           acp.ClientCapabilities
		onElicit       func(context.Context, acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error)
		wantElicitReqs int
	}{
		{
			name:         "client supports form elicitation",
			questionArgs: map[string]any{"question": "Tabs or spaces?", "options": []any{"tabs", "spaces"}},
			caps: acp.ClientCapabilities{
				Elicitation: &acp.ElicitationCapabilities{Form: &acp.ElicitationFormCapabilities{}},
			},
			onElicit: func(_ context.Context, req acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
				require.NotNil(t, req.Form)
				assert.Equal(t, "Tabs or spaces?", req.Form.Message)
				return acp.CreateElicitationResponse{
					Accept: &acp.CreateElicitationAccept{
						Action:  "accept",
						Content: map[string]acp.ElicitationContentValue{"answer": acp.NewElicitationContentValueString("tabs")},
					},
				}, nil
			},
			wantElicitReqs: 1,
		},
		{
			name:           "client without elicitation does not hang",
			questionArgs:   map[string]any{"question": "Proceed?"},
			wantElicitReqs: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := startACPHarness(t, nil,
				modelToolCall("ask_user_question", tc.questionArgs),
				modelText("Done."),
			)
			h.client.onElicit = tc.onElicit
			sess := h.initAndNewSession(t, tc.caps)

			resp, err := h.conn.Prompt(context.Background(), acp.PromptRequest{
				SessionId: sess.SessionId,
				Prompt:    []acp.ContentBlock{acp.TextBlock("Ask me")},
			})
			require.NoError(t, err)
			assert.Equal(t, acp.StopReasonEndTurn, resp.StopReason)
			assert.Len(t, h.client.snapshotElicitRequests(), tc.wantElicitReqs)
		})
	}
}
