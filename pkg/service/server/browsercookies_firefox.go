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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Implements: DESK-11, DSK-125 — Firefox local cookie store discovery and reader.

func firefoxRoots(home string) []string {
	return []string{
		filepath.Join(home, "Library", "Application Support", "Firefox", "Profiles"),
		filepath.Join(home, ".mozilla", "firefox"),
	}
}

func resolveDirectFirefoxDB(sourceProfile string) (string, bool) {
	st, err := os.Stat(sourceProfile)
	if err != nil {
		return "", false
	}
	if !st.IsDir() {
		return sourceProfile, true
	}
	cand := filepath.Join(sourceProfile, "cookies.sqlite")
	if _, err := os.Stat(cand); err == nil {
		return cand, true
	}
	return "", false
}

func defaultFirefoxProfileDB(root string) string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	var fallback string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		cand := filepath.Join(root, e.Name(), "cookies.sqlite")
		if _, err := os.Stat(cand); err != nil {
			continue
		}
		if strings.HasSuffix(e.Name(), ".default-release") {
			return cand
		}
		if fallback == "" || strings.HasSuffix(e.Name(), ".default") {
			fallback = cand
		}
	}
	return fallback
}

func resolveFirefoxCookieDB(sourceProfile string) (string, error) {
	if sourceProfile != "" {
		if cand, ok := resolveDirectFirefoxDB(sourceProfile); ok {
			return cand, nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	for _, root := range firefoxRoots(home) {
		if sourceProfile != "" {
			cand := filepath.Join(root, sourceProfile, "cookies.sqlite")
			if _, err := os.Stat(cand); err == nil {
				return cand, nil
			}
			continue
		}
		if cand := defaultFirefoxProfileDB(root); cand != "" {
			return cand, nil
		}
	}
	return "", errors.New("firefox cookies.sqlite database not found")
}

func scanFirefoxCookieRow(rows *sql.Rows, domains []string, now time.Time) (localCookie, bool, error) {
	var (
		host, name, val, path string
		secure, httpOnly      int
		expiry                int64
	)
	if err := rows.Scan(&host, &name, &val, &path, &secure, &httpOnly, &expiry); err != nil {
		return localCookie{}, false, err
	}
	if !cookieDomainMatches(host, domains) {
		return localCookie{}, false, nil
	}
	var exp time.Time
	if expiry > 0 {
		exp = time.Unix(expiry, 0).UTC()
		if exp.Before(now) {
			return localCookie{}, false, nil
		}
	}
	if path == "" {
		path = "/"
	}
	return localCookie{
		Domain:   host,
		Name:     name,
		Value:    val,
		Path:     path,
		Secure:   secure != 0,
		HTTPOnly: httpOnly != 0,
		Expires:  exp,
	}, true, nil
}

func readFirefoxCookies(ctx context.Context, sourceProfile string, domains []string, now time.Time) ([]localCookie, []string, error) {
	srcPath, err := resolveFirefoxCookieDB(sourceProfile)
	if err != nil {
		return nil, nil, err
	}
	db, cleanup, err := openSQLiteSnapshot(srcPath)
	if err != nil {
		return nil, nil, err
	}
	defer cleanup()

	rows, err := db.QueryContext(ctx, `SELECT host, name, value, path, isSecure, isHttpOnly, expiry FROM moz_cookies`)
	if err != nil {
		return nil, nil, fmt.Errorf("query Firefox cookies: %w", err)
	}
	defer rows.Close()

	var cookies []localCookie
	for rows.Next() {
		c, keep, err := scanFirefoxCookieRow(rows, domains, now)
		if err != nil {
			return nil, nil, err
		}
		if keep {
			cookies = append(cookies, c)
		}
	}
	return cookies, nil, rows.Err()
}
