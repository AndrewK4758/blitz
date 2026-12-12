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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/retail-cortex/blitz/pkg/atomicfile"
)

// Implements: DESK-11, DSK-125 — Chromium-compatible SQLite cookie store
// creation and metadata-only import manifest persistence.

const profileCookieSchemaSQL = `
CREATE TABLE IF NOT EXISTS meta (key LONGVARCHAR NOT NULL UNIQUE PRIMARY KEY, value LONGVARCHAR);
INSERT OR IGNORE INTO meta (key, value) VALUES ('version', '20');
CREATE TABLE IF NOT EXISTS cookies (
	creation_utc INTEGER NOT NULL,
	host_key TEXT NOT NULL,
	top_frame_site_key TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL,
	value TEXT NOT NULL,
	encrypted_value BLOB NOT NULL DEFAULT X'',
	path TEXT NOT NULL,
	expires_utc INTEGER NOT NULL,
	is_secure INTEGER NOT NULL,
	is_httponly INTEGER NOT NULL,
	last_access_utc INTEGER NOT NULL,
	has_expires INTEGER NOT NULL,
	is_persistent INTEGER NOT NULL,
	priority INTEGER NOT NULL DEFAULT 1,
	samesite INTEGER NOT NULL DEFAULT -1,
	source_scheme INTEGER NOT NULL DEFAULT 2,
	source_port INTEGER NOT NULL DEFAULT 443,
	last_update_utc INTEGER NOT NULL DEFAULT 0,
	UNIQUE (host_key, name, path)
);`

const profileCookieUpsertSQL = `
INSERT INTO cookies (
	creation_utc, host_key, name, value, encrypted_value, path,
	expires_utc, is_secure, is_httponly, last_access_utc,
	has_expires, is_persistent, last_update_utc
) VALUES (?, ?, ?, ?, X'', ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(host_key, name, path) DO UPDATE SET
	value = excluded.value,
	encrypted_value = X'',
	expires_utc = excluded.expires_utc,
	is_secure = excluded.is_secure,
	is_httponly = excluded.is_httponly,
	last_access_utc = excluded.last_access_utc,
	has_expires = excluded.has_expires,
	is_persistent = excluded.is_persistent,
	last_update_utc = excluded.last_update_utc`

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func openProfileCookieDB(ctx context.Context, profileDir string) (*sql.DB, string, error) {
	defaultDir := filepath.Join(profileDir, "Default")
	if err := os.MkdirAll(defaultDir, 0o700); err != nil {
		return nil, "", err
	}
	dbPath := filepath.Join(defaultDir, "Cookies")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, "", err
	}
	if _, err := db.ExecContext(ctx, profileCookieSchemaSQL); err != nil {
		_ = db.Close()
		return nil, "", fmt.Errorf("init Blitz profile cookie store: %w", err)
	}
	return db, dbPath, nil
}

func upsertProfileCookies(ctx context.Context, db *sql.DB, cookies []localCookie, now time.Time) ([]string, []cookieImportRecord, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, profileCookieUpsertSQL)
	if err != nil {
		return nil, nil, err
	}
	defer stmt.Close()

	nowMicros := timeToWebkitMicros(now)
	var domainSet []string
	records := make([]cookieImportRecord, 0, len(cookies))
	for _, c := range cookies {
		expMicros := timeToWebkitMicros(c.Expires)
		hasExp := boolToInt(!c.Expires.IsZero())
		if _, err := stmt.ExecContext(ctx, nowMicros, c.Domain, c.Name, c.Value, c.Path, expMicros, boolToInt(c.Secure), boolToInt(c.HTTPOnly), nowMicros, hasExp, hasExp, nowMicros); err != nil {
			return nil, nil, fmt.Errorf("write cookie %s/%s: %w", c.Domain, c.Name, err)
		}
		if d := strings.TrimPrefix(strings.ToLower(c.Domain), "."); d != "" {
			domainSet = append(domainSet, d)
		}
		records = append(records, cookieImportRecord{
			Domain:   c.Domain,
			Name:     c.Name,
			Path:     c.Path,
			Secure:   c.Secure,
			HTTPOnly: c.HTTPOnly,
			Expires:  c.Expires,
		})
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	slices.Sort(domainSet)
	return slices.Compact(domainSet), records, nil
}

// writeProfileCookies writes imported cookies into the isolated Blitz profile's
// Chromium-compatible SQLite store (<profileDir>/Default/Cookies, 0600) and
// saves a metadata-only manifest (no cookie values) beside it.
func writeProfileCookies(ctx context.Context, profileDir, sourceBrowser string, cookies []localCookie, now time.Time) ([]string, error) {
	db, dbPath, err := openProfileCookieDB(ctx, profileDir)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	domainSet, records, err := upsertProfileCookies(ctx, db, cookies, now)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(dbPath, 0o600)

	manifest := cookieImportManifest{
		SourceBrowser: sourceBrowser,
		ImportedAt:    now.UTC(),
		Domains:       domainSet,
		Cookies:       records,
	}
	if err := atomicfile.WriteJSON(filepath.Join(profileDir, "imported-cookies.json"), manifest, 0o600); err != nil {
		return nil, err
	}
	return domainSet, nil
}
