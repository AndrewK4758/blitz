# Experience

## How to work
- When executing inline scripts in the shell, pass multiline script code via stdin heredocs (python3 - <<'EOF') instead of python3 -c to prevent shell parsing and quote escaping errors. (2026-11-27 "Validate the token usage calculatoins against this conversa…"; 2026-11-28 "Hello")
- Read target file contents immediately before calling replace_in_file and include sufficient context lines to guarantee target_content is unique. (2026-11-28 "I am now running the latest version of Blitz. Please verify…"; 2026-11-29 "Examine the latest changes in this project and ensure they…")
- Do not run build, formatting, or dependency checking scripts when investigating conceptual or architectural questions; inspect files directly instead. (2026-11-27 "Validate the token usage calculatoins against this conversa…")

## This project
- Run ACP test and coverage targets with `timeout_seconds: 120` or higher, and full `bazel test --config=race //...` or `.agents/scripts/test-coverage.sh` runs with `timeout_seconds: 1800`, because subprocess startup exceeds 30s and full suite runs can exceed the 10m0s default. (2026-11-28 "Hello"; 2026-11-29 "Examine the latest changes in this project and ensure they…"; 2026-12-10 "Create a new branch for harness-mm")
- When tools/check_format.sh reports unformatted Go code or out-of-date BUILD files, fix them with bazel run //tools:tidy rather than invoking host gofmt. (2026-11-28 "When enabling antigravity, I get the following error: \"llm.…"; 2026-11-28 "Hello")
- `gopls` and `typescript-language-server` are not installed on PATH here, so `lsp` fails for Go and TypeScript; use `graph_workspace`, `search_workspace`, `grep`, and `read_file` instead. (2026-12-10 "Grab the feat/external-dirs branch and do a code review of…"; 2026-12-10 "Create a new branch for harness-mm")
- Bazel symlinks (`bazel-blitz/`) and `execroot`/`testlogs` paths resolve outside the workspace and fail in `list_files`, `read_file`, and `grep`; inspect Bazel test logs or external dependencies via `run_shell_command` instead. (2026-12-10 "Grab the feat/external-dirs branch and do a code review of…"; 2026-12-10 "Create a new branch for harness-mm")
- When model tiering is enabled, pass `tier: "frontier"` when invoking `coder` for multi-file Go/Bazel changes; mid-tier `coder` escalated on 100% of tasks (averaging 38.5 calls and $1.86/task). (2026-12-10 "Grab the feat/external-dirs branch and do a code review of…"; 2026-12-10 "Create a new branch for harness-mm")

