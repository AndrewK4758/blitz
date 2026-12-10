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

package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	"github.com/retail-cortex/blitz/pkg/atomicfile"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/tools"
)

const (
	defaultObservationLimit = 4000
	maxObservationLimit     = 8000
	obsOffsetUnit           = "unicode_code_points"
)

var obsIDPattern = regexp.MustCompile(`^obs_[0-9a-f]{64}$`)

// obsArchive stores full tool observations content-addressed by obs_<sha256>,
// scoped per session, in memory and optionally persisted under dir.
type obsArchive struct {
	mu       sync.RWMutex
	dir      string
	sessions map[string]map[string]string
}

func newObsArchive(dir string) *obsArchive {
	if dir != "" {
		dir = config.ExpandHome(dir)
	}
	return &obsArchive{
		dir:      dir,
		sessions: map[string]map[string]string{},
	}
}

func obsIDFor(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return "obs_" + hex.EncodeToString(sum[:])
}

func obsSessionHash(sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return hex.EncodeToString(sum[:])
}

// Archive stores raw under sessionID, returning its content-addressed obs_<sha256> ID.
func (a *obsArchive) Archive(sessionID, raw string) string {
	if a == nil || sessionID == "" {
		return ""
	}
	id := obsIDFor(raw)
	a.mu.Lock()
	defer a.mu.Unlock()

	bucket := a.sessions[sessionID]
	if bucket == nil {
		bucket = map[string]string{}
		a.sessions[sessionID] = bucket
	}
	bucket[id] = raw

	if a.dir != "" {
		sdir := filepath.Join(a.dir, obsSessionHash(sessionID))
		path := filepath.Join(sdir, id)
		if info, err := os.Lstat(path); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				if werr := atomicfile.MkdirWrite(path, []byte(raw), 0o700, 0o600); werr != nil {
					slog.Warn("failed to persist observation archive", "session", sessionID, "id", id, "error", werr)
				}
			}
		} else if !info.Mode().IsRegular() {
			slog.Warn("observation archive path is not a regular file", "session", sessionID, "path", path)
		}
	}
	return id
}

// Recall returns a paged Unicode code-point slice of the observation id stored
// for sessionID.
func (a *obsArchive) Recall(sessionID, id string, offset, limit int) (tools.RecallObservationOutput, error) {
	if sessionID == "" {
		return tools.RecallObservationOutput{}, errors.New("unknown observation in this session")
	}
	if !obsIDPattern.MatchString(id) {
		return tools.RecallObservationOutput{}, fmt.Errorf("invalid observation_id %q: expected obs_<64 hex chars>", id)
	}
	if offset < 0 {
		return tools.RecallObservationOutput{}, fmt.Errorf("invalid offset %d: must be >= 0", offset)
	}
	if limit <= 0 {
		limit = defaultObservationLimit
	} else if limit > maxObservationLimit {
		limit = maxObservationLimit
	}

	raw, err := a.load(sessionID, id)
	if err != nil {
		return tools.RecallObservationOutput{}, err
	}

	runes := []rune(raw)
	total := len(runes)
	if offset > total {
		return tools.RecallObservationOutput{}, fmt.Errorf("offset %d exceeds observation length %d", offset, total)
	}
	end := min(offset+limit, total)
	var nextOffset *int
	if end < total {
		n := end
		nextOffset = &n
	}
	return tools.RecallObservationOutput{
		ObservationID:   id,
		Offset:          offset,
		NextOffset:      nextOffset,
		TotalCharacters: total,
		OffsetUnit:      obsOffsetUnit,
		Text:            string(runes[offset:end]),
	}, nil
}

func (a *obsArchive) load(sessionID, id string) (string, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()

	if a.dir != "" {
		sdir := filepath.Join(a.dir, obsSessionHash(sessionID))
		if dinfo, err := os.Lstat(sdir); err == nil {
			if !dinfo.IsDir() {
				return "", fmt.Errorf("observation directory %s is not a directory", sdir)
			}
			path := filepath.Join(sdir, id)
			if info, err := os.Lstat(path); err == nil {
				if !info.Mode().IsRegular() {
					return "", fmt.Errorf("observation %s is not a regular file", id)
				}
				data, rerr := os.ReadFile(path)
				if rerr != nil {
					return "", fmt.Errorf("read observation %s: %w", id, rerr)
				}
				raw := string(data)
				if obsIDFor(raw) != id {
					return "", fmt.Errorf("observation %s failed integrity check (checksum mismatch)", id)
				}
				return raw, nil
			} else if !errors.Is(err, fs.ErrNotExist) {
				return "", fmt.Errorf("stat observation %s: %w", id, err)
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("stat observation dir: %w", err)
		}
	}

	bucket := a.sessions[sessionID]
	if bucket == nil {
		return "", errors.New("unknown observation in this session")
	}
	raw, ok := bucket[id]
	if !ok {
		return "", errors.New("unknown observation in this session")
	}
	if obsIDFor(raw) != id {
		return "", fmt.Errorf("observation %s failed integrity check (checksum mismatch)", id)
	}
	return raw, nil
}

// Forget removes all archived observations for sessionID from memory and disk.
func (a *obsArchive) Forget(sessionID string) {
	if a == nil || sessionID == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.sessions, sessionID)
	if a.dir != "" {
		_ = os.RemoveAll(filepath.Join(a.dir, obsSessionHash(sessionID)))
	}
}
