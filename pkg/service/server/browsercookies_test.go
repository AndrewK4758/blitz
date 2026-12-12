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
	"encoding/binary"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Implements: DESK-11, DSK-125 — local browser cookie extraction, decryption,
// binarycookies parsing, and isolated Blitz profile cookie store tests.

const (
	testChromeCookiesSchema  = `CREATE TABLE cookies (host_key TEXT, name TEXT, value TEXT, encrypted_value BLOB, path TEXT, is_secure INTEGER, is_httponly INTEGER, expires_utc INTEGER)`
	testFirefoxCookiesSchema = `CREATE TABLE moz_cookies (host TEXT, name TEXT, value TEXT, path TEXT, isSecure INTEGER, isHttpOnly INTEGER, expiry INTEGER)`
)

func writeTestCookieSQLite(t *testing.T, dbPath, schema, insertSQL string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	_, err = db.Exec(schema)
	require.NoError(t, err)
	_, err = db.Exec(insertSQL, args...)
	require.NoError(t, err)
	require.NoError(t, db.Close())
}

func encryptTestChromeRaw(t *testing.T, key, padded []byte) []byte {
	t.Helper()
	block, err := aes.NewCipher(key)
	require.NoError(t, err)
	iv := bytes.Repeat([]byte(" "), aes.BlockSize)
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)
	return ct
}

