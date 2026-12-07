# TypeScript Testing Best Practices (Vitest / Jest)

## Declarative Assertions & Parameterized Tables

- **Use rich matchers:** assert with `expect(got).toEqual(...)`, `toMatchObject(...)`, `toThrow(...)`, and `await expect(promise).rejects.toThrow(...)` rather than manual `if` checks or boolean `expect(x === y).toBe(true)`.
- **Use `it.each` / `describe.each` for case tables:** keep test logic linear—store inputs, expected outputs, and expected error patterns in the table rows with zero `if`/`else` branching in the test callback.
- **Split distinct behaviors:** write separate focused `it("...")` blocks when scenarios differ in setup or side effects.

## Fixtures, Fakes & Boundaries

- **Shared builders:** create small factory helpers (`makeOrder(overrides?)`) for test data so tests specify only the fields relevant to the case.
- **Mock at boundaries, not internals:** prefer in-memory fakes for repositories/clocks and MSW (`msw`) or `nock` for HTTP boundaries rather than mocking private helpers or module internals.
- **Clean timers & state:** reset mocks/fake timers in `beforeEach`/`afterEach` (`vi.restoreAllMocks()`, `vi.useRealTimers()`).
