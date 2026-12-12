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
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Implements: DESK-11, DSK-125 — Chrome/Chromium local cookie store discovery
// and AES-128-CBC (v10/v11, v24+ host digest) cookie decryption.

// lookupChromePassword retrieves the OS keychain password used by Chrome/Chromium
// to encrypt local cookies. Replaced in tests.
var lookupChromePassword = defaultChromePassword

func defaultChromePassword(ctx context.Context, goos string) (string, error) {
	switch goos {
	case "darwin":
		out, err := exec.CommandContext(ctx, "security", "find-generic-password", "-w", "-s", "Chrome Safe Storage", "-a", "Chrome").Output()
		if err != nil {
			return "", fmt.Errorf("macOS keychain Chrome Safe Storage lookup failed: %w", err)
		}
		return strings.TrimSpace(string(out)), nil
	case "linux":
		out, err := exec.CommandContext(ctx, "secret-tool", "lookup", "application", "chrome").Output()
		if err == nil && len(bytes.TrimSpace(out)) > 0 {
			return strings.TrimSpace(string(out)), nil
		}
		// Chromium falls back to "peanuts" on Linux when no keyring secret is set.
		return "peanuts", nil
	default:
		return "", fmt.Errorf("cookie decryption for chrome is not supported on %s", goos)
	}
}

func chromeProfileCookieFile(dir string) (string, bool) {
	for _, rel := range []string{"Cookies", filepath.Join("Network", "Cookies")} {
		cand := filepath.Join(dir, rel)
		if _, err := os.Stat(cand); err == nil {
			return cand, true
		}
	}
	return "", false
}

func chromeUserDataDirs(home, goos string) []string {
	switch goos {
	case "darwin":
		return []string{
			filepath.Join(home, "Library", "Application Support", "Google", "Chrome"),
			filepath.Join(home, "Library", "Application Support", "Chromium"),
		}
	case "linux":
		return []string{
			filepath.Join(home, ".config", "google-chrome"),
			filepath.Join(home, ".config", "chromium"),
		}
	default:
		return []string{filepath.Join(home, "AppData", "Local", "Google", "Chrome", "User Data")}
	}
}

