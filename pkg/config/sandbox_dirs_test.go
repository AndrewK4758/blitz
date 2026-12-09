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
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func evalDir(t *testing.T, dir string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	return real
}

func TestValidateExternalDir(t *testing.T) {
	isolateConfigEnv(t)
	home := evalDir(t, t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfgDir := filepath.Join(home, ".blitz")
	require.NoError(t, os.MkdirAll(cfgDir, 0o700))

	ws := evalDir(t, t.TempDir())
	vendorRO := filepath.Join(ws, "vendor-ro")
	nestedRW := filepath.Join(ws, "sub")
	require.NoError(t, os.MkdirAll(vendorRO, 0o755))
	require.NoError(t, os.MkdirAll(nestedRW, 0o755))

	extDir := evalDir(t, t.TempDir())
	extFile := filepath.Join(t.TempDir(), "file.txt")
	require.NoError(t, os.WriteFile(extFile, []byte("x"), 0o644))

	sshDir := filepath.Join(home, ".ssh")
	require.NoError(t, os.MkdirAll(sshDir, 0o700))
	linkToSSH := filepath.Join(t.TempDir(), "ssh-link")
	if err := os.Symlink(sshDir, linkToSSH); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	linkToExt := filepath.Join(t.TempDir(), "ext-link")
	require.NoError(t, os.Symlink(extDir, linkToExt))

	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(home, "xdg-run"))
	xdgBlitz := filepath.Join(home, "xdg-run", "blitz")
	require.NoError(t, os.MkdirAll(xdgBlitz, 0o700))

	fsRoot := filepath.VolumeName(ws) + string(filepath.Separator)
	tests := []struct {
		name    string
		rawPath string
		mode    ExternalDirMode
		want    string
		wantErr error
	}{
		{name: "valid external ro", rawPath: extDir, mode: ModeReadOnly, want: extDir},
		{name: "valid external rw via symlink resolves canonical", rawPath: linkToExt, mode: ModeReadWrite, want: extDir},
		{name: "nested vendor-ro allowed in read-only mode", rawPath: "vendor-ro", mode: ModeReadOnly, want: vendorRO},
		{name: "nested subpath rejected in read-write mode", rawPath: "sub", mode: ModeReadWrite, wantErr: ErrInvalidExternalDir},
		{name: "primary workspace rejected", rawPath: ws, mode: ModeReadOnly, wantErr: ErrInvalidExternalDir},
		{name: "missing path rejected", rawPath: filepath.Join(home, "does-not-exist"), mode: ModeReadOnly, wantErr: ErrInvalidExternalDir},
		{name: "regular file rejected", rawPath: extFile, mode: ModeReadOnly, wantErr: ErrInvalidExternalDir},
		{name: "root rejected", rawPath: fsRoot, mode: ModeReadOnly, wantErr: ErrBlockedExternalDir},
		{name: "home rejected", rawPath: "~", mode: ModeReadOnly, wantErr: ErrBlockedExternalDir},
		{name: "ssh rejected", rawPath: "~/.ssh", mode: ModeReadOnly, wantErr: ErrBlockedExternalDir},
		{name: "symlink to ssh rejected after EvalSymlinks", rawPath: linkToSSH, mode: ModeReadOnly, wantErr: ErrBlockedExternalDir},
		{name: "blitz config dir rejected", rawPath: cfgDir, mode: ModeReadOnly, wantErr: ErrBlockedExternalDir},
		{name: "blitz xdg runtime dir rejected", rawPath: xdgBlitz, mode: ModeReadOnly, wantErr: ErrBlockedExternalDir},
	}

	if runtime.GOOS != "windows" {
		if _, err := os.Stat("/etc"); err == nil {
			tests = append(tests, struct {
				name    string
				rawPath string
				mode    ExternalDirMode
				want    string
				wantErr error
			}{name: "etc rejected", rawPath: "/etc", mode: ModeReadOnly, wantErr: ErrBlockedExternalDir})
		}
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateExternalDir(cfgDir, ws, tc.rawPath, tc.mode)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestOverlayAdditiveSandboxPathsROWins(t *testing.T) {
	isolateConfigEnv(t)
	cfgDir := evalDir(t, t.TempDir())
	ws := evalDir(t, t.TempDir())
	sharedA := evalDir(t, t.TempDir())
	sharedB := evalDir(t, t.TempDir())
	sharedC := evalDir(t, t.TempDir())

	globalDoc := "[sandbox]\nallowed_paths = " + tomlList([]string{sharedA, sharedC}) + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, ".env.toml"), []byte(globalDoc), 0o600))

	wsCfgDir := WorkspaceSettingsDir(cfgDir, ws)
	require.NoError(t, os.MkdirAll(wsCfgDir, 0o700))
	wsDoc := "[sandbox]\nread_only_paths = " + tomlList([]string{sharedB, sharedA}) + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(wsCfgDir, ".env.toml"), []byte(wsDoc), 0o600))

	cfg, err := LoadWorkspace(cfgDir, ws)
	require.NoError(t, err)
	assert.Equal(t, []string{sharedC}, cfg.Sandbox.AllowedPaths, "global RW minus RO-overridden overlap")
	assert.Equal(t, []string{sharedB, sharedA}, cfg.Sandbox.ReadOnlyPaths, "RO wins on canonical overlap")
}

