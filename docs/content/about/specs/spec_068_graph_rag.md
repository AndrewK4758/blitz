---
title: "068 · Workspace knowledge graph & Hybrid GraphRAG"
weight: 68
---

*Native pure-Go knowledge graph and Hybrid GraphRAG (`spec_068_graph_rag`)*

| | |
|---|---|
| Status | **Implemented** (v1): pure-Go AST/structural extractors, incremental SQLite graph (`graph.db`), Louvain-style community clustering, Hybrid GraphRAG (`graph_workspace`), CLI (`blitz graph`, `/graph`), and unified monorepo cache/trace/log/data exclusion (`pkg/engine/ignore`). |
| Source | `pkg/engine/ignore/ignore.go`, `pkg/engine/graph` (`types.go`, `store.go`, `roots.go`, `extract_go.go`, `extract_md.go`, `extract_lang.go`, `extract_docs.go`, `extract_config.go`, `extract_paths.go`, `cluster.go`, `analyze.go`), `pkg/engine/graph.go`, `pkg/api/graph.go`, `pkg/engine/tools/graph.go`, `pkg/engine/runtime/plan.go`, `proto/blitz/v1/workspace.proto`, `pkg/service/server/workspace_tools.go`, `pkg/client/client.go`, `apps/cli/graph.go`, `apps/cli/internal/tui/graph.go` |
| Tests | `pkg/engine/ignore/ignore_test.go`, `pkg/engine/graph/{extract_test,store_test,cluster_analyze_test,bench_test}.go`, `pkg/engine/graph_test.go`, `pkg/engine/tools/graph_test.go`, `pkg/service/server/graph_test.go`, `apps/cli/graph_test.go`, `apps/cli/internal/tui/graph_test.go` |
| Depends on | [spec_035_search](spec_035_search.md) (index lifecycle, blocked-path checks, opt-in enrichment and redaction), [spec_028_monorepo](spec_028_monorepo.md) (`pure = "on"` builds) |

## 1. Purpose

Flat keyword and chunk-vector search (`search_workspace`) locates individual passages, while `lsp` resolves single-symbol definitions and references. Neither answers multi-hop architectural questions—impact radius across packages, shortest path between subsystems, community structure, core abstractions (god nodes), or cross-artifact links between code, Markdown specs, and docs. This spec adds a native pure-Go knowledge graph alongside workspace search.

## 2. Unified monorepo exclusion (`pkg/engine/ignore`)

- **GRPH-01** One canonical pure-Go exclusion package (`pkg/engine/ignore`) governs workspace walkers (`pkg/engine/files.go`, `pkg/engine/tools/grep.go`, `pkg/engine/tools/blockedscan.go`, `pkg/engine/tools/skillaudit/audit.go`, `pkg/engine/search/enrich.go`, and `pkg/engine/graph`):
  - **Cache, build, dependency, and runtime directories** (`IsCacheOrClutterDir` / `IsCacheOrClutterPath`): `.git`, `.hg`, `.svn`, `.blitz`, `.agents/scratch`, `node_modules`, `.pnpm-store`, `.yarn`, `.npm`, `bower_components`, `vendor`, `Pods`, virtual environments (`.venv`, `venv`, `env`, `.conda`, `.tox`, `.nox`, `.eggs`, `*.egg-info`, `.bundle`), `bazel-*` symlinks and output directories, `.bazel*`, `target`, `dist`, `build`, `out`, `zig-out`, `.zig-cache`, `DerivedData`, `CMakeFiles`, `_build`, `.build`, `coverage`, `htmlcov`, `storybook-static`, `__pycache__`, `.cache*`, `.pytest_cache`, `.mypy_cache`, `.ruff_cache`, `.hypothesis`, `.ipynb_checkpoints`, `.gradle`, `.next`, `.nuxt`, `.svelte-kit`, `.angular`, `.vite`, `.turbo`, `.parcel-cache`, `.nx`, `.eslintcache`, `.rollup.cache`, `.webpack`, `.terraform`, `.terragrunt-cache`, `.direnv`, `.devenv`, `.sass-cache`, `logs`, `traces`, `test-results`, `playwright-report`, `blob-report`.
  - **Traces, logs, and coverage dumps** (`IsTraceOrLogFile`): `*.log`, `*.log.*`, `*.out`, `*.trace`, `*.pprof`, `*.prof`, `*.cpuprofile`, `*.memprofile`, `*.har`, `*.pcap`, `*.pcapng`, `*.perf`, `*.heapsnapshot`, `*.lcov`, `*.coverage`, `coverage.dat`, `lcov.info`.
  - **Data files and binary dumps** (`IsDataFile`): tabular/columnar/database/archive formats (`.csv`, `.tsv`, `.tab`, `.parquet`, `.arrow`, `.feather`, `.jsonl`, `.ndjson`, `.sqlite`, `.sqlite3`, `.db`, `.db-wal`, `.db-shm`, `.avro`, `.orc`, `.h5`, `.hdf5`, `.npy`, `.npz`, `.pkl`, `.pickle`, `.xlsx`, `.xls`, `.ods`, `.dump`, `.bin`, `.dat`, `.gz`, `.zip`, `.tar`, `.tgz`, `.zst`, `.7z`, `.bz2`, `.xz`). `search_workspace` continues indexing CSV/TSV headers per `SRCH-17`, while the knowledge graph skips all `SkipForGraph` files (`IsCacheOrClutterPath || IsTraceOrLogFile || IsDataFile || IsGeneratedOrLockFile`).
  - **Gitignored files** are never indexed in the graph, even when `search.include_ignored = true`.

