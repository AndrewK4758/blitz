# SQL & Database Testing Best Practices

## Test Against a Real Engine

- **Never rely on brittle SQL-string equality checks** in unit tests—formatting tweaks break them while real syntax, constraint, and `NULL` bugs slip through.
- **Run migrations + queries on a real engine:** use in-memory SQLite (`:memory:` / `t.TempDir()`), an ephemeral Postgres instance / testcontainer, or per-test rolled-back transactions/schemas so constraints, triggers, types, and query plans are verified for real.

## Reusable Fixtures & Parameterized Cases

- **Seed builders:** extract concise helper functions (`insertOrder(t, db, ...)`) for test setup rather than repeating `INSERT INTO ...` strings in every test.
- **Cover SQL edge cases declaratively:** use table-driven / parameterized cases testing:
  - Empty tables / zero matching rows
  - `NULL` values in join keys, filter columns, and aggregates (`COUNT(*)` vs `COUNT(col)`, `SUM` returning `NULL`)
  - Duplicate rows, tie-breaking in `ORDER BY`, and pagination boundaries (`LIMIT`/`OFFSET` or keyset cursors)
  - Constraint failures (unique violations, foreign keys, `CHECK` constraints)
- Keep each test isolated (fresh DB, schema, or rolled-back transaction) so tests run deterministically and in parallel.
