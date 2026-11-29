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

package acp

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIDSerialization(t *testing.T) {
	t.Run("number id", func(t *testing.T) {
		id := ID{Num: 42}
		b, err := json.Marshal(id)
		require.NoError(t, err)
		assert.Equal(t, "42", string(b))

		var unmarshaled ID
		err = json.Unmarshal(b, &unmarshaled)
		require.NoError(t, err)
		assert.False(t, unmarshaled.IsStr)
		assert.Equal(t, int64(42), unmarshaled.Num)
		assert.Equal(t, "42", unmarshaled.String())
	})

	t.Run("string id", func(t *testing.T) {
		id := ID{Str: "req-1", IsStr: true}
		b, err := json.Marshal(id)
		require.NoError(t, err)
		assert.Equal(t, `"req-1"`, string(b))

		var unmarshaled ID
		err = json.Unmarshal(b, &unmarshaled)
		require.NoError(t, err)
		assert.True(t, unmarshaled.IsStr)
		assert.Equal(t, "req-1", unmarshaled.Str)
		assert.Equal(t, "req-1", unmarshaled.String())
	})

	t.Run("invalid id", func(t *testing.T) {
		var id ID
		err := json.Unmarshal([]byte(`{"invalid": true}`), &id)
		assert.Error(t, err)
	})
}

func TestProtocolMessages(t *testing.T) {
	t.Run("initialize params and result", func(t *testing.T) {
		p := InitializeParams{
			ProtocolVersion: ProtocolVersion,
			ClientInfo: ClientInfo{
				Name:    "blitz",
				Version: "1.3.5",
			},
			Capabilities: Capabilities{
				Streaming: true,
				Tools:     true,
			},
		}
		data, err := json.Marshal(p)
		require.NoError(t, err)
		assert.Contains(t, string(data), `"protocolVersion":1`)

		res := InitializeResult{
			ProtocolVersion: ProtocolVersion,
			AgentInfo: AgentInfo{
				Name:    "antigravity",
				Version: "2.0",
				Vendor:  "google",
			},
			Capabilities: Capabilities{
				Streaming: true,
			},
		}
		data, err = json.Marshal(res)
		require.NoError(t, err)
		assert.Contains(t, string(data), `"vendor":"google"`)
	})

	t.Run("session event", func(t *testing.T) {
		ev := SessionEvent{
			SessionID: "s-123",
			Type:      EventTextDelta,
			Text:      "Hello from Antigravity",
		}
		data, err := json.Marshal(ev)
		require.NoError(t, err)
		assert.Contains(t, string(data), `"text_delta"`)

		var decoded SessionEvent
		err = json.Unmarshal(data, &decoded)
		require.NoError(t, err)
		assert.Equal(t, EventTextDelta, decoded.Type)
		assert.Equal(t, "Hello from Antigravity", decoded.Text)
	})

	t.Run("prompt content serialization", func(t *testing.T) {
		p := SessionPromptParams{
			SessionID: "s-1",
			Prompt:    TextContent("hello ACP"),
		}
		data, err := json.Marshal(p)
		require.NoError(t, err)
		assert.Contains(t, string(data), `"prompt":[{"type":"text","text":"hello ACP"}]`)

		// Unmarshal from array format
		var decoded SessionPromptParams
		err = json.Unmarshal(data, &decoded)
		require.NoError(t, err)
		require.Len(t, decoded.Prompt, 1)
		assert.Equal(t, "hello ACP", decoded.Prompt[0].Text)

		// Unmarshal from string format (backwards compatibility)
		legacyJSON := []byte(`{"sessionId":"s-1","prompt":"hello legacy"}`)
		var decodedLegacy SessionPromptParams
		err = json.Unmarshal(legacyJSON, &decodedLegacy)
		require.NoError(t, err)
		require.Len(t, decodedLegacy.Prompt, 1)
		assert.Equal(t, "hello legacy", decodedLegacy.Prompt[0].Text)

		// Invalid prompt content format
		var invalidContent PromptContent
		err = json.Unmarshal([]byte(`12345`), &invalidContent)
		assert.Error(t, err)
	})

	t.Run("session new and set model", func(t *testing.T) {
		newParams := SessionNewParams{
			Cwd:                 "/test/dir",
			DisableBuiltInTools: true,
		}
		data, err := json.Marshal(newParams)
		require.NoError(t, err)
		assert.Contains(t, string(data), `"cwd":"/test/dir"`)
		assert.Contains(t, string(data), `"disableBuiltInTools":true`)

		setParams := SetModelParams{
			SessionID: "sess-1",
			ModelID:   "gemini-3.8-flash-high",
		}
		data, err = json.Marshal(setParams)
		require.NoError(t, err)
		assert.Contains(t, string(data), `"modelId":"gemini-3.8-flash-high"`)
	})
}