func resolveChromeCookieDB(sourceProfile, goos string) (string, error) {
	if sourceProfile != "" {
		if st, err := os.Stat(sourceProfile); err == nil {
			if !st.IsDir() {
				return sourceProfile, nil
			}
			if cand, ok := chromeProfileCookieFile(sourceProfile); ok {
				return cand, nil
			}
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	profile := sourceProfile
	if profile == "" {
		profile = "Default"
	}
	for _, base := range chromeUserDataDirs(home, goos) {
		if cand, ok := chromeProfileCookieFile(filepath.Join(base, profile)); ok {
			return cand, nil
		}
	}
	return "", fmt.Errorf("chrome cookie database not found for profile %q", profile)
}

func deriveChromeKey(ctx context.Context, goos string) ([]byte, error) {
	pass, err := lookupChromePassword(ctx, goos)
	if err != nil {
		return nil, err
	}
	iters := 1003
	if goos == "linux" {
		iters = 1
	}
	return pbkdf2.Key(sha1.New, pass, []byte("saltysalt"), iters, 16)
}

type chromeKeyLoader struct {
	goos  string
	tried bool
	key   []byte
	err   error
}

func (l *chromeKeyLoader) get(ctx context.Context) ([]byte, error) {
	if !l.tried {
		l.tried = true
		l.key, l.err = deriveChromeKey(ctx, l.goos)
	}
	return l.key, l.err
}

func decryptChromeField(ctx context.Context, host string, enc []byte, keys *chromeKeyLoader) (string, error) {
	key, err := keys.get(ctx)
	if err != nil {
		return "", err
	}
	return decryptChromeCookieValue(enc, host, key)
}

func scanChromeCookieRow(ctx context.Context, rows *sql.Rows, domains []string, now time.Time, keys *chromeKeyLoader) (cookie localCookie, keep, skipped bool, err error) {
	var (
		host, name, val, path string
		enc                   []byte
		secure, httpOnly      int
		expiresUTC            int64
	)
	if err := rows.Scan(&host, &name, &val, &enc, &path, &secure, &httpOnly, &expiresUTC); err != nil {
		return localCookie{}, false, false, err
	}
	if !cookieDomainMatches(host, domains) {
		return localCookie{}, false, false, nil
	}
	var exp time.Time
	if expiresUTC > 0 {
		exp = webkitMicrosToTime(expiresUTC)
		if exp.Before(now) {
			return localCookie{}, false, false, nil
		}
	}
	if val == "" && len(enc) > 0 {
		plain, derr := decryptChromeField(ctx, host, enc, keys)
		if derr != nil {
			return localCookie{}, false, true, nil
		}
		val = plain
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
	}, true, false, nil
}

func formatChromeSkipWarning(skipped int, keyErr error) []string {
	if skipped == 0 {
		return nil
	}
	msg := fmt.Sprintf("skipped %d Chrome cookie(s) that could not be decrypted", skipped)
	if keyErr != nil {
		msg += ": " + keyErr.Error()
	}
	return []string{msg}
}

func readChromeCookies(ctx context.Context, sourceProfile string, domains []string, now time.Time, goos string) ([]localCookie, []string, error) {
	srcPath, err := resolveChromeCookieDB(sourceProfile, goos)
	if err != nil {
		return nil, nil, err
	}
	db, cleanup, err := openSQLiteSnapshot(srcPath)
	if err != nil {
		return nil, nil, err
	}
	defer cleanup()

	rows, err := db.QueryContext(ctx, `SELECT host_key, name, value, encrypted_value, path, is_secure, is_httponly, expires_utc FROM cookies`)
	if err != nil {
		return nil, nil, fmt.Errorf("query Chrome cookies: %w", err)
	}
	defer rows.Close()

	keys := &chromeKeyLoader{goos: goos}
	var (
		cookies []localCookie
		skipped int
	)
	for rows.Next() {
		c, keep, rowSkipped, err := scanChromeCookieRow(ctx, rows, domains, now, keys)
		if err != nil {
			return nil, nil, err
		}
		if rowSkipped {
			skipped++
			continue
		}
		if keep {
			cookies = append(cookies, c)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return cookies, formatChromeSkipWarning(skipped, keys.err), nil
}

// decryptChromeCookieValue decrypts a Chrome v10/v11 AES-128-CBC encrypted
// cookie payload, removing PKCS#7 padding and any Chromium v24+ 32-byte
// SHA-256(host_key) prefix.
func decryptChromeCookieValue(enc []byte, hostKey string, key []byte) (string, error) {
	if len(enc) < 3 {
		return "", errors.New("encrypted cookie too short")
	}
	prefix := string(enc[:3])
	if prefix != "v10" && prefix != "v11" {
		return "", fmt.Errorf("unsupported Chrome cookie encryption prefix %q", prefix)
	}
	ciphertext := enc[3:]
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return "", errors.New("invalid ciphertext block length")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	iv := bytes.Repeat([]byte(" "), aes.BlockSize)
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, ciphertext)
	unpadded, err := pkcs7Unpad(plain, aes.BlockSize)
	if err != nil {
		return "", err
	}
	return string(stripChromeHostDigest(unpadded, hostKey)), nil
}

// stripChromeHostDigest removes Chromium v24+'s leading 32-byte SHA-256(host_key)
// digest when present.
func stripChromeHostDigest(unpadded []byte, hostKey string) []byte {
	if len(unpadded) < sha256.Size {
		return unpadded
	}
	sum := sha256.Sum256([]byte(hostKey))
	if bytes.Equal(unpadded[:sha256.Size], sum[:]) {
		return unpadded[sha256.Size:]
	}
	return unpadded
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, errors.New("invalid PKCS#7 block size")
	}
	pad := int(data[len(data)-1])
	if pad == 0 || pad > blockSize || pad > len(data) {
		return nil, errors.New("invalid PKCS#7 padding")
	}
	for _, b := range data[len(data)-pad:] {
		if int(b) != pad {
			return nil, errors.New("corrupt PKCS#7 padding")
		}
	}
	return data[:len(data)-pad], nil
}
