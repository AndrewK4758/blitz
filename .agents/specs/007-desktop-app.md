# 007. Desktop Application

Status: draft
Depends on: 001-overview.md, 002-monorepo-toolchain.md, 003-security-sandboxing.md, 004-engine-core.md, 005-service-daemon.md

## Context
The Blitz desktop application provides a graphical IDE-like experience built with Electron and React. It interfaces with `blitzd` to display workspaces, file trees, interactive agent conversations, file diffs, and approval prompts in a structured visual layout.

## Goals
- Provide an integrated visual environment combining workspace navigation, code editing, and agent collaboration.
- Render visual diff reviews and interactive approval gates.
- Communicate with the local `blitzd` service or embedded service instance seamlessly.

## Non-goals
- Operating as a standalone cloud web editor disconnected from the local filesystem.
- Bundling heavy third-party plugins that bypass sandbox constraints.

## Requirements
- `DESK-01`: The application must package and run across macOS (`dmg`), Linux (`deb`, `pkg.tar.zst`), and Windows (`zip`).
- `DESK-02`: The workspace view must display the file explorer tree, open file editor tabs, and syntax highlighting.
- `DESK-03`: Proposed file modifications must be presented in a dedicated side-by-side or unified visual diff view with granular review controls.
- `DESK-04`: Approval gates for file edits and shell commands must display contextual command details and risk assessments before confirmation.
- `DESK-05`: The chat interface must support task progress tracking, tool execution inspection, and reasoning trace inspection.
- `DESK-06`: The application must gracefully detect if `blitzd` is absent and start or manage the local service instance transparently.

## Done when
The Electron desktop application launches on supported platforms, connects to `blitzd`, loads workspace files, renders diffs, and conducts full agent turns with visual approvals.

## Open questions
- Wayland fractional scaling and hardware acceleration workarounds on specific Linux graphics configurations.
