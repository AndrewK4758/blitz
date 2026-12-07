# SQL Design, Modularity & Performance

## Modularity & DRY

- **Named CTEs over nested subqueries:** break multi-stage aggregations, filtering, or windowing into linear, readable CTEs (`WITH active_users AS (...), totals AS (...) SELECT ...`).
- **Centralize queries:** keep queries in dedicated `.sql` files (`sqlc`, query files) or a single repository module—never copy-paste the same multi-line SQL string across multiple handlers or services.
- **Explicit projections & joins:** list output columns explicitly (never `SELECT *` in production queries) and always use ANSI `INNER JOIN` / `LEFT JOIN ... ON ...` rather than comma-separated `FROM a, b` joins.

## Correctness & Dialect Hygiene

- **Parameterize every variable:** use positional (`$1`, `?`) or named (`@name`, `:name`) bind parameters; never build SQL with string concatenation or format strings for user-controlled values.
- **Handle `NULL` intentionally:** remember `NULL = NULL` is unknown; use `IS [NOT] DISTINCT FROM` (Postgres/SQLite 3.39+), `COALESCE`, and `NULLIF` where appropriate.
- **Deterministic results:** pair `LIMIT` / pagination with a deterministic tie-breaking `ORDER BY` (e.g., `ORDER BY created_at DESC, id DESC`).

## Migrations & Performance

- **Small, safe migrations:** keep schema changes focused, add `NOT NULL` safely (backfill or default), and pair heavy table alterations with non-blocking index creation (`CREATE INDEX CONCURRENTLY` on Postgres when appropriate).
- **Sargable predicates:** keep indexed/partitioned columns bare on one side of comparisons (`created_at >= $1 AND created_at < $2` instead of `DATE(created_at) = $1`) so indexes and partition pruning work.
- **Verify plans:** inspect hot or complex queries with `EXPLAIN` / `EXPLAIN ANALYZE` rather than guessing index usage.
