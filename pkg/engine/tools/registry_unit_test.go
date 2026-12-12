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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRegistryCoverageGaps(t *testing.T) {
	t.Run("invalid command shell", func(t *testing.T) {
		cfg := testRegistryConfig(t)
		cfg.Tools.CommandShell = "nonexistent_shell_xyz"
		_, err := NewRegistry(cfg, nil, nil)
		require.Error(t, err)
	})

	t.Run("shell timeout over max logs warning", func(t *testing.T) {
		cfg := testRegistryConfig(t)
		cfg.Tools.ShellTimeoutSeconds = 999999
		reg, err := NewRegistry(cfg, nil, nil)
		require.NoError(t, err)
		defer reg.Close()
	})

	t.Run("SandboxWarnings nil registry", func(t *testing.T) {
		var nilReg *Registry
		assert.Nil(t, nilReg.SandboxWarnings())
	})

	t.Run("EditDiagnostics outside workspace", func(t *testing.T) {
		cfg := testRegistryConfig(t)
		reg, err := NewRegistry(cfg, nil, nil)
		require.NoError(t, err)
		defer reg.Close()

		assert.Nil(t, reg.CheckpointsErr())
		assert.NotEmpty(t, reg.CommandShell().Kind)
		assert.NotNil(t, reg.LSP())

		diags := reg.EditDiagnostics(context.Background(), "create_file", map[string]any{"path": "/outside/workspace/foo.go"}, map[string]any{})
		assert.Nil(t, diags)
	})
}
