# 002. Monorepo and Toolchain

Status: draft
Depends on: 001-overview.md

## Context
Blitz is organized as a monorepo containing the CLI, daemon service, desktop frontend, shared packages, and developer tooling. To ensure strict hermeticity, reproducible artifacts, and architectural boundaries, all builds and tests run through Bazel 9.2.

## Goals
- Enforce reproducible builds across all target operating systems.
- Validate architectural package dependencies automatically.
- Enforce uniform code formatting, licensing compliance, and third-party notices.

## Non-goals
- Relying on host-installed global compilers or runtime packages without Bazel pinning.
- Allowing circular or cross-application dependencies.

## Requirements
- `TOOL-01`: Build orchestration must be managed through Bazel 9.2 (`.bazelversion`), downloading pinned versions of Go, Node, pnpm, buf, and Hugo.
- `TOOL-02`: Applications in `apps/` must depend only on shared packages in `pkg/` and must never depend directly on each other (`bazel run //tools:check_deps`).
- `TOOL-03`: Frontend packages must never depend on `pkg/engine`.
- `TOOL-04`: Every source file must contain the standard Apache 2.0 license header verified via `bazel run //tools:license_headers`.
- `TOOL-05`: Format checks must be verified prior to commits via `tools/check_format.sh`.
- `TOOL-06`: Third-party notices and licenses must be generated and tracked via `tools/third_party_notices.sh`.

## Done when
`bazel build //...` and `bazel test //...` succeed cleanly across the repository with all dependency and license checks passing.

## Open questions
- Ongoing evaluation of Bazel remote build cache options for CI acceleration.
