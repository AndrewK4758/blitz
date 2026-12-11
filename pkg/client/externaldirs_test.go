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

package client

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/retail-cortex/blitz/pkg/config"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExternalDirsClientHelpersAndRemote(t *testing.T) {
	r, baseURL := attachURL(t, nil)
	ctx := context.Background()
	ws := t.TempDir()
	ext := t.TempDir()

	// Non-opening helpers operate cleanly over HTTP.
	listed, err := ListExternalDirsHTTP(ctx, http.DefaultClient, baseURL, ws)
	require.NoError(t, err)
	assert.Empty(t, listed.Dirs)

	added, err := AddExternalDirHTTP(ctx, http.DefaultClient, baseURL, ws, ext, config.ModeReadOnly)
	require.NoError(t, err)
	require.Len(t, added.Dirs, 1)
	assert.Equal(t, config.CanonicalSandboxPath(ws, ext), added.Dirs[0].Path)
	assert.Equal(t, config.ModeReadOnly, added.Dirs[0].Mode)
	assert.Equal(t, config.ScopeWorkspace, added.Dirs[0].Scope)

	_, err = AddExternalDirHTTP(ctx, http.DefaultClient, baseURL, ws, ext, config.ModeReadOnly)
	require.Error(t, err)
	assert.True(t, errors.Is(err, config.ErrExternalDirExists), "unexpected err: %v", err)

	updated, err := UpdateExternalDirHTTP(ctx, http.DefaultClient, baseURL, ws, ext, config.ModeReadWrite)
	require.NoError(t, err)
	require.Len(t, updated.Dirs, 1)
	assert.Equal(t, config.ModeReadWrite, updated.Dirs[0].Mode)

	removed, err := RemoveExternalDirHTTP(ctx, http.DefaultClient, baseURL, ws, ext)
	require.NoError(t, err)
	assert.Empty(t, removed.Dirs)

	// Remote convenience wrappers target the attached workspace directly.
	rExt := t.TempDir()
	_, err = r.AddExternalDir(ctx, rExt, config.ModeReadOnly)
	require.NoError(t, err)
	rList, err := r.ExternalDirs(ctx)
	require.NoError(t, err)
	require.Len(t, rList.Dirs, 1)
	_, err = r.UpdateExternalDir(ctx, rExt, config.ModeReadWrite)
	require.NoError(t, err)
	_, err = r.RemoveExternalDir(ctx, rExt)
	require.NoError(t, err)

	// Error mapping & proto enum conversions.
	_, err = ListExternalDirsHTTP(ctx, http.DefaultClient, baseURL, "")
	require.NoError(t, err) // empty ws expands to cwd
	_, err = AddExternalDirHTTP(ctx, http.DefaultClient, baseURL, ws, filepath.VolumeName(ws)+string(filepath.Separator), config.ModeReadOnly)
	require.ErrorIs(t, err, config.ErrBlockedExternalDir)
	_, err = UpdateExternalDirHTTP(ctx, http.DefaultClient, baseURL, ws, ext, config.ModeReadOnly)
	require.ErrorIs(t, err, config.ErrExternalDirNotFound)
	_, err = RemoveExternalDirHTTP(ctx, http.DefaultClient, baseURL, ws, ext)
	require.ErrorIs(t, err, config.ErrExternalDirNotFound)
	_, err = RemoveExternalDir(ctx, filepath.Join(t.TempDir(), "missing.sock"), ws, ext)
	require.Error(t, err)

	assert.Equal(t, pb.ExternalDirMode_EXTERNAL_DIR_MODE_UNSPECIFIED, externalDirModeToPB(config.ExternalDirMode("bogus")))
	assert.Equal(t, config.ScopeGlobal, externalDirScopeFromPB(pb.ExternalDirScope_EXTERNAL_DIR_SCOPE_GLOBAL))
	assert.Equal(t, config.ScopeCLI, externalDirScopeFromPB(pb.ExternalDirScope_EXTERNAL_DIR_SCOPE_CLI))

	// IncludeContext flags and option updates round-trip through client helpers.
	extCtx := t.TempDir()
	ctxAdded, err := AddExternalDirHTTPWithContext(ctx, http.DefaultClient, baseURL, ws, extCtx, config.ModeReadOnly, false)
	require.NoError(t, err)
	require.Len(t, ctxAdded.Dirs, 1)
	assert.False(t, ctxAdded.Dirs[0].IncludeContext)

	enableCtx := true
	ctxUpdated, err := UpdateExternalDirHTTPWithOptions(ctx, http.DefaultClient, baseURL, ws, extCtx, "", &enableCtx)
	require.NoError(t, err)
	require.Len(t, ctxUpdated.Dirs, 1)
	assert.Equal(t, config.ModeReadOnly, ctxUpdated.Dirs[0].Mode)
	assert.True(t, ctxUpdated.Dirs[0].IncludeContext)

	// Remote WithContext/WithOptions convenience wrappers and unreachable socket error propagation.
	rCtxDir := t.TempDir()
	rAdded, err := r.AddExternalDirWithContext(ctx, rCtxDir, config.ModeReadOnly, false)
	require.NoError(t, err)
	assert.NotEmpty(t, rAdded.Dirs)
	rUpd, err := r.UpdateExternalDirWithOptions(ctx, rCtxDir, config.ModeReadWrite, &enableCtx)
	require.NoError(t, err)
	assert.NotEmpty(t, rUpd.Dirs)

	deadSock := filepath.Join(t.TempDir(), "missing.sock")
	_, err = ListExternalDirs(ctx, deadSock, ws)
	require.Error(t, err)
	_, err = AddExternalDir(ctx, deadSock, ws, ext, config.ModeReadOnly)
	require.Error(t, err)
	_, err = AddExternalDirWithContext(ctx, deadSock, ws, ext, config.ModeReadOnly, false)
	require.Error(t, err)
	_, err = UpdateExternalDir(ctx, deadSock, ws, ext, config.ModeReadWrite)
	require.Error(t, err)
	_, err = UpdateExternalDirWithOptions(ctx, deadSock, ws, ext, config.ModeReadWrite, &enableCtx)
	require.Error(t, err)
}
