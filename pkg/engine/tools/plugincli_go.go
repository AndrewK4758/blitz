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
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/retail-cortex/blitz/pkg/plugins"
)

const pluginGoBuildLimit = 2 * time.Minute

// goBuildLookPath resolves the go binary on PATH; overridden in tests.
var goBuildLookPath = exec.LookPath

// resolveGoBinary resolves a pre-built platform binary first, falling back to
// cached on-demand compilation of cli.Source with CGO_ENABLED=0 (PLG-51).
// Implements: PLG-51, PLG-52
func (p *PluginCLI) resolveGoBinary(ctx context.Context, pluginRoot string, plug *plugins.Plugin, liveHash string, allowNetwork bool) (binPath, mountDir string, err error) {
	if p == nil {
		return "", "", errors.New("plugin CLI runner is nil")
	}
	if plug == nil || plug.CLI == nil {
		return "", "", errors.New("plugin does not declare a micro-CLI")
	}
	if cand, found, err := findPrebuiltGoBinary(pluginRoot, plug.CLI); err != nil || found {
		return cand, "", err
	}
	if plug.CLI.Source == "" {
		return "", "", fmt.Errorf("no pre-built binary found for %s/%s and no Go source declared", runtime.GOOS, runtime.GOARCH)
	}
	goBin, err := goBuildLookPath("go")
	if err != nil {
		return "", "", fmt.Errorf("%w (%s/%s)", ErrPluginGoUnavailable, runtime.GOOS, runtime.GOARCH)
	}
	verifiedHash, err := verifyPluginIntegrity(pluginRoot, liveHash)
	if err != nil {
		return "", "", err
	}
	return p.compileCachedGoBinary(ctx, goBin, pluginRoot, plug, verifiedHash, allowNetwork)
}

func findPrebuiltGoBinary(pluginRoot string, cli *plugins.CLISpec) (string, bool, error) {
	if cli == nil || cli.Binary == "" {
		return "", false, nil
	}
	resolved := cli.ResolvedBinary(runtime.GOOS, runtime.GOARCH)
	cand := filepath.Join(pluginRoot, filepath.FromSlash(resolved))
	candidates := []string{cand}
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(cand), ".exe") {
		candidates = append(candidates, cand+".exe")
	}
	for _, c := range candidates {
		info, err := os.Lstat(c)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", false, fmt.Errorf("stat pre-built binary %q: %w", resolved, err)
		}
		if !info.Mode().IsRegular() {
			return "", false, fmt.Errorf("pre-built binary %q must be a regular file", resolved)
		}
		return c, true, nil
	}
	return "", false, nil
}

func (p *PluginCLI) compileCachedGoBinary(ctx context.Context, goBin, pluginRoot string, plug *plugins.Plugin, verifiedHash string, allowNetwork bool) (string, string, error) {
	hashKey := strings.TrimPrefix(verifiedHash, "sha256:")
	lock := p.buildLock(hashKey)
	lock.Lock()
	defer lock.Unlock()

	binDir := filepath.Join(p.binCacheDir, hashKey)
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		return "", "", err
	}
	if real, err := filepath.EvalSymlinks(binDir); err == nil {
		binDir = real
	}
	binName := plug.Name
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	outPath := filepath.Join(binDir, binName)
	if info, err := os.Stat(outPath); err == nil && info.Mode().IsRegular() {
		return outPath, binDir, nil
	}
	if err := p.runGoBuild(ctx, goBin, pluginRoot, plug, outPath, allowNetwork); err != nil {
		return "", "", err
	}
	return outPath, binDir, nil
}

func (p *PluginCLI) runGoBuild(ctx context.Context, goBin, pluginRoot string, plug *plugins.Plugin, outPath string, allowNetwork bool) error {
	buildDir, target := goBuildTarget(pluginRoot, plug.CLI.Source)
	args := []string{"build"}
	if info, err := os.Stat(filepath.Join(buildDir, "vendor")); err == nil && info.IsDir() {
		args = append(args, "-mod=vendor")
	}
	binDir, binName := filepath.Dir(outPath), filepath.Base(outPath)
	tmpFile, err := os.CreateTemp(binDir, binName+".tmp.*")
	if err != nil {
		return err
	}
	tmpOut := tmpFile.Name()
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpOut)
		return err
	}
	defer os.Remove(tmpOut)
	args = append(args, "-o", tmpOut, target)

	buildCtx, cancel := context.WithTimeout(ctx, pluginGoBuildLimit)
	defer cancel()
	cmd := exec.CommandContext(buildCtx, goBin, args...)
	cmd.Dir = buildDir
	cmd.Env = goBuildEnv(allowNetwork)
	outBuf := newCappedBuffer(pluginOutputLimit)
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("compiling Go plugin %q: %w: %s", plug.Name, err, p.scrub(lastLines(outBuf.String(), 15)))
	}
	if err := os.Chmod(tmpOut, 0o700); err != nil {
		return err
	}
	return os.Rename(tmpOut, outPath)
}

func goBuildTarget(pluginRoot, source string) (buildDir, target string) {
	rel := "./" + strings.TrimPrefix(filepath.ToSlash(source), "./")
	if _, err := os.Stat(filepath.Join(pluginRoot, "go.mod")); err == nil {
		return pluginRoot, rel
	}
	srcPath := filepath.Join(pluginRoot, filepath.FromSlash(source))
	if info, err := os.Stat(srcPath); err == nil && info.IsDir() {
		if _, err := os.Stat(filepath.Join(srcPath, "go.mod")); err == nil {
			return srcPath, "."
		}
	}
	return pluginRoot, rel
}

func goBuildEnv(allowNetwork bool) []string {
	keep := map[string]bool{
		"PATH": true, "HOME": true, "USER": true, "TMPDIR": true, "TMP": true, "TEMP": true,
		"GOROOT": true, "GOPATH": true, "GOCACHE": true, "GOMODCACHE": true,
		"XDG_CACHE_HOME": true, "SYSTEMROOT": true,
	}
	var env []string
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if ok && keep[k] {
			env = append(env, kv)
		}
	}
	env = append(env, "CGO_ENABLED=0", "GOFLAGS=", "GOWORK=off", "GOENV=off")
	if !allowNetwork {
		env = append(env, "GOPROXY=off", "GOSUMDB=off")
	}
	return env
}

func (p *PluginCLI) buildLock(key string) *sync.Mutex {
	p.buildMu.Lock()
	defer p.buildMu.Unlock()
	if p.buildLocks == nil {
		p.buildLocks = map[string]*sync.Mutex{}
	}
	if p.buildLocks[key] == nil {
		p.buildLocks[key] = &sync.Mutex{}
	}
	return p.buildLocks[key]
}
