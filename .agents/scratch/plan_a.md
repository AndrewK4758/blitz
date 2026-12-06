### 1. Objective

Support cross-provider fallback chains (`llm.fallback_models` / `fallbackModel`) without breaking or colliding `prompt_cache_key` values. When a session falls back from a primary model to a secondary model (across providers or endpoints), each chain member must receive a deterministic, isolated `prompt_cache_key` scoped to `(sessionID, tier, target)`—so fallback attempts do not collide with the primary's cache key, and the primary's cache key remains stable when it recovers on subsequent turns.

---

### 2. Implementation Plan

1. **Add a context helper for fallback target identity in `pkg/engine/runtime/cachekey.go`**:
   - Define an unexported context key `cacheKeyTargetKey struct{}` and helpers `withCacheKeyTarget(ctx context.Context, target string) context.Context` and `cacheKeyTargetFrom(ctx context.Context) string`.
   - Update `openAICacheKeyMiddleware` in `pkg/engine/runtime/cachekey.go` so `keyInput` incorporates the target when present (alongside `sessionID` and `activeTierFrom(req.Context())`):
     - Base: `sessionID`
     - With tier: `sessionID + ":" + tier`
     - With fallback target: append `":" + target` (when `target := cacheKeyTargetFrom(req.Context()); target != ""`).
   - Keep `cacheKeyForSession(keyInput)` unchanged so the resulting `prompt_cache_key` remains deterministic and `<= 64` characters (`"blitz-" + hex(sha256[:12])`).

2. **Tag fallback attempts with the target identity in `pkg/engine/runtime/fallback.go`**:
   - In `(f *fallbackModel) try(ctx context.Context, i int, m model.LLM, ...)`, when `i > 0` (a fallback member is being tried), derive a stable target identifier from `m.Name()` (or `fmt.Sprintf("%d:%s", i, m.Name())` to disambiguate duplicate model names across different providers) and wrap `ctx` with `withCacheKeyTarget(ctx, target)` before calling `m.GenerateContent(ctx, req, stream)`.
   - Leave `i == 0` (the primary model) untagged so its `prompt_cache_key` is identical whether or not fallback models are configured, preserving cache continuity when the primary recovers.

3. **Preserve existing `prompt_cache_key` opt-out behavior for non-OpenAI / incompatible gateways**:
   - No changes needed to `withSkipCacheKey` / `skipCacheKey` in `pkg/engine/runtime/cachekey.go` or `droppableParams` in `pkg/engine/runtime/apiresponse.go`; `apiProvider` will continue to strip `prompt_cache_key` on 400s for gateways that reject it, and Ollama/loopback endpoints will continue to skip injection.

4. **Add unit and integration tests in `pkg/engine/runtime/cachekey_test.go` and `pkg/engine/runtime/fallback_test.go`**:
   - In `pkg/engine/runtime/cachekey_test.go` (`TestOpenAICacheKeyMiddleware`): add subtests verifying that `withCacheKeyTarget` produces distinct, deterministic `prompt_cache_key` values per `(session, tier, target)` and that an empty target matches the existing `sessionID` / `sessionID:tier` key.
   - In `pkg/engine/runtime/fallback_test.go`: add a test with a `fallbackModel` chain (e.g., primary failing -> fallback succeeding -> primary recovering) that inspects outgoing HTTP bodies via `roundTripFunc` to verify:
     - Primary (`i == 0`) receives `cacheKeyForSession(sessionID)`.
     - Fallback (`i > 0`) receives a distinct, deterministic `prompt_cache_key`.
     - Recovered primary (`i == 0` on the next turn) receives the original `cacheKeyForSession(sessionID)`.

---

### 3. Risks and Unknowns

- **Duplicate model names across providers**: If a chain has `openai/gpt-5` and `azure/gpt-5`, `m.Name()` alone may be `"gpt-5"` for both. Including the chain index `i` (or provider prefix if available) in the target string avoids collisions, though it assumes chain ordering is stable within a session.
- **Non-OpenAI providers**: Anthropic (`pkg/engine/runtime/anthropic.go`) uses `cache_control` breakpoints on message/tool blocks rather than `prompt_cache_key`, and Gemini uses `cachedContent`. Cross-provider fallback to/from Anthropic or Gemini does not use `openAICacheKeyMiddleware`, so their caching is unaffected; however, if a chain has `anthropic -> openai -> openai-compatible`, only the OpenAI-compatible members use `prompt_cache_key`.
- **Context propagation**: `fallbackModel.try` passes the wrapped `ctx` into `m.GenerateContent(ctx, req, stream)`. Any custom `model.LLM` wrapper in `chain` must forward `ctx` to the underlying HTTP request.

---

### 4. Verification

Run the runtime package tests with the race detector and preflight checks:

- Targeted tests:
  ```sh
  bazel test --config=race //pkg/engine/runtime:runtime_test --test_filter="TestCacheKey|TestOpenAICacheKey|TestFallback"
  ```
- Full runtime suite:
  ```sh
  bazel test --config=race //pkg/engine/runtime/...
  ```
- Formatting, license headers, and dependency isolation:
  ```sh
  .agents/scripts/preflight.sh
  ```