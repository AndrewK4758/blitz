# 004. Engine Core

Status: draft
Depends on: 001-overview.md, 002-monorepo-toolchain.md, 003-security-sandboxing.md

## Context
`pkg/engine` encapsulates the core agent execution runtime built on Google's Agent Development Kit (ADK). It orchestrates prompt turns, handles model provider communication, executes tools within sandboxed boundaries, manages context windows, and tracks execution state.

## Goals
- Provide a unified agent execution loop across all entry points.
- Support multi-provider model routing with automatic fallback and stall detection.
- Maintain accurate context management, compacting older turns when approaching token limits.
- Expose typed tool APIs for filesystem inspection, editing, and execution.

## Non-goals
- Embedding UI-specific layout logic inside the engine.
- Maintaining separate agent execution loops for CLI versus desktop.

## Requirements
- `ENG-01`: The engine must implement the turn lifecycle adhering to ADK conventions, coordinating model requests and tool invocation.
- `ENG-02`: Model adapters must support Gemini (and Vertex AI), Anthropic Claude, OpenAI-compatible APIs (and Azure OpenAI), AWS Bedrock, local Ollama endpoints, and ACP agent runners (`antigravity`, `claude-acp`).
- `ENG-03`: The engine must detect model response stalls and support configured retry/fallback policies across backup models.
- `ENG-04`: Context window compaction must summarize or prune historical turn state when token limits approach model thresholds while preserving critical instructions.
- `ENG-05`: Project instruction files (`AGENTS.md`, `CLAUDE.md`, `GEMINI.md`) must be discovered and loaded into context automatically.
- `ENG-06`: Tool invocations must be dispatched through the permission and approval brokers before execution.

## Done when
Agent turns run reliably across all supported model providers, tools execute within sandboxed permissions, and context compaction triggers predictably without crashing or losing prompt state.

## Open questions
- Standardization of reasoning trace extraction across disparate provider APIs.
