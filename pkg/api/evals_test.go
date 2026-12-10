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

package api

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEvalTotalTokens(t *testing.T) {
	res := EvalResult{InputTokens: 120, OutputTokens: 30, CachedTokens: 50}
	assert.Equal(t, int64(150), res.TotalTokens())

	run := EvalRun{InputTokens: 1000, OutputTokens: 250, CachedTokens: 400}
	assert.Equal(t, int64(1250), run.TotalTokens())
}

func TestCompareEvalRuns(t *testing.T) {
	mkRes := func(caseID, agent, status string, score float64, inTok, outTok int64) EvalResult {
		return EvalResult{
			Case:         caseID,
			Agent:        agent,
			Status:       status,
			Score:        score,
			InputTokens:  inTok,
			OutputTokens: outTok,
		}
	}

	tests := []struct {
		name         string
		baseline     EvalRun
		candidate    EvalRun
		wantComplete bool
		wantAccepted bool
		wantBaseTok  int64
		wantCandTok  int64
		wantDeltaTok int64
		wantSaving   float64
		wantReason   string
	}{
		{
			name: "accepted saving with equal quality",
			baseline: EvalRun{
				Status: EvalPassed,
				Results: []EvalResult{
					mkRes("c1", "blitz", EvalPass, 1.0, 600, 200),
					mkRes("c2", "blitz", EvalPass, 0.8, 100, 100),
				},
			},
			candidate: EvalRun{
				Status: EvalPassed,
				Results: []EvalResult{
					mkRes("c1", "blitz", EvalPass, 1.0, 400, 100),
					mkRes("c2", "blitz", EvalPass, 0.9, 150, 100),
				},
			},
			wantComplete: true,
			wantAccepted: true,
			wantBaseTok:  1000,
			wantCandTok:  750,
			wantDeltaTok: -250,
			wantSaving:   0.25,
			wantReason:   "accepted",
		},
		{
			name: "matches shared (Case, Agent) pairs only",
			baseline: EvalRun{
				Status: EvalPassed,
				Results: []EvalResult{
					mkRes("c1", "blitz", EvalPass, 1.0, 800, 200),
					mkRes("extra", "blitz", EvalPass, 1.0, 5000, 500),
				},
			},
			candidate: EvalRun{
				Status: EvalPassed,
				Results: []EvalResult{
					mkRes("c1", "blitz", EvalPass, 1.0, 400, 100),
				},
			},
			wantComplete: true,
			wantAccepted: true,
			wantBaseTok:  1000,
			wantCandTok:  500,
			wantDeltaTok: -500,
			wantSaving:   0.5,
			wantReason:   "accepted",
		},
		{
			name: "quality regression in pass rate rejected",
			baseline: EvalRun{
				Status: EvalPassed,
				Results: []EvalResult{
					mkRes("c1", "blitz", EvalPass, 1.0, 800, 200),
				},
			},
			candidate: EvalRun{
				Status: EvalFailed,
				Results: []EvalResult{
					mkRes("c1", "blitz", EvalFail, 1.0, 400, 100),
				},
			},
			wantComplete: true,
			wantAccepted: false,
			wantBaseTok:  1000,
			wantCandTok:  500,
			wantDeltaTok: -500,
			wantSaving:   0.5,
			wantReason:   "pass rate regressed",
		},
		{
			name: "quality regression in mean score rejected",
			baseline: EvalRun{
				Status: EvalPassed,
				Results: []EvalResult{
					mkRes("c1", "blitz", EvalPass, 0.95, 800, 200),
				},
			},
			candidate: EvalRun{
				Status: EvalPassed,
				Results: []EvalResult{
					mkRes("c1", "blitz", EvalPass, 0.80, 400, 100),
				},
			},
			wantComplete: true,
			wantAccepted: false,
			wantBaseTok:  1000,
			wantCandTok:  500,
			wantDeltaTok: -500,
			wantSaving:   0.5,
			wantReason:   "mean score regressed",
		},
		{
			name: "token increase rejected",
			baseline: EvalRun{
				Status: EvalPassed,
				Results: []EvalResult{
					mkRes("c1", "blitz", EvalPass, 1.0, 400, 100),
				},
			},
			candidate: EvalRun{
				Status: EvalPassed,
				Results: []EvalResult{
					mkRes("c1", "blitz", EvalPass, 1.0, 600, 200),
				},
			},
			wantComplete: true,
			wantAccepted: false,
			wantBaseTok:  500,
			wantCandTok:  800,
			wantDeltaTok: 300,
			wantSaving:   -0.6,
			wantReason:   "did not reduce tokens",
		},
		{
			name: "zero measured tokens rejected as incomplete",
			baseline: EvalRun{
				Status: EvalPassed,
				Results: []EvalResult{
					mkRes("c1", "blitz", EvalPass, 1.0, 0, 0),
				},
			},
			candidate: EvalRun{
				Status: EvalPassed,
				Results: []EvalResult{
					mkRes("c1", "blitz", EvalPass, 1.0, 200, 50),
				},
			},
			wantComplete: false,
			wantAccepted: false,
			wantBaseTok:  0,
			wantCandTok:  250,
			wantDeltaTok: 250,
			wantReason:   "incomplete",
		},
		{
			name: "stopped candidate rejected as incomplete",
			baseline: EvalRun{
				Status: EvalPassed,
				Results: []EvalResult{
					mkRes("c1", "blitz", EvalPass, 1.0, 800, 200),
				},
			},
			candidate: EvalRun{
				Status: EvalStopped,
				Results: []EvalResult{
					mkRes("c1", "blitz", EvalPass, 1.0, 200, 50),
				},
			},
			wantComplete: false,
			wantAccepted: false,
			wantBaseTok:  1000,
			wantCandTok:  250,
			wantDeltaTok: -750,
			wantSaving:   0.75,
			wantReason:   "incomplete",
		},
		{
			name: "no matching pairs rejected as incomplete",
			baseline: EvalRun{
				Status: EvalPassed,
				Results: []EvalResult{
					mkRes("c1", "blitz", EvalPass, 1.0, 800, 200),
				},
			},
			candidate: EvalRun{
				Status: EvalPassed,
				Results: []EvalResult{
					mkRes("c2", "coder", EvalPass, 1.0, 200, 50),
				},
			},
			wantComplete: false,
			wantAccepted: false,
			wantReason:   "no matching",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CompareEvalRuns(tt.baseline, tt.candidate)
			assert.Equal(t, tt.wantComplete, got.Complete)
			assert.Equal(t, tt.wantAccepted, got.Accepted)
			assert.Equal(t, tt.wantBaseTok, got.BaselineTotalTokens)
			assert.Equal(t, tt.wantCandTok, got.CandidateTotalTokens)
			assert.Equal(t, tt.wantDeltaTok, got.TokenDelta)
			assert.InDelta(t, tt.wantSaving, got.TokenSavingFraction, 1e-9)
			assert.Contains(t, got.Reason, tt.wantReason)
		})
	}
}
