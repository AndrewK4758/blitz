---
title: "069 · Agent Client Protocol (ACP)"
weight: 69
---

*Agent Client Protocol (`blitz acp`) stdio server bridging newline-delimited JSON-RPC 2.0 to `blitzd` over Connect/gRPC (`spec_069_acp`)*

| | |
|---|---|
| Status | **Implemented** (v1.5.0): thin `blitz acp` stdio subcommand (`apps/cli/acp.go`), `coder/acp-go-sdk` v1 wire adapter and forward-compatible version negotiation (`pkg/acp/bridge/v1.go`), protocol-agnostic bridge core ready for ACP v2 (`pkg/acp/bridge/core.go`), fail-closed permissions (`Approve`), question elicitation (`Answer`), and process table turn tracking (`PR-02`). |
| Source | `apps/cli/acp.go`, `apps/cli/main.go`, `apps/cli/helpgroups.go`, `pkg/acp/bridge/core.go`, `pkg/acp/bridge/v1.go`, `pkg/acp/bridge/turn.go`, `pkg/acp/bridge/sessions.go`, `pkg/acp/bridge/serve.go`, `pkg/acp/bridge/workgroup.go`, `proto/blitz/v1/session.proto`, `proto/blitz/v1/workspace.proto`, `proto/blitz/v1/config.proto` |
| Tests | `pkg/acp/bridge/bridge_test.go`, `apps/cli/acp_test.go` |
| Depends on | [spec_020_cli](spec_020_cli.md) (`blitz` CLI command tree and conventions), [spec_021_service](spec_021_service.md) (`blitzd` socket Connect API), [spec_005_approvals](spec_005_approvals.md) (fail-closed approval gate), [spec_006_filetools](spec_006_filetools.md) (file sandbox, blocked paths, checkpoints and `/undo`), [spec_007_shell](spec_007_shell.md) (OS sandbox, process guard), [spec_052_processes](spec_052_processes.md) (`PR-02` process table tracking) |

## 1. Purpose

The Agent Client Protocol (ACP) standardizes two-way communication between code editors (such as Zed, JetBrains, Neovim, VS Code extensions, and the ACP conductor) and AI coding agents over newline-delimited JSON-RPC 2.0. This specification defines Blitz's ACP agent server implementation, delivered via `blitz acp`.

Blitz attaches cleanly to ACP clients without duplicating engine internals or compromising architectural boundaries: `blitz acp` acts as a thin stdio bridge to the local `blitzd` background daemon, routing all file operations, shell executions, permission gates, and process lifecycles through Blitz's battle-tested OS sandbox and approval broker.

```mermaid
flowchart LR
  IDE["ACP Client\n(Zed · JetBrains · Neovim · Conductor)"]
  CLI["apps/cli: blitz acp\n(thin stdio subcommand)"]
  SDK["pkg/acp/bridge/v1.go\ncoder/acp-go-sdk\n(NewAgentSideConnection)"]
  CORE["pkg/acp/bridge: Core\n(Protocol-Agnostic Session, Stream,\nCancel & Permission Router)"]
  RPC["proto/blitz/v1 Connect Clients\n(SessionService · WorkspaceService · ConfigService)"]
  DAEMON["blitzd (Unix Socket)\nOS Sandbox · Checkpoints · Process Table"]

  IDE <-->|"NDJSON JSON-RPC 2.0\n(stdin/stdout)"| CLI
  CLI --> SDK --> CORE --> RPC
  RPC <-->|"Connect/gRPC\n~/.blitz/run/blitz.sock"| DAEMON
```

## 2. Requirements

- **ACP-01** **Thin stdio CLI subcommand (`blitz acp`).**
  - Exposed via `blitz acp` in `apps/cli/acp.go` and registered in the `"run"` help group (`CLI-08`).
  - Communicates over `stdin` and `stdout` using newline-delimited JSON-RPC 2.0.
  - Connects to `blitzd` via existing Connect/gRPC client bindings (`SessionServiceClient`, `WorkspaceServiceClient`, `ConfigServiceClient`).
  - **Architectural Boundary**: Neither `apps/cli` nor `pkg/acp/bridge` may import `pkg/engine` or `pkg/service`. All turns, file operations, and tool executions run exclusively inside `blitzd`.

- **ACP-02** **Wire adapter and v2-ready bridge core.**
  - Implements ACP v1 (`protocolVersion: 1`, Schema `1.34.1`) backed by `coder/acp-go-sdk` (`pkg/acp/bridge/v1.go`).
  - **Forward-Compatible Version Negotiation**: When a client sends `initialize` requesting `protocolVersion >= 2`, Blitz responds with `protocolVersion: 1` per ACP negotiation rules, enabling seamless connection for v2 clients supporting v1 fallback.
  - Advertises `AgentInfo{Name: "blitz", Version: ...}` and `AgentCapabilities` (`LoadSession: true`, `Image: true`, `EmbeddedContext: true`, session list/title/delete capabilities).
  - All core session routing, stream event conversion, cancellation, permission handling, and configuration bridging reside in a protocol-agnostic core (`pkg/acp/bridge/core.go`), isolating the v1 SDK wire adapter and ensuring trivial drop-in replacement when an ACP v2 SDK becomes available.

