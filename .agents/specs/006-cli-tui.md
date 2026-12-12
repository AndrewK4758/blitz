# 006. CLI and Terminal Interface

Status: draft
Depends on: 001-overview.md, 002-monorepo-toolchain.md, 003-security-sandboxing.md, 004-engine-core.md

## Context
The `blitz` executable provides both an interactive terminal REPL and a non-interactive command-line interface. It is optimized for speed, minimal resource footprint, and scriptability in developer terminal environments.

## Goals
- Deliver fast, responsive interactive terminal sessions.
- Provide scriptable one-shot prompt execution for CI and shell pipelines.
- Render diffs and approvals clearly in the terminal.

## Non-goals
- Re-implementing a graphical IDE within terminal curses.
- Embedding `pkg/engine` directly in the CLI binary; all workspace turns execute through `blitzd` (shared daemon or ephemeral `--local` instance).

## Requirements
- `CLI-01`: Cold startup latency of `blitz` must not exceed 50 milliseconds (target ~20 ms).
- `CLI-02`: Interactive REPL mode must support multi-line prompt editing, history search, and slash commands (including `/undo`, `/help`, `/model`, `/doctor`, `/optimize`).
- `CLI-03`: Single-argument or piped invocations (e.g. `blitz "query"`) must execute non-interactively and exit with distinct exit codes reflecting completion, error, or budget exhaustion.
- `CLI-04`: Scriptable output must support raw JSON and streaming line-delimited JSON formats with `--output-format json|stream-json` (and `--input-format stream-json`), plus `--json` on inspection subcommands.
- `CLI-05`: File modifications must display colored unified diffs in the terminal prior to prompting for developer approval.
- `CLI-06`: Diagnostic checks via `blitz doctor` must verify environment configuration, API keys, and sandbox functionality.
- `CLI-07`: **Plugin Micro-CLIs (`/plugin` & `blitz plugin run|trust|config`)**: The CLI and TUI must support running executable plugin micro-CLIs (Python and Go) via `/plugin <name> [subcmd] [args...]` and `blitz plugin run`, enforcing global hash-pinned trust acknowledgement and staged diff confirmation before writing workspace files.
- `CLI-08`: **Agent Client Protocol (`blitz acp`)**: Provide a thin `blitz acp` stdio subcommand bridging newline-delimited JSON-RPC 2.0 ACP clients (via `coder/acp-go-sdk` v1 with a protocol-agnostic `pkg/acp/bridge` core ready for ACP v2) to `blitzd` over Connect/gRPC without importing `pkg/engine` (`spec_069_acp`).

## Done when
The `blitz` CLI starts within performance thresholds, executes interactive turns with diff renderings, and provides parseable JSON output in non-interactive pipeline runs.

## Open questions
- Windows terminal ANSI color and pty emulation nuances across legacy conhost and modern Windows Terminal.
