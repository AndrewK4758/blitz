# Blitz Specifications

Blitz is a zero-gimmick, high-performance Go coding agent (kind: software) comprising a fast CLI, a local background daemon, and an Electron desktop IDE.

## Index

- [001-overview.md](001-overview.md) — Purpose, target audience, performance targets, execution isolation, and shared project quality gates.
- [002-monorepo-toolchain.md](002-monorepo-toolchain.md) — Bazel build system, workspace structure, dependency isolation rules, licensing, and CI gates.
- [003-security-sandboxing.md](003-security-sandboxing.md) — OS sandboxing (Bubblewrap/Seatbelt), interactive approval broker, filesystem boundaries, and OS keychain credential storage.
- [004-engine-core.md](004-engine-core.md) — Agent engine, multi-provider model routing (Gemini, Anthropic, OpenAI, Ollama), turn lifecycle, and context compaction.
- [005-service-daemon.md](005-service-daemon.md) — Background daemon (`blitzd`), Connect RPC protocol, multi-client session coordination, and scheduled workers.
- [006-cli-tui.md](006-cli-tui.md) — Terminal interactive REPL (`blitz`), one-shot execution, slash commands, and streaming JSON scriptability.
- [007-desktop-app.md](007-desktop-app.md) — Electron desktop IDE environment, file tree navigation, diff inspection, and session integration.
- [008-prompt-optimizer.md](008-prompt-optimizer.md) — Per-session prompt and tool-output optimizer: coding and general profiles, request-time pruning, savings telemetry, `/optimize`.
- [009-model-tiering.md](009-model-tiering.md) — Opt-in complexity-based model tiering and Hub-and-Spoke escalation: agent `tier` frontmatter, provider tier resolution, waterfall/budget escalation, edge compression, asymmetric review, cache-key isolation, `/tiers`.
