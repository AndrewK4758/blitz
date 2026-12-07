---
name: go
description: Write and change Go code cleanly (modular files, LSP/gopls AST navigation, DRY/KISS helper reuse, errors, concurrency, declarative table-driven tests with -race, gofmt and vet)
tags: [go, golang, development]
version: "2.0.0"
author: "Blitz"
category: development
agents: [blitz, coder]
trigger_phrases:
  - write this in go
  - change the go code
  - add a go package
  - fix the go tests
  - golang
execution_hints:
  hitl_tier: TIER_1_AUTO_READ
scripts:
  - name: audit
    description: Analyze Go files for monolithic size, high function complexity, repeated long literals (DRY), and brute-force test branching
    language: builtin
    entry_point: go.audit
---
# Go

## 1. Look first (`lsp` AST & existing helpers)

- Read `go.mod` (module path, `go` version, existing dependencies) and the package build setup (`go`, Bazel, Makefile).
- **Navigate with `lsp` (`gopls`) first:** run `lsp` `outline` on large files to see their AST/symbol tree and line ranges before `read_file`; use `symbols`, `definition`, `references`, and `hover` to find existing helpers, interfaces, and call sites so you reuse instead of duplicating. Fall back to `search_workspace`/`grep` if `gopls` isn't available.
- Read `references/architecture.md` (`read_skill_file`) for modularity, DRY/KISS, error (`%w`), context, and concurrency rules; read `references/testing.md` before writing or refactoring tests.

## 2. Write it cleanly

- **Small cohesive files & flat functions:** split packages into focused files (~300–500 lines) by type or responsibility; keep functions short with early returns and low complexity.
- **DRY & KISS:** search the repo for existing utilities first; extract shared helpers, constants, or templates instead of duplicating call chains or long inline strings/queries. Add a dependency only when stdlib or an existing dep can't do it.
- **Idiomatic Go:** return wrapped errors (`fmt.Errorf("...: %w", err)`) once (log or return, not both); define small interfaces at the consumer; pass `ctx context.Context` first; bound every goroutine (`WaitGroup`/`errgroup`); `defer` resource cleanup.

## 3. Test & Audit

- Write declarative table-driven tests (`t.Run`) using the project's assertion library (`testify/require` + `assert`, or `go-cmp`) without `if`/`else` branching in test loops. See `references/testing.md`.
- Run `run_skill_script` (`skill: "go", script: "audit"`, optional `args: ["<dir>"]`) when refactoring or reviewing Go packages to catch monolithic files, high complexity, DRY smells, and test branching.

## 4. Check it

Before saying it's done: `gofmt -l .` is clean (or the project's formatter/tidy command), `go vet ./...` passes, tests pass with `go test -race ./...` (or `bazel test --config=race ...`), `lsp` `diagnostics` reports no errors, and `go mod tidy` leaves `go.mod`/`go.sum` unchanged.
