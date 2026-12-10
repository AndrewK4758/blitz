// Copyright 2026 Retail Cortex
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/session"
)

// The files git runs commands from, in a repository at any depth and its
// submodules', and only those (SH-23b).
func TestIsGitControl(t *testing.T) {
	for p, want := range map[string]bool{
		".git/config":                       true,
		".git/config.worktree":              true,
		".git/hooks":                        true,
		".git/hooks/pre-commit":             true,
		".git/info/attributes":              true,
		".git/modules/sub/config":           true,
		".git/modules/a/b/hooks/post-merge": true,
		".git/HEAD":                         false,
		".git/index":                        false,
		".git/objects/ab/cdef":              false,
		".git/refs/heads/main":              false,
		".git/info/exclude":                 false,
		"vendor/lib/.git/config":            false, // a repository the agent cloned
		"config":                            false,
		"git/config":                        false,
		".github/hooks/x":                   false,
	} {
		assert.Equal(t, want, isGitControl(p), p)
	}
	if caseInsensitiveFS {
		assert.True(t, isGitControl(".GIT/hooks/pre-commit"), "another spelling of the same file")
	}
}

// The agent's file tools refuse to write them, directly or through a
// link; git's other files are written as usual.
func TestWorkspaceRefusesGitControl(t *testing.T) {
	ws, dir := newTestWorkspace(t)
	writeFile(t, filepath.Join(dir, ".git", "config"), "[core]\n")
	for _, p := range []string{".git/config", ".git/hooks/pre-commit", ".git/info/attributes"} {
		_, err := ws.WritablePath(p)
		assert.ErrorIs(t, err, ErrReadOnlyPath, p)
		assert.ErrorContains(t, err, "git's config, hooks and attributes", p)
	}
	require.NoError(t, os.Symlink(filepath.Join(dir, ".git", "config"), filepath.Join(dir, "innocent.ini")))
	_, err := ws.WritablePath("innocent.ini")
	assert.ErrorIs(t, err, ErrReadOnlyPath, "through a link")
	_, err = ws.WritablePath(".git/HEAD")
	assert.NoError(t, err)
	_, err = ws.WritablePath("vendor/lib/.git/config")
	assert.NoError(t, err, "a repository cloned further down is the agent's")
}

// A tool call a local model wrote as text is asked about even in bypass
// mode, where a real call runs unasked (spec_056 CA-50a; security review
// runtime#4).
func TestTextCallsAreAlwaysAsked(t *testing.T) {
	req := api.ApprovalRequest{Tool: "run_shell_command", Kind: api.ActionCommand, Detail: "make build", Targets: []string{"make build"}}
	for _, mode := range []api.PermissionMode{api.ModeBypass} {
		t.Run(string(mode), func(t *testing.T) {
			h, reqs := decisionHooks(api.DecisionOnce)
			h.policy.Mode = mode
			h.SetRules(rulesOf(t, []string{"shell(make *)"}, nil, nil))
			real := agent.NewToolContext(&mockIC{ctx: context.Background()}, "adk-123", &session.EventActions{}, nil)
			require.NoError(t, h.Approve(real, req))
			assert.Empty(t, *reqs, "a real call in bypass mode")
			fromText := agent.NewToolContext(&mockIC{ctx: context.Background()}, TextCallPrefix+"1", &session.EventActions{}, nil)
			require.NoError(t, h.Approve(fromText, req))
			require.Len(t, *reqs, 1, "a call read from text is asked")
		})
	}
}

// Blitz's own settings are blocked wherever they were read from, not only
// ~/.blitz (security review enterprise#4: MODENV_PREFIX or --config left
// them readable).
func TestSettingsBlockedWhereverTheyAre(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, ".env.toml"), "[llm.gemini]\napi_key = \"secret\"\n")
	cfg := config.DefaultConfig()
	cfg.Tools.WorkspaceDir = t.TempDir()
	cfg.Dir = dir
	r, err := NewRegistry(cfg, nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() { r.Close() })
	_, blocked := r.Workspace().Blocked().Match(filepath.Join(dir, ".env.toml"))
	assert.True(t, blocked, "the settings file")
	_, blocked = r.Workspace().Blocked().Match(filepath.Join(dir, "workspaces", "x", ".env.toml"))
	assert.True(t, blocked)
	assert.Empty(t, settingsBlocked(""))
}

