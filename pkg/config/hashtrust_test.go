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

package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A skill is reviewed at one content hash: another (a changed script)
// isn't, and the decision is kept by the folder, symlinks resolved.
func TestHashTrust(t *testing.T) {
	settings, skill := t.TempDir(), t.TempDir()
	s := OpenSkillTrust(settings)
	assert.False(t, s.Reviewed(skill, "sha256:a"))
	assert.False(t, s.Reviewed(skill, ""), "no content, nothing reviewed")
	require.NoError(t, s.Trust(skill, "sha256:a"))
	require.NoError(t, s.Trust(skill, "sha256:a"), "again: nothing to write")
	assert.True(t, s.Reviewed(skill, "sha256:a"))
	assert.False(t, s.Reviewed(skill, "sha256:b"), "changed since")
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(skill, link))
	assert.True(t, OpenSkillTrust(settings).Reviewed(link, "sha256:a"), "through a link, from a new store")
	assert.False(t, s.Reviewed(filepath.Join(skill, "missing"), "sha256:a"))
	assert.Error(t, OpenSkillTrust(filepath.Join(skill, "file")).Trust(filepath.Join(skill, "missing"), "x"))

	// A deleted or moved file's trust is forgotten, by its path.
	file := filepath.Join(t.TempDir(), "shop.yaml")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	c := OpenConnectorTrust(settings)
	require.NoError(t, c.Trust(file, "h"))
	assert.True(t, c.Reviewed(file, "h"))
	require.NoError(t, os.Remove(file))
	require.NoError(t, c.Forget(file))
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	assert.False(t, c.Reviewed(file, "h"), "forgotten, even though it's back as it was")
	require.NoError(t, c.Forget(file), "nothing to forget")
	assert.True(t, s.Reviewed(skill, "sha256:a"), "the skills' store is apart")

	// A file whose decisions are null has none.
	require.NoError(t, os.WriteFile(filepath.Join(settings, "connector-trust.json"), []byte(`{"connections": null}`), 0o600))
	assert.False(t, OpenConnectorTrust(settings).Reviewed(file, "h"))
}

func TestHashTrustDamaged(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{name: "invalid JSON", raw: "{damaged"},
		{name: "invalid key payload", raw: `{"skills": "not-an-object"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			settings, skill := t.TempDir(), t.TempDir()
			p := filepath.Join(settings, "skill-trust.json")
			require.NoError(t, os.WriteFile(p, []byte(tc.raw), 0o600))

			s := OpenSkillTrust(settings)
			assert.False(t, s.Reviewed(skill, "sha256:a"))
			assert.NoFileExists(t, p)
			assert.FileExists(t, p+".damaged")

			require.NoError(t, s.Trust(skill, "sha256:a"))
			assert.True(t, s.Reviewed(skill, "sha256:a"))
		})
	}
}

// OpenPluginTrust stores global plugin trust in plugin-trust.json (0o600) under
// the "plugins" key, isolated from skill and connector trust stores.
// Implements: PLG-52
func TestOpenPluginTrust(t *testing.T) {
	settings, pluginDir := t.TempDir(), t.TempDir()
	pt := OpenPluginTrust(settings)
	assert.False(t, pt.Reviewed(pluginDir, "sha256:v1"))

	require.NoError(t, pt.Trust(pluginDir, "sha256:v1"))
	assert.True(t, pt.Reviewed(pluginDir, "sha256:v1"))
	assert.False(t, pt.Reviewed(pluginDir, "sha256:v2"), "hash change invalidates trust")

	trustPath := filepath.Join(settings, "plugin-trust.json")
	info, err := os.Stat(trustPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	raw, err := os.ReadFile(trustPath)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"plugins"`)

	// Canonical symlink resolution & cross-instance read.
	link := filepath.Join(t.TempDir(), "plugin-link")
	require.NoError(t, os.Symlink(pluginDir, link))
	assert.True(t, OpenPluginTrust(settings).Reviewed(link, "sha256:v1"))

	// Isolated from skills and connectors.
	assert.False(t, OpenSkillTrust(settings).Reviewed(pluginDir, "sha256:v1"))
	assert.False(t, OpenConnectorTrust(settings).Reviewed(pluginDir, "sha256:v1"))

	// Revocation via Forget.
	require.NoError(t, pt.Forget(pluginDir))
	assert.False(t, pt.Reviewed(pluginDir, "sha256:v1"))
}
