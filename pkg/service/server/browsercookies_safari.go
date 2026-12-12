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
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"
)

// Implements: DESK-11, DSK-125 — Safari Cookies.binarycookies discovery and parser.

// macAbsoluteEpoch is Safari binarycookies' timestamp epoch (2001-01-01 UTC).
var macAbsoluteEpoch = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)

func resolveSafariCookieFile(sourceProfile string) (string, error) {
	if sourceProfile != "" {
		if st, err := os.Stat(sourceProfile); err == nil {
			if !st.IsDir() {
				return sourceProfile, nil
			}
			cand := filepath.Join(sourceProfile, "Cookies.binarycookies")
			if _, err := os.Stat(cand); err == nil {
				return cand, nil
			}
		}
		return "", fmt.Errorf("safari cookie file not found at %q", sourceProfile)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	for _, cand := range []string{
		filepath.Join(home, "Library", "Containers", "com.apple.Safari", "Data", "Library", "Cookies", "Cookies.binarycookies"),
		filepath.Join(home, "Library", "Cookies", "Cookies.binarycookies"),
	} {
		if _, err := os.Stat(cand); err == nil {
			return cand, nil
		}
	}
	return "", errors.New("safari Cookies.binarycookies file not found")
}

func readSafariCookies(sourceProfile string, domains []string, now time.Time) ([]localCookie, []string, error) {
	path, err := resolveSafariCookieFile(sourceProfile)
	if err != nil {
		return nil, nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	parsed, err := parseBinaryCookies(raw)
	if err != nil {
		return nil, nil, err
	}
	var out []localCookie
	for _, c := range parsed {
		if !cookieDomainMatches(c.Domain, domains) {
			continue
		}
		if !c.Expires.IsZero() && c.Expires.Before(now) {
			continue
		}
		out = append(out, c)
	}
	return out, nil, nil
}

// parseBinaryCookies decodes Apple's Safari .binarycookies binary format.
func parseBinaryCookies(data []byte) ([]localCookie, error) {
	if len(data) < 8 || string(data[:4]) != "cook" {
		return nil, errors.New("invalid Safari binarycookies header")
	}
	numPages := int(binary.BigEndian.Uint32(data[4:8]))
	pos := 8
	if numPages < 0 || pos+numPages*4 > len(data) {
		return nil, errors.New("truncated Safari binarycookies page table")
	}
	pageSizes := make([]int, numPages)
	for i := range numPages {
		pageSizes[i] = int(binary.BigEndian.Uint32(data[pos : pos+4]))
		pos += 4
	}
	return parseBinaryCookiePages(data[pos:], pageSizes)
}

func parseBinaryCookiePages(data []byte, pageSizes []int) ([]localCookie, error) {
	var out []localCookie
	pos := 0
	for _, sz := range pageSizes {
		if sz < 8 || pos+sz > len(data) {
			return nil, errors.New("truncated Safari binarycookies page")
		}
		pageCookies, err := parseBinaryCookiePage(data[pos : pos+sz])
		if err != nil {
			return nil, err
		}
		out = append(out, pageCookies...)
		pos += sz
	}
	return out, nil
}

func parseBinaryCookiePage(page []byte) ([]localCookie, error) {
	if len(page) < 8 {
		return nil, errors.New("truncated Safari cookie page")
	}
	numCookies := int(binary.LittleEndian.Uint32(page[4:8]))
	if numCookies < 0 || 8+numCookies*4 > len(page) {
		return nil, errors.New("invalid Safari cookie count")
	}
	var out []localCookie
	for i := range numCookies {
		off := int(binary.LittleEndian.Uint32(page[8+i*4 : 12+i*4]))
		c, keep, err := parseBinaryCookieRecord(page, off)
		if err != nil {
			return nil, err
		}
		if keep {
			out = append(out, c)
		}
	}
	return out, nil
}

func parseBinaryCookieRecord(page []byte, off int) (localCookie, bool, error) {
	if off < 0 || off+48 > len(page) {
		return localCookie{}, false, errors.New("out-of-bounds Safari cookie offset")
	}
	recSize := int(binary.LittleEndian.Uint32(page[off : off+4]))
	if recSize < 48 || off+recSize > len(page) {
		return localCookie{}, false, errors.New("invalid Safari cookie record size")
	}
	rec := page[off : off+recSize]
	flags := binary.LittleEndian.Uint32(rec[8:12])
	urlOff := int(binary.LittleEndian.Uint32(rec[16:20]))
	nameOff := int(binary.LittleEndian.Uint32(rec[20:24]))
	pathOff := int(binary.LittleEndian.Uint32(rec[24:28]))
	valOff := int(binary.LittleEndian.Uint32(rec[28:32]))
	expSec := math.Float64frombits(binary.LittleEndian.Uint64(rec[40:48]))

	domain := readCString(rec, urlOff)
	name := readCString(rec, nameOff)
	if domain == "" || name == "" {
		return localCookie{}, false, nil
	}
	cookiePath := readCString(rec, pathOff)
	if cookiePath == "" {
		cookiePath = "/"
	}
	return localCookie{
		Domain:   domain,
		Name:     name,
		Value:    readCString(rec, valOff),
		Path:     cookiePath,
		Secure:   flags&0x1 != 0,
		HTTPOnly: flags&0x4 != 0,
		Expires:  safariExpiry(expSec),
	}, true, nil
}

func safariExpiry(expSec float64) time.Time {
	if expSec <= 0 || math.IsNaN(expSec) || math.IsInf(expSec, 0) {
		return time.Time{}
	}
	return macAbsoluteEpoch.Add(time.Duration(expSec * float64(time.Second))).UTC()
}

func readCString(buf []byte, off int) string {
	if off < 0 || off >= len(buf) {
		return ""
	}
	end := bytes.IndexByte(buf[off:], 0)
	if end < 0 {
		return string(buf[off:])
	}
	return string(buf[off : off+end])
}