func encryptTestChromeWithKey(t *testing.T, key, plain []byte) []byte {
	t.Helper()
	pad := aes.BlockSize - (len(plain) % aes.BlockSize)
	padded := append(append([]byte(nil), plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	return encryptTestChromeRaw(t, key, padded)
}

// encryptTestChromeCookie builds a Chrome v10 AES-128-CBC encrypted cookie blob
// matching macOS/Linux Chromium encryption (with optional v24+ SHA-256 host prefix).
func encryptTestChromeCookie(t *testing.T, password, goos, hostKey, value string, withHostDigest bool) []byte {
	t.Helper()
	iters := 1003
	if goos == "linux" {
		iters = 1
	}
	key, err := pbkdf2.Key(sha1.New, password, []byte("saltysalt"), iters, 16)
	require.NoError(t, err)
	var plain []byte
	if withHostDigest {
		sum := sha256.Sum256([]byte(hostKey))
		plain = append(plain, sum[:]...)
	}
	plain = append(plain, []byte(value)...)
	return append([]byte("v10"), encryptTestChromeWithKey(t, key, plain)...)
}

// buildTestBinaryCookies creates a valid Safari .binarycookies file containing
// the provided cookies.
func buildTestBinaryCookies(cookies []localCookie) []byte {
	var pageBuf bytes.Buffer
	pageBuf.Write([]byte{0x00, 0x00, 0x01, 0x00})
	_ = binary.Write(&pageBuf, binary.LittleEndian, uint32(len(cookies)))

	var records [][]byte
	for _, c := range cookies {
		records = append(records, buildTestBinaryCookieRecord(c))
	}

	offset := uint32(8 + len(cookies)*4 + 4)
	for _, r := range records {
		_ = binary.Write(&pageBuf, binary.LittleEndian, offset)
		offset += uint32(len(r))
	}
	_ = binary.Write(&pageBuf, binary.LittleEndian, uint32(0))
	for _, r := range records {
		pageBuf.Write(r)
	}
	pageBytes := pageBuf.Bytes()

	var out bytes.Buffer
	out.WriteString("cook")
	_ = binary.Write(&out, binary.BigEndian, uint32(1))
	_ = binary.Write(&out, binary.BigEndian, uint32(len(pageBytes)))
	out.Write(pageBytes)
	return out.Bytes()
}

func buildTestBinaryCookieRecord(c localCookie) []byte {
	var rec bytes.Buffer
	urlOff := uint32(48)
	nameOff := urlOff + uint32(len(c.Domain)+1)
	pathOff := nameOff + uint32(len(c.Name)+1)
	valOff := pathOff + uint32(len(c.Path)+1)
	totalSize := valOff + uint32(len(c.Value)+1)

	var flags uint32
	if c.Secure {
		flags |= 0x1
	}
	if c.HTTPOnly {
		flags |= 0x4
	}
	expSec := 0.0
	if !c.Expires.IsZero() {
		expSec = c.Expires.Sub(macAbsoluteEpoch).Seconds()
	}
	_ = binary.Write(&rec, binary.LittleEndian, totalSize)
	_ = binary.Write(&rec, binary.LittleEndian, uint32(0))
	_ = binary.Write(&rec, binary.LittleEndian, flags)
	_ = binary.Write(&rec, binary.LittleEndian, uint32(0))
	_ = binary.Write(&rec, binary.LittleEndian, urlOff)
	_ = binary.Write(&rec, binary.LittleEndian, nameOff)
	_ = binary.Write(&rec, binary.LittleEndian, pathOff)
	_ = binary.Write(&rec, binary.LittleEndian, valOff)
	rec.Write(make([]byte, 8))
	_ = binary.Write(&rec, binary.LittleEndian, math.Float64bits(expSec))
	for _, s := range []string{c.Domain, c.Name, c.Path, c.Value} {
		rec.WriteString(s)
		rec.WriteByte(0)
	}
	return rec.Bytes()
}

func stubChromePassword(t *testing.T, fn func(context.Context, string) (string, error)) {
	t.Helper()
	prev := lookupChromePassword
	lookupChromePassword = fn
	t.Cleanup(func() { lookupChromePassword = prev })
}

func readSQLiteCookieValues(t *testing.T, dbPath string) map[string]string {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	defer db.Close()
	rows, err := db.Query(`SELECT name, value FROM cookies`)
	require.NoError(t, err)
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var n, v string
		require.NoError(t, rows.Scan(&n, &v))
		got[n] = v
	}
	require.NoError(t, rows.Err())
	return got
}

// ImportBrowserCookies extracts domain-scoped cookies from Chrome into an
// isolated Blitz browser profile without returning cookie secret values over
// RPC or writing them to the metadata manifest (Implements: DESK-11, DSK-125).
func TestImportBrowserCookiesChromeOverTheAPI(t *testing.T) {
	c, _ := serve(t, nil)
	ctx := context.Background()
	future := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	past := time.Now().UTC().Add(-24 * time.Hour)

	stubChromePassword(t, func(context.Context, string) (string, error) { return "test-keychain-secret", nil })

	chromeDB := filepath.Join(t.TempDir(), "Cookies")
	encLegacy := encryptTestChromeCookie(t, "test-keychain-secret", runtime.GOOS, ".example.com", "secret-session-1", false)
	encV24 := encryptTestChromeCookie(t, "test-keychain-secret", runtime.GOOS, "app.example.com", "secret-v24-token", true)
	writeTestCookieSQLite(t, chromeDB, testChromeCookiesSchema, `INSERT INTO cookies VALUES
		('.example.com', 'sid', '', ?, '/', 1, 1, ?),
		('app.example.com', 'csrf', '', ?, '/api', 1, 0, ?),
		('app.example.com', 'expired_tok', 'old', X'', '/', 1, 1, ?),
		('other.org', 'other_sid', 'nope', X'', '/', 1, 1, ?),
		('app.example.com', 'corrupt', '', X'763130010203', '/', 1, 1, ?)`,
		encLegacy, timeToWebkitMicros(future),
		encV24, timeToWebkitMicros(future),
		timeToWebkitMicros(past),
		timeToWebkitMicros(future),
		timeToWebkitMicros(future),
	)

	res, err := c.workspaces.ImportBrowserCookies(ctx, connect.NewRequest(&pb.ImportBrowserCookiesRequest{
		SourceBrowser: "chrome",
		SourceProfile: chromeDB,
		Domains:       []string{"https://example.com/login"},
	}))
	require.NoError(t, err)
	assert.Equal(t, "preview", res.Msg.ProfileName)
	assert.Equal(t, "chrome", res.Msg.SourceBrowser)
	assert.Equal(t, int32(2), res.Msg.Imported)
	assert.Equal(t, []string{"app.example.com", "example.com"}, res.Msg.Domains)
	assert.Len(t, res.Msg.Cookies, 2)
	assert.NotEmpty(t, res.Msg.Warnings, "corrupt encrypted row produces a warning")

	profileDir := filepath.Join(os.Getenv("HOME"), ".blitz", "browser", "profiles", "preview")
	gotValues := readSQLiteCookieValues(t, filepath.Join(profileDir, "Default", "Cookies"))
	assert.Equal(t, map[string]string{
		"sid":  "secret-session-1",
		"csrf": "secret-v24-token",
	}, gotValues)

	manifestBytes, err := os.ReadFile(filepath.Join(profileDir, "imported-cookies.json"))
	require.NoError(t, err)
	assert.NotContains(t, string(manifestBytes), "secret-session-1")
	assert.NotContains(t, string(manifestBytes), "secret-v24-token")
}

// ImportBrowserCookies extracts domain-scoped cookies from Firefox and Safari
// into an explicit Blitz browser profile (Implements: DESK-11, DSK-125).
func TestImportBrowserCookiesFirefoxAndSafariOverTheAPI(t *testing.T) {
	c, s := serve(t, nil)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	cfg := pb.NewConfigServiceClient(http.DefaultClient, srv.URL)
	ctx := context.Background()
	future := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	past := time.Now().UTC().Add(-24 * time.Hour)

	_, err := cfg.CreateBrowserProfile(ctx, connect.NewRequest(&pb.CreateBrowserProfileRequest{Name: "preview"}))
	require.NoError(t, err)

	ffDB := filepath.Join(t.TempDir(), "cookies.sqlite")
	writeTestCookieSQLite(t, ffDB, testFirefoxCookiesSchema, `INSERT INTO moz_cookies VALUES
		('.dev.local', 'ff_auth', 'ff-val-123', '/', 0, 1, ?),
		('.dev.local', 'ff_old', 'expired', '/', 0, 1, ?),
		('unrelated.test', 'x', 'y', '/', 0, 0, ?)`,
		future.Unix(), past.Unix(), future.Unix(),
	)

	ffRes, err := c.workspaces.ImportBrowserCookies(ctx, connect.NewRequest(&pb.ImportBrowserCookiesRequest{
		ProfileName:   "preview",
		SourceBrowser: "firefox",
		SourceProfile: ffDB,
		Domains:       []string{"dev.local"},
	}))
	require.NoError(t, err)
	assert.Equal(t, int32(1), ffRes.Msg.Imported)
	assert.Equal(t, "ff_auth", ffRes.Msg.Cookies[0].Name)

	safariFile := filepath.Join(t.TempDir(), "Cookies.binarycookies")
	rawSafari := buildTestBinaryCookies([]localCookie{
		{Domain: ".shop.example.com", Name: "sf_tok", Value: "safari-val", Path: "/", Secure: true, HTTPOnly: true, Expires: future},
		{Domain: ".shop.example.com", Name: "sf_old", Value: "old", Path: "/", Expires: past},
		{Domain: ".other.example.net", Name: "skip", Value: "no", Path: "/", Expires: future},
	})
	require.NoError(t, os.WriteFile(safariFile, rawSafari, 0o600))

	sfRes, err := c.workspaces.ImportBrowserCookies(ctx, connect.NewRequest(&pb.ImportBrowserCookiesRequest{
		ProfileName:   "preview",
		SourceBrowser: "safari",
		SourceProfile: safariFile,
		Domains:       []string{"example.com"},
	}))
	require.NoError(t, err)
	assert.Equal(t, int32(1), sfRes.Msg.Imported)
	assert.Equal(t, "sf_tok", sfRes.Msg.Cookies[0].Name)
	assert.True(t, sfRes.Msg.Cookies[0].Secure)
	assert.True(t, sfRes.Msg.Cookies[0].HttpOnly)
}

// Implements: DESK-11, DSK-125
func TestImportBrowserCookiesErrors(t *testing.T) {
	c, _ := serve(t, nil)
	ctx := context.Background()

	assertCode := func(code connect.Code) func(t *testing.T, err error) {
		return func(t *testing.T, err error) {
			t.Helper()
			assert.Equal(t, code, connect.CodeOf(err))
		}
	}

	cases := []struct {
		name  string
		req   *pb.ImportBrowserCookiesRequest
		check func(t *testing.T, err error)
	}{
		{"unsupported browser", &pb.ImportBrowserCookiesRequest{SourceBrowser: "opera", Domains: []string{"example.com"}}, assertCode(connect.CodeInvalidArgument)},
		{"missing domains", &pb.ImportBrowserCookiesRequest{SourceBrowser: "chrome"}, assertCode(connect.CodeInvalidArgument)},
		{"whitespace-only domains", &pb.ImportBrowserCookiesRequest{SourceBrowser: "safari", Domains: []string{"  "}}, assertCode(connect.CodeInvalidArgument)},
		{"invalid profile name", &pb.ImportBrowserCookiesRequest{SourceBrowser: "chrome", ProfileName: "Bad Profile!", Domains: []string{"example.com"}}, assertCode(connect.CodeInvalidArgument)},
		{"path traversal profile name", &pb.ImportBrowserCookiesRequest{SourceBrowser: "safari", ProfileName: "../bad", Domains: []string{"example.com"}}, assertCode(connect.CodeInvalidArgument)},
		{"missing source file", &pb.ImportBrowserCookiesRequest{SourceBrowser: "safari", SourceProfile: filepath.Join(t.TempDir(), "missing"), Domains: []string{"example.com"}}, assertCode(connect.CodeInvalidArgument)},
		{"nonexistent explicit profile", &pb.ImportBrowserCookiesRequest{SourceBrowser: "chrome", ProfileName: "does-not-exist", Domains: []string{"example.com"}}, func(t *testing.T, err error) {
			t.Helper()
			assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
			_, info := errorReason(t, err)
			assert.Equal(t, "NO_BROWSER_PROFILE", info.Reason)
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.workspaces.ImportBrowserCookies(ctx, connect.NewRequest(tc.req))
			require.Error(t, err)
			tc.check(t, err)
		})
	}
}

// Implements: DESK-11, DSK-125
func TestImportBrowserCookiesProfileResolution(t *testing.T) {
	ctx := context.Background()
	c, s := serve(t, nil)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	cfg := pb.NewConfigServiceClient(http.DefaultClient, srv.URL)

	home := t.TempDir()
	t.Setenv("HOME", home)
	safariDir := filepath.Join(home, "Library", "Containers", "com.apple.Safari", "Data", "Library", "Cookies")
	require.NoError(t, os.MkdirAll(safariDir, 0o700))
	safariData := buildTestBinaryCookies([]localCookie{
		{Domain: ".example.com", Name: "sid", Value: "tok", Path: "/", Secure: true, HTTPOnly: true},
	})
	require.NoError(t, os.WriteFile(filepath.Join(safariDir, "Cookies.binarycookies"), safariData, 0o600))

	_, err := cfg.CreateBrowserProfile(ctx, connect.NewRequest(&pb.CreateBrowserProfileRequest{Name: "work"}))
	require.NoError(t, err)
	ws := t.TempDir()
	_, err = cfg.SetWorkspaceBrowserProfile(ctx, connect.NewRequest(&pb.SetWorkspaceBrowserProfileRequest{
		Workspace: ws,
		Name:      "work",
	}))
	require.NoError(t, err)

	res, err := c.workspaces.ImportBrowserCookies(ctx, connect.NewRequest(&pb.ImportBrowserCookiesRequest{
		Workspace:     ws,
		SourceBrowser: "safari",
		Domains:       []string{"example.com"},
	}))
	require.NoError(t, err)
	assert.Equal(t, "work", res.Msg.ProfileName)
	assert.Equal(t, int32(1), res.Msg.Imported)

	resDef, err := c.workspaces.ImportBrowserCookies(ctx, connect.NewRequest(&pb.ImportBrowserCookiesRequest{
		SourceBrowser: "safari",
		Domains:       []string{"example.com"},
	}))
	require.NoError(t, err)
	assert.Equal(t, "preview", resDef.Msg.ProfileName)
	assert.Equal(t, int32(1), resDef.Msg.Imported)
}

func TestNormalizeAndMatchCookieDomains(t *testing.T) {
	norm := normalizeCookieDomains([]string{
		" https://App.Example.COM:8443/login ",
		"sub.example.com/path",
		".example.com.",
		"bad domain",
		"   ",
	})
	assert.Equal(t, []string{"app.example.com", "example.com", "sub.example.com"}, norm)
	assert.Equal(t, []string{"example.com"}, normalizeCookieDomains([]string{"example.com:8443"}))

	matchCases := []struct {
		name string
		host string
		want bool
	}{
		{"leading dot subdomain", ".app.example.com", true},
		{"exact root domain", "example.com", true},
		{"empty host", "", false},
		{"unrelated suffix collision", "notexample.com", false},
	}
	for _, tc := range matchCases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, cookieDomainMatches(tc.host, norm))
		})
	}
}

