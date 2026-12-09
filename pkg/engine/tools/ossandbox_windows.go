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

//go:build windows

package tools

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/retail-cortex/blitz/pkg/config"
	"golang.org/x/sys/windows"
)

// The Windows sandbox runs each command with a write-restricted token: a
// copy of Blitz's own token whose writes must also be allowed to a SID of
// Blitz's own (sandboxSID) or the logon session's. Blitz grants that SID
// write access to the writable directories (an inheritable ACL entry,
// added once and kept) and denies it on the read-only and blocked ones, so
// a command can write only there. Reading and the network aren't limited:
// Windows can't confine those without an AppContainer, which keeps
// toolchains from working.

var (
	advapi32                  = windows.NewLazySystemDLL("advapi32.dll")
	procCreateRestrictedToken = advapi32.NewProc("CreateRestrictedToken")
)

// CreateRestrictedToken flags.
const (
	disableMaxPrivilege = 0x1
	writeRestricted     = 0x8
)

// fileDeleteChild is FILE_DELETE_CHILD: deleting what a directory holds.
const fileDeleteChild = 0x40

// writeRights are the rights the sandbox's SID is given on writable
// directories and refused on read-only ones: every way of changing a file.
const writeRights = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA |
	windows.FILE_WRITE_ATTRIBUTES | windows.DELETE | fileDeleteChild | windows.WRITE_DAC | windows.WRITE_OWNER

// sandboxSIDFile keeps the sandbox's SID, so its ACL entries are made once
// and reused by every run.
func sandboxSIDFile() string {
	return filepath.Join(config.ConfigDir(""), "run", "windows-sandbox-sid")
}

var sandboxSIDOnce = struct {
	sync.Once
	sid *windows.SID
	err error
}{}

// sandboxSID is the SID sandboxed commands write as: random, made the
// first time and kept in sandboxSIDFile.
func sandboxSID() (*windows.SID, error) {
	sandboxSIDOnce.Do(func() {
		path := sandboxSIDFile()
		if b, err := os.ReadFile(path); err == nil {
			if sid, err := windows.StringToSid(strings.TrimSpace(string(b))); err == nil {
				sandboxSIDOnce.sid = sid
				return
			}
		}
		var r [12]byte
		if _, err := rand.Read(r[:]); err != nil {
			sandboxSIDOnce.err = err
			return
		}
		s := fmt.Sprintf("S-1-5-21-%d-%d-%d-1000", binary.LittleEndian.Uint32(r[0:]), binary.LittleEndian.Uint32(r[4:]), binary.LittleEndian.Uint32(r[8:]))
		sid, err := windows.StringToSid(s)
		if err != nil {
			sandboxSIDOnce.err = err
			return
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			sandboxSIDOnce.err = err
			return
		}
		if err := os.WriteFile(path, []byte(s+"\n"), 0o600); err != nil {
			sandboxSIDOnce.err = err
			return
		}
		sandboxSIDOnce.sid = sid
	})
	return sandboxSIDOnce.sid, sandboxSIDOnce.err
}

// nativeSandbox makes the sandbox's ACL entries for spec and checks that a
// command runs with its token. Commands keep their argv: the token is the
// sandbox (nativePrepare).
func nativeSandbox(spec OSSandboxSpec) (sandboxWrapper, error) {
	sid, err := sandboxSID()
	if err != nil {
		return nil, fmt.Errorf("the sandbox's SID: %w", err)
	}
	for _, d := range spec.WritableDirs {
		if err := ensureACE(d, sid, windows.GRANT_ACCESS); err != nil {
			return nil, fmt.Errorf("letting the sandbox write in %s: %w", d, err)
		}
	}
	for _, d := range append(append([]string(nil), spec.ReadOnlyDirs...), blockedLiterals(spec.Blocked)...) {
		if _, err := os.Stat(d); err != nil {
			continue
		}
		if err := ensureACE(d, sid, windows.DENY_ACCESS); err != nil {
			return nil, fmt.Errorf("keeping the sandbox from writing in %s: %w", d, err)
		}
	}
	if spec.shared == nil || !spec.shared.probed.Load() {
		if err := probeRestricted(sid); err != nil {
			return nil, err
		}
		if spec.shared != nil {
			spec.shared.probed.Store(true)
		}
	}
	return func(_ context.Context, argv []string) ([]string, error) { return argv, nil }, nil
}

