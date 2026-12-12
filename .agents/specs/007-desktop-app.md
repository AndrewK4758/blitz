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
- `DESK-03`: Proposed file modifications must be presented in a dedicated side-by-side or unified visual diff view with granular review controls, supporting `session`, `uncommitted`, `branch` (vs. base ref), and recent `commits` diff scopes, `Mod+F` diff search, and multi-file inline review comment chips attached to the composer.
- `DESK-04`: Approval gates for file edits and shell commands must display contextual command details and risk assessments before confirmation.
- `DESK-05`: The chat interface must support task progress tracking, tool execution inspection, and reasoning trace inspection.
- `DESK-06`: The application must gracefully detect if `blitzd` is absent and start or manage the local service instance transparently.
- `DESK-07`: **Worktree Threads & Parallel Chats**: One-click isolated git worktree creation (`<repo>/.blitz/worktrees/<name>` on branch `blitz/<name>`) from the Desktop chat header, parallel turn execution across worktree sessions, and lifecycle settle/merge/remove actions.
- `DESK-08`: **Composer Queue, Steer, Stash, Cite & Inline Rewind**: Mid-turn follow-up queue (reorder, edit, promote to immediate steer), `Cmd/Ctrl+S` draft/attachment stash, assistant text selection citation chips, and first-class inline rewind mode selection (`both`, `conversation`, `code`).
- `DESK-09`: **Pull Request & CI Watch Integration**: PR creation/status in the Changes/Git toolbar, `#` PR/issue composer autocomplete chips, and opt-in `Watch PR` background polling that wakes the thread on CI check failures or review comments.
- `DESK-10`: **Thread Lifecycle & Sidebar Grouping**: Grouping threads into `Pinned`, `Working`, `Active`, `Snoozed`, and `Settled`, plus project-less scratch threads promotable to a workspace.
- `DESK-11`: **Built-In Browser Element Picker, Annotations & Cookie Import**: Click-to-pick DOM element selector/HTML capture, screenshot region annotation, and local browser cookie import into preview profiles.
- `DESK-12`: **Plugin Management Settings & `/plugin` Execution UX**: Provide **Settings › Resources › Plugins** for installing, updating, removing, enabling/disabling, managing marketplaces, trusting/revoking plugins globally, and toggling `review_writes` (default ON) and `allow_agent_tools` (default OFF), plus `/plugin <name> [subcmd] [args...]` autocomplete, manual trust modal, and staged diff review modal in the conversation view.

## Done when
The Electron desktop application launches on supported platforms, connects to `blitzd`, loads workspace files, renders diffs, and conducts full agent turns with visual approvals.

## Open questions
- Wayland fractional scaling and hardware acceleration workarounds on specific Linux graphics configurations.
