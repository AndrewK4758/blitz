# React Testing Best Practices (Testing Library + Vitest/Jest)

## User-Centric Queries & Actions

- **Query by accessibility role and label first:** `getByRole("button", { name: "Save" })`, `getByLabelText("Email")`, `getByText(...)`—use `getByTestId` only when no accessible role/label exists, and avoid querying by CSS class or DOM structure.
- **Act like a user:** use `await userEvent.setup().click(...)` / `.type(...)` rather than low-level `fireEvent` unless testing synthetic events that `userEvent` doesn't model.
- **Assert visible behavior:** check rendered text, disabled states, ARIA attributes (`toBeDisabled()`, `toHaveAccessibleName()`), and emitted callbacks—never internal hook state.

## Declarative Tables & Clean Helpers

- **Parameterize variant/state matrices with `it.each`:** test empty, loading, error, and populated states declaratively without `if`/`else` branching inside test bodies.
- **Shared render helpers:** wrap repeated `Provider` / router / query-client setup in a small `renderWithProviders(ui, options)` test helper.
- **Mock at the network boundary:** prefer MSW (`msw`) or injected fetcher fakes over mocking child components or React hooks.
