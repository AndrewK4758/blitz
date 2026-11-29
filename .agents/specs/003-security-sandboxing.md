# 003. Security and Sandboxing

Status: draft
Depends on: 001-overview.md, 002-monorepo-toolchain.md

## Context
Executing LLM-generated commands and applying automated file edits requires robust defense-in-depth. Blitz implements strict OS sandboxing, user approval gates, filesystem boundary enforcement, and secure credential handling.

## Goals
- Prevent unauthorized access or modification to sensitive files outside the workspace.
- Isolate shell commands using kernel sandboxing mechanisms.
- Require explicit developer approvals for mutating actions unless configured otherwise.
- Prevent secret leakage into version control or unencrypted files.

## Non-goals
- Running untrusted malicious code without host isolation guarantees.
- Bypassing approval checks during interactive sessions without developer consent.

## Requirements
- `SEC-01`: On Linux, shell commands must run within Bubblewrap (`bwrap`) containers restricting filesystem and network access according to policy.
- `SEC-02`: On macOS, shell commands must be constrained using Seatbelt sandbox profiles.
- `SEC-03`: File write and delete operations outside the configured workspace root must be blocked by the file sandbox.
- `SEC-04`: An interactive approval gate must prompt developers before executing file modifications or shell commands, offering single-turn, session-long, or permanent approval options.
- `SEC-05`: Every turn that modifies files must create a reversible checkpoint allowing restoration via `/undo`.
- `SEC-06`: Provider API keys must be retrieved from and written to the native OS keychain via `blitz config set-key`.
- `SEC-07`: Pre-commit secret scanning hooks (`blitz security scan-secrets`) must prevent accidental commits containing credentials.

## Done when
Shell execution inside test sandboxes conforms to isolation profiles, file modifications outside workspace boundaries fail with permission errors, and `/undo` reverts file modifications reliably.

## Open questions
- Parity for AppArmor user namespace configuration on upcoming Linux distributions.