func writeTestCookieFile(t *testing.T, path string, data []byte) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, data, 0o600))
}

func TestResolveChromeCookieDB(t *testing.T) {
	dir := t.TempDir()
	netCookies := filepath.Join(dir, "Network", "Cookies")
	writeTestCookieFile(t, netCookies, []byte("db"))
	got, err := resolveChromeCookieDB(dir, "darwin")
	require.NoError(t, err)
	assert.Equal(t, netCookies, got)

	home := t.TempDir()
	t.Setenv("HOME", home)
	macDB := filepath.Join(home, "Library", "Application Support", "Google", "Chrome", "Default", "Cookies")
	writeTestCookieFile(t, macDB, []byte("db"))
	got, err = resolveChromeCookieDB("", "darwin")
	require.NoError(t, err)
	assert.Equal(t, macDB, got)

	linDB := filepath.Join(home, ".config", "chromium", "Work", "Network", "Cookies")
	writeTestCookieFile(t, linDB, []byte("db"))
	got, err = resolveChromeCookieDB("Work", "linux")
	require.NoError(t, err)
	assert.Equal(t, linDB, got)

	_, err = resolveChromeCookieDB("MissingProfile", "windows")
	assert.Error(t, err)

	t.Setenv("HOME", "")
	_, err = resolveChromeCookieDB("", "darwin")
	assert.Error(t, err)
}

