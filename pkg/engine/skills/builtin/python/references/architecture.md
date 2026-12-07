# Python Architecture, Modularity & DRY/KISS

## Module Decomposition

- **Split by domain responsibility:** keep modules focused (~300–450 lines) rather than dumping routes, models, parsing, and formatting into one file. Promote cohesive multi-file subsystems to packages with explicit public exports in `__init__.py`.
- **No import-time side effects:** avoid I/O, network calls, or global singletons at module import time; gate scripts behind `if __name__ == "__main__":` or `[project.scripts]`.
- **Dependency injection:** pass clients, clocks, and config into functions or classes rather than reading module globals.

## Complexity, DRY & KISS

- **Guard clauses & small functions:** prefer early returns over deep nesting (<= 3–4 indent levels); split functions past ~50–70 lines into named steps.
- **Extract shared utilities & data:** avoid duplicating multi-step call patterns or repeating long inline strings (SQL, prompts, HTML/JSON templates). Move shared logic into small helper functions and long static text into constants or package data files.
- **Choose the simplest construct:** use comprehensions over `map`/`filter` with lambdas, `pathlib.Path` over `os.path`, `enumerate`/`zip` over manual indexing, and `dataclasses` (or the project's Pydantic/attrs) over untyped nested `dict`s.

## Typing, Errors, Async & Data Work

- **Types:** annotate public functions, methods, and return types using the project's Python version syntax (`X | None`, `Sequence[str]`, `Protocol` for structural interfaces).
- **Exceptions:** subclass a package-specific base exception when callers need to catch domain errors; catch specific exceptions only, never bare `except:`; chain with `raise DomainError(...) from err`.
- **Async & resources:** use `with` / `async with` for files, locks, and connections; never call blocking sync I/O inside `async def`.
- **Data & notebooks:** keep notebook cells re-runnable top-to-bottom, vectorize pandas/numpy operations instead of row loops, and pin random seeds where reproducibility matters.
