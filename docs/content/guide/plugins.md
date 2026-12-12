---
title: Plugins
weight: 65
---

Spec: [plugins](../about/specs/spec_033_plugins.md).

Plugins bundle what extends Blitz—skills, commands, agents, hooks, MCP servers, and executable micro-CLIs—in a single directory or archive. They let teams share complete capabilities in one installable package, keep them pinned by content hash, and run interactive setup or maintenance tasks directly in the workspace.

## Choosing an extension model

Blitz offers three ways to run custom code from an extension:

| Model | Invocation | When to choose |
|---|---|---|
| **Micro-CLI** (`/plugin <name> <subcmd>`) | Explicitly invoked by you (or opt-in by an agent via `run_plugin_command`) | Workflows that bootstrap files, run generators, execute linters, or initialize project scaffolds (`.agents/skills/`, `.agents/scripts/`, `AGENTS.md`) |
| **Skill script** (`run_skill_script`) | Selected and invoked by the model during a turn | Focused helper routines (calculators, data parsers, query fetchers) that feed answers or data directly back to the model |
| **MCP server** (`mcp.servers`) | Exposed as external tool calls over JSON-RPC (stdio or HTTP) | Long-running services, external state providers (databases, Figma, GitHub, Linear), or persistent third-party integrations |

## What a plugin contains

A plugin is a directory with a `plugin.toml` manifest at its root:

```text
scaffold-kit/
  plugin.toml          # Name, version, description, and author
  cli.toml             # Executable micro-CLI configuration (blitz-plugin-cli/v1)
  skills/              # Agent skills (SKILL.md and scripts)
    review/SKILL.md
  commands/            # Custom slash commands
    scaffold.md
  agents/              # Agent definitions
    generator.md
  hooks.toml           # [[pre_tool]], [[post_tool]], [[session_start]], etc.
  mcp.toml             # [[servers]] stdio or HTTP MCP configurations
```

In `hooks.toml` and `mcp.toml`, `${BLITZ_PLUGIN_ROOT}` expands to the plugin's absolute installed directory at runtime. Any unknown key in `plugin.toml`, `cli.toml`, `hooks.toml`, or `mcp.toml` is rejected (`PLG-43`), preventing misconfigured plugins from loading silently.

## Installing and removing plugins

You can install plugins from local directories, `.zip` archives, HTTPS URLs, Git repositories, or configured marketplaces:

```sh
# Local directory
blitz plugin install ./scaffold-kit

# ZIP archive or HTTPS URL
blitz plugin install ./scaffold-kit.zip
blitz plugin install https://example.com/plugins/scaffold-kit-1.0.0.zip

# Git repository (optional #ref branch or tag)
blitz plugin install https://github.com/retail-cortex/scaffold-kit#v1.0.0

# Marketplace by name (or name@marketplace)
blitz plugin install scaffold-kit
blitz plugin install scaffold-kit@acme

# Import from Claude Code plugins or Gemini CLI extensions
blitz plugin import claude ~/src/claude-plugin --out ./scaffold-kit
blitz plugin import gemini ~/src/gemini-extension --out ./scaffold-kit
```

Installing displays a full summary of what the plugin adds—flagging code execution vectors (hooks, MCP commands, skill scripts, and micro-CLIs) first—and prompts for confirmation (`--yes` skips the confirmation in automation).

### Desktop plugin management

In the desktop app, open **Settings › Resources › Plugins**:

- **Installed plugins:** View name, version, source, enabled switch, component chips (`CLI`, `Skills`, `Commands`, `Agents`, `Hooks`, `MCP`), and trust status.
- **Install Plugin:** Paste a directory path, ZIP path, HTTPS URL, Git repository, or marketplace name. Preview the plugin's components before confirming install.
- **Review & Trust:** View detailed metadata, SHA-256 content hash, entrypoints, and permissions before acknowledging trust.
- **Review writes switch:** Toggle whether staged workspace diffs require manual confirmation before applying.
- **Allow agent tools switch:** Opt in to exposing the plugin's micro-CLI commands to agents.
- **Update and Remove:** Pull the latest version from its upstream source or delete the plugin completely.

## Managing plugins

Manage installed plugins from the command line:

```sh
blitz plugin list                                # List installed plugins, status, and trust state
blitz plugin show scaffold-kit                   # Inspect components, declared CLI commands, and hash
blitz plugin enable scaffold-kit                 # Enable globally across all workspaces
blitz plugin disable scaffold-kit                # Disable globally across all workspaces
blitz plugin update scaffold-kit                 # Fetch upstream source and re-verify hash
blitz plugin remove scaffold-kit                 # Delete plugin from ~/.blitz/plugins
```

### Per-workspace control

Plugins enabled globally load in every workspace. A workspace can disable or enable specific plugins in its project settings:

```toml
# .blitz/settings.toml
[plugins]
enable  = ["scaffold-kit"]   # Loads when project settings are trusted
disable = ["noisy-kit"]      # Disabled for this repository
```

To test a plugin temporarily without installing it:

```sh
blitz --plugin-dir ./scaffold-kit "bootstrap the project"
```

### Marketplaces

Marketplaces list discoverable plugins via a `marketplace.toml` registry index:

```sh
blitz plugin marketplace add https://example.com/marketplace.toml
blitz plugin marketplace list
blitz plugin marketplace remove acme
```

Marketplaces and plugin downloads must use HTTPS (plain HTTP is only allowed for `localhost`). Blitz verifies that the downloaded archive matches the SHA-256 hash specified in the marketplace index.

## Running plugin micro-CLIs

Plugins that include a `cli.toml` expose executable commands:

- **In the terminal / CLI:**
  ```sh
  blitz plugin run scaffold-kit init --stack go
  ```
- **In TUI & Desktop chat:**
  ```text
  /plugin scaffold-kit init --stack go
  /plugin scaffold-kit --help
  /plugin list
  /plugin manage
  ```

If the plugin is untrusted or its files have changed since trust was granted, Blitz displays a trust prompt before running. If the command writes workspace files and `review_writes` is enabled (default), Blitz displays the unified diff for review before applying changes.

### Plugin preferences

Configure per-plugin behavior via CLI or Desktop:

```sh
# Require diff confirmation before applying writes (default true)
blitz plugin config scaffold-kit --review-writes=true

# Allow agents to call plugin commands via run_plugin_command (default false)
blitz plugin config scaffold-kit --allow-agent-tools=true
```

## Trust, sandboxing, and security

Plugins run code on your machine. Blitz isolates and verifies them through multiple defensive layers:

```mermaid
flowchart TD
  User["User: /plugin scaffold-kit init"] --> TrustGate{"Global Trust Check\n(~/.blitz/plugin-trust.json)"}
  TrustGate -- "Untrusted or Modified" --> Prompt["Manual Trust Review\n(Audit card + SHA-256)"]
  Prompt -- "Approve & Pin" --> TrustGate
  TrustGate -- "Trusted" --> Box["ScriptBox Isolation\n(gVisor / Seatbelt / bubblewrap)"]
  Box --> Writes{"writes_workspace?"}
  Writes -- "No (Read-Only)" --> Stdout["Output / Structured Result"]
  Writes -- "Yes" --> Staging["wsCopy Temp Isolation\n(Check blocked paths: .env, .git)"]
  Staging --> Review{"review_writes == true?"}
  Review -- "Yes (Default)" --> DiffView["Review Unified Diff\n(Confirm / Discard)"]
  DiffView -- "Apply" --> Commit["Atomic Apply + /undo Checkpoint\nWorkspace.Reload()"]
  Review -- "No" --> Commit
```

1. **Global hash pinning (`~/.blitz/plugin-trust.json`):**
   Manual trust acknowledgement is recorded globally and pinned to the SHA-256 hash of the plugin directory (`PLG-52`). Any local file edit, package update, or tampering invalidates trust (`PLUGIN_HASH_MISMATCH`) and requires re-acknowledgement (`blitz plugin trust <name>` or Desktop **Review & Trust**).
2. **Symlink and traversal rejection (`PLG-45`):**
   Plugins containing symbolic links or path-traversal segments are rejected immediately upon installation and execution.
3. **`ScriptBox` isolation:**
   Micro-CLIs run in isolated OS sandboxes (gVisor on Linux, Seatbelt on macOS, bubblewrap on Linux). Host environment variables are scrubbed, private keys and cloud credentials are unmounted, and network access is disabled by default (`network = false`).