func TestResolveFirefoxCookieDB(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "cookies.sqlite")
	writeTestCookieFile(t, db, []byte("db"))
	got, err := resolveFirefoxCookieDB(dir)
	require.NoError(t, err)
	assert.Equal(t, db, got)

	home := t.TempDir()
	t.Setenv("HOME", home)
	mozRoot := filepath.Join(home, ".mozilla", "firefox")
	defDB := filepath.Join(mozRoot, "abc.default", "cookies.sqlite")
	relDB := filepath.Join(mozRoot, "xyz.default-release", "cookies.sqlite")
	writeTestCookieFile(t, defDB, []byte("1"))
	writeTestCookieFile(t, relDB, []byte("2"))

	got, err = resolveFirefoxCookieDB("")
	require.NoError(t, err)
	assert.Equal(t, relDB, got)

	got, err = resolveFirefoxCookieDB("abc.default")
	require.NoError(t, err)
	assert.Equal(t, defDB, got)

	_, err = resolveFirefoxCookieDB("missing")
	assert.Error(t, err)

	t.Setenv("HOME", "")
	_, err = resolveFirefoxCookieDB("")
	assert.Error(t, err)
}

func TestResolveSafariCookieFile(t *testing.T) {
	dir := t.TempDir()
	sf := filepath.Join(dir, "Cookies.binarycookies")
	writeTestCookieFile(t, sf, []byte("cook"))
	got, err := resolveSafariCookieFile(dir)
	require.NoError(t, err)
	assert.Equal(t, sf, got)

	home := t.TempDir()
	t.Setenv("HOME", home)
	_, err = resolveSafariCookieFile("")
	assert.Error(t, err)

	libSF := filepath.Join(home, "Library", "Cookies", "Cookies.binarycookies")
	writeTestCookieFile(t, libSF, []byte("cook"))
	got, err = resolveSafariCookieFile("")
	require.NoError(t, err)
	assert.Equal(t, libSF, got)

	t.Setenv("HOME", "")
	_, err = resolveSafariCookieFile("")
	assert.Error(t, err)
}

