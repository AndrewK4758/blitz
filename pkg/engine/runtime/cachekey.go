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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/openai/openai-go/v3/option"
)

type skipCacheKeyKey struct{}

// withSkipCacheKey marks ctx so openAICacheKeyMiddleware does not inject
// prompt_cache_key (e.g. for remote Ollama servers that reject unknown fields).
func withSkipCacheKey(ctx context.Context) context.Context {
	return context.WithValue(ctx, skipCacheKeyKey{}, true)
}

func skipCacheKey(ctx context.Context) bool {
	v, _ := ctx.Value(skipCacheKeyKey{}).(bool)
	return v
}

// cacheKeySessionID returns the session ID for prompt_cache_key sticky routing:
// the ADK invocation's session ID, falling back to runState.sessionID.
func cacheKeySessionID(ctx context.Context) string {
	if id := adkSessionID(ctx); id != "" {
		return id
	}
	if st := stateFrom(ctx); st != nil {
		return st.sessionID
	}
	return ""
}

// cacheKeyForSession returns a deterministic, length-bounded (<= 64 chars)
// OpenAI prompt_cache_key derived from sessionID.
func cacheKeyForSession(sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return "blitz-" + hex.EncodeToString(sum[:12])
}

// openAICacheKeyMiddleware injects a deterministic prompt_cache_key derived
// from the session ID into OpenAI /responses and /chat/completions POST bodies
// so OpenAI routes repeated turns to the same prompt-cache replica.
func openAICacheKeyMiddleware(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
	if req.Method != http.MethodPost || req.Body == nil || req.Body == http.NoBody || skipCacheKey(req.Context()) {
		return next(req)
	}
	path := strings.TrimSuffix(req.URL.Path, "/")
	if !strings.HasSuffix(path, "/responses") && !strings.HasSuffix(path, "/chat/completions") {
		return next(req)
	}
	sessionID := cacheKeySessionID(req.Context())
	if sessionID == "" {
		return next(req)
	}
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return nil, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil || doc == nil {
		setBody(req, body)
		return next(req)
	}
	if _, exists := doc["prompt_cache_key"]; exists {
		setBody(req, body)
		return next(req)
	}
	// Isolate OpenAI prompt_cache_key per session + tier when model tiering
	// tags an active tier on ctx (Implements: TIER-09).
	keyInput := sessionID
	if tier := activeTierFrom(req.Context()); tier != "" {
		keyInput = sessionID + ":" + tier
	}
	rawKey, err := json.Marshal(cacheKeyForSession(keyInput))
	if err != nil {
		setBody(req, body)
		return next(req)
	}
	doc["prompt_cache_key"] = rawKey
	out, err := json.Marshal(doc)
	if err != nil {
		setBody(req, body)
		return next(req)
	}
	setBody(req, out)
	return next(req)
}
