---
name: react
description: Write and change React components in TypeScript cleanly (modular components/hooks, LSP AST navigation, state locality, accessibility, Testing Library)
tags: [react, typescript, frontend, development]
version: "2.0.0"
author: "Blitz"
category: development
agents: [blitz, coder]
trigger_phrases:
  - build a react component
  - change the react page
  - fix the front end
  - add a form in react
  - react hook
execution_hints:
  hitl_tier: TIER_1_AUTO_READ
scripts:
  - name: audit
    description: Analyze React/TSX files for oversized components, index keys, clickable divs, unsafe any, repeated literals (DRY), and test branching
    language: builtin
    entry_point: react.audit
---
# React

## 1. Look first (`lsp` AST & existing UI patterns)

- Read `package.json` (React version, framework: Vite/Next.js/Remix, lockfile), `tsconfig`, and 2–3 nearby components. Never invent a new visual style; reuse the project's components, layout patterns, and design tokens.
- **Navigate with `lsp` (`typescript-language-server`) first:** use `lsp` `outline` to inspect component/hook structure before reading large files; use `symbols` and `references` to find existing UI primitives and hooks.
- For shared `.ts` helpers or complex types, activate `typescript`; read `references/components.md` (`read_skill_file`) for component/hook design and `references/testing.md` when writing UI tests.

## 2. Write it cleanly

- **Small single-job components:** split components that fetch, manage complex state, and render large JSX trees into small presentational components, custom hooks (`use*.ts`), and pure `.ts` helpers.
- **State, effects & accessibility:** keep state local and derive values during render; clean up effects with complete dependency arrays; use stable data keys (never array index for dynamic lists); use semantic HTML (`<button>`, `<label>`, alt text, keyboard focus, contrast).

## 3. Test & Audit

- With Vitest/Jest and Testing Library: render, act with `userEvent`, and query via `getByRole` / labels (not test ids or internal state), using `it.each` without `if`/`else` test loops. See `references/testing.md`.
- Run `run_skill_script` (`skill: "react", script: "audit"`, optional `args: ["<dir>"]`) when refactoring or reviewing React components.

## 4. Check it

Before saying it's done: `tsc --noEmit` passes, the linter is clean, `lsp` `diagnostics` is clean, tests pass, and for visible changes verify the running app (`browser` tool when available) across empty, loading, error, and full states.
