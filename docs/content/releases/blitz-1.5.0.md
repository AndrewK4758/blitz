---
title: Blitz 1.5.0
weight: 1
---

Blitz 1.5.0 delivers **parallel git worktree threads and multi-chat**, **executable plugin micro-CLIs**, **Agent Client Protocol (`blitz acp`) server support**, **mid-turn prompt queueing and steering**, **PR & branch-diff review workflows**, **DOM region annotations and cookie import**, a **historical usage view**, and a **`blitzd` `/mcp` endpoint**.

### Get started

1. Update Blitz. It updates itself, or run `sudo apt upgrade` or `brew upgrade --cask blitz`, or download it from the [GitHub release](https://github.com/retail-cortex/blitz/releases/tag/v1.5.0).
2. Restart the Blitz service when prompted so the updated daemon, sandbox, and desktop runtime take effect.
3. Try a new workflow:
   - Start an isolated branch thread from the Desktop workspace picker or with `blitz thread start --worktree`.
   - Install or inspect a plugin in **Settings → Resources → Plugins**, or run one via `/plugin <name> <subcmd>` or `blitz plugin run <name>`.
   - Connect an external ACP editor or orchestrator to `blitz acp` over stdio.

### What's new & better

- **Worktree threads & parallel multi-chat (`SRV-08`).** Run multiple concurrent conversations in the same repository without stepping on each other's working trees:
  - **Git worktrees per thread.** Desktop threads can be created in isolated `git worktree` checkouts (or switched back to the main checkout), with worktree lifecycle tracking, branch/base comparison, and cleanup.
  - **Parallel execution & process isolation.** Multiple chat sessions run concurrently in `blitzd`, with background and terminal processes tracked per thread and cleaned up cleanly on thread close or worktree teardown.
  - **CLI thread driving (`blitz thread`).** Added `blitz thread start`, `send`, `show`, and `list` (with `--worktree`, `--worktree-name`, `--worktree-ref`, and `--json`) to script and inspect daemon threads from the terminal.
- **Core IDE loop: queueing, stashing, review & GitHub PRs.**
  - **Mid-turn queue & steer-next.** Queue follow-up prompts while a turn is running, reorder or pop stashed drafts, and send steering messages without losing context.
  - **Review & diff search.** Search inside diffs on the **Changes** panel, compare branch-vs-base or individual commit scopes, and inspect changes alongside active threads.
  - **GitHub PR creation & check status.** Create or inspect pull requests directly from **Changes**, resolve PR `@`-mentions, and watch CI check status updates from `blitzd`.
  - **Sidebar thread lifecycle & scratch threads.** Pin, rename, archive, and delete threads, and start lightweight scratch threads that stay uncluttered until promoted or cleared.
- **Executable plugin micro-CLIs (`PLG-50`–`PLG-55`, `CLI-07`).** Extend Blitz globally with sandboxed Python or Go command-line bundles declared via `cli.toml`:
  - **Run everywhere.** Invoke trusted plugins with `/plugin <name> <subcmd> [args]` in Desktop and the TUI, or `blitz plugin run <name> [subcmd] [args...]` from the CLI.
  - **Global hash-pinned trust & write review.** Plugins and trust pins (`blitz plugin trust`, `blitz plugin config`) live globally, require explicit review when manifest/entrypoint hashes change, support per-plugin write-review prompts (`review_writes`), and keep agent tool exposure opt-in (`expose_to_agent`).
  - **Settings → Resources → Plugins.** Dedicated management UI for marketplaces, plugin installation/updates/removal, trust verification, runtime settings, and micro-CLI permissions, documented in the new [Plugins guide](../guide/plugins.md).
- **Agent Client Protocol (`blitz acp`) (`ACP-01`–`ACP-08`, `CLI-08`).** Expose Blitz as a standard ACP agent over newline-delimited JSON-RPC 2.0 on stdin/stdout:
  - **Sandboxed daemon bridge.** Powered by `github.com/coder/acp-go-sdk` and a protocol-agnostic bridge in `pkg/acp/bridge`, routing all session lifecycle, prompt streaming, cancellation, permissions, and file/terminal operations through `blitzd`'s OS sandbox.
  - **Clean stdio framing.** `blitz acp` supports `--cwd`, `--log-file`, `--verbose`, and `--local` while keeping `stdout` strictly reserved for JSON-RPC frames. See the new [ACP guide](../guide/acp.md).
- **Built-in browser picker, cookie import, `/mcp` & historical usage.**
  - **DOM region annotator & cookie import.** Select and annotate regions in the Desktop web preview to attach visual context to prompts, and import cookies from Chrome, Firefox, or Safari into workspace browser profiles.
  - **`blitzd` `/mcp` endpoint.** Connect external MCP clients to the running daemon over HTTP/SSE.
  - **Historical usage drawer.** Inspect aggregated historical token usage, cache hits, and costs across sessions from the Desktop status bar.

### Hardening & quality

- **Work-group lifecycle & process safety.** Attached daemon, ACP, and tool goroutines to explicit `workGroup` lifecycles with deterministic shutdown and leak tests.
- **Security & sandbox isolation.** Enforced `GOWORK=off` for Go plugin builds, validated plugin and browser cookie paths, added nil-pointer guards across RPC and tool boundaries, and verified real Linux `bubblewrap` sandbox enforcement (`TestOSSandboxEnforcement`) and packaging (`deb`, `pacman`, `snap`, and Linux tarball) via Colima alongside macOS.
- **Test coverage.** Expanded unit and integration suites across Go (`94.07%` combined line coverage) and Desktop React/TypeScript components.

### Good to know

- Executable plugin micro-CLIs run inside Blitz's OS sandbox by default and remain hidden from model tool calls unless **Expose to agent** (`expose_to_agent`) is explicitly enabled for that plugin.
- `blitz acp` keeps all filesystem and shell execution inside `blitzd`'s sandbox rather than delegating unguarded host execution to external ACP clients.
