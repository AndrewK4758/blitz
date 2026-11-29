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

// OptimizerSettings are a conversation's prompt and context optimizer
// settings, resolved: an unset mode or budget reads as its default
// (.agents/specs/008 OPT-01, OPT-09).
type OptimizerSettings struct {
	// Enabled is the master switch (opt:enabled).
	Enabled bool
	// Mode is "general" or "coding" (opt:mode).
	Mode string
	// MaxToolTokens is the estimated-token budget of one tool output value
	// (opt:max_tool_tokens).
	MaxToolTokens int
	// StripFiller strips conversational filler from prompts
	// (opt:strip_filler).
	StripFiller bool
}
