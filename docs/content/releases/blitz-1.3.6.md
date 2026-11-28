---
title: Blitz 1.3.6
weight: 1
---

Blitz 1.3.6 adds support for external agent runners via Agent Client Protocol (Google Antigravity and Claude Code ACP), introduces an intelligent change detector for Blitz service restarts, and optimizes file scanning across large repositories.

### Get started

1. Update Blitz. It updates itself, or run `sudo apt upgrade` or `brew upgrade --cask blitz`, or download it from the [GitHub release](https://github.com/retail-cortex/blitz/releases/tag/v1.3.6).
2. Restart the Blitz service when prompted so the updated runtime and protocol adapters take effect.
3. Configure Google Antigravity or Claude Code ACP under **Settings › Providers** to use external subscription-backed agent runtimes.

### What's better

- **Google Antigravity and Claude Code via ACP.** Blitz now supports external ACP runners through `pkg/acp`, enabling seamless integration with Google Antigravity (`agy acp`) and Claude Code (`claude acp`). Blitz exposes host tools to external runners via an embedded lightweight IDE MCP server on a local loopback port, maintaining full persona and system prompt fidelity.
- **Intelligent settings change detector.** Closing Settings now only prompts to restart the Blitz service when changes actually require a daemon restart (global resource connectors, MCP servers, or service daemon logging/worker infrastructure). Hot-reloaded settings—including model selections, API keys, provider credentials, permissions, personality, voice, and appearance—apply immediately in memory without interrupting your workflow or prompting for unnecessary restarts.
- **Faster workspace file scanning.** Workspace file searches, indexing, and grep scanning automatically ignore build artifacts and dependency trees (such as `bazel-*`, `node_modules`, `.venv`, and cache directories), keeping file searches responsive in large monorepos.
- **Hardened embedded MCP Toolbox concurrency.** Embedded database connectors and MCP Toolbox initializations are protected against race conditions during concurrent server startups.

### Good to know

- Existing database connectors and MCP servers continue to operate without reconfiguration.
- When configuring Antigravity or Claude ACP, ensure the respective CLI binary (`agy` or `claude`) is accessible on your system PATH or specify its path in Settings.
