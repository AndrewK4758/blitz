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

package server

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver for Chrome/Firefox/Blitz cookie stores
)

// Implements: DESK-11, DSK-125 — local browser cookie extraction (Chrome,
// Safari, Firefox) and isolated Blitz preview profile cookie storage.

// localCookie is a single cookie read from a local browser store before being
// written into an isolated Blitz browser profile.
type localCookie struct {
	Domain   string
	Name     string
	Value    string
	Path     string
	Secure   bool
	HTTPOnly bool
	Expires  time.Time // zero means session cookie
}

// cookieImportRecord is persisted as metadata-only JSON (never cookie values)
// inside the isolated profile directory for diagnostics.
type cookieImportRecord struct {
	Domain   string    `json:"domain"`
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	Secure   bool      `json:"secure"`
	HTTPOnly bool      `json:"http_only"`
	Expires  time.Time `json:"expires,omitempty"`
}

type cookieImportManifest struct {
	SourceBrowser string               `json:"source_browser"`
	ImportedAt    time.Time            `json:"imported_at"`
	Domains       []string             `json:"domains"`
	Cookies       []cookieImportRecord `json:"cookies"`
}

// webkitEpochOffsetMicros is the number of microseconds between 1601-01-01
// (Windows/Chromium epoch) and 1970-01-01 (Unix epoch).
const webkitEpochOffsetMicros int64 = 11644473600 * 1_000_000

func webkitMicrosToTime(micros int64) time.Time {
	unixMicros := micros - webkitEpochOffsetMicros
	return time.UnixMicro(unixMicros).UTC()
}

func timeToWebkitMicros(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UTC().UnixMicro() + webkitEpochOffsetMicros
}

// normalizeCookieDomains cleans user-supplied domain filters (stripping URL
// schemes/paths, leading dots, whitespace, and duplicates).
func normalizeCookieDomains(raw []string) []string {
	var out []string
	for _, entry := range raw {
		if d := normalizeSingleCookieDomain(entry); d != "" {
			out = append(out, d)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func normalizeSingleCookieDomain(entry string) string {
	s := strings.TrimSpace(entry)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
			s = u.Hostname()
		}
	} else if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	if h, _, ok := strings.Cut(s, ":"); ok && h != "" {
		s = h
	}
	s = strings.Trim(strings.ToLower(s), ". \t\r\n")
	if s == "" || strings.ContainsAny(s, " \t\r\n") {
		return ""
	}
	return s
}

// cookieDomainMatches reports whether cookieHost matches any requested filter domain.
func cookieDomainMatches(cookieHost string, domains []string) bool {
	h := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(cookieHost)), ".")
	if h == "" {
		return false
	}
	for _, d := range domains {
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}

// readLocalBrowserCookies reads non-expired cookies matching domains from the
// specified local browser ("chrome", "safari", or "firefox").
func readLocalBrowserCookies(ctx context.Context, browser, sourceProfile string, domains []string, now time.Time) ([]localCookie, []string, error) {
	switch browser {
	case "chrome":
		return readChromeCookies(ctx, sourceProfile, domains, now, runtime.GOOS)
	case "firefox":
		return readFirefoxCookies(ctx, sourceProfile, domains, now)
	case "safari":
		return readSafariCookies(sourceProfile, domains, now)
	default:
		return nil, nil, fmt.Errorf("unsupported source_browser %q (expected chrome, safari, or firefox)", browser)
	}
}

// copySQLiteSnapshot copies a SQLite database (and optional WAL/SHM sidecars)
// to a private temp directory so reading never contends with a running browser.
func copySQLiteSnapshot(srcPath string) (dbPath string, cleanup func(), err error) {
	tmpDir, err := os.MkdirTemp("", "blitz-cookies-*")
	if err != nil {
		return "", nil, err
	}
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", nil, err
	}
	cleanup = func() { _ = os.RemoveAll(tmpDir) }
	dst := filepath.Join(tmpDir, "cookies.sqlite")
	if err := copyFileMode(srcPath, dst, 0o600); err != nil {
		cleanup()
		return "", nil, err
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, statErr := os.Stat(srcPath + suffix); statErr == nil {
			_ = copyFileMode(srcPath+suffix, dst+suffix, 0o600)
		}
	}
	return dst, cleanup, nil
}

// openSQLiteSnapshot copies srcPath into a private temp directory and opens it
// with the pure-Go SQLite driver.
func openSQLiteSnapshot(srcPath string) (*sql.DB, func(), error) {
	snapPath, cleanup, err := copySQLiteSnapshot(srcPath)
	if err != nil {
		return nil, nil, err
	}
	db, err := sql.Open("sqlite", snapPath)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return db, func() {
		_ = db.Close()
		cleanup()
	}, nil
}

func copyFileMode(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
