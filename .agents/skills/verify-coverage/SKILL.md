---
name: verify-coverage
description: Runs the local test suite with race detection and verifies that test coverage meets or exceeds the required 94% floor
---

# Verify Coverage

Runs all project Go unit and integration tests under the race detector, aggregates LCOV test coverage metrics, and guarantees coverage remains at or above the 94% threshold.

Serves:
- `.agents/specs/001-overview.md`
- `.agents/specs/002-monorepo-toolchain.md`

## Procedure

1. **Run coverage script**:
   ```bash
   .agents/scripts/test-coverage.sh
   ```

2. **Run targeted tests during active debugging**:
   When working on specific packages or subtests:
   ```bash
   bazel test --config=race //pkg/engine/...
   bazel test --config=race //pkg/engine:engine_test --test_filter=TestSpecificCase
   ```

3. **Inspect coverage deficits**:
   If overall line coverage drops below the floor defined in `tools/coverage/floor.txt`:
   - Inspect `docs/data/coverage.json` or run `tools/coverage.sh --keep_going` to locate packages and files lacking test coverage.
   - Author additional table-driven Testify tests covering uncovered branches and error paths.

4. **Re-verify after adding tests**:
   Ensure the coverage script exits cleanly with code 0 before concluding work.
