---
name: python
description: Write and change Python code cleanly (modular modules, LSP/pyright AST navigation, typing, DRY/KISS helper reuse, pytest parameterization, ruff); new projects use python-uv
tags: [python, development]
version: "2.0.0"
author: "Blitz"
category: development
agents: [blitz, coder]
trigger_phrases:
  - write this in python
  - change the python code
  - fix the python tests
  - add a python module
execution_hints:
  hitl_tier: TIER_1_AUTO_READ
scripts:
  - name: audit
    description: Analyze Python files for monolithic modules, deep nesting, bare excepts, repeated long strings (DRY), and brute-force test branching
    language: builtin
    entry_point: python.audit
---
# Python

## 1. Look first (`lsp` AST & project setup)

- Read `pyproject.toml` (Python version, dependencies, `[tool.*]` settings) and the lock file (`uv.lock`, `poetry.lock`, `requirements*.txt`). Always run via the project's environment (`uv run`, `poetry run`, or documented venv); never `pip install` into system Python. For a new project, activate `python-uv` instead.
- **Navigate with `lsp` (`pyright`) first:** use `lsp` `outline` to inspect classes, functions, and line ranges before reading large files; use `symbols`, `definition`, and `references` to reuse existing utilities. Fall back to `search_workspace`/`grep` if `pyright` isn't available.
- Read `references/architecture.md` (`read_skill_file`) when structuring or refactoring modules; read `references/testing.md` when writing or fixing tests.

## 2. Write it cleanly

- **Modular files & flat functions:** organize modules by domain responsibility (~300–450 lines max per file); keep functions small, pure where possible, and flat with early returns.
- **DRY & KISS:** reuse stdlib (`pathlib`, `functools`, `itertools`, `textwrap`) and existing project helpers; extract shared functions, constants, or template files instead of repeating call sequences or long inline strings/SQL.
- **Idiomatic Python:** annotate public signatures (`list[str]`, `X | None`), use `dataclasses`/Pydantic for structured data, raise specific chained exceptions (`raise ... from err`), never bare `except:`, use `with` for resources and `logging` over `print` in libraries.

## 3. Test & Audit

- Use `pytest` with `@pytest.mark.parametrize`, `pytest.raises(..., match=...)`, reusable `@pytest.fixture` factories, `tmp_path`, and `monkeypatch`—avoid `if`/`else` branching inside test bodies. See `references/testing.md`.
- Run `run_skill_script` (`skill: "python", script: "audit"`, optional `args: ["<dir>"]`) when reviewing or refactoring Python code.

## 4. Check it

Before saying it's done: tests pass (`uv run pytest` or project runner), linter and formatter are clean (`ruff check` and `ruff format --check`), `lsp` `diagnostics` is clean, and the type checker (`mypy`/`pyright`) passes if configured.
