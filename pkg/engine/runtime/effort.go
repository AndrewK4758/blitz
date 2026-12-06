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

	"github.com/retail-cortex/blitz/pkg/engine/tiers"
	"github.com/retail-cortex/blitz/pkg/textutil"
	"google.golang.org/adk/v2/model"
)

const (
	lightweightMinimalMaxTokens = 8000
	midRoutineMaxTokens         = 32000
	midHighMinTokens            = 64000
)

// dynamicEffortFor selects a dynamic reasoning effort level for req when
// model tiering and dynamic_effort are both enabled, the model supports
// reasoning_effort (info.Effort), and no explicit effort setting was supplied
// by /effort, [model_settings], or agent frontmatter (Implements: TIER-12).
//
// Curve:
//   - lightweight: "minimal" when estTokens < 8000 && fails == 0 (clamped to "low"
//     for Gemini, which rejects ThinkingLevelMinimal on models like gemini-3.8-flash),
//     else "low"
//   - mid: "high" when fails >= 1 || estTokens >= 64000,
//     "low" when turns > 1 && fails == 0 && estTokens < 32000, else "medium"
//   - frontier: "xhigh" when fails >= 1 || escalated, else "high"
func dynamicEffortFor(ctx context.Context, info ModelInfo, req *model.LLMRequest) string {
	if req == nil || !info.Effort {
		return ""
	}
	st := stateFrom(ctx)
	if st == nil {
		return ""
	}
	resolved := st.effectiveTiers()
	if !resolved.IsEnabled() || !resolved.DynamicEffortEnabled() {
		return ""
	}
	tier := activeTierFrom(ctx)
	if !tiers.ValidTier(tier) {
		return ""
	}
	estTokens := estimateRequestTokens(req)
	fails := st.tierFailures.Load()
	turns := st.turns.Load()
	escalated := st.tierEscalated.Load()

	switch tier {
	case tiers.Lightweight:
		if estTokens < lightweightMinimalMaxTokens && fails == 0 && info.API != "gemini" {
			return "minimal"
		}
		return "low"
	case tiers.Mid:
		if fails >= 1 || estTokens >= midHighMinTokens {
			return "high"
		}
		if turns > 1 && fails == 0 && estTokens < midRoutineMaxTokens {
			return "low"
		}
		return "medium"
	case tiers.Frontier:
		if fails >= 1 || escalated {
			return "xhigh"
		}
		return "high"
	default:
		return ""
	}
}

// estimateRequestTokens cheaply estimates the token size of req.Contents using
// textutil.EstimateTokensN over part text and structured tool call args and
// responses (Implements: TIER-12).
func estimateRequestTokens(req *model.LLMRequest) int {
	if req == nil {
		return 0
	}
	chars := 0
	for _, c := range req.Contents {
		if c == nil {
			continue
		}
		for _, p := range c.Parts {
			if p == nil {
				continue
			}
			chars += len(p.Text)
			if p.FunctionCall != nil {
				chars += len(p.FunctionCall.Name) + estimateValueChars(p.FunctionCall.Args)
			}
			if p.FunctionResponse != nil {
				chars += len(p.FunctionResponse.Name) + estimateValueChars(p.FunctionResponse.Response)
			}
		}
	}
	return textutil.EstimateTokensN(chars)
}

// estimateValueChars approximates serialized character length for JSON-like
// tool call arguments and responses without allocating JSON buffers.
func estimateValueChars(v any) int {
	switch x := v.(type) {
	case nil:
		return 0
	case string:
		return len(x)
	case map[string]any:
		n := 0
		for k, val := range x {
			n += len(k) + estimateValueChars(val) + 4
		}
		return n
	case []any:
		n := 0
		for _, elem := range x {
			n += estimateValueChars(elem) + 2
		}
		return n
	default:
		return 8
	}
}