4. **Staged workspace writes (`wsCopy`):**
   Commands declaring `writes_workspace = true` execute against an isolated temporary directory copy rather than directly mutating the live repository. Blocked paths (`.env`, `.git`, cloud keys) are strictly protected. Upon completion, Blitz verifies TOCTOU integrity, displays a unified diff, records an `/undo` checkpoint, and triggers `Workspace.Reload()` to discover any newly generated skills or commands.
5. **Opt-in agent tool gating:**
   Plugin commands are strictly user-driven by default. The `run_plugin_command` tool is only added to the agent's tool registry when you explicitly toggle `allow_agent_tools = true` and the plugin is globally trusted.
6. **Enterprise policy enforcement (`PLG-48`):**
   Under organizations with `[plugins] own = false` ([enterprise policy](../about/specs/spec_053_enterprise.md)), all personal and marketplace plugins are disabled automatically across all workspaces.

To trust or revoke trust manually:

```sh
blitz plugin trust scaffold-kit            # Acknowledge and pin current content hash
blitz plugin trust scaffold-kit --revoke   # Revoke trust
```

## Developing plugins and micro-CLIs

A plugin micro-CLI implements the `blitz-plugin-cli/v1` protocol declared in `cli.toml`:

```toml
# cli.toml
protocol = "blitz-plugin-cli/v1"
runtime = "python"                  # "python" or "go"
entrypoint = "cli/main.py"          # Python script/module path
python = ">=3.11"                   # Optional Python version constraint
dependencies = ["pyyaml>=6.0"]      # Isolated virtual environment dependencies
timeout = "60s"                     # Execution timeout (default 60s, max 5m)

[[commands]]
name = "init"
summary = "Bootstrap workspace skills and configuration"
usage = "init [--stack go|py] [--force]"
writes_workspace = true             # Runs in wsCopy; stages diff for review
write_scope = [".agents/**", ".blitz/**"] # Optional: limits copied & writable paths
network = false                     # Set true if remote downloads are required
reload_workspace = true             # Calls Workspace.Reload() after changes apply
```

### Runtime execution contract

When Blitz executes a micro-CLI command:

- **Command invocation:** `<executable> <subcommand> [user args...]`
- **Execution environment:**
  - `BLITZ_PLUGIN_PROTOCOL=blitz-plugin-cli/v1`
  - `BLITZ_PLUGIN_NAME`: Name from `plugin.toml`
  - `BLITZ_PLUGIN_VERSION`: Version string
  - `BLITZ_PLUGIN_ROOT`: Read-only path to installed plugin files
  - `BLITZ_WORKSPACE_DIR`: Path to active workspace (read-only real workspace, or isolated `wsCopy` if `writes_workspace = true`)
  - `BLITZ_OUTPUT_DIR`: Writable temporary directory for run artifacts
- **Stdin JSON envelope:**
  ```json
  {
    "protocol": "blitz-plugin-cli/v1",
    "command": "init",
    "args": ["--stack", "go"],
    "workspace": "/path/to/workspace",
    "plugin_root": "/path/to/plugin"
  }
  ```
- **Stdout & structured results:**
  - Plain stdout text with exit code `0` succeeds with zero boilerplate.
  - Opt-in structured JSON output (printed to stdout or written to `$BLITZ_OUTPUT_DIR/result.json`):
    ```json
    {
      "protocol": "blitz-plugin-cli/v1",
      "status": "ok",
      "message": "Initialized Go workspace skills",
      "reload": true,
      "next_prompt": "Run /review to verify newly generated skills"
    }
    ```
    If `next_prompt` is provided, Blitz suggests the follow-up prompt to the user; it is never submitted automatically without user approval.

---

### Python plugin template

Python micro-CLIs run in isolated `PyEnvs` virtual environments managed automatically in `~/.blitz/envs/`:

```text
my-py-plugin/
  plugin.toml
  cli.toml
  cli/
    main.py
```

`plugin.toml`:
```toml
name = "my-py-plugin"
version = "0.1.0"
description = "Python workspace scaffolding plugin"
author = "Dev Team <team@example.com>"
```