func TestExternalDirCRUDLifecycle(t *testing.T) {
	isolateConfigEnv(t)
	cfgDir := evalDir(t, t.TempDir())
	ws := evalDir(t, t.TempDir())
	globalRO := evalDir(t, t.TempDir())
	localDir := evalDir(t, t.TempDir())
	ephemeralDir := evalDir(t, t.TempDir())
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, ".env.toml"), []byte("[sandbox]\nread_only_paths = "+tomlList([]string{globalRO})+"\n"), 0o600))

	_, got, err := AddExternalDir(cfgDir, ws, localDir, ModeReadOnly)
	require.NoError(t, err)
	assert.Equal(t, localDir, got)

	// Duplicate fails with ErrExternalDirExists (both workspace and global).
	_, _, err = AddExternalDir(cfgDir, ws, localDir, ModeReadWrite)
	require.ErrorIs(t, err, ErrExternalDirExists)
	_, _, err = AddExternalDir(cfgDir, ws, globalRO, ModeReadOnly)
	require.ErrorIs(t, err, ErrExternalDirExists)

	// Global-only entries reject workspace Update and Remove.
	_, _, err = UpdateExternalDir(cfgDir, ws, globalRO, ModeReadWrite)
	require.ErrorIs(t, err, ErrExternalDirGlobalReadOnly)
	_, _, err = RemoveExternalDir(cfgDir, ws, globalRO)
	require.ErrorIs(t, err, ErrExternalDirGlobalReadOnly)

	// Mode toggle RO -> RW succeeds for workspace-scoped dir.
	_, _, err = UpdateExternalDir(cfgDir, ws, localDir, ModeReadWrite)
	require.NoError(t, err)
	entries, err := EffectiveExternalDirs(cfgDir, ws)
	require.NoError(t, err)
	assert.Equal(t, []ExternalDirEntry{
		{Path: localDir, RawPath: localDir, Mode: ModeReadWrite, Scope: ScopeWorkspace},
		{Path: globalRO, RawPath: globalRO, Mode: ModeReadOnly, Scope: ScopeGlobal},
	}, entries)

	// Removing a directory that was deleted from disk still succeeds.
	_, _, err = AddExternalDir(cfgDir, ws, ephemeralDir, ModeReadOnly)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(ephemeralDir))
	_, _, err = RemoveExternalDir(cfgDir, ws, ephemeralDir)
	require.NoError(t, err)
}

