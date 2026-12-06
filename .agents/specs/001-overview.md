# 001. Overview

Status: draft
Kind: software
Depends on: none

## Context
Blitz is a zero-gimmick, high-performance Go coding agent designed for software developers and engineering teams. It reads developer workspaces, executes changes, verifies results, and gets out of the way without conversational filler. The system delivers unified agent functionality across three interfaces—a command-line interface (`blitz`), a persistent background daemon (`blitzd`), and an Electron desktop application—sharing a common core engine.

## Goals
- Provide sub-second CLI startup and low memory footprint for terminal workflows.
- Enforce strict security via OS sandboxing and interactive approval gates.
- Maintain high code reliability with table-driven tests and a strict CI coverage floor.
- Support multiple model providers seamlessly (Gemini, Vertex AI, Claude, OpenAI-compatible, Azure OpenAI, AWS Bedrock, Ollama, and ACP agent runners).

## Non-goals
- Unbounded conversational filler when a direct engineering action or answer is requested.
- Unsandboxed, auto-approving command execution by default.
- Distributed multi-tenant cloud hosting of the local per-user execution daemon.

## Requirements
- `OVER-01`: The CLI binary must start in approximately 20 milliseconds and idle at approximately 40 megabytes of memory.
- `OVER-02`: All command execution must be isolated by OS sandboxing by default (Bubblewrap on Linux, Seatbelt on macOS).
- `OVER-03`: Model provider API keys must be securely stored in the local OS keychain (or encrypted fallback when unavailable) rather than plaintext configuration files.
- `OVER-04`: Test suite execution must enforce a coverage floor of at least 94% in CI (`tools/coverage/floor.txt`).
- `OVER-05`: The build and release system must produce reproducible, cross-platform binaries for macOS (`darwin_arm64`, `darwin_amd64`), Linux (`linux_amd64`, `linux_arm64`), and Windows (`windows_amd64`).
- `OVER-06`: The core engine must support model routing across Google Gemini (and Vertex AI), Anthropic Claude, OpenAI-compatible APIs (and Azure OpenAI), AWS Bedrock, local Ollama instances, and ACP agent runners.

## Done when
The system builds across supported platforms, executes interactive and non-interactive developer workflows within target performance bounds, and passes test coverage gates at ≥94%.

## Open questions
- Minimum memory footprints for the Electron desktop environment across diverse desktop window managers.
- Long-term Windows native sandboxing parity against macOS Seatbelt and Linux Bubblewrap.
