---
name: check-preflight
description: Runs format, license header, dependency isolation, and build tidy checks before staging or committing changes
---

# Preflight Verification

Ensures code adheres to monorepo hygiene, licensing, formatting, and dependency isolation standards before git commit or pull request creation.

Serves:
- `.agents/specs/002-monorepo-toolchain.md`

## Procedure

1. **Run the preflight script**:
   ```bash
   .agents/scripts/preflight.sh
   ```

2. **If format checks fail (`tools/check_format.sh`)**:
   - For Go format issues: run Bazel's gofmt to format modified files:
     ```bash
     goroot="$(bazel run --noshow_progress @rules_go//go -- env GOROOT)"
     "$goroot/bin/gofmt" -w <path-to-file>
     ```
   - For BUILD file discrepancies: regenerate Bazel targets:
     ```bash
     bazel run //:gazelle
     ```
   - For missing Apache license headers: apply missing headers:
     ```bash
     bazel run //tools:license_headers
     ```

3. **If dependency check fails (`//tools:check_deps`)**:
   - Inspect output to identify forbidden cross-app dependencies or front-end imports of `pkg/engine`.
   - Refactor imported symbols into `pkg/` shared libraries.

4. **If build tidy fails (`//tools:tidy`)**:
   - Run `bazel run //tools:tidy` to re-sync `MODULE.bazel.lock` and Go dependencies.
