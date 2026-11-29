# 008. Session-Scoped Prompt and Context Optimizer

Status: draft (experimental feature)
Depends on: 001-overview.md, 004-engine-core.md, 005-service-daemon.md, 006-cli-tui.md

## Context
Every model call resends the conversation, so verbose prompts and noisy tool output (shell logs with ANSI colour codes, long test runs, fetched pages) are paid for again on every turn. The engine already prunes stale tool results, windows file reads and compacts history (`ENG-04`). The optimizer adds a user-controlled, per-session layer on top: it shrinks what is sent to the model just before each call, with a `coding` profile that never alters code and a `general` profile that compresses prose more aggressively. It works on a copy of the request in the engine's `beforeModel` callback, so the stored history keeps the full content and switching the optimizer off restores full fidelity on the next call.

## Goals
- Reduce input tokens per model call for sessions that opt in.
- Never corrupt code, stack traces, file paths or other text the agent must reproduce exactly.
- Let each session switch the optimizer on or off, and between profiles, at runtime.
- Measure what the optimizer saves.

## Non-goals
- Rewriting or truncating stored session history (compaction, `ENG-04`, owns that).
- Pruning results the agent edits against (`read_file`, search, glob, edit tools).
- Exact tokenizer counts; budgets use the shared chars/4 estimate.
- A desktop switch in the window's chrome (a later change to 007); until then the desktop composer takes the same `/optimize` command.

## Settings
Settings are kept in the session's metadata, alongside its own model, and are read once at the start of each turn. The `opt:*` names are the vocabulary used in status output and documentation.

| Setting | Type | Default | Meaning |
|---|---|---|---|
| `opt:enabled` | bool | `false` | Master switch for the session. |
| `opt:mode` | string | `general` | Profile: `general` or `coding`. Unknown values fall back to the default. |
| `opt:max_tool_tokens` | int | `2000` | Estimated-token budget (chars/4, about 8000 characters) for one tool output value before head/tail truncation. Values ≤ 0 take the default. |
| `opt:strip_filler` | bool | `true` | Strip conversational filler from prompts (see Filler). |

## Filler
Filler is politeness that carries no instruction. It is matched only at sentence boundaries and as whole words, in prose, in both profiles:
- **Openers** at the start of every sentence, stacked up to four deep: greetings ("Hi there!", "Good morning,"), requests ("could/can/would/will you (please)", "would you mind", "I was wondering if you could", "I'd like you to", "I need you to", "if possible,", "do me a favour and"), and a leading "please" or "kindly".
- **Sign-offs** that end a line: "thanks", "thank you", "cheers", "much appreciated", "let me know if you have any questions", "hope this helps", with tails such as "so much" and "in advance".
- A sentence-closing ", please".

Prose that follows inline code does not start a sentence. A quoted "Please wait", "thanks to the cache" and "hello world" are not filler. A prompt that would be left empty ("Thanks!") is sent as written.

Part-of-speech deletion (for example dropping every Penn `DT` and `UH` token with a tagger such as `prose`) is ruled out. `DT` includes *all*, *no*, *any*, *every*, *this* and *that*, and `UH` includes *no* and *yes*, so dropping them inverts instructions ("delete all files except…", "No, keep the old API"). Rejoining tokens also loses newlines, indentation and contractions.

## Profiles

