🎯 **OBJECTIVE**

Support cross-provider fallback chains (`llm.fallback_models`, including chains built via `runtime.NewModel` and `WithTierBuilder`) so that failover across heterogeneous providers (`openai`, `anthropic`, `vertex-anthropic`, `bedrock`, `azure`, `gemini`, `api`, `enterprise`, `ollama`, `antigravity`, `claude-acp`) **preserves existing primary prompt-cache keys byte-for-byte**, **isolates and warms each fallback member's own cache shard and pruning horizon**, **prevents mid-turn provider flapping from thrashing caches**, and **gracefully suppresses unsupported cache-key parameters on non-OpenAI-native gateways without tripping the fallback circuit breaker**.

---

📊 **PROJECT ANALYSIS**

Blitz already wires cross-provider chains in `pkg/engine/runtime/model_factory.go` (`NewModel`), runs per-member request adaptation in `pkg/engine/runtime/settings.go` (`settingsModel.GenerateContent` → `adaptRequestWithPrune`), and isolates provider state via `Origin` (`pkg/engine/runtime/origin.go`). However, six concrete gaps break or degrade prompt caching when fallback chains cross providers or endpoints:

```mermaid
flowchart TD
    BM["Engine.beforeModel<br/>(engine_callbacks.go)<br/>pruneCutFor(sessionID) mutates single<br/>shared sessionCacheState before try"] --> IM["imageModel.GenerateContent<br/>(images.go)"]
    IM --> FM["fallbackModel.GenerateContent<br/>(fallback.go)<br/>15s breaker cooldown; no turn stickiness;<br/>no fallback cache scope on ctx"]
    FM --> M0["Member 0 (Primary)<br/>settingsModel -> Adapter"]
    FM --> M1["Member 1 (Fallback)<br/>settingsModel -> Adapter"]
    M0 --> CK0["openAICacheKeyMiddleware<br/>(cachekey.go)<br/>key = hash(sessionID[:tier])"]
    M1 --> CK1["openAICacheKeyMiddleware<br/>(cachekey.go)<br/>COLLIDES with Member 0 key;<br/>400 on custom base_url/Azure trips breaker"]
    M1 --> ANT["anthropicModel (anthropic.go)<br/>flattenForeignLoop + cache_control;<br/>Bedrock/Azure/API drop cache_ttl;<br/>Vertex fallbackState misses runState"]
```

