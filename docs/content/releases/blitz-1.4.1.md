---
title: Blitz 1.4.1
weight: 1
---

Blitz 1.4.1 introduces a pure-Go **Workspace Knowledge Graph (Hybrid GraphRAG)**, upgrades Blitz's built-in programming skills to **Type 3** with LSP AST outlines and in-process static analyzers, unifies monorepo exclusion rules, hardens engine memory and workspace isolation, and eliminates false Linux sandbox scan-limit warnings.

### Get started

1. Update Blitz. It updates itself, or run `sudo apt upgrade` or `brew upgrade --cask blitz`, or download it from the [GitHub release](https://github.com/retail-cortex/blitz/releases/tag/v1.4.1).
2. Restart the Blitz service when prompted so the updated knowledge graph, skills, and sandbox take effect.
3. Try `/graph` (or `blitz graph`) in any workspace to inspect its communities, hubs, bridges, and symbol call paths, or ask an agent to trace an architecture flow across packages.

### What's better

- **Native workspace knowledge graph & Hybrid GraphRAG (`graph_workspace`, `/graph`, `blitz graph`).** Blitz now builds a pure-Go, SQLite-persisted knowledge graph (`pkg/engine/graph`) across Go, TypeScript/JavaScript, Python, SQL, Protobuf, Markdown/specs, Word (`.docx`), PDF (`.pdf`), Jupyter notebooks (`.ipynb`), `.toml`, `.yaml`/`.yml`, and `.txt`—indexing packages, types, functions, methods, sections, call edges, Louvain communities, hubs, bridges, and cross-domain surprises, while capturing target-link relationships to unindexed data files and assets (such as `.csv`, `.xlsx`, `.parquet`, and images). `graph_workspace` fuses hybrid search with multi-hop traversal (`query`, `neighbors`, `path`, `overview`, `community`), exposed via Connect RPC (`QueryGraph`), the CLI (`blitz graph`), the terminal REPL, and the desktop composer (`/graph`).
- **Word (`.docx`) indexing in workspace search.** `documentSource` now extracts `.docx` headings, text, and `[text](url)` hyperlinks via `pkg/docx`, making Word documents searchable alongside PDFs and notebooks.
- **Tighter Go call-edge resolution (`schemaVersion = 2`).** Local variables, closures, and short unqualified identifiers (such as `defer release()`) no longer create false cross-package call links; receiver-qualified calls resolve deterministically and `graph.db` cleanly rebuilds on upgrade.
- **Type 3 built-in programming skills & LSP `outline`.** The `go`, `python`, `typescript`, `react`, `sql`, `code-review`, and `testing-tdd` skills now ship modular `references/*.md` architecture/testing guides and compiled in-process `skillaudit` static analyzers (`language: builtin`), paired with `lsp(operation: "outline")` (`textDocument/documentSymbol`) so agents inspect file symbol structure before reading ranges.
- **Unified monorepo exclusions (`pkg/engine/ignore`).** Search, knowledge graph, file listing, `skillaudit`, and sandbox scans share canonical exclusion rules that skip `node_modules`, `bazel-*`, `__pycache__`, `.venv`, traces, logs, data files, and generated/lock artifacts.
- **Engine memory, goroutine & workspace isolation hardening.** Compact `int32` edge-indexed `memGraph`, lazy snapshot loading, 5-minute idle snapshot eviction (`EvictIfIdle`), bounded SQLite connection/page caches, canonical `workspace_dir` DB isolation guards, reader ref-counting (`acquireSearch`) across search reloads, and process-wide `indexSem` scan throttling—verified leak-free with `goleak` and `-race`.
- **No more false Linux sandbox scan-limit warnings.** Bubblewrap's blocked-path scan now walks only workspace roots (`ScanDirs`, excluding `~/.cache` and `/tmp`) and skips directory traversal entirely when all blocked patterns are absolute non-`**` globs—eliminating false `"50000, 12 folders deep"` warnings in normal workspaces while reporting exact limit diagnostics when a workspace genuinely exceeds scan limits.
- **Full-width desktop composer & shared sub-agent process watcher.** Removed the `1100px` width cap on the pinned desktop prompt box so it spans the available width and focuses on any non-interactive click; shared the workspace `ProcessManager` across worktree-isolated sub-agents (`WithSharedProcesses`) and added immediate `WatchProcesses` push notifications so background servers started by agents or sub-agents show up immediately in the status bar and tray.

### Good to know

- Existing workspaces automatically rebuild `graph.db` under `schemaVersion = 2` on first sync without losing chat history or settings.
- Built-in `skillaudit` analyzers run in-process with zero external Python or container overhead.
- See [Blitz 1.4.0](blitz-1.4.0.md) for Model Tiering (`/tiers`) and ACP/optimizer updates.
