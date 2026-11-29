# Experience

## How to work
- When executing inline scripts in the shell, pass multiline script code via stdin heredocs (python3 - <<'EOF') instead of python3 -c to prevent shell parsing and quote escaping errors. (2026-11-27 "Validate the token usage calculatoins against this conversa…"; 2026-11-28 "Hello")
- Read target file contents immediately before calling replace_in_file and include sufficient context lines to guarantee target_content is unique. (2026-11-28 "I am now running the latest version of Blitz. Please verify…"; 2026-11-29 "Examine the latest changes in this project and ensure they…")
- Do not run build, formatting, or dependency checking scripts when investigating conceptual or architectural questions; inspect files directly instead. (2026-11-27 "Validate the token usage calculatoins against this conversa…")

## This project
- Run ACP test and coverage targets with an explicit timeout of at least 120s (e.g., timeout_seconds: 120) because subprocess and mock transport initialization exceeds the 30s default limit. (2026-11-28 "Hello"; 2026-11-29 "Examine the latest changes in this project and ensure they…")
- When tools/check_format.sh reports unformatted Go code or out-of-date BUILD files, fix them with bazel run //tools:tidy rather than invoking host gofmt. (2026-11-28 "When enabling antigravity, I get the following error: \"llm.…"; 2026-11-28 "Hello")

