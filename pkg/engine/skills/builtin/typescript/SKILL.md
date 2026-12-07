---
name: typescript
description: Write and change TypeScript code cleanly (modular files, LSP AST navigation, strict types, DRY/KISS helper reuse, declarative Vitest/Jest tests, tsc and lint)
tags: [typescript, javascript, node, development]
version: "2.0.0"
author: "Blitz"
category: development
agents: [blitz, coder]
trigger_phrases:
  - write this in typescript
  - change the typescript code
  - fix the typescript tests
  - add a typescript module
  - refactor typescript
execution_hints:
  hitl_tier: TIER_1_AUTO_READ
scripts:
  - name: audit
    description: Analyze TypeScript files for monolithic size, deep nesting, unsafe any/casts, repeated long strings (DRY), and brute-force test branching
    language: builtin
    entry_point: typescript.audit
---
# TypeScript

## 1. Look first (`lsp` AST & project conventions)

- Read `package.json` (scripts, package manager from `pnpm-lock.yaml`/`yarn.lock`/`package-lock.json`), `tsconfig.json` (`strict`, path aliases, module target), and nearby modules.
- **Navigate with `lsp` (`typescript-language-server`) first:** use `lsp` `outline` to inspect exported symbols and line ranges before reading large files; use `symbols`, `definition`, and `references` to reuse existing utilities and types. Fall back to `search_workspace`/`grep` if the server isn't available.
- Read `references/architecture.md` (`read_skill_file`) when structuring modules or designing types; read `references/testing.md` when writing or fixing tests. (For UI components, activate `react` too.)

## 2. Write it cleanly

- **Modular files & flat functions:** keep files focused (~300–450 lines max) with one clear responsibility; keep functions short using early returns and low nesting.
- **DRY & KISS:** search for existing utilities before writing helpers; extract shared functions, typed constants, or template helpers instead of repeating call sequences or long inline strings/queries.
- **Strict typing:** prefer discriminated unions, `unknown` + type guards/schema validation (e.g., Zod if already used), and `readonly` data over `any`, unsafe `as` casts, or `@ts-ignore`.

## 3. Test & Audit

- Use the project's runner (Vitest or Jest) with declarative matchers (`toEqual`, `toMatchObject`, `toThrow`, `rejects.toThrow`), `it.each` tables, and shared fixture factories—avoid `if`/`else` branching inside tests. See `references/testing.md`.
- Run `run_skill_script` (`skill: "typescript", script: "audit"`, optional `args: ["<dir>"]`) when refactoring or reviewing TypeScript code.

## 4. Check it

Before saying it's done: `tsc --noEmit` (or project typecheck script) passes, the linter/formatter (ESLint/Biome/Prettier) is clean, `lsp` `diagnostics` shows no errors, and all tests pass.
