---
title: Blitz 1.4.3
weight: 1
---

Blitz 1.4.3 introduces **External Workspace Directories** across the Desktop UI, CLI, sandbox, search, and Knowledge Graph, adds **lossless observation recall** and **silent-reasoning recovery** to the agent engine, and ships **ADK v2.9.1**, `enterprise` provider support, and CVE updates.

### Get started

1. Update Blitz. It updates itself, or run `sudo apt upgrade` or `brew upgrade --cask blitz`, or download it from the [GitHub release](https://github.com/retail-cortex/blitz/releases/tag/v1.4.3).
2. Restart the Blitz service when prompted so the updated sandbox, engine, and runtime take effect.
3. Attach a shared library or sibling repository from **Workspace Settings → External directories** or with `blitz config external-dirs add <path> --mode ro` (or `--mode rw`).

### What's new & better

- **External Workspace Directories (`#147`, `#149`).** Work across repositories, shared libraries, and reference folders outside your primary workspace root without loosening sandbox isolation:
  - **Configure & manage anywhere.** Attach external roots in **Workspace Settings → External directories** (with a directory browser, staged pending additions, and a **Reload workspace** button) or via `blitz config external-dirs list|add|set-mode|remove` (talking to the running `blitzd` service or falling back to offline config edits).
  - **Per-root `ro` / `rw` access control.** Persisted under `[sandbox]` (`allowed_paths` and `read_only_paths`) with read-only-wins deduplication, symlink canonicalization, blocked system/home/Blitz-internal path guards, and linked-worktree `.git/commondir` protection.
  - **Desktop, Search & GraphRAG integration.** Browse external roots in the Files shelf with per-root read-only badges and editor gating, drag-and-drop/link/export Markdown across roots, `@`-mention external files, and index them in workspace search and the Knowledge Graph (`graph_workspace`) with isolated root scoping and open-time purge.
- **Lossless observation recall (`#157`).** Pruned `run_shell_command` and `web_fetch` outputs from earlier turns are now archived per session under content-addressed `obs_<sha256>` IDs. Agents can page through archived outputs on demand via `recall_observation` without re-running commands—keeping prompt prefixes cache-warm while preserving full fidelity.
- **Silent-reasoning recovery (`#157`).** When a model turn finishes with only internal reasoning (`Thought` / `ThoughtSignature`) and no visible reply or tool call, the engine runs bounded same-session recovery so the final answer is surfaced instead of stopping silently.
- **Token-gated evals & task economics (`#157`).** `EvalResult`, `EvalRun`, and task outcome telemetry now track `input_tokens`, `output_tokens`, `cached_tokens`, and `calls`, with `api.CompareEvalRuns` gating candidate changes on preserved pass rate and mean score with strictly lower total tokens.

### Fixes & upgrades

- **`enterprise` provider enum (`#150` / `#158`).** Added `"enterprise"` to `llm.provider`, `blitz doctor` checks, and model defaults.
- **MCP idle-timeout race (`#158`).** Tracked in-flight MCP tool listing and session connection calls so idle checks do not stop an MCP server mid-discovery.
- **Worker run status accuracy (`#156`).** Fixed `ListRunningWorkerRuns` so runs that have already ended are no longer listed as running while watchers drain.
- **ADK v2.9.1 & CVE updates (`#158`).** Upgraded `google.golang.org/adk/v2` to `v2.9.1` (implementing `model.LLM.Capabilities()`, dropping upstreamed live voice patches, and removing duplicate OpenAI reasoning token subtraction) and bumped Go to `1.27.5` and `golang.org/x/net` to `v0.64.0` to clear `govulncheck` advisories.

### Good to know

- External directory access defaults to read-only (`ro`) unless explicitly added or switched to `rw`, and paths resolving inside sensitive system, home, or Blitz internal folders are rejected.
- Observation archives are scoped to each session and cleaned up automatically when sub-agent sessions end.
