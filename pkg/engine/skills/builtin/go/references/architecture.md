# Go Architecture, Modularity & DRY/KISS

## File & Package Layout

- **One package per directory**, named for what it provides (`invoice`, not `utils`, `common`, or `helpers`). Use `internal/` for packages external modules must not import, and `cmd/<name>/main.go` for binaries.
- **Keep files focused (~300–500 lines):** split large packages along cohesive boundaries (e.g., `store.go`, `validate.go`, `render.go`, `errors.go`) instead of accumulating a monolithic file.
- **No hidden package-level mutable state:** inject dependencies via structs or parameters so tests run in parallel without cross-test interference.

## Complexity, DRY & KISS

- **Flat control flow:** keep functions short (~40–80 lines) and cyclomatic complexity low (<= 10–12). Use guard clauses and early returns rather than nested `if`/`else` pyramids.
- **Reuse before writing:** run `lsp` `symbols` or `search_workspace` before introducing a helper, parser, or client wrapper.
- **Extract shared helpers & constants:** when a multi-step call sequence, validation, or long-form string/query/prompt repeats (or approaches 3+ uses), extract a small helper function, constant, or `//go:embed` template file. Don't over-abstract a one-off into unnecessary generics or interface hierarchies.

## Errors, Interfaces, Context & Concurrency

- **Errors:** wrap with context (`fmt.Errorf("reading %s: %w", path, err)`), inspect with `errors.Is`/`errors.As`, and expose sentinel errors (`var ErrNotFound = errors.New(...)`) when callers branch on them. Handle each error once.
- **Interfaces:** small (1–3 methods), defined in the consuming package, not alongside the implementation. Accept interfaces, return concrete structs.
- **Context:** `ctx context.Context` is the first parameter of I/O or blocking functions, never stored in structs, and checked via `select` on `ctx.Done()` in loops.
- **Concurrency & resources:** every goroutine has an owner (`sync.WaitGroup`, `errgroup.Group`) and shutdown path. Place `sync.Mutex` directly above the fields it protects. `defer f.Close()` immediately after opening; check errors on `Close()` for writers.
