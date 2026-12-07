# TypeScript Architecture, Modularity & DRY/KISS

## Module Decomposition

- **One responsibility per file (~300–450 lines ceiling):** separate domain types, pure transformations, I/O clients, and CLI/HTTP wiring into distinct files rather than building monolithic index/service files.
- **Explicit exports:** avoid circular imports and hidden module-load side effects; inject configuration and I/O dependencies into services and handlers.

## Strict Types Without Over-Engineering

- **Model states explicitly:** use discriminated unions (`{ ok: true; value: T } | { ok: false; error: E }`) rather than optional-everything bags or boolean flag combinations.
- **Eliminate `any`:** accept `unknown` at untrusted boundaries (JSON, HTTP, env, CLI) and narrow with type guards or the project's schema validator (e.g., `zod`/`valibot`). Never suppress errors with `@ts-ignore` or `as any`.
- **Keep types simple (KISS):** avoid clever multi-level conditional/mapped types where clear interfaces or small union types suffice.

## DRY & Control Flow

- **Early returns:** keep functions concise (~40–70 lines) and guard invalid states at the top so the main path stays unindented.
- **Extract repeated logic & literals:** when call chains, error formatting, or long inline strings/templates repeat, lift them into a single shared helper or constant module.
- **Async hygiene:** propagate `AbortSignal` through fetch/async flows, avoid floating promises, and clean up timers/streams in `try`/`finally`.