func TestDecryptChromeCookieValueValid(t *testing.T) {
	key := make([]byte, 16)
	hostDigest := sha256.Sum256([]byte(".example.com"))
	v24Val := append(hostDigest[:], []byte("v24-secret")...)
	otherDigest := sha256.Sum256([]byte(".other.com"))
	nonMatching32 := append(otherDigest[:], []byte("raw")...)

	cases := []struct {
		name string
		enc  []byte
		want string
	}{
		{"valid v11", append([]byte("v11"), encryptTestChromeWithKey(t, key, []byte("plain-val"))...), "plain-val"},
		{"valid v24 host digest", append([]byte("v10"), encryptTestChromeWithKey(t, key, v24Val)...), "v24-secret"},
		{"32+ byte non-digest payload preserved", append([]byte("v10"), encryptTestChromeWithKey(t, key, nonMatching32)...), string(nonMatching32)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decryptChromeCookieValue(tc.enc, ".example.com", key)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestDecryptChromeCookieValueErrors(t *testing.T) {
	key := make([]byte, 16)
	cases := []struct {
		name string
		enc  []byte
		key  []byte
	}{
		{"too short", []byte("v1"), key},
		{"bad prefix", []byte("v991234567890123456"), key},
		{"bad block len", []byte("v10short"), key},
		{"bad aes key", append([]byte("v10"), make([]byte, 16)...), []byte("short")},
		{"zero pkcs7 pad", append([]byte("v10"), encryptTestChromeRaw(t, key, make([]byte, 16))...), key},
		{"corrupt pkcs7 pad", append([]byte("v10"), encryptTestChromeRaw(t, key, []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 9, 2})...), key},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decryptChromeCookieValue(tc.enc, ".example.com", tc.key)
			assert.Error(t, err)
		})
	}
	_, err := pkcs7Unpad([]byte("123"), 16)
	assert.Error(t, err)
}