// A profile's own sites reach the private network by name only: never a
// literal address, never a site that names no domain (BP-04a; security
// review electron#1).
func TestProfileSiteHost(t *testing.T) {
	is := profileSiteHost([]string{"*", "10.*", "192.168.1.5", "intranet", "*.corp.example", "wiki.example.org"})
	for host, want := range map[string]bool{
		"wiki.example.org":  true,
		"git.corp.example":  true,
		"attacker.example":  false,
		"192.168.1.5":       false,
		"10.0.0.1":          false,
		"[fd00::1]":         false,
		"intranet":          false,
		"anything.anywhere": false,
	} {
		assert.Equal(t, want, is(host), host)
	}
}

// The person's own file operations refuse .git in any spelling the disk
// takes for it, and an upload replacing a file keeps its mode (security
// review files#8, files#10).
func TestUserFilesGitSpellingAndUploadMode(t *testing.T) {
	ws, dir := newTestWorkspace(t)
	ctx := context.Background()
	if caseInsensitiveFS {
		_, err := UserPath(".GIT/hooks/pre-commit")
		assert.ErrorIs(t, err, ErrGitDir)
	}
	_, err := UserPath(".gitignore")
	assert.NoError(t, err, "a name that starts the same isn't .git")
	writeFile(t, filepath.Join(dir, "secret.txt"), "old")
	require.NoError(t, os.Chmod(filepath.Join(dir, "secret.txt"), 0o600))
	tmp, err := ws.UserCreateUpload("secret.txt")
	require.NoError(t, err)
	require.NoError(t, ws.UserAppend(tmp, []byte("new")))
	require.NoError(t, ws.UserFinishUpload(ctx, tmp, "secret.txt", true))
	info, err := os.Stat(filepath.Join(dir, "secret.txt"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "kept, not 0644")
}

// A folder copied into itself by another spelling (a case variant on a
// disk that ignores case, a linked parent) is refused, not copied for
// ever (security review files#9).
func TestUserCopyIntoItselfBySpelling(t *testing.T) {
	ws, dir := newTestWorkspace(t)
	ctx := context.Background()
	writeFile(t, filepath.Join(dir, "docs", "a.md"), "a")
	require.NoError(t, os.Symlink("docs", filepath.Join(dir, "alias")))
	assert.ErrorContains(t, ws.UserCopy(ctx, "docs", filepath.Join("alias", "copy")), "into itself")
	if caseInsensitiveFS {
		assert.ErrorContains(t, ws.UserCopy(ctx, "docs", filepath.Join("DOCS", "copy")), "into itself")
	}
	require.NoError(t, ws.UserCopy(ctx, "docs", "docs2"), "elsewhere is fine")
}

// Unsafe mode is the person's: refused while connected to an
// organization, and a setting asking for it then opens in default with
// the reason (APR-14e); without one it's taken.
func TestUnsafeModeAndTheOrganization(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.WorkspaceDir = t.TempDir()
	cfg.Blitz.PermissionMode = "unsafe"
	r, err := NewRegistry(cfg, nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() { r.Close() })
	// Never where a workspace starts, whatever its settings say: chosen
	// each time (a settings file is one the agent's command could write).
	assert.Equal(t, api.ModeDefault, r.Hooks().Mode())
	assert.ErrorIs(t, r.ModeNote(), api.ErrUnsafeChosenEachTime)
	require.NoError(t, r.SetPermissionMode(api.ModeUnsafe), "chosen, it's taken")
	assert.Equal(t, api.ModeUnsafe, r.Hooks().Mode())

	org := config.DefaultConfig()
	org.Tools.WorkspaceDir = t.TempDir()
	org.Blitz.PermissionMode = "unsafe"
	org.Enterprise.URL = "https://blitz.example.com"
	ro, err := NewRegistry(org, nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() { ro.Close() })
	assert.Equal(t, api.ModeDefault, ro.Hooks().Mode())
	assert.ErrorIs(t, ro.ModeNote(), api.ErrUnsafeNotHere)
	assert.ErrorIs(t, ro.SetPermissionMode(api.ModeUnsafe), api.ErrUnsafeNotHere)
	// Nothing asked in it, as in bypass.
	h, reqs := decisionHooks(api.DecisionDeny)
	h.policy.Mode = api.ModeUnsafe
	require.NoError(t, h.Approve(context.Background(), api.ApprovalRequest{Tool: "run_shell_command", Kind: api.ActionCommand, Detail: "make"}))
	assert.Empty(t, *reqs)
}

// Bubblewrap binds only what exists, so a repository without hooks/ or
// info/attributes gets empty ones first: a command can't then make one
// git would run (SH-23b, as Ubuntu's CI found). What's there is kept.
func TestGitControlFilesMadeToBind(t *testing.T) {
	dir := t.TempDir()
	git := filepath.Join(dir, ".git")
	require.NoError(t, os.MkdirAll(git, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(git, "config"), []byte("[core]\n"), 0o644))
	got := gitControlFiles([]string{dir, filepath.Join(dir, "no-repo")})
	assert.ElementsMatch(t, []string{filepath.Join(git, "config"), filepath.Join(git, "hooks"), filepath.Join(git, "info", "attributes")}, got)
	b, err := os.ReadFile(filepath.Join(git, "info", "attributes"))
	require.NoError(t, err)
	assert.Empty(t, b, "empty: as none to git")
	assert.DirExists(t, filepath.Join(git, "hooks"))

	require.NoError(t, os.WriteFile(filepath.Join(git, "info", "attributes"), []byte("*.go diff=golang\n"), 0o644))
	gitControlFiles([]string{dir})
	b, _ = os.ReadFile(filepath.Join(git, "info", "attributes"))
	assert.Equal(t, "*.go diff=golang\n", string(b), "the person's own kept")
}

func TestWorktreeGitControlProtectionAndNonMutation(t *testing.T) {
	mainRepo, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	mainGit := filepath.Join(mainRepo, ".git")
	wtGitDir := filepath.Join(mainGit, "worktrees", "wt1")
	require.NoError(t, os.MkdirAll(wtGitDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(mainGit, "config"), []byte("[core]\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(wtGitDir, "config"), []byte("[core]\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(wtGitDir, "config.worktree"), []byte("[extensions]\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(wtGitDir, "commondir"), []byte("../..\n"), 0o644))

	wtRoot, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	wtPointer := filepath.Join(wtRoot, ".git")
	require.NoError(t, os.WriteFile(wtPointer, []byte("gitdir: "+wtGitDir+"\n"), 0o644))

	// Case 1: standalone worktree WITHOUT mainRepo in writable -> only .git pointer protected;
	// ensureGitControl must NOT mutate unmounted mainRepo parent.
	standaloneFiles := gitControlFiles([]string{wtRoot})
	assert.Contains(t, standaloneFiles, wtPointer)
	assert.NotContains(t, standaloneFiles, filepath.Join(wtGitDir, "config"))
	assert.NoDirExists(t, filepath.Join(wtGitDir, "hooks"), "must not create hooks in unmounted parent gitdir")
	assert.NoFileExists(t, filepath.Join(wtGitDir, "info", "attributes"), "must not create info/attributes in unmounted parent gitdir")
	assert.NoDirExists(t, filepath.Join(mainGit, "hooks"), "must not create hooks in unmounted parent commondir")

	standaloneSBPL := gitControlSBPL([]string{wtRoot})
	assert.Contains(t, standaloneSBPL, sbplString(filepath.ToSlash(wtPointer)))
	assert.NotContains(t, standaloneSBPL, sbplString(filepath.ToSlash(filepath.Join(wtGitDir, "config"))))

	// Case 1b: symlinked worktree root resolves to canonical wtPointer without mutating unmounted parent.
	aliasParent := t.TempDir()
	wtAlias := filepath.Join(aliasParent, "wt-link")
	require.NoError(t, os.Symlink(wtRoot, wtAlias))
	aliasFiles := gitControlFiles([]string{wtAlias})
	assert.Contains(t, aliasFiles, wtPointer)
	assert.NotContains(t, aliasFiles, filepath.Join(wtGitDir, "config"))
	assert.NoDirExists(t, filepath.Join(wtGitDir, "hooks"), "must not create hooks in unmounted parent gitdir via alias")
	assert.NoFileExists(t, filepath.Join(wtGitDir, "info", "attributes"), "must not create info/attributes in unmounted parent gitdir via alias")
	assert.NoDirExists(t, filepath.Join(mainGit, "hooks"), "must not create hooks in unmounted parent commondir via alias")

	aliasSBPL := gitControlSBPL([]string{wtAlias})
	assert.Contains(t, aliasSBPL, sbplString(filepath.ToSlash(wtPointer)))
	assert.NotContains(t, aliasSBPL, sbplString(filepath.ToSlash(filepath.Join(wtGitDir, "config"))))

	// Case 2: BOTH worktree and mainRepo mounted in writable -> Go tools, bwrap, and SBPL protect all targets.
	ws, err := OpenWorkspace(WorkspaceOptions{
		Dir:          wtRoot,
		AllowedPaths: []string{mainRepo},
	})
	require.NoError(t, err)
	t.Cleanup(func() { ws.Close() })

	for _, target := range []string{
		wtPointer,
		filepath.Join(wtGitDir, "config"),
		filepath.Join(wtGitDir, "config.worktree"),
		filepath.Join(wtGitDir, "hooks", "pre-commit"),
		filepath.Join(wtGitDir, "info", "attributes"),
		filepath.Join(mainGit, "config"),
		filepath.Join(mainGit, "hooks", "post-checkout"),
		filepath.Join(mainGit, "info", "attributes"),
	} {
		t.Run("go_writable_refused/"+filepath.Base(target), func(t *testing.T) {
			_, err := ws.WritablePath(target)
			assert.ErrorIs(t, err, ErrGitControl, target)
		})
	}

	bothFiles := gitControlFiles(ws.WritableDirs())
	for _, want := range []string{
		wtPointer,
		filepath.Join(wtGitDir, "config"),
		filepath.Join(wtGitDir, "config.worktree"),
		filepath.Join(wtGitDir, "hooks"),
		filepath.Join(wtGitDir, "info", "attributes"),
		filepath.Join(mainGit, "config"),
		filepath.Join(mainGit, "hooks"),
		filepath.Join(mainGit, "info", "attributes"),
	} {
		assert.Contains(t, bothFiles, want, "bwrap control bind missing %s", want)
	}

	bothSBPL := gitControlSBPL(ws.WritableDirs())
	for _, want := range []string{
		filepath.ToSlash(wtPointer),
		filepath.ToSlash(filepath.Join(wtGitDir, "config")),
		filepath.ToSlash(filepath.Join(wtGitDir, "config.worktree")),
		filepath.ToSlash(filepath.Join(wtGitDir, "hooks")),
		filepath.ToSlash(filepath.Join(wtGitDir, "info", "attributes")),
		filepath.ToSlash(filepath.Join(mainGit, "config")),
		filepath.ToSlash(filepath.Join(mainGit, "info", "attributes")),
	} {
		assert.Contains(t, bothSBPL, sbplString(want), "Seatbelt SBPL missing %s", want)
	}
}

func TestOpenWorkspaceExternalRootsAndROWinsDedup(t *testing.T) {
	wsDir := t.TempDir()
	rwDir := t.TempDir()
	overlapDir := t.TempDir()

	ws, err := OpenWorkspace(WorkspaceOptions{
		Dir:           wsDir,
		AllowedPaths:  []string{rwDir, overlapDir},
		ReadOnlyPaths: []string{overlapDir},
	})
	require.NoError(t, err)
	t.Cleanup(func() { ws.Close() })

	realRW, _ := filepath.EvalSymlinks(rwDir)
	realOverlap, _ := filepath.EvalSymlinks(overlapDir)
	assert.Equal(t, []ExternalRoot{
		{Dir: realRW, Writable: true},
		{Dir: realOverlap, Writable: false},
	}, ws.ExternalRoots())
}

func TestBlockedScanLimitWarningNonDestructive(t *testing.T) {
	scan := newBlockedScan(OSSandboxSpec{})
	assert.Empty(t, scan.LimitWarning())

	scan.limited = "entries"
	scan.limitDir = "/big/tree"
	w1 := scan.LimitWarning()
	assert.Contains(t, w1, "50000 entries at /big/tree")
	assert.False(t, scan.told, "LimitWarning must not consume turn limitNote")

	assert.Equal(t, w1, scan.limitNote())
	assert.Empty(t, scan.limitNote(), "limitNote stays one-shot per turn")
	assert.Equal(t, w1, scan.LimitWarning(), "LimitWarning still surfaces for UI after turn notice fires")
}

func TestWorktreeGitEdgeCases(t *testing.T) {
	realTmp := func() string {
		d, err := filepath.EvalSymlinks(t.TempDir())
		require.NoError(t, err)
		return d
	}
	_, ok := resolveWorktreeGit("")
	assert.False(t, ok)
	tmpDir := os.TempDir()
	assert.False(t, isGitControlPath("", []string{tmpDir}))
	assert.False(t, isGitControlPath(filepath.Join(tmpDir, "x"), nil))
	assert.False(t, pathInAnyWritable("", []string{tmpDir}))
	assert.False(t, isGitDirControlRel("objects/pack", true))

	parent := realTmp()
	wt := filepath.Join(parent, "wt")
	mainGit := filepath.Join(parent, "main", ".git")
	wtGit := filepath.Join(mainGit, "worktrees", "wt")
	require.NoError(t, os.MkdirAll(wt, 0o755))
	require.NoError(t, os.MkdirAll(wtGit, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wtGit, "commondir"), []byte("../.."), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: ../main/.git/worktrees/wt\n"), 0o644))

	resolved, ok := resolveWorktreeGit(wt)
	require.True(t, ok)
	assert.Equal(t, wtGit, resolved.gitDir)
	assert.Equal(t, mainGit, resolved.commonDir)

	// Pointer without gitdir line or oversized file still protects the .git file itself.
	noGitdir := realTmp()
	require.NoError(t, os.WriteFile(filepath.Join(noGitdir, ".git"), []byte("not a gitdir pointer\n"), 0o644))
	p1, ok := resolveWorktreeGit(noGitdir)
	require.True(t, ok)
	assert.Empty(t, p1.gitDir)

	bigFile := realTmp()
	require.NoError(t, os.WriteFile(filepath.Join(bigFile, ".git"), []byte(strings.Repeat("x", 5000)), 0o644))
	p2, ok := resolveWorktreeGit(bigFile)
	require.True(t, ok)
	assert.Empty(t, p2.gitDir)
}

func TestReadSmallTextAndCommondirRejectSymlinks(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	target := filepath.Join(base, "target.txt")
	require.NoError(t, os.WriteFile(target, []byte("hello"), 0o644))
	sym := filepath.Join(base, "link.txt")
	if err := os.Symlink(target, sym); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	_, err = readSmallText(sym, 4096)
	assert.Error(t, err, "readSmallText must reject symlinks")

	mainGit := filepath.Join(base, "main", ".git")
	wtGit := filepath.Join(mainGit, "worktrees", "wt")
	wtRoot := filepath.Join(base, "wt")
	require.NoError(t, os.MkdirAll(wtGit, 0o755))
	require.NoError(t, os.MkdirAll(wtRoot, 0o755))

	commonTarget := filepath.Join(base, "commondir-target")
	require.NoError(t, os.WriteFile(commonTarget, []byte("../..\n"), 0o644))
	require.NoError(t, os.Symlink(commonTarget, filepath.Join(wtGit, "commondir")))
	require.NoError(t, os.WriteFile(filepath.Join(wtRoot, ".git"), []byte("gitdir: "+wtGit+"\n"), 0o644))

	resolved, ok := resolveWorktreeGit(wtRoot)
	require.True(t, ok)
	assert.Equal(t, wtGit, resolved.gitDir)
	assert.Empty(t, resolved.commonDir, "resolveWorktreeGit must ignore symlinked commondir")
}
