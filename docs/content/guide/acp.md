---
title: Agent Client Protocol (ACP)
weight: 48
---

The [Agent Client Protocol (ACP)](https://agentclientprotocol.org) standardizes communication between code editors and AI coding agents over newline-delimited JSON-RPC 2.0. With `blitz acp`, you can drive Blitz from ACP-compatible editors—including **Zed**, **JetBrains**, **Neovim**, and the **ACP Conductor**—while keeping all file modifications, command execution, and permission checks inside Blitz's battle-tested background service (`blitzd`).

Spec: [ACP](../about/specs/spec_069_acp.md).

```mermaid
flowchart LR
  IDE["ACP Client\n(Zed · JetBrains · Neovim · Conductor)"]
  CLI["apps/cli: blitz acp\n(thin stdio subcommand)"]
  SDK["pkg/acp/bridge/v1.go\ncoder/acp-go-sdk v1\n(JSON-RPC 2.0 stdio)"]
  CORE["pkg/acp/bridge: Core\n(Protocol-Agnostic Session, Stream,\nCancel & Permission Router)"]
  RPC["proto/blitz/v1 Connect Clients\n(SessionService · WorkspaceService · ConfigService)"]
  DAEMON["blitzd (Unix Socket)\nOS Sandbox · Checkpoints · Process Table"]

  IDE <-->|"NDJSON JSON-RPC 2.0\n(stdin/stdout)"| CLI
  CLI --> SDK --> CORE --> RPC
  RPC <-->|"Connect/gRPC\n~/.blitz/run/blitz.sock"| DAEMON
```

## Architecture and protocol support

`blitz acp` runs as a lightweight terminal subcommand connecting standard input and output to the running `blitzd` service:

1. **Official ACP v1 Wire Protocol**: Blitz implements ACP v1 (`protocolVersion: 1`, Schema `1.34.1`) backed by `coder/acp-go-sdk`. It handles complete schema validation, cancellation barriers (`$/cancel_request`), ordered notifications, and request budgets.
2. **Forward-Compatible Negotiation**: When an editor connecting via ACP v2 or higher initializes Blitz (`initialize` with `protocolVersion: 2`), Blitz responds with `protocolVersion: 1` per ACP negotiation rules. Clients that support v1 fallback negotiate smoothly without errors.
3. **v2-Ready Bridge Core**: All Blitz daemon logic—session handling, streaming events, slash command advertisement, permission prompts, and model configuration—lives in a protocol-agnostic `bridge.Core` (`pkg/acp/bridge/core.go`). The v1 SDK adapter is isolated, allowing seamless drop-in support for ACP v2 as SDK revisions land.
4. **Architectural Boundary**: In adherence to Blitz's dependency rules, neither `apps/cli` nor `pkg/acp/bridge` imports `pkg/engine` or `pkg/service`. All turns, file operations, and tool runs execute through the daemon's Connect RPCs.

## Editor configuration recipes

Configure your editor to launch `blitz acp` as an external agent server. Ensure `blitz` is installed on your `PATH` (or provide the absolute binary path).

### Zed

Add Blitz to your Zed settings (`~/.config/zed/settings.json`):

```json
{
  "agent_servers": {
    "Blitz": {
      "command": "blitz",
      "args": ["acp"]
    }
  }
}
```

Zed will launch `blitz acp`, negotiate capabilities, and display Blitz in the Zed Agent panel.

### JetBrains

In JetBrains IDEs with the ACP plugin installed, configure Blitz under **Settings / Preferences › Tools › Agent Client Protocol (ACP)**:

- **Name**: `Blitz`
- **Executable**: `blitz` (or `/usr/local/bin/blitz`)
- **Arguments**: `acp`
- **Transport**: `Standard I/O (stdio)`

### Neovim

In Neovim, configure Blitz in your favorite ACP-compatible plugin (such as `avante.nvim` or `codecompanion.nvim`):

#### avante.nvim

```lua
require('avante').setup({
  provider = "acp",
  acp = {
    command = "blitz",
    args = { "acp" },
  },
})
```

#### codecompanion.nvim

```lua
require('codecompanion').setup({
  adapters = {
    acp = function()
      return require('codecompanion.adapters').extend('acp', {
        command = { "blitz", "acp" },
      })
    end,
  },
})
```

### ACP Conductor

To run the ACP conductor or test testbed runs against Blitz:

```sh
npx @agentclientprotocol/conductor --agent "blitz acp"
```

## Capabilities and protocol mapping

Blitz maps ACP events to `blitzd` Connect RPCs:

| ACP Method / Event | Behavior in Blitz | Underlying Connect RPC |
|---|---|---|
| `initialize` | Negotiates protocol version, returns `AgentInfo{Name: "blitz"}`, and advertises capabilities (`LoadSession`, `Image`, `EmbeddedContext`, session management) | `WorkspaceService.GetServiceInfo` |
| `session/new` | Creates a session in the editor's workspace directory (`cwd`), advertises slash commands, modes, and models | `SessionService.NewSession`, `WorkspaceService.ListCommands` |
| `session/load` | Loads an existing session and replays transcript history (`user_message_chunk`, `agent_message_chunk`) | `SessionService.LoadSession` |
| `session/list` | Lists saved sessions for the workspace | `SessionService.ListSessions` |
| `session/set_title` | Renames an existing session | `SessionService.RenameSession` |
| `session/delete` | Deletes a session and associated checkpoints | `SessionService.DeleteSession` |
| `session/prompt` | Maps prompt text, inline images (`AddImage`), and resource blocks into turns with process table tracking (`PR-02`) | `SessionService.RunTurn`, `WorkspaceService.AddImage` |
| `session/cancel` | Stops an active turn immediately and denies pending approvals | `SessionService.StopTurn` |
| `session/set_mode` | Updates permission mode (`default`, `auto`, `plan`, `bypass`) | `WorkspaceService.SetSetting` |
| `session/set_config_option` | Configures target LLM model or reasoning effort (`thought_level`) | `SessionService.SetSessionModel`, `WorkspaceService.SetSetting` |
| `session/update` | Streams messages, reasoning thoughts, tool calls with diffs, plans, and token usage | Mapped from `pb.TurnEvent` stream |
| `session/request_permission` | Prompts editor for tool approvals (`allow_once`, `allow_always`, `reject_once`) | `pb.TurnEvent_ApprovalRequest` → `SessionService.Approve` |
| `elicitation/create` | Bridges clarifying questions (`ask_user_question`) to editor elicitation UI | `pb.TurnEvent_Question` → `SessionService.Answer` |

### Streaming updates

During turn execution, Blitz sends fine-grained `session/update` notifications:
- **`agent_message_chunk`**: Assistant response text as it streams from the model.
- **`agent_thought_chunk`**: Chain-of-thought reasoning steps when reasoning or extended thinking is active.
- **`tool_call` and `tool_call_update`**: Real-time tool invocations with inferred `ToolKind` (`read`, `edit`, `delete`, `search`, `execute`, `fetch`, `think`, `other`), resolved file paths, and unified diffs.
- **`plan`**: Step-by-step task lists when executing complex workflows or plan mode.
- **`available_commands_update`**: Blitz's slash commands (such as `/undo`, `/doctor`, `/review`, or custom commands) exposed as ACP slash commands.
- **`usage_update`**: Input, output, and cached token counts and calculated cost per turn.

## Security, sandboxing, and permissions

Unlike lightweight agent scripts, Blitz does not execute shell commands or file writes inside the editor's process:

```mermaid
flowchart TD
  Client["Editor (Zed / Neovim / JetBrains)"] -->|"session/prompt"| ACP["blitz acp"]
  ACP -->|"Connect/gRPC"| Daemon["blitzd"]
  Daemon --> Sandbox{"Seatbelt / bubblewrap\nOS Sandbox"}
  Sandbox --> Blocked{"Blocked Paths Check\n(.env, id_rsa, cloud keys)"}
  Blocked -- "Blocked" --> Deny["Refuse Access"]
  Blocked -- "Allowed" --> Checkpoint["/undo Checkpoint"]
  Checkpoint --> Execution["Atomic File Write / Sandboxed Shell"]
  Execution --> ApprovalPrompt{"session/request_permission\n(Editor Prompt)"}
  ApprovalPrompt -- "allow_once / allow_always" --> Commit["Apply Execution"]
  ApprovalPrompt -- "reject / error / cancel" --> FailClosed["DECISION_DENY\n(Fail-Closed)"]
```

1. **OS Sandbox Isolation**: All file tools and terminal commands run exclusively inside `blitzd`'s sandbox (Seatbelt on macOS, bubblewrap on Linux). Host environment variables are scrubbed, private keys are protected, and network access follows workspace rules.
2. **Blocked Path Protection**: Protected paths (`.env`, `.git`, SSH keys, cloud credentials) cannot be read or overwritten through ACP sessions.
3. **Atomic Writes and `/undo` Checkpoints**: File edits generate unified diffs and record restorable checkpoints. You can run `/undo` at any point in the editor.
4. **Process Table Tracking (`PR-02`)**: Each ACP turn receives a tracked turn ID (`acp-<hex>`), making active ACP turns visible in `blitz ps` and manageable across desktop and CLI interfaces.
5. **Fail-Closed Permission Model**: When `session/request_permission` is issued to the editor, any error, user cancellation, timeout, or client disconnection triggers `DECISION_DENY`. Unapproved actions never execute on dropped connections.
6. **Graceful Clarifications**: When the model uses `ask_user_question`, Blitz uses `elicitation/create` if the editor advertises support; if unsupported, it fails gracefully without stalling the stream.

## CLI flags and troubleshooting

```sh
# Launch ACP bridge for current directory
blitz acp

# Fallback working directory if client omits cwd
blitz acp --cwd /path/to/project

# Enable diagnostic logging to a dedicated file
blitz acp --log-file ~/.blitz/acp.log

# Verbose logging (written to stderr, never stdout)
blitz acp --verbose

# Run with an isolated private daemon
blitz acp --local
```

### Standard I/O hygiene

ACP communicates over standard input (`stdin`) and standard output (`stdout`) via newline-delimited JSON-RPC frames. Stray bytes, raw logger text, or terminal escape codes on `stdout` will break JSON-RPC framing and cause editors to disconnect.

- Blitz guarantees that **no logs or diagnostic banners are written to stdout**.
- SDK diagnostics and debug logs are sent to `--log-file` if specified, or discarded.
- In `--verbose` mode, diagnostic logs route strictly to `stderr`.
- If an editor fails to connect, test the binary directly:
  ```sh
  echo '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientInfo":{"name":"test","version":"1.0"}}}' | blitz acp
  ```
  The command should output a single line of valid JSON with `"protocolVersion": 1` and `agentInfo.name = "blitz"`.