func TestParseBinaryCookiesErrors(t *testing.T) {
	badInnerPage := func() []byte {
		var buf bytes.Buffer
		buf.WriteString("cook")
		_ = binary.Write(&buf, binary.BigEndian, uint32(1))
		_ = binary.Write(&buf, binary.BigEndian, uint32(12))
		page := make([]byte, 12)
		binary.LittleEndian.PutUint32(page[4:8], 99)
		buf.Write(page)
		return buf.Bytes()
	}()

	containerCases := []struct {
		name string
		data []byte
	}{
		{"bad magic", []byte("nope1234")},
		{"truncated page table", []byte{'c', 'o', 'o', 'k', 0, 0, 0, 5}},
		{"truncated page", []byte{'c', 'o', 'o', 'k', 0, 0, 0, 1, 0, 0, 0, 20, 0, 0, 0, 0}},
		{"page smaller than header", append([]byte{'c', 'o', 'o', 'k', 0, 0, 0, 1, 0, 0, 0, 4}, make([]byte, 4)...)},
		{"corrupt inner page", badInnerPage},
	}
	for _, tc := range containerCases {
		t.Run("container/"+tc.name, func(t *testing.T) {
			_, err := parseBinaryCookies(tc.data)
			assert.Error(t, err)
		})
	}

	badCountPage := make([]byte, 12)
	binary.LittleEndian.PutUint32(badCountPage[4:8], 5)
	oobOffsetPage := make([]byte, 16)
	binary.LittleEndian.PutUint32(oobOffsetPage[4:8], 1)
	binary.LittleEndian.PutUint32(oobOffsetPage[8:12], 100)
	badRecSizePage := make([]byte, 64)
	binary.LittleEndian.PutUint32(badRecSizePage[4:8], 1)
	binary.LittleEndian.PutUint32(badRecSizePage[8:12], 12)
	binary.LittleEndian.PutUint32(badRecSizePage[12:16], 10)

	pageCases := []struct {
		name string
		page []byte
	}{
		{"truncated header", []byte{1, 2, 3}},
		{"invalid cookie count", badCountPage},
		{"out-of-bounds offset", oobOffsetPage},
		{"record size below minimum", badRecSizePage},
	}
	for _, tc := range pageCases {
		t.Run("page/"+tc.name, func(t *testing.T) {
			_, err := parseBinaryCookiePage(tc.page)
			assert.Error(t, err)
		})
	}
}