// probeRestricted runs a command with the sandbox's token: PowerShell when
// there's one (a .NET program, which needs more of Windows than cmd does),
// else cmd.
func probeRestricted(sid *windows.SID) error {
	cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), "/d", "/c", "exit 0")
	if sh, err := ResolveCommandShell(""); err == nil && sh.Kind == ShellPowerShell {
		cmd = exec.Command(sh.Path, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "exit 0")
	}
	done, err := withRestrictedToken(cmd, sid)
	if err != nil {
		return fmt.Errorf("a restricted token: %w", err)
	}
	defer done()
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("a command with a restricted token failed: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// nativePrepare gives each command the sandbox's token.
func nativePrepare(OSSandboxSpec) func(*exec.Cmd) (func(), error) {
	return func(cmd *exec.Cmd) (func(), error) {
		sid, err := sandboxSID()
		if err != nil {
			return nil, err
		}
		return withRestrictedToken(cmd, sid)
	}
}

// withRestrictedToken makes cmd start with a write-restricted copy of
// Blitz's token; the function it returns closes the token (once cmd has
// started, or won't).
func withRestrictedToken(cmd *exec.Cmd, sid *windows.SID) (func(), error) {
	tok, err := restrictedToken(sid)
	if err != nil {
		return nil, err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Token = syscall.Token(tok)
	var once sync.Once
	return func() { once.Do(func() { tok.Close() }) }, nil
}

// restrictedToken is Blitz's token with no privileges, whose writes must
// also be allowed to sid or the logon session, and whose new objects (a
// pipe, a file outside an inheriting directory) are its user's, the
// system's and sid's.
func restrictedToken(sid *windows.SID) (windows.Token, error) {
	return restrictedTokenWith(sid, restrictingWellKnown, disableMaxPrivilege|writeRestricted)
}

// restrictingWellKnown are the well-known SIDs a sandboxed command's
// writes may also be allowed to: RESTRICTED (S-1-5-12), which Windows
// grants the system objects a restricted process needs, and Everyone,
// without which .NET programs such as pwsh can't start (BCrypt fails to
// load). So what grants Everyone write (C:\Users\Public) isn't confined.
var restrictingWellKnown = []windows.WELL_KNOWN_SID_TYPE{windows.WinRestrictedCodeSid, windows.WinWorldSid}

// restrictedTokenWith is restrictedToken with these well-known SIDs among
// the restricting ones, and these CreateRestrictedToken flags.
func restrictedTokenWith(sid *windows.SID, wellKnown []windows.WELL_KNOWN_SID_TYPE, flags uintptr) (windows.Token, error) {
	var cur windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_ADJUST_DEFAULT, &cur); err != nil {
		return 0, err
	}
	defer cur.Close()
	restricting := []windows.SIDAndAttributes{{Sid: sid}}
	for _, k := range wellKnown {
		w, err := windows.CreateWellKnownSid(k)
		if err != nil {
			return 0, err
		}
		restricting = append(restricting, windows.SIDAndAttributes{Sid: w})
	}
	if logon, err := logonSID(cur); err == nil {
		// The window station and desktop are the logon session's: without
		// it a console program can't start.
		restricting = append(restricting, windows.SIDAndAttributes{Sid: logon})
	}
	var tok windows.Token
	r, _, e := procCreateRestrictedToken.Call(uintptr(cur), flags,
		0, 0, 0, 0, uintptr(len(restricting)), uintptr(unsafe.Pointer(&restricting[0])), uintptr(unsafe.Pointer(&tok)))
	if r == 0 {
		return 0, fmt.Errorf("CreateRestrictedToken: %w", e)
	}
	if err := setDefaultDACL(tok, cur, sid); err != nil {
		tok.Close()
		return 0, err
	}
	return tok, nil
}

// logonSID is the token's logon session SID.
func logonSID(t windows.Token) (*windows.SID, error) {
	groups, err := t.GetTokenGroups()
	if err != nil {
		return nil, err
	}
	for _, g := range groups.AllGroups() {
		if g.Attributes&windows.SE_GROUP_LOGON_ID == windows.SE_GROUP_LOGON_ID {
			return g.Sid.Copy()
		}
	}
	return nil, errors.New("no logon SID")
}

// tokenDefaultDACL is TOKEN_DEFAULT_DACL.
type tokenDefaultDACL struct {
	DefaultDacl *windows.ACL
}

// setDefaultDACL makes the objects tok's processes create without an
// inherited ACL full-access to cur's user, the system and sid, so a
// sandboxed command can write what it made.
func setDefaultDACL(tok, cur windows.Token, sid *windows.SID) error {
	user, err := cur.GetTokenUser()
	if err != nil {
		return err
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return err
	}
	var entries []windows.EXPLICIT_ACCESS
	for _, s := range []*windows.SID{user.User.Sid, system, sid} {
		entries = append(entries, windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Trustee:           windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeValue: windows.TrusteeValueFromSID(s)},
		})
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return err
	}
	info := tokenDefaultDACL{DefaultDacl: acl}
	return windows.SetTokenInformation(tok, windows.TokenDefaultDacl, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
}