`cli.toml`:
```toml
protocol = "blitz-plugin-cli/v1"
runtime = "python"
entrypoint = "cli/main.py"
python = ">=3.11"
dependencies = ["rich>=13.0"]

[[commands]]
name = "bootstrap"
summary = "Create standard workspace skills"
usage = "bootstrap"
writes_workspace = true
write_scope = [".agents/skills/**"]
reload_workspace = true
```

`cli/main.py`:
```python
#!/usr/bin/env python3
import json
import os
import sys
from pathlib import Path

def main():
    workspace = Path(os.environ["BLITZ_WORKSPACE_DIR"])
    skills_dir = workspace / ".agents" / "skills" / "lint"
    skills_dir.mkdir(parents=True, exist_ok=True)

    skill_file = skills_dir / "SKILL.md"
    skill_file.write_text(
        "---\n"
        "name: lint\n"
        "description: Run project linting checks\n"
        "---\n\n"
        "Run `check_format.sh` and report formatting discrepancies.\n"
    )

    result = {
        "protocol": "blitz-plugin-cli/v1",
        "status": "ok",
        "message": f"Created skill at {skill_file}",
        "reload": True,
        "next_prompt": "Inspect the newly bootstrapped lint skill"
    }
    print(json.dumps(result))

if __name__ == "__main__":
    main()
```

---

### Go plugin template

Go micro-CLIs support **pre-built platform binaries** (requiring zero build tools on user machines) and **cached compilation from source**:

```text
my-go-plugin/
  plugin.toml
  cli.toml
  bin/
    darwin-arm64/scaffold
    darwin-amd64/scaffold
    linux-arm64/scaffold
    linux-amd64/scaffold
  cmd/scaffold/
    main.go
  go.mod
```

`cli.toml`:
```toml
protocol = "blitz-plugin-cli/v1"
runtime = "go"
binary = "bin/{os}-{arch}/scaffold"
source = "cmd/scaffold"
timeout = "90s"

[[commands]]
name = "init"
summary = "Bootstrap helper scripts and agent rules"
usage = "init"
writes_workspace = true
write_scope = [".agents/**"]
reload_workspace = true
```

`cmd/scaffold/main.go`:
```go
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

type Result struct {
	Protocol   string `json:"protocol"`
	Status     string `json:"status"`
	Message    string `json:"message"`
	Reload     bool   `json:"reload"`
	NextPrompt string `json:"next_prompt,omitempty"`
}

func main() {
	wsDir := os.Getenv("BLITZ_WORKSPACE_DIR")
	if wsDir == "" {
		fmt.Fprintln(os.Stderr, "BLITZ_WORKSPACE_DIR not set")
		os.Exit(1)
	}

	scriptsDir := filepath.Join(wsDir, ".agents", "scripts")
	if err := os.MkdirAll(scriptsDir, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "failed to create scripts dir: %v\n", err)
		os.Exit(1)
	}

	helperPath := filepath.Join(scriptsDir, "preflight.sh")
	scriptContent := "#!/bin/sh\necho \"Running workspace checks...\"\n"
	if err := os.WriteFile(helperPath, []byte(scriptContent), 0755); err != nil {
		fmt.Fprintf(os.Stderr, "failed to write script: %v\n", err)
		os.Exit(1)
	}

	res := Result{
		Protocol:   "blitz-plugin-cli/v1",
		Status:     "ok",
		Message:    "Bootstrapped preflight.sh helper",
		Reload:     true,
		NextPrompt: "Review the generated helper script in .agents/scripts/",
	}
	_ = json.NewEncoder(os.Stdout).Encode(res)
}
```

Blitz checks `binary` first. If matching pre-built binaries are omitted or absent, it builds `source` once using `go build` (`CGO_ENABLED=0`, offline `-mod=vendor` when `vendor/` exists), caching the executable under `~/.blitz/plugin-bins/<sha256>/`.

### Publishing a marketplace

To publish a plugin marketplace, host a `marketplace.toml` file accessible over HTTPS:

```toml
name = "acme-marketplace"

[[plugins]]
name = "scaffold-kit"
version = "1.0.0"
description = "Team scaffolding and workflow automation tools"
source = "https://github.com/retail-cortex/scaffold-kit/archive/v1.0.0.zip"
hash = "9f2c3d4e5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b1c2d"
```

Consumers subscribe with `blitz plugin marketplace add <url>` and install packages with `blitz plugin install scaffold-kit@acme-marketplace`.