### `coding`
For software engineering, debugging and repository navigation.
- Protected spans pass through byte-for-byte: fenced blocks (```` ``` ```` or `~~~`, including an unclosed fence, which protects the rest of the text), tag blocks (a line such as `<added-content …>` up to its closing `</added-content>` line, which is how Blitz attaches pasted content), inline `` `code` `` spans, stack-trace lines (`goroutine N`, `panic:`, `\tat `, `Traceback`, `File "…", line N`, `name.go:NN`) and lines that are file paths.
- Prose lines keep their indentation and newlines. Only trailing spaces and tabs are trimmed, and filler is stripped.
- No article or stop-word removal, so constraints such as *only*, *unless*, *without*, *except*, *before* and *after* survive.

### `general`
For Q&A, summarisation and conversation.
- Filler is stripped and runs of whitespace in prose collapse to a single space.
- A run of prose lines that parses as a JSON object or array is minified and then protected, so spaces inside its strings survive.
- Fenced and inline code are protected exactly as in `coding`, because users paste code in any mode.
- No telegraphic compression (dropping articles or auxiliary verbs): the savings are small and the meaning risk is not.

### Tool output (both profiles)
Applies to top-level string values in the results of `run_shell_command`, background command output, `web_fetch` and MCP tools. `read_file`, edit and write tools, search, grep and glob, and the keys `error`, `path` and `diagnostics` are never touched. In order:
1. Strip ANSI CSI and OSC escape sequences, and keep only the last redraw of a line a terminal rewrote with carriage returns (progress bars).
2. Collapse runs of three or more newlines to two.
3. Fold runs of identical consecutive lines (repeated stack frames, progress lines) into one line plus a `[… previous line repeated N more times]` note, when that is shorter.
4. Truncate to the budget, keeping the first 30% and the last 70% (so the error at the bottom of a log survives), cutting only on UTF-8 boundaries and leaving a `[… N chars (~T tokens) omitted …]` marker.
Whitespace is never collapsed in tool output.

## Requirements
- `OPT-01`: Optimizer settings must be stored per session, read once per turn, and carried into the turn's sub-agent runs.
- `OPT-02`: With `opt:enabled` false the request contents must be sent unchanged.
- `OPT-03`: The optimizer must work on copies of the request contents, never mutate stored events, and be deterministic so prompt-cache prefixes stay stable between calls.
- `OPT-04`: In the `coding` profile, protected spans must stay byte-for-byte intact and prose may only lose trailing whitespace and filler.
- `OPT-05`: In the `general` profile, prose must be filler-stripped and whitespace-collapsed, JSON prose minified, and code spans protected.
- `OPT-06`: Tool output pruning must follow the tool output rules above and leave exempt tools and keys unchanged.
- `OPT-07`: A panic or error inside the optimizer must be recovered, logged as a warning, and the unmodified contents sent.
- `OPT-08`: Each optimized call must record a `blitz.optimizer.chars_saved` counter (attributes `mode`, `kind` = `prompt` | `tool`) and an `optimizer` event on the turn's span with `opt.enabled`, `opt.mode`, `opt.chars_saved` and `opt.tokens_saved_est`, carrying sizes only, never content.
- `OPT-09`: Settings must be readable and writable over `SessionService.GetSessionOptimizer` / `SetSessionOptimizer`, and with `/optimize [status|on|off|coding|general] [tokens N] [filler on|off]` in both the terminal and the desktop composer, read the same way in each.
- `OPT-10`: Turning the optimizer on (from off) must immediately show the user a warning that it is experimental and may reduce the agent's accuracy, and how to turn it off; showing or adjusting it while already on must not repeat the warning.

## Refinements over the source design
The originating design targeted ADK `Session.State` and an `AfterToolCallback`. Blitz differs deliberately:
- Settings live in Blitz session metadata, because Blitz does not use ADK session state, and JSON-decoded state would yield `float64` where the design asserted `int`.
- Tool output is pruned on the request copy rather than before it is stored, so turning the optimizer off restores full output.
- The budget is in estimated tokens (`opt:max_tool_tokens`) rather than characters (`opt:max_tool_chars`).
- Truncation cuts on UTF-8 boundaries; the design sliced bytes.
- Inline code, `~~~` fences and unclosed fences are protected; the design split only on triple backticks.
- General-mode tool output keeps its whitespace; the design's `strings.Fields` join destroyed code and diffs.
- Filler is matched at every sentence boundary, not just the start of the prompt, and needs whole words and greeting punctuation, so "hide" and "hello world" are not stripped.
- Request contents are copied on write instead of mutated in place.

## Done when
`/optimize on coding` shrinks a noisy shell result in the next request while the session's stored events keep the full output, `/optimize off` restores unchanged requests, the savings counter is exported, and coverage stays at or above the floor.

## Open questions
- Tree-sitter AST condensing of large source reads (needs cgo grammars under hermetic Bazel).
- A real tokenizer per provider for budgets, in place of chars/4.
