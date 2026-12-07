# Detailed Code Review Checklist

## Structure, Complexity & DRY/KISS

- [ ] Are files modular and focused (~300–500 lines max), rather than monolithic god files?
- [ ] Are functions concise with flat control flow (early returns / guard clauses, low cyclomatic complexity)?
- [ ] Did the change reuse existing workspace utilities (`lsp` `symbols` / `search_workspace`) instead of reimplementing helpers?
- [ ] Are repeated call sequences or long inline strings/queries/templates extracted into shared helpers, constants, or templates?
- [ ] Is the design as simple as possible (KISS/YAGNI)—no speculative interfaces or unused indirection?

## Test Quality

- [ ] Do tests cover edge cases, errors, and concurrency (`-race` in Go) alongside behavior changes?
- [ ] Are tests declarative and parameterized (`t.Run` tables, `@pytest.mark.parametrize`, `it.each`) without brute-force `if`/`else` branching inside test bodies?
- [ ] Do tests use the stack's assertion matchers (`testify`/`go-cmp`, `pytest` `assert`/`raises`, Vitest `expect`, Testing Library `getByRole`) and proper helpers (`t.Helper()`, `@pytest.fixture`, shared factories)?

## Correctness, Security & Hygiene

- [ ] **Errors:** contextualized and handled once (never silently ignored or bare `except:`).
- [ ] **Resources & Concurrency:** files/streams/bodies closed (`defer`, `with`, `finally`), contexts/abort signals propagated, goroutines bounded and synchronized.
- [ ] **Security & SQL:** parameterized queries (no string interpolation), no hardcoded secrets, input validated at boundaries.