func TestParseBinaryCookiesRecordsAndCString(t *testing.T) {
	assert.Equal(t, "", readCString([]byte("abc"), -1))
	assert.Equal(t, "bc", readCString([]byte("abc"), 1))

	raw := buildTestBinaryCookies([]localCookie{
		{Domain: "", Name: "skip", Value: "x", Path: "/"},
		{Domain: ".example.com", Name: "sf_nopath", Value: "v", Path: ""},
	})
	parsed, err := parseBinaryCookies(raw)
	require.NoError(t, err)
	require.Len(t, parsed, 1)
	assert.Equal(t, "/", parsed[0].Path)
}

func TestWriteProfileCookies(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()

	profDir := t.TempDir()
	written, err := writeProfileCookies(ctx, profDir, "chrome", []localCookie{
		{Domain: ".example.com", Name: "sess", Value: "v1", Path: "", Secure: true, HTTPOnly: true},
		{Domain: ".example.com", Name: "sess", Value: "v2", Path: "/", Secure: true, HTTPOnly: true},
	}, now)
	require.NoError(t, err)
	assert.Equal(t, []string{"example.com"}, written)
	info, err := os.Stat(filepath.Join(profDir, "Default", "Cookies"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	assert.True(t, strings.HasSuffix(info.Name(), "Cookies"))

	blocker := filepath.Join(t.TempDir(), "file-blocker")
	require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))
	_, err = writeProfileCookies(ctx, blocker, "chrome", nil, now)
	assert.Error(t, err)

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = writeProfileCookies(cctx, t.TempDir(), "chrome", nil, now)
	assert.Error(t, err)
}

func TestDefaultChromePassword(t *testing.T) {
	ctx := context.Background()
	t.Setenv("PATH", t.TempDir())
	_, err := defaultChromePassword(ctx, "darwin")
	assert.Error(t, err)
	pass, err := defaultChromePassword(ctx, "linux")
	require.NoError(t, err)
	assert.Equal(t, "peanuts", pass)
	_, err = defaultChromePassword(ctx, "windows")
	assert.Error(t, err)

	binDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(binDir, "secret-tool"), []byte("#!/bin/sh\necho my-linux-secret\n"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(binDir, "security"), []byte("#!/bin/sh\necho my-mac-secret\n"), 0o755))
	t.Setenv("PATH", binDir)

	pass, err = defaultChromePassword(ctx, "linux")
	require.NoError(t, err)
	assert.Equal(t, "my-linux-secret", pass)

	pass, err = defaultChromePassword(ctx, "darwin")
	require.NoError(t, err)
	assert.Equal(t, "my-mac-secret", pass)
}

func TestCopySQLiteSnapshotAndUnsupportedBrowser(t *testing.T) {
	ctx := context.Background()
	_, _, err := readLocalBrowserCookies(ctx, "edge", "", []string{"example.com"}, time.Now())
	assert.Error(t, err)

	_, _, err = copySQLiteSnapshot(filepath.Join(t.TempDir(), "missing.db"))
	assert.Error(t, err)

	walSrc := filepath.Join(t.TempDir(), "cookies.db")
	require.NoError(t, os.WriteFile(walSrc, []byte("main"), 0o600))
	require.NoError(t, os.WriteFile(walSrc+"-wal", []byte("wal"), 0o600))
	require.NoError(t, os.WriteFile(walSrc+"-shm", []byte("shm"), 0o600))
	snap, cleanup, err := copySQLiteSnapshot(walSrc)
	require.NoError(t, err)
	assert.FileExists(t, snap+"-wal")
	assert.FileExists(t, snap+"-shm")
	cleanup()

	srcFile := filepath.Join(t.TempDir(), "src.db")
	require.NoError(t, os.WriteFile(srcFile, []byte("data"), 0o600))
	assert.Error(t, copyFileMode(srcFile, t.TempDir(), 0o600))
}