- **ACP-03** **Session lifecycle.**
  - `session/new`: Creates a session for the target workspace `cwd` (falling back to the `--cwd` flag or process working directory) via `SessionService.NewSession`. Returns `sessionId`, `modes`, `models`, and `configOptions` (`mode`, `model`, `thought_level`), and emits an initial `available_commands_update` notification advertising Blitz's slash commands.
  - `session/load`: Loads an existing session via `SessionService.LoadSession`. Replays transcript history (`user_message_chunk` and `agent_message_chunk`), emits available commands, and returns active modes and options.
  - `session/list`: Lists persisted sessions for `cwd` (or all workspaces) via `SessionService.ListSessions`.
  - `session/set_title`: Renames a session via `SessionService.RenameSession`.
  - `session/delete`: Deletes a session and associated checkpoints via `SessionService.DeleteSession`.

- **ACP-04** **Prompt execution and cancellation.**
  - `session/prompt`: Accepts ACP `ContentBlock`s:
    - Text blocks map directly to prompt text.
    - Inline base64 image blocks upload via `WorkspaceService.AddImage` and attach as image references (`spec_011_images`).
    - `resource` and `resource_link` blocks map to `ContextBlock` entries prepended to turn context.
  - Allocates an ACP turn ID (`acp-<hex>`) tracked in the `blitzd` process table (`PR-02`) so active turns are visible and manageable across CLI, TUI, and desktop.
  - Streams outbound events and completes with a normalized `stopReason` (`end_turn`, `cancelled`, `max_tokens`, `max_turn_requests`, `refusal`).
  - `session/cancel`: Cancels an in-flight turn via `SessionService.StopTurn` (`stopReason: "cancelled"`) and promptly denies any pending approval requests.

- **ACP-05** **Streaming notifications (`session/update`).**
  - Translates `proto.TurnEvent` streams into ACP `session/update` notifications in real-time:
    - `agent_message_chunk`: Streaming markdown text responses.
    - `agent_thought_chunk`: Streaming model reasoning and chain-of-thought blocks.
    - `tool_call` & `tool_call_update`: Emits tool invocations with inferred `ToolKind` (`read`, `edit`, `delete`, `search`, `execute`, `fetch`, `think`, `other`), resolved file locations, and unified diffs.
    - `plan`: Task lists and plan mode steps.
    - `available_commands_update`: Dynamically available slash commands.
    - `usage_update`: Turn and cumulative input/output/cached token counts and costs.

- **ACP-06** **Fail-closed permissions and OS-sandboxed execution.**
  - `session/request_permission`: Bridges `pb.TurnEvent_ApprovalRequest` to client permission prompts (`allow_once`, `allow_always`, `reject_once`).
  - **Strict Fail-Closed Invariant**: Any error, client cancellation, or connection disconnect defaults immediately to `DECISION_DENY`. Turns never stall indefinitely or execute unapproved actions on transport failures.
  - `elicitation/create`: Bridges `pb.TurnEvent_Question` (`ask_user_question`) to client elicitation dialogs when the client advertises capability; falls back gracefully when unsupported.
  - **Sandbox Invariant**: All file modifications and shell commands execute inside `blitzd`'s OS sandbox (Seatbelt on macOS, bubblewrap on Linux). Blocked-path protections (`.env`, private keys), atomic file writes, and `/undo` checkpoints are fully preserved. Client-side filesystem and terminal execution APIs are neither required nor permitted.

- **ACP-07** **Modes and configuration options.**
  - `session/set_mode`: Maps client mode selections (`default`, `auto`, `plan`, `bypass`) to workspace permission modes via `WorkspaceService.SetSetting("permission_mode", ...)` and emits `current_mode_update`.
  - `session/set_config_option`: Updates session configuration:
    - `mode`: Permission mode.
    - `model`: Target LLM model selection via `SessionService.SetSessionModel`.
    - `thought_level`: Reasoning effort level (`low`, `medium`, `high`, `max`) via `WorkspaceService.SetSetting("effort", ...)`.
    - Emits `config_option_update` on successful updates.

- **ACP-08** **Stdout hygiene and concurrency safety.**
  - **Framing Hygiene**: Raw diagnostic output, banners, progress bars, and unhandled errors must never be written to `os.Stdout`. Diagnostic logs route exclusively to `--log-file` or `os.Stderr` (when `--verbose` is enabled).
  - **Panic Recovery**: Concurrency across JSON-RPC readers, writer channels, and background permission handlers must run on safe `workGroup` primitives that recover panics, log stack traces to diagnostics, and shut down cleanly without leaking goroutines.
