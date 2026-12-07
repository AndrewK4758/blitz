# React Component Design, Hooks & DRY/KISS

## Modularity & Extraction

- **Keep components focused (< ~200–250 lines):** when a component grows large, extract subcomponents (by visual/semantic section), stateful logic into custom hooks (`useOrderForm.ts`), and pure formatting/validation into plain `.ts` utilities.
- **Reuse project primitives & DRY styling:** compose existing design-system components, Tailwind/CSS tokens, and shared formatters rather than duplicating JSX blocks or long utility-class strings.
- **Strict Props:** type props with an explicit interface/type; no `any`.

## State, Effects & Rendering

- **Local & derived state:** keep state as close to its consumer as possible; derive filtered/sorted/formatted values directly during render instead of mirroring them in `useState` + `useEffect`.
- **Use the project's data layer:** reuse React Query, Redux, Zustand, or existing fetchers rather than adding a new state library.
- **Effects for external sync only:** use `useEffect` strictly for DOM, subscriptions, or timers—always return a cleanup function and keep dependency arrays complete without eslint-disable suppressions.

## Lists, Forms, Accessibility & Performance

- **Keys:** use stable unique IDs from data; never use array index as `key` on lists that can reorder, filter, or mutate.
- **Forms:** controlled inputs with explicit `<label>` associations, disabled submit state while pending, and inline error feedback near the control.
- **Accessibility:** semantic elements (`<button type="button">` instead of clickable `<div>`), meaningful `alt` text, keyboard navigation, and accessible contrast in light/dark modes.
- **Performance:** measure before adding `useMemo`, `useCallback`, or `React.memo`; virtualize large lists; lazy-load heavy routes.
