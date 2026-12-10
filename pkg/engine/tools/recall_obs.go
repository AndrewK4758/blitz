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
	"errors"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
)

// ObservationRecaller retrieves a paged slice of an archived tool observation
// belonging to sessionID. The runtime engine supplies it.
type ObservationRecaller func(ctx context.Context, sessionID, observationID string, offset, limit int) (RecallObservationOutput, error)

// SetObservationRecaller supplies recall_observation's recaller; nil turns it off.
func (r *Registry) SetObservationRecaller(o ObservationRecaller) {
	r.notesMu.Lock()
	defer r.notesMu.Unlock()
	r.obsRecall = o
}

func (r *Registry) observationRecaller() ObservationRecaller {
	r.notesMu.Lock()
	defer r.notesMu.Unlock()
	return r.obsRecall
}

// RecallObservationInput is what recall_observation takes.
type RecallObservationInput struct {
	ObservationID string `json:"observation_id" jsonschema:"The observation ID (obs_<sha256>) from a pruned tool output"`
	Offset        int    `json:"offset,omitempty" jsonschema:"Zero-based Unicode code-point offset to start reading from (default 0)"`
	Limit         int    `json:"limit,omitempty" jsonschema:"Maximum Unicode code points to return (default 4000, max 8000)"`
}

// RecallObservationOutput is what recall_observation returns.
type RecallObservationOutput struct {
	ObservationID   string `json:"observation_id,omitempty"`
	Offset          int    `json:"offset"`
	NextOffset      *int   `json:"next_offset,omitempty"`
	TotalCharacters int    `json:"total_characters"`
	OffsetUnit      string `json:"offset_unit,omitempty"`
	Text            string `json:"text,omitempty"`
	Error           string `json:"error,omitempty"`
}

var errObservationArchiveOff = errors.New("observation archive is not available")

// NewRecallObservationTool is recall_observation: reads a full or paged slice
// of a tool output that was archived during earlier-turn context pruning.
func NewRecallObservationTool(r *Registry) (tool.Tool, error) {
	return functiontool.New(
		functiontool.Config{
			Name: "recall_observation",
			Description: "Retrieve full or paged content of a tool output that was pruned from an earlier turn and archived under an observation_id (obs_<sha256>). " +
				"Pass observation_id and optional offset and limit (in Unicode code points; default 4000, max 8000); follow next_offset to page through long outputs.",
		},
		func(ctx agent.Context, in RecallObservationInput) (RecallObservationOutput, error) {
			recall := r.observationRecaller()
			if recall == nil {
				return RecallObservationOutput{Error: errObservationArchiveOff.Error()}, nil
			}
			out, err := recall(ctx, ctx.SessionID(), in.ObservationID, in.Offset, in.Limit)
			if err != nil {
				return RecallObservationOutput{Error: err.Error()}, nil
			}
			return out, nil
		},
	)
}