func TestProjectNeverFromProjectSandboxPaths(t *testing.T) {
	ws := projectWorkspace(t, map[string]string{
		".blitz/settings.toml": fmt.Sprintf("[sandbox]\nallowed_paths = %s\nread_only_paths = %s\n",
			tomlList([]string{filepath.Join(evalDir(t, t.TempDir()), "a")}),
			tomlList([]string{filepath.Join(evalDir(t, t.TempDir()), "b")})),
	})
	isolateConfigEnv(t)
	cfgDir := evalDir(t, t.TempDir())

	cfg, err := LoadWorkspace(cfgDir, ws)
	require.NoError(t, err)
	assert.Empty(t, cfg.Sandbox.AllowedPaths)
	assert.Empty(t, cfg.Sandbox.ReadOnlyPaths)
	require.NotNil(t, cfg.Project)
	assert.Empty(t, cfg.Project.Problems, "neverFromProject goes to Ignored, not Problems")
	it, ok := item(cfg.Project.Ignored, ProjectSetting, "sandbox.allowed_paths", "")
	require.True(t, ok, "sandbox.allowed_paths missing from Project.Ignored")
	assert.Equal(t, ReasonNever, it.Reason)
	itRO, okRO := item(cfg.Project.Ignored, ProjectSetting, "sandbox.read_only_paths", "")
	require.True(t, okRO, "sandbox.read_only_paths missing from Project.Ignored")
	assert.Equal(t, ReasonNever, itRO.Reason)
}

func TestFormatExternalDirsInstructionsAndEquality(t *testing.T) {
	assert.Empty(t, FormatExternalDirsInstructions(nil))
	base := t.TempDir()
	rwDir := filepath.Join(base, "rw")
	roDir := filepath.Join(base, "ro")
	xml := FormatExternalDirsInstructions([]ExternalDirState{
		{Dir: rwDir, Writable: true},
		{Dir: roDir, Writable: false},
	})
	assert.Contains(t, xml, `<external-directories>`)
	assert.Contains(t, xml, fmt.Sprintf(`<directory path=%q mode="rw" />`, rwDir))
	assert.Contains(t, xml, fmt.Sprintf(`<directory path=%q mode="ro" />`, roDir))

	dirA := filepath.Join(base, "a")
	dirB := filepath.Join(base, "b")
	a := []ExternalDirState{{Dir: dirB, Writable: false}, {Dir: dirA, Writable: true}}
	b := []ExternalDirState{{Dir: dirA, Writable: true}, {Dir: dirB, Writable: false}}
	assert.True(t, ExternalDirsEqual(a, b))
	c := []ExternalDirState{{Dir: dirA, Writable: false}, {Dir: dirB, Writable: false}}
	assert.False(t, ExternalDirsEqual(a, c), "mode difference must not compare equal")
}

func TestUpdateExternalDirRefusesGlobalROEscalation(t *testing.T) {
	cfgDir := t.TempDir()
	ws := t.TempDir()
	shared := t.TempDir()

	globalToml := filepath.Join(ConfigDir(cfgDir), ".env.toml")
	require.NoError(t, os.MkdirAll(filepath.Dir(globalToml), 0o700))
	require.NoError(t, os.WriteFile(globalToml, []byte("[sandbox]\nread_only_paths = "+tomlList([]string{shared})+"\n"), 0o600))

	wsToml := filepath.Join(WorkspaceSettingsDir(cfgDir, ws), ".env.toml")
	require.NoError(t, os.MkdirAll(filepath.Dir(wsToml), 0o700))
	require.NoError(t, os.WriteFile(wsToml, []byte("[sandbox]\nread_only_paths = "+tomlList([]string{shared})+"\n"), 0o600))

	_, _, err := UpdateExternalDir(cfgDir, ws, shared, ModeReadWrite)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrExternalDirGlobalReadOnly)
}

