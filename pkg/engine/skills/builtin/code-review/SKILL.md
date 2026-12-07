---
name: code-review
description: Architecture and code quality review guidelines enforcing modularity, DRY, KISS/YAGNI, SOLID, low complexity, test quality, security, and resource hygiene
tags: [review, solid, dry, kiss, security, architecture]
version: "2.0.0"
author: "Blitz"
---
# Code Review & Architecture Hygiene Guidelines

When reviewing or refactoring code across any stack (Go, Python, TypeScript/React, SQL):

1. **Navigate with AST first:** use `lsp` `outline` (and `symbols`/`references`) before reading large files, and run the matching language skill's compiled `audit` script (`run_skill_script` on `go`, `python`, `typescript`, `react`, or `sql`) when available to surface structural smells quickly.
2. **Modularity & Low Complexity:** flag monolithic files (> ~450–500 lines), oversized functions, and deep nesting; recommend splitting by cohesive responsibility with early returns.
3. **DRY, KISS & YAGNI:** flag duplicated call chains, copy-pasted blocks, and repeated long inline strings/queries that belong in a shared helper, constant, or template—while avoiding premature abstractions before real reuse exists.
4. **Best-in-Breed Tests:** flag brute-force `if`/`else` branching in test loops, hand-rolled assertion boilerplate, missing `t.Helper()`/fixtures, and internal-only mocks; prefer declarative assertions, parameterized tables, and boundary fakes.
5. **SOLID, Resources & Error Handling:** verify focused responsibilities, consumer-side small interfaces, explicit resource cleanup (`defer Close()`, `with`, `try/finally`), bounded goroutines/async tasks, parameterized SQL, and contextualized error wrapping without silent swallows.

Read `references/checklist.md` (`read_skill_file`) for the detailed per-category audit checklist.
