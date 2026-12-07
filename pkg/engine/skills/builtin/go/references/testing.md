# Go Testing Best Practices

## Declarative Assertions Over Boilerplate

- Follow the repository's assertion library (`github.com/stretchr/testify/require` for fatal preconditions, `assert` for checks, or `github.com/google/go-cmp/cmp` for deep struct diffs) rather than hand-rolled `if got != want { t.Errorf(...) }` blocks.
- Keep failure messages crisp and contextual (`require.NoError(t, err)` / `assert.Equal(t, tc.want, got)`).

## Clean Table-Driven Tests (No Brute-Force Branching)

- Group test cases in a `[]struct{ ... }` slice (or `map[string]struct{ ... }` for order independence) and run each with `t.Run(tc.name, func(t *testing.T) { ... })`.
- **Avoid `if`/`else` trees inside the loop body:**
  - Put expected values, error substrings (`wantErr string`), or small per-case `check func(t *testing.T, got Result)` callbacks on the table row rather than branching on `tc.name` or flags inside the loop.
  - If two scenarios verify fundamentally different flows or setup, split them into separate focused `Test*` functions rather than forcing them into one branch-heavy table.

## Helpers, Fixtures & Isolation

- **Always call `t.Helper()`** in every test helper or builder function that accepts `*testing.T` or `testing.TB`, so failures point to the calling line.
- **Isolate state:** prefer `t.TempDir()`, `t.Setenv()`, `t.Cleanup()`, and `httptest.NewServer` over global state or manual cleanup.
- **Test through exported APIs:** prefer a small fake implementing the consumer's interface over heavy reflection-based mock frameworks.
- **Race detection:** always verify concurrent code and shared state with `-race`.
