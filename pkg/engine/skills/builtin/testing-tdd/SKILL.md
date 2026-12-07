---
name: testing-tdd
description: Language-agnostic Test-Driven Development (TDD) cycle enforcing declarative assertions, parameterized tables, boundary fakes, and regression guarantees
tags: [testing, tdd, unit-tests, quality]
version: "2.0.0"
author: "Blitz"
---
# Test-Driven Development (TDD) Protocol

Follow the **Red -> Green -> Refactor** cycle across Go, Python, TypeScript/React, and SQL:

1. **Red Phase (Write Failing Tests First)**
   - Test behavior through the public API using concrete inputs and boundary fakes—not internal implementation details.
   - Use **declarative assertions** (`testify`/`go-cmp`, `pytest` `assert`/`pytest.raises`, Vitest/Jest `expect`, Testing Library `getByRole`) and **parameterized tables** (`t.Run` cases, `@pytest.mark.parametrize`, `it.each`)—never brute-force `if`/`else` branching inside test assertions.
   - Extract repeated setup into clean fixtures/helpers (`t.Helper()`, `@pytest.fixture`, test factories).
   - Run the suite and confirm the new tests fail for the expected reason.

2. **Green Phase (Implement Minimal Compliant Code)**
   - Write the simplest modular code needed to pass—avoid monolithic functions or speculative generalization (KISS/YAGNI).

3. **Refactor Phase (Clean Structure & DRY)**
   - Eliminate duplication across implementation and tests (extract shared helpers, constants, or fixtures), keep files/functions small and flat, and re-run the project's full test suite (with `-race` for Go, typechecks/linters, and real-engine checks for SQL).
