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
	"cmp"
	"context"

	"github.com/retail-cortex/blitz/pkg/config"
)

// newClaudeACPModel creates a new model adapter communicating with Claude via Agent Client Protocol (ACP).
func newClaudeACPModel(_ context.Context, cfg config.ClaudeACPConfig, name string) (*antigravityModel, error) {
	name = cmp.Or(name, cfg.Model, "claude-sonnet-4-6")
	bin := cmp.Or(cfg.Path, "claude")
	args := cfg.Args
	if len(args) == 0 {
		args = []string{"--acp"}
	}
	agCfg := config.AntigravityConfig{
		Path:       bin,
		Transport:  cfg.Transport,
		SocketPath: cfg.SocketPath,
		Model:      name,
		Args:       args,
	}
	return &antigravityModel{
		name:          name,
		provider:      "claude-acp",
		skipIDEMCP:    true,
		cfg:           agCfg,
		sessions:      make(map[string]string),
		systemPrompts: make(map[string]string),
	}, nil
}