func TestExternalDirValidationAndCRUDErrorPaths(t *testing.T) {
	isolateConfigEnv(t)
	home := evalDir(t, t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	prefix := evalDir(t, t.TempDir())
	cfgRoot := ConfigDir(prefix)
	require.NoError(t, os.MkdirAll(filepath.Join(cfgRoot, "nested"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(cfgRoot, "run"), 0o700))

	ws := evalDir(t, t.TempDir())
	ext := evalDir(t, t.TempDir())

	assert.Empty(t, CanonicalSandboxPath(ws, "   "))
	assert.Equal(t, filepath.Join(ws, "rel", "leaf"), CanonicalSandboxPath(ws, filepath.Join("rel", "leaf")))

	_, err := ValidateExternalDir(prefix, ws, ext, ExternalDirMode("bogus"))
	require.ErrorIs(t, err, ErrInvalidExternalDir)
	_, err = ValidateExternalDir(prefix, ws, "   ", ModeReadOnly)
	require.ErrorIs(t, err, ErrInvalidExternalDir)
	_, err = ValidateExternalDir(prefix, filepath.Join("relative", "ws"), ext, ModeReadOnly)
	require.ErrorIs(t, err, ErrInvalidExternalDir)
	_, err = ValidateExternalDir(prefix, filepath.Join(home, "missing-ws"), ext, ModeReadOnly)
	require.ErrorIs(t, err, ErrInvalidExternalDir)

	_, err = ValidateExternalDir(prefix, ws, filepath.Join(cfgRoot, "nested"), ModeReadOnly)
	require.ErrorIs(t, err, ErrBlockedExternalDir)
	_, err = ValidateExternalDir(prefix, ws, filepath.Join(cfgRoot, "run"), ModeReadOnly)
	require.ErrorIs(t, err, ErrBlockedExternalDir)
	if runtime.GOOS != "windows" {
		if _, statErr := os.Stat("/usr"); statErr == nil {
			_, err = ValidateExternalDir(prefix, ws, "/usr", ModeReadOnly)
			require.ErrorIs(t, err, ErrBlockedExternalDir)
		}
	}

	// Duplicate RW + RO entries resolve with RO winning in ExternalDirsEqual.
	assert.True(t, ExternalDirsEqual(
		[]ExternalDirState{{Dir: ext, Writable: true}, {Dir: ext, Writable: false}},
		[]ExternalDirState{{Dir: ext, Writable: false}},
	))

	// CRUD error branches and RW -> RO downgrade.
	_, _, err = AddExternalDir(prefix, filepath.Join("rel", "ws"), ext, ModeReadOnly)
	require.ErrorIs(t, err, ErrInvalidExternalDir)
	_, _, err = UpdateExternalDir(prefix, filepath.Join("rel", "ws"), ext, ModeReadWrite)
	require.ErrorIs(t, err, ErrInvalidExternalDir)
	_, _, err = UpdateExternalDir(prefix, ws, filepath.Join(home, "missing-ext"), ModeReadWrite)
	require.ErrorIs(t, err, ErrInvalidExternalDir)
	_, _, err = UpdateExternalDir(prefix, ws, ext, ModeReadWrite)
	require.ErrorIs(t, err, ErrExternalDirNotFound)
	_, _, err = RemoveExternalDir(prefix, ws, "   ")
	require.ErrorIs(t, err, ErrInvalidExternalDir)
	_, _, err = RemoveExternalDir(prefix, filepath.Join("rel", "ws"), ext)
	require.ErrorIs(t, err, ErrInvalidExternalDir)

	_, _, err = AddExternalDir(prefix, ws, ext, ModeReadWrite)
	require.NoError(t, err)
	_, _, err = UpdateExternalDir(prefix, ws, ext, ModeReadOnly)
	require.NoError(t, err)
	entries, err := EffectiveExternalDirs(prefix, ws)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, ModeReadOnly, entries[0].Mode)

	// Runtime dir in os.TempDir() is blocked.
	tmpRun := filepath.Join(os.TempDir(), fmt.Sprintf("blitz-%d", os.Getuid()))
	_ = os.MkdirAll(tmpRun, 0o700)
	t.Cleanup(func() { _ = os.Remove(tmpRun) })
	if realTmp, err := canonicalExistingDir(tmpRun); err == nil {
		_, err = ValidateExternalDir(prefix, ws, realTmp, ModeReadOnly)
		require.ErrorIs(t, err, ErrBlockedExternalDir)
	}

	// Malformed TOML surfaces clear parse errors across reads and mutations.
	wsToml := filepath.Join(WorkspaceSettingsDir(prefix, ws), ".env.toml")
	require.NoError(t, os.WriteFile(wsToml, []byte("[sandbox\nbroken"), 0o600))
	_, err = EffectiveExternalDirs(prefix, ws)
	require.Error(t, err)
	_, err = SnapshotExternalDirs(prefix, ws)
	require.Error(t, err)
	_, _, err = RemoveExternalDir(prefix, ws, ext)
	require.Error(t, err)
}