func TestReadChromeCookiesEdgeCases(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	t.Setenv("HOME", t.TempDir())

	_, _, err := readChromeCookies(ctx, "NoSuchProfile", []string{"example.com"}, now, "linux")
	assert.Error(t, err)

	badDB := filepath.Join(t.TempDir(), "not-sqlite")
	require.NoError(t, os.WriteFile(badDB, []byte("not a sqlite file"), 0o600))
	_, _, err = readChromeCookies(ctx, badDB, []string{"example.com"}, now, "linux")
	assert.Error(t, err)

	chromeDB := filepath.Join(t.TempDir(), "Cookies")
	linKey, err := pbkdf2.Key(sha1.New, "peanuts", []byte("saltysalt"), 1, 16)
	require.NoError(t, err)
	encVal := append([]byte("v11"), encryptTestChromeWithKey(t, linKey, []byte("lin-val"))...)
	writeTestCookieSQLite(t, chromeDB, testChromeCookiesSchema, `INSERT INTO cookies VALUES ('.example.com', 'lin', '', ?, '', 1, 1, 0)`, encVal)

	stubChromePassword(t, func(context.Context, string) (string, error) { return "", errors.New("keychain locked") })
	got, warns, err := readChromeCookies(ctx, chromeDB, []string{"example.com"}, now, "linux")
	require.NoError(t, err)
	assert.Empty(t, got)
	require.Len(t, warns, 1)
	assert.Contains(t, warns[0], "keychain locked")

	stubChromePassword(t, func(context.Context, string) (string, error) { return "peanuts", nil })
	got, warns, err = readChromeCookies(ctx, chromeDB, []string{"example.com"}, now, "linux")
	require.NoError(t, err)
	assert.Empty(t, warns)
	require.Len(t, got, 1)
	assert.Equal(t, "lin-val", got[0].Value)
	assert.Equal(t, "/", got[0].Path)

	nullDB := filepath.Join(t.TempDir(), "null-chrome.sqlite")
	writeTestCookieSQLite(t, nullDB, testChromeCookiesSchema, `INSERT INTO cookies VALUES (NULL, 'n', 'v', X'', '/', 0, 0, 0)`)
	_, _, err = readChromeCookies(ctx, nullDB, nil, now, "darwin")
	assert.Error(t, err)
}

func TestReadFirefoxAndSafariCookiesEdgeCases(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	home := t.TempDir()
	t.Setenv("HOME", home)

	_, _, err := readFirefoxCookies(ctx, "", []string{"example.com"}, now)
	assert.Error(t, err)

	mozRoot := filepath.Join(home, ".mozilla", "firefox")
	require.NoError(t, os.MkdirAll(filepath.Join(mozRoot, "empty-dir"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(mozRoot, "profiles.ini"), []byte("x"), 0o600))
	defDir := filepath.Join(mozRoot, "only.default")
	require.NoError(t, os.MkdirAll(defDir, 0o755))
	ffDB := filepath.Join(defDir, "cookies.sqlite")
	writeTestCookieSQLite(t, ffDB, testFirefoxCookiesSchema, `INSERT INTO moz_cookies VALUES ('.example.com', 'ff', 'val', '', 0, 0, 0)`)

	got, _, err := readFirefoxCookies(ctx, "", []string{"example.com"}, now)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "/", got[0].Path)

	badFF := filepath.Join(t.TempDir(), "bad.sqlite")
	require.NoError(t, os.WriteFile(badFF, []byte("not sqlite"), 0o600))
	_, _, err = readFirefoxCookies(ctx, badFF, []string{"example.com"}, now)
	assert.Error(t, err)

	nullFF := filepath.Join(t.TempDir(), "null-ff.sqlite")
	writeTestCookieSQLite(t, nullFF, testFirefoxCookiesSchema, `INSERT INTO moz_cookies VALUES (NULL, 'n', 'v', '/', 0, 0, 0)`)
	_, _, err = readFirefoxCookies(ctx, nullFF, nil, now)
	assert.Error(t, err)

	badSafari := filepath.Join(t.TempDir(), "Cookies.binarycookies")
	require.NoError(t, os.WriteFile(badSafari, []byte("bad-magic"), 0o600))
	_, _, err = readSafariCookies(badSafari, []string{"example.com"}, now)
	assert.Error(t, err)

	unreadable := filepath.Join(t.TempDir(), "no-read.binarycookies")
	require.NoError(t, os.WriteFile(unreadable, []byte("cook"), 0o000))
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o600) })
	_, _, err = readSafariCookies(unreadable, nil, now)
	assert.Error(t, err)
}