### Root Causes Identified in the Codebase
1. **Unscoped `prompt_cache_key` collisions (`pkg/engine/runtime/cachekey.go:90-101`)**: `openAICacheKeyMiddleware` hashes only `sessionID` (or `sessionID + ":" + tier` per `.agents/specs/009-model-tiering.md` `TIER-09`). Two OpenAI-compatible members in a chain (e.g., `openai/gpt-5` → `openai/gpt-5-mini`, `openai/gpt-5` → `azure/gpt-5`, `anthropic/claude-opus-5` → `openai/gpt-5` → `api/gpt-5`) emit identical `prompt_cache_key` values despite different models and different `adaptRequest` prefix rewrites, causing replica routing collisions and shard eviction. Naively adding `Origin` to *all* calls would break `TIER-09` and invalidate existing single-provider primary cache keys.
2. **Unhandled `prompt_cache_key` 400 refusals on non-`api` OpenAI-compatible endpoints (`pkg/engine/runtime/learn.go:67`, `pkg/engine/runtime/cloud.go:185`, `pkg/engine/runtime/model_factory.go:609-661`)**: `newOpenAIModelFor` installs `openAICacheKeyMiddleware` on every non-loopback endpoint, but only `apiProvider` (`apiprovider.go:469`, `apiresponse.go:44`) auto-drops refused `prompt_cache_key`, and only `m.provider == "ollama"` calls `withSkipCacheKey`. Neither `azure` (`t.provider` is left `""` in `newAzureModel`) nor custom-`base_url` `openai` endpoints (OpenRouter, Groq, vLLM, etc.) learn/drop `prompt_cache_key` in `recogniseRefusal` (`settingOf("prompt_cache_key")` returns `""`), so a 400 immediately trips `fallbackModel`'s breaker (`MDL-61a`).
3. **Single session-wide `sessionCacheState` / `pruneCutFor` (`pkg/engine/runtime/engine.go:304-350`, `engine_callbacks.go:117-121`)**: `Engine.cacheState` is keyed only by `sessionID`, assumes a fixed `warmCacheWindow = 5 * time.Minute` (ignoring Anthropic's `1h` `cache_ttl`), and advances `lastCall = now` in `beforeModel` *before* knowing which member answers or whether the call succeeds. During a fallback, fallback turns keep resetting `lastCall` for the primary (and vice versa), and a 6-minute idle gap advances `pruneCut` and mutates `contents[:n]`, invalidating an Anthropic `1h` cache.
4. **Mid-turn cache thrashing from 15s breaker probing (`pkg/engine/runtime/fallback.go:85-157`, `pkg/engine/breaker/breaker.go:45`)**: Once `breaker.InitialCooldown` (`15s`) expires during a multi-step tool loop, `fallbackModel` probes Primary mid-turn. Switching providers mid-turn triggers `flattenForeignLoop` (Claude) or `signCurrentCalls` (Gemini) and re-pays cold cache writes on both providers.
5. **Duplicate chain members with tiering/conversation overrides (`pkg/engine/runtime/model_factory.go:55-78`, `pkg/engine/workspace.go:475`)**: `NewModel(ctx, cfg, overrideModel)` unconditionally appends `cfg.LLM.FallbackModels`. When `overrideModel` (from `/model` or `WithTierBuilder`) matches an entry in `FallbackModels`, `chain` contains duplicates `[X, X, Y]`, causing redundant retries and split cache shards for the same model.
6. **Secondary cross-provider cache/session leaks**:
   - `anthropicModel.fallbackState` (`anthropic.go:94`) keys `m.states` by `adkSessionID(ctx)` only (missing `runState.sessionID` fallback), colliding on `""` for out-of-band calls.
   - `newBedrockModel` (`cloud.go:81`), `newAzureModel` (`cloud.go:147`), and `buildAPIModel` (`apiprovider.go:224`) leave `anthropicModel.cacheTTL` empty instead of honoring Anthropic/gateway cache TTL settings.
   - `antigravityModel.getOrCreateSession` (`antigravity.go:89`) keys ACP sessions only by `adkSessionID(ctx)` without invalidating when another provider answered intervening turns.

---

📋 **PROPOSED IMPLEMENTATION PLAN**

### Step 1: Isolate fallback `prompt_cache_key` shards while preserving primary keys byte-for-byte
- **Files**: `pkg/engine/runtime/cachekey.go`, `pkg/engine/runtime/fallback.go`, `pkg/engine/runtime/settings.go`
- **Changes**:
  1. In `pkg/engine/runtime/cachekey.go`, add a typed context helper for fallback cache scoping:
     - `type fallbackCacheScopeKey struct{}`
     - `func withFallbackCacheScope(ctx context.Context, scope string) context.Context`
     - `func fallbackCacheScopeFrom(ctx context.Context) string`
  2. Update `openAICacheKeyMiddleware` (`pkg/engine/runtime/cachekey.go:90-101`) key derivation to:
     - Base: `keyInput := sessionID`
     - Tier (`TIER-09`): if `tier := activeTierFrom(req.Context()); tier != ""` → `keyInput += ":" + tier`
     - Fallback scope: if `scope := fallbackCacheScopeFrom(req.Context()); scope != ""` → `keyInput += ":fb:" + scope`
     - Hash with `cacheKeyForSession(keyInput)` (`"blitz-" + hex(sha256[:12])`, always 30 chars `<= 64`).
     - **Invariant**: When `i == 0` (primary) or no `fallbackModel` is present, `scope == ""`, so `prompt_cache_key` is **100% unchanged** (`cacheKeyForSession(sessionID)` / `cacheKeyForSession(sessionID + ":" + tier)`). When primary recovers, it returns to its exact original cache key.
  3. Add a helper `func cacheScopeFor(m model.LLM) string` in `pkg/engine/runtime/fallback.go` that unwraps wrappers (`*imageModel`, `*agentSettingsModel`, `*settingsModel`) to extract `settingsModel.origin().key()` (`api|provider|model`), falling back to `m.Name()`.
  4. In `(*fallbackModel).try` (`pkg/engine/runtime/fallback.go:125`), when `i > 0`, derive `callCtx := withFallbackCacheScope(ctx, cacheScopeFor(m))` and pass `callCtx` to `m.GenerateContent(callCtx, req, stream)`. For `i == 0`, pass `ctx` unmodified.

### Step 2: Deduplicate fallback chain construction in `NewModel`
- **Files**: `pkg/engine/runtime/model_factory.go`
- **Changes**:
  1. In `NewModel(ctx, cfg, overrideModel)` (`pkg/engine/runtime/model_factory.go:55-78`), track `seen := map[string]bool{p + "\x00" + modelName: true}` using the canonical `(p, modelName)` returned by `ParseModelRef`.
  2. While iterating `cfg.LLM.FallbackModels`, skip any ref whose parsed `(fp, fname)` is already in `seen` before calling `newProviderModel`.
  3. This prevents duplicate `[X, X, Y]` chains when `WithTierBuilder` (`pkg/engine/workspace.go:475`) or conversation model switches match a configured fallback entry, ensuring member `X` never retries itself under a different `:fb:` cache shard.

### Step 3: Teach `settingsModel` and refusal learning to drop unsupported `prompt_cache_key` without tripping fallback breakers
- **Files**: `pkg/engine/runtime/learn.go`, `pkg/engine/runtime/settings.go`, `pkg/engine/runtime/cloud.go`
- **Changes**:
  1. In `pkg/engine/runtime/learn.go`:
     - Extend `settingOf(field string)` (`learn.go:67`) with `case f == "prompt_cache_key": return "prompt_cache_key"`.
     - Extend the backtick/quoted `NoParam` sub-pattern in `refusalPatterns` (`learn.go:59`) to include `prompt_cache_key` alongside `temperature|top_p|top_k|seed` (matching `apiresponse.go:58-60`).
  2. In `pkg/engine/runtime/settings.go`:
     - In `(*settingsModel).GenerateContent` (`settings.go:150-205`), before calling `m.inner.GenerateContent`, compute `callCtx := ctx`; if `slices.Contains(info.Refused, "prompt_cache_key")`, set `callCtx = withSkipCacheKey(callCtx)`.
     - Inside the refusal retry loop (`attempt == 0` → `info = withFact(info, *learned)`), re-evaluate `slices.Contains(info.Refused, "prompt_cache_key")` so the immediate retry strips `prompt_cache_key` on that `(provider, model)` in `modelfacts` without returning an error to `fallbackModel` or tripping its breaker.
  3. In `pkg/engine/runtime/cloud.go:186` (`newAzureModel`), set `t.provider = "azure"` alongside `t.key` on `*toolCallParsingModel` so Azure refusals and errors attribute cleanly to `"azure"`.

### Step 4: Scope `Engine.cacheState` / pruning horizon per `(sessionID, origin)` and honor per-provider TTLs
- **Files**: `pkg/engine/runtime/engine.go`, `pkg/engine/runtime/engine_callbacks.go`, `pkg/engine/runtime/settings.go`, `pkg/engine/runtime/origin.go`, `pkg/engine/runtime/anthropic.go`
- **Changes**:
  1. In `pkg/engine/runtime/engine.go`:
     - Replace `cacheState map[string]sessionCacheState` with `cacheState map[cacheStateKey]sessionCacheState`, where `type cacheStateKey struct { sessionID, origin string }`. Keep `origin == ""` as the default key for mock/unwrapped models so direct unit tests remain straightforward.
     - Add `warmCacheWindowFor(m model.LLM) time.Duration` (returns `time.Hour` when an unwrapped `*anthropicModel` has `cacheTTL == "1h"`, else `warmCacheWindow = 5 * time.Minute`).
     - Split `pruneCutFor` into:
       - `(*Engine).peekPruneCut(sessionID, origin string, ttl time.Duration, n int) int` — computes the cache-safe cut without mutating `lastCall` (returns existing frozen `pruneCut` when `now.Sub(st.lastCall) < ttl`, `0` on first call, or `n` once idle `>= ttl` or shrunk).
       - `(*Engine).commitCacheState(sessionID, origin string, cut int)` — updates `st.lastCall = now` and `st.pruneCut = cut` **only** when a model call actually produces a response.
       - `(*Engine).safePruneCutFor(sessionID string, members []cacheMember, n int) int` — returns the minimum `peekPruneCut` across warm chain members so `beforeModel` never mutates a prefix that another warm member in the chain still holds cached. (For a single-model setup, this collapses to exact existing behavior.)
     - Update `(*Engine).forgetCacheState(sessionID string)` (`engine.go:346`) to delete all map entries where `k.sessionID == sessionID` (preserving `TruncateSession` and `ForgetSession`).
  2. In `pkg/engine/runtime/origin.go` and `pkg/engine/runtime/settings.go`:
     - Replace the boolean `prunedRequestKey` / `st.pruned` with a cut-aware context helper (`withPruneCutLookup(ctx, lookupFn)` and `appliedPruneCut(ctx) int` / `st.prunedCut atomic.Int32`, initialized to `-1` meaning unpruned).
     - In `(*Engine).beforeModel` (`engine_callbacks.go:117`), compute `safeCut := e.safePruneCutFor(...)`, run `pruneRequestContentsBefore(req.Contents, safeCut)`, store `st.prunedCut.Store(int32(safeCut))`, and attach the per-origin lookup on `ctx` (or read via `Engine` hook in `runState`).
     - In `(*settingsModel).GenerateContent` (`settings.go:85`), resolve `memberCut := resolvePruneCut(ctx, o, m.warmWindow(), len(req.Contents))`. If `memberCut > appliedCut`, pass `memberCut` to `adaptRequestWithPruneCut(o, req, memberCut)` so cold fallback members still prune stale tool outputs on their own request copy without touching the shared `req` or any warm primary's prefix.
     - In `(*Engine).afterModel` (`engine_callbacks.go:189`), once a final non-partial response arrives, commit `e.commitCacheState(id, o.key(), usedCut)` keyed by the actual serving `Origin` (`originOf(resp)`). Failed attempts never pollute `lastCall`.

### Step 5: Add cache-aware fallback stickiness to prevent mid-turn and warm-window cache thrashing
- **Files**: `pkg/config/config.go`, `pkg/engine/runtime/fallback.go`, `pkg/engine/runtime/engine.go`, `pkg/engine/runtime/model_factory.go`
- **Changes**:
  1. In `pkg/config/config.go`:
     - Add `FallbackSticky string `toml:"fallback_sticky"`` to `LLMConfig` (lines 203–207) with valid choices `[]string{"turn", "cache", "off"}` (default `"turn"` when empty) registered in `choices` (`config.go:1319`) so `CheckSettings` (`pkg/config/check.go`) validates it automatically.
  2. In `pkg/engine/runtime/engine.go`:
     - Add a mutex-guarded `fallbackSticky map[*fallbackModel]int` (or `map[string]int` keyed by primary origin) on `runState` (not inherited blindly by child sub-agents using a different chain), plus a session-level `fallbackWarm map[string]stickyChoice` (sessionID + primary → `{index, lastUsed}`) on `Engine` for `"cache"` mode, cleared in `forgetCacheState`.
  3. In `pkg/engine/runtime/fallback.go`:
     - Add `stickyMode string` (`"turn"`, `"cache"`, `"off"`) and `now func() time.Time` fields to `fallbackModel` (wired from `cfg.LLM.FallbackSticky` in `NewModel`; `newFallbackModel` defaults to `"turn"` when `runState` is present and `"off"` when `stateFrom(ctx) == nil`, preserving all standalone unit tests in `fallback_test.go`).
     - Add `(*fallbackModel).order(ctx context.Context) []int`:
       - If `"turn"` and the current `runState` already received output from member `k > 0`, try `k` first (if its breaker allows), then the remaining members in chain order. On a new user turn (fresh `runState`), order resets to `[0, 1, ...]` so primary recovers cleanly at turn boundaries once its breaker cooldown ends.
       - If `"cache"` and member `k > 0` answered this session within `warmCacheWindow`, try `k` first until `k` fails or the warm window expires.
       - If `"off"`, always iterate `[0, 1, ...]` (legacy behavior).
     - Record `k` in `runState` (and session warm map in `"cache"` mode) only after `produced == true` in `(*fallbackModel).try`.

### Step 6: Harden Anthropic, Cloud/Gateway, and ACP adapter edge cases in cross-provider chains
- **Files**: `pkg/engine/runtime/anthropic.go`, `pkg/engine/runtime/cloud.go`, `pkg/engine/runtime/apiprovider.go`, `pkg/engine/runtime/antigravity.go`, `pkg/engine/runtime/providertools.go`
- **Changes**:
  1. `pkg/engine/runtime/anthropic.go:94`: Change `(*anthropicModel).fallbackState` to key `m.states` by `cacheKeySessionID(ctx)` instead of `adkSessionID(ctx)` so Vertex AI Claude fallbacks in non-ADK or runState-only contexts don't collide on `""`.
  2. `pkg/engine/runtime/cloud.go:81,147` and `pkg/engine/runtime/apiprovider.go:224`: Propagate Anthropic `cacheTTL` (e.g., from `cfg.LLM.Anthropic.CacheTTL` or a dedicated option, defaulting to `"5m"`/`""`) into `anthropicModel` on Bedrock, Azure Foundry, and `api` Messages gateways so `warmCacheWindowFor` and `staticCacheControl` stay consistent across Claude hosts.
  3. `pkg/engine/runtime/providertools.go:554` (`declareCalled`): Keep synthetic reference declarations appended strictly after static tools (already sorted) and verify via unit test that calling a provider tool on Member A does not reorder existing static function declarations when Member B (Anthropic/OpenAI) takes over.
  4. `pkg/engine/runtime/antigravity.go:89-113` (`getOrCreateSession`): Key `m.sessions` by `cacheKeySessionID(ctx) + "\x00" + activeTierFrom(ctx)` and invalidate the ACP session if the preceding assistant turn in `req.Contents` originated from a foreign provider (so an ACP fallback never resumes stale context after another provider handled intervening turns).

### Step 7: Observability & Spec Updates
- **Files**: `pkg/observability/metrics.go`, `pkg/engine/runtime/fallback.go`, `docs/content/about/specs/spec_015_models.md`, `docs/content/about/specs/spec_056_conversation_adapters.md`
- **Changes**:
  1. In `pkg/observability/metrics.go`, add counter `blitz.fallback.calls` (`from_model`, `served_provider`, `served_model`, `sticky` bool) and helper `RecordFallbackCall(ctx, fromModel, servedProvider, servedModel string, sticky bool)`.
  2. In `pkg/engine/runtime/fallback.go`, emit `RecordFallbackCall` and attach span event `"model.fallback"` (with `fallback.cache_scope`, `fallback.sticky`) when `i > 0` produces output.
  3. Document the cross-provider cache-key isolation and turn-stickiness contracts under `spec_015_models.md` (MDL-60–65) and `spec_056_conversation_adapters.md` (CA-28, CA-28a, CA-90–92).

### Alternatives Considered
- **Alternative A (Always include `Origin` in `prompt_cache_key`)**: Simpler (one line in `cachekey.go`), *rejected* because it violates `.agents/specs/009-model-tiering.md` (`TIER-09`: `sessionID + ":" + tier`), breaks existing tests (`TestOpenAICacheKeyMiddleware`, `TestOpenAIModelCacheKeyIntegration`), and invalidates all active primary prompt caches on upgrade.
- **Alternative B (Pass `prompt_cache_key` only on primary, omit on fallbacks)**: Avoids collisions, *rejected* because multi-turn outages on the primary would forfeit OpenAI sticky prompt-cache routing on the fallback for the entire outage duration.
- **Alternative C (Disable `beforeModel` pruning whenever a fallback chain is configured)**: Preserves all prefixes trivially, *rejected* because long sessions with a configured fallback chain would lose `CA-28a` context savings even when the primary never fails.

### Agent Coordination Recommendation
- **Implementation**: `coder` (Steps 1–6 across `pkg/engine/runtime`, `pkg/config`, `pkg/observability`).
- **Tests & Coverage**: `qa` / `coverage-writer` (Step 7 + unit/conformance tests in `cachekey_test.go`, `fallback_test.go`, `origin_test.go`, `conformance_test.go`, `learn_test.go`, `model_factory_test.go`).
- **Spec & Docs**: `docs-engineer` (updating `spec_015_models.md`, `spec_056_conversation_adapters.md`).

---

⚠️ **RISKS AND UNKNOWNS**

1. **Gateway-specific `prompt_cache_key` semantics**: OpenAI documents `prompt_cache_key` (`<= 64` chars) as a routing hint alongside prefix hashing, whereas third-party OpenAI-compatible gateways (LiteLLM, Portkey, Azure APIM, custom corporate proxies) vary—some reject unknown fields with 400 (covered by Step 3), while others may silently ignore it or use it as a literal cache partition key without hashing the model name (covered by Step 1's `:fb:<origin>` isolation).
2. **`beforeModel` side effects vs. deferred per-member pruning (`pkg/engine/runtime/engine_callbacks.go:117-128`)**: `Reads().Shown(ctx, req.Contents)`, `edgeCompress`, and `optimize` run in `beforeModel` on `req.Contents` pruned to `safeCut`. If a cold fallback later prunes further (`memberCut > safeCut`) inside `settingsModel`, `Reads().Shown` will have recorded the less-pruned view from `beforeModel`, meaning the read-dedup log might think a stale `read_file` was still shown to that fallback. Mitigation: only trigger further pruning in `settingsModel` when `memberCut > safeCut`, and verify whether `Reads().Shown` needs a post-selection update or if `edgeCompress`/optimizer stability is unaffected.
3. **Sub-agent & parallel workflow concurrency**: Parallel workflow steps or concurrent background tasks sharing a session can invoke the same `fallbackModel` concurrently. All new state (`runState.fallbackSticky`, `Engine.cacheState`, `Engine.fallbackWarm`) must be mutex-protected and verified under `--config=race`.
4. **Anthropic `1h` cache write cost on transient fallback**: If a user configures `cache_ttl = "1h"` on Anthropic and Anthropic is a *fallback* for a flaky primary, falling back for a single turn would pay the 1h cache write surcharge. Unknown: whether fallback Anthropic members should default to `"5m"` unless explicitly opted into `"1h"` for fallbacks (worth confirming or exposing via `cache_ttl`).
5. **Coverage floor (`94.0%`)**: New branches in `fallback.go`, `cachekey.go`, `engine.go`, `settings.go`, and `learn.go` must have thorough table-driven unit tests so total line coverage stays `>= 94.0%`.

---

🛡️ **VERIFICATION GATES**

### 1. New & Updated Unit / Conformance Tests to Add
- `pkg/engine/runtime/cachekey_test.go`:
  - Primary call (`i == 0`) produces exact legacy `cacheKeyForSession(sessionID)` and `cacheKeyForSession(sessionID + ":" + tier)` (`TIER-09`).
  - Fallback call (`i > 0`) produces distinct, deterministic `<= 64`-char keys per `(sessionID, tier, origin)` and does not collide across two OpenAI-compatible fallbacks (`openai/gpt-5` → `openai/gpt-5-mini`, `openai/gpt-5` → `azure/gpt-5`).
  - Primary recovery returns to the exact original primary `prompt_cache_key`.
- `pkg/engine/runtime/fallback_test.go`:
  - Mid-turn stickiness (`fallback_sticky = "turn"`): primary fails on step 1 of a tool loop → fallback answers step 1 and step 2 (even after `breaker.InitialCooldown` elapses mid-turn) → next turn (`Execute`) probes primary and recovers cleanly.
  - Warm-cache stickiness (`fallback_sticky = "cache"`) and legacy mode (`fallback_sticky = "off"`).
  - Deduplication in `NewModel` when `overrideModel` matches an entry in `FallbackModels`.
- `pkg/engine/runtime/learn_test.go` & `pkg/engine/runtime/settings_test.go`:
  - Non-`api` OpenAI-compatible fallback returning HTTP 400 `"Unsupported parameter: 'prompt_cache_key'"` learns `NoParam("prompt_cache_key")`, retries once with `withSkipCacheKey`, succeeds without tripping `fallbackModel`'s breaker, and leaves other chain members' cache keys intact.
- `pkg/engine/runtime/origin_test.go`:
  - Update `TestCacheSafePruningHorizon` for `cacheStateKey`, plus add cross-provider test verifying: (a) failed primary attempt does not advance `lastCall`, (b) fallback turns do not reset primary's warm window, (c) Anthropic `1h` warm prefix stays unpruned across a 6m idle gap while a 5m OpenAI fallback prunes on its own copy.
- `pkg/engine/runtime/conformance_test.go`:
  - Extend `TestConformanceFallbackMidLoop` with a full `Primary -> Fallback -> Primary Recovery` wirefake check asserting `prompt_cache_key` continuity on OpenAI, `cache_control` breakpoint integrity on Anthropic, and zero provider refusals across the 3×3 matrix.

### 2. Exact Bazel Test & Preflight Commands
```bash
# Targeted race tests for all touched packages
bazel test --config=race //pkg/engine/runtime:runtime_test \
  --test_filter='TestCacheKey|TestOpenAI|TestFallback|TestConformance|TestCacheSafe|TestWithPruned|TestLearn|TestNewModel|TestSettings|TestAnthropic'
bazel test --config=race //pkg/engine/runtime/...
bazel test --config=race //pkg/engine/breaker/...
bazel test --config=race //pkg/config/...
bazel test --config=race //pkg/observability/...

# Format, license headers, dependency isolation, BUILD tidy
.agents/scripts/preflight.sh

# Full race test suite + >= 94.0% coverage floor check
.agents/scripts/test-coverage.sh
```

---

### Summary
- **Found**: Six concrete interactions where Blitz's cross-provider fallback chains break or degrade prompt caching—unscoped OpenAI `prompt_cache_key` collisions (`cachekey.go`), unlearned `prompt_cache_key` 400 refusals tripping breakers on non-`api` endpoints (`learn.go`, `cloud.go`), session-wide `Engine.cacheState` / `pruneCutFor` ignoring per-origin freshness and 1h TTLs (`engine.go`, `engine_callbacks.go`), 15s breaker flapping mid-turn (`fallback.go`), duplicate chain entries when tiering/overrides overlap `fallback_models` (`model_factory.go`), and adapter session/TTL inconsistencies (`anthropic.go`, `antigravity.go`).
- **Verification**: Investigation verified directly against source files, specs (`009-model-tiering.md`, `spec_015_models.md`, `spec_056_conversation_adapters.md`), and existing test suites (`cachekey_test.go`, `fallback_test.go`, `origin_test.go`, `conformance_test.go`). No files were modified in planning mode.
- **Open items**: Decide whether Anthropic fallback members should inherit `cache_ttl = "1h"` or cap at `"5m"` to avoid 1h write surcharges during brief failovers, and confirm whether `Reads().Shown` needs adjustment when a cold fallback prunes further than `safeCut`.