---
name: sql
description: Write, modularize, migrate, and test SQL in application codebases (named CTEs, centralized parameterized queries, schema hygiene, indexing, real-engine tests)
tags: [sql, databases, migrations, development]
version: "2.0.0"
author: "Blitz"
category: development
agents: [blitz, coder]
trigger_phrases:
  - write sql
  - add a database migration
  - optimize this sql query
  - refactor sql queries
  - sql schema
execution_hints:
  hitl_tier: TIER_1_AUTO_READ
scripts:
  - name: audit
    description: Analyze SQL files and inline SQL for SELECT *, implicit joins, deeply nested subqueries, unbounded reads, and string concatenation
    language: builtin
    entry_point: sql.audit
---
# SQL & Database Engineering

*(For drafting a single read-only Blitz connector query from a connector schema, activate `sql-query` instead.)*

## 1. Look first

- Inspect existing schema definitions, migrations (`migrations/`, Goose/Alembic/Prisma/Drizzle), query files (`sqlc`, `.sql`), and target dialect (`PostgreSQL`, `SQLite`, `BigQuery`, `MySQL`).
- Check existing views, CTEs, and repository helpers so new queries reuse established joins and predicates instead of duplicating SQL across files.
- Read `references/design-and-performance.md` (`read_skill_file`) when designing queries or migrations; read `references/testing.md` when testing queries or schemas.

## 2. Write it cleanly

- **Modular & DRY SQL:** decompose multi-step logic into small, named CTEs (`WITH step AS (...)`) or views instead of deeply nested subqueries. Centralize queries in `.sql` files or repository helpers rather than repeating long inline SQL strings across application code.
- **Safe & explicit:** always use bound parameters (`$1`/`?`/`@name`), never string interpolation/concatenation. Name explicit columns (no `SELECT *`), use explicit `JOIN ... ON`, deterministic `ORDER BY` + `LIMIT`, and keep migrations small, atomic, and reversible.

## 3. Test & Audit

- Test queries and migrations against a real engine (in-memory SQLite, ephemeral Postgres, or rolled-back test transaction) with reusable seed builders and parameterized edge cases (empty sets, `NULL`s, duplicates). See `references/testing.md`.
- Run `run_skill_script` (`skill: "sql", script: "audit"`, optional `args: ["<dir>"]`) when adding or refactoring SQL files and data access layers.

## 4. Check it

Before saying it's done: migrations apply cleanly forward (and rollback where supported), `sqlc`/schema codegen or typechecks pass, `audit` reports no unresolved issues, and query/integration tests pass.