## 3. Graph storage, extractors & algorithms

- **GRPH-10** **Pure-Go incremental store.** Stored per workspace at `config.WorkspaceSettingsDir/search/graph.db` (`modernc.org/sqlite`, WAL mode, never written inside the repository). Indexes primary workspace files first alongside active mounted external roots (`pkg/engine/graph/roots.go`). `Sync` hashes `(size, mtime, conceptDigest)` and lazily reads only new or changed files, capping nodes at `search.graph_max_nodes` (default `50000`). On open with configured external roots, stale removed-root nodes, orphaned stub `KindFile` nodes, and obsolete communities are purged deterministically. Enabled when `search.enabled = true` and `search.graph = true` (default `true`). `SearchDocuments` (`.pdf`, `.docx`, `.ipynb`) are stat-capped at `tools.max_file_size_bytes` and their extracted text is bounded at `256 KiB` for graph extraction.
- **GRPH-11** **Deterministic extractors & provenance.** Each indexed document carries `DocInput.RootDir` and `DocInput.RelPath`: clutter checks (`SkipForGraph`) run on `RelPath`, relative workspace references and Markdown/TS/JS/Proto/Notebook imports resolve strictly within `DocInput.RootDir`, and external symbol, package, table, service, message, RPC, and concept IDs are qualified by their owning root so identical paths across roots never collide.
  - Go (standard library AST parser): packages, types, interfaces, functions, methods (1-based line ranges), `imports` (`EXTRACTED`), `implements_spec` (`Implements: SPEC-ID`, `EXTRACTED`), `implements`, and `calls` (`INFERRED`).
  - Markdown (`goldmark`) and Word documents (`.docx` converted via `docx.ToMarkdown` in `pkg/docx/read.go` with hyperlink preservation): sections (`#`, `##`), relative links and images (`links_to` `EXTRACTED`), spec requirement IDs (`KindSpec`), and backtick symbol mentions (`references` `INFERRED`).
  - PDFs (`.pdf`), Jupyter notebooks (`.ipynb`), configs (`.toml`, `.yaml`/`.yml`), and plain text (`.txt`): page/cell/top-level key sections (`KindSection`), spec requirement IDs (`KindSpec`), language-extracted code cells (`.ipynb`), and relative workspace file references (`references` `EXTRACTED`).
  - Python, TypeScript/JavaScript, SQL, and Protobuf: pure-Go structural extractors for imports, definitions, tables/views/CTEs, RPC services/messages, calls (`INFERRED`), and quoted relative workspace file references (`references` `EXTRACTED`).
  - Target-link materialization: when an extracted link or reference targets a valid relative workspace file excluded from content indexing by `SkipForGraph` (such as `.csv`, `.xlsx`, `.parquet`, or images), the extractor emits the `links_to`/`references` edge and materializes a stub `KindFile` node (`file:<path>`) subject to `searchAllowed` filtering.
  - Opt-in LLM concepts: when `search.enrich = true`, `describer.Describe` may emit optional `entities` and `relations` in the same redacted single-call JSON reply (`INFERRED`/`AMBIGUOUS`). Zero LLM calls when `search.enrich = false`.
- **GRPH-12** **Clustering & analytics.** Pure-Go deterministic Louvain-style modularity clustering with isolate handling and second-pass splitting of oversized communities (>25% of graph, min 10 nodes); god nodes (`Hubs`), Brandes betweenness (`Bridges`, exact for `|V| <= 1000`, `k=256` sampled pivots above), cross-boundary `Surprises`, weighted `Neighborhood` (BFS/DFS truncated to `token_budget`), and `ShortestPath`.
- **GRPH-13** **Safety.** Blocked paths (`w.searchAllowed`) and removed external roots are excluded at both index time and query time (`nodeAllowed` filtering on queries, `Stats()`, `Community()`, `Communities()`, and `overview`) so rules added later or unmounted folders hide nodes immediately.

## 4. Surfaces

- **GRPH-20** **Agent tool (`graph_workspace`).** Read-only (`planReadOnlyTools["graph_workspace"] = true`), offered to `blitz`, `coder`, and `planning-agent`, supporting `operation`: `query` (Hybrid GraphRAG seeded by `search.Index` BM25/trigram/vector hits + `nodes_fts`), `neighbors`, `path`, `overview`, and `community`, returning `path:line` and `lines` windows (`SRCH-41a`).
- **GRPH-21** **API, CLI & REPL.** Exposed via `api.SearchBackend.QueryGraph`, `WorkspaceService.QueryGraph` (`GRAPH_DISABLED` when off), `blitz graph [overview|query|neighbors|path|community]`, and `/graph`.