// ensureACE gives (GRANT_ACCESS) or refuses (DENY_ACCESS) sid the write
// rights on dir and everything in it, unless dir already has that entry
// of its own. Adding one updates what's in dir, which takes a while for
// a big tree, once.
func ensureACE(dir string, sid *windows.SID, mode windows.ACCESS_MODE) error {
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	want := uint8(windows.ACCESS_ALLOWED_ACE_TYPE)
	if mode == windows.DENY_ACCESS {
		want = windows.ACCESS_DENIED_ACE_TYPE
	}
	if dacl != nil {
		for i := uint16(0); i < dacl.AceCount; i++ {
			var ace *windows.ACCESS_ALLOWED_ACE
			if err := windows.GetAce(dacl, uint32(i), &ace); err != nil {
				return err
			}
			own := ace.Header.AceFlags&windows.INHERITED_ACE == 0
			aceSID := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if own && ace.Header.AceType == want && aceSID.Equals(sid) && ace.Mask&writeRights == writeRights {
				return nil
			}
		}
	}
	entry := windows.EXPLICIT_ACCESS{
		AccessPermissions: writeRights,
		AccessMode:        mode,
		Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee:           windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeValue: windows.TrusteeValueFromSID(sid)},
	}
	if mode == windows.GRANT_ACCESS {
		// Writing means reading back and running what was written too.
		entry.AccessPermissions |= windows.GENERIC_READ | windows.GENERIC_EXECUTE
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{entry}, dacl)
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

// blockedLiterals are the blocked paths that name one place (no glob),
// the only ones an ACL entry can protect.
func blockedLiterals(m *PathMatcher) []string {
	if m == nil {
		return nil
	}
	var out []string
	for _, r := range m.rules {
		p := config.ExpandHome(strings.TrimSpace(r.pattern))
		if strings.ContainsAny(p, "*?[{") || !filepath.IsAbs(p) {
			continue
		}
		out = append(out, filepath.Clean(p))
	}
	return out
}

// windowsToolCaches are where Python, Go, Node and PowerShell keep their
// caches, under %LOCALAPPDATA% (L) or the home folder (H): writable in the
// sandbox, made if missing so a first build can write there. The rest of
// %LOCALAPPDATA% (browsers' profiles among it) isn't.
var windowsToolCaches = []struct{ base, rel string }{
	{"L", "go-build"}, {"L", "gopls"}, {"H", `go\pkg\mod`},
	{"L", `pip\Cache`}, {"L", `uv\cache`}, {"L", `pypoetry\Cache`}, {"H", ".cache"},
	{"L", "npm-cache"}, {"L", "pnpm"}, {"L", `pnpm-cache`}, {"L", `Yarn\Cache`}, {"L", "node-gyp"},
	{"L", "ms-playwright"}, {"L", `Microsoft\Windows\PowerShell`},
}

// platformWritableDirs are Windows' writable directories outside the
// workspace: the temporary folder and the tools' caches.
func platformWritableDirs() []string {
	var dirs []string
	add := func(d string) {
		if real, err := canonicalDir(d); err == nil {
			dirs = append(dirs, real)
		}
	}
	add(os.TempDir())
	local := os.Getenv("LOCALAPPDATA")
	home, _ := os.UserHomeDir()
	for _, c := range windowsToolCaches {
		base := local
		if c.base == "H" {
			base = home
		}
		if base == "" {
			continue
		}
		d := filepath.Join(base, c.rel)
		_ = os.MkdirAll(d, 0o755)
		add(d)
	}
	if dirs == nil {
		dirs = []string{}
	}
	return dirs
}

// sandboxHint says how to do without the sandbox when it's required and
// unavailable.
const sandboxHint = "Set sandbox.shell = \"auto\" in the settings to run commands unsandboxed"

// sandboxLimits says what the sandbox doesn't confine here.
const sandboxLimits = "reads, the network and folders everyone can write aren't limited on Windows"
