# Blitz Agent Instructions

Blitz is a zero-gimmick, high-performance Go coding agent (kind: software) comprising a fast terminal CLI (`blitz`), a persistent background daemon (`blitzd`), and an Electron desktop IDE.

## How to work here
- **Hermetic Bazel First**: Always use Bazel for builds, tests, and formatting to maintain reproducible, hermetic builds. Avoid calling native host tools (`go`, `pnpm`, `buf`) directly.
- **Verify Before Reporting Done**: Before reporting code changes as ready, staging commits, or pushing, run `.agents/scripts/preflight.sh` and affected `bazel test --config=race` targets (plus `.agents/scripts/test-coverage.sh` or `tools/coverage.sh --keep_going` to verify the 94.0% coverage threshold in `tools/coverage/floor.txt`).
- **Architectural Isolation**: `apps/` depend strictly on `pkg/`, never on each other. Desktop front ends must never depend on `pkg/engine` (enforced via `bazel run //tools:check_deps`).
- **Clean Hygiene**: Every source file requires an Apache license header (`bazel run //tools:license_headers`), doc comments on exported symbols, and formatting passes (`tools/check_format.sh`).
- **Scratch Space**: Working files (downloads, drafts, test data) go in `.agents/scratch/`, which git ignores.

## Specifications
The specifications in `.agents/specs/` (indexed in `.agents/specs/README.md`) define what Blitz must do. When a specification changes, revisit skills with `/skills update` and agents with `/agents update`.

## Build, Test, and Verification Commands
- Build everything: `bazel build //...`
- Run CLI: `bazel run //apps/cli:blitz -- <args>`
- Run daemon: `bazel run //apps/service:blitzd`
- Run all tests: `bazel test --config=race //...`
- Run single test target / test case: `bazel test //pkg/engine/...` or `bazel test //pkg/engine:engine_test --test_filter=TestSpecific`
- Format code: `tools/check_format.sh`
- Tidy build and Go modules: `bazel run //tools:tidy`
- Check dependencies: `bazel run //tools:check_deps`
- Verify license headers: `bazel run //tools:license_headers`
- Check coverage: `tools/coverage.sh --keep_going`
- Update third-party notices: `tools/third_party_notices.sh`

## Workspace Layout
- `apps/`: User-facing applications (`cli/`, `service/`, `desktop/`, `electron/`, `tray/`, `vscode/`).
- `pkg/`: Core shared libraries, engine, protocol, agent runtimes, and ACP adapters.
- `proto/`: Protocol buffer definitions for Connect RPC interfaces.
- `docs/`: Documentation site and architectural specifications (`docs/content/about/specs/`).
- `tools/`: Build, linting, format, coverage, and license validation scripts.
- `.agents/`: Harness configuration, skills, agents, scripts, and specifications.

## Boundaries
- Never invoke host `go`, `pnpm`, or `buf` commands unless explicitly modifying Bazel bootstrap configurations.
- Never decrease test coverage below the required floor (`tools/coverage/floor.txt`).
- Never introduce dependencies between applications or import `pkg/engine` into desktop web UI code.
- Never commit secrets, credentials, or write plaintext API tokens to configuration files; always use the OS keychain / keyring integration.
- Never run destructive commands or force push (`git push -f`, `rm -rf /`).

## Gotchas
- Tests run with `--config=race`; concurrency races or uncoordinated map access will immediately fail CI.
- Always run `.agents/scripts/preflight.sh` (which runs `tools/check_format.sh`, `check_deps`, and `tidy`) and relevant `bazel test --config=race` targets before reporting fixes as ready, staging commits, or pushing, or CI checks will fail.
- Adding third-party Go dependencies requires running `tools/third_party_notices.sh` to update notices.

## Harness Locations
Skills are in `.agents/skills/<name>/SKILL.md`, agents in `.agents/agents/<name>.md`, support scripts in `.agents/scripts/`, and workers in `.agents/workers/`.

## Scripts
- `.agents/scripts/preflight.sh`: Runs format checks, license header checks, dependency isolation checks, and build tidy (`.agents/scripts/preflight.sh`).
- `.agents/scripts/test-coverage.sh`: Runs full test suite with race detector and verifies line coverage meets `floor.txt` (`.agents/scripts/test-coverage.sh`).
- `.agents/scripts/release-check.sh`: Validates preflight checks, third-party notices, test coverage, and clean git state for release (`.agents/scripts/release-check.sh`).

@EXPERIENCE.md
