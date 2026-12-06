---
name: add-connect-rpc
description: Steps to author or update protobuf schemas and implement Connect RPC handlers between client, daemon, and UI
---

# Add or Modify Connect RPC

Manages modifications to Connect RPC contracts in `proto/`, generates Go and TypeScript bindings, and implements handlers in `pkg/service/` and clients in `pkg/client/` or `apps/desktop/`.

Serves:
- `.agents/specs/005-service-daemon.md`
- `.agents/specs/006-cli-tui.md`
- `.agents/specs/007-desktop-app.md`

## Procedure

1. **Modify or author Protobuf definitions**:
   - Edit proto files under `proto/blitz/v1/` (e.g. `proto/blitz/v1/session.proto`, `proto/blitz/v1/workspace.proto`, `proto/blitz/v1/config.proto`).
   - Format and validate proto linting via Bazel:
     ```bash
     bazel run //tools:buf -- format -w
     bazel test //proto/blitz/v1:blitzv1_proto_lint
     ```

2. **Regenerate code bindings**:
   - Update Bazel BUILD rules if adding new proto packages:
     ```bash
     bazel run //:gazelle
     ```
   - Compile protobuf targets:
     ```bash
     bazel build //proto/...
     ```

3. **Implement Go daemon handlers**:
   - Implement the RPC interface in `pkg/service/server/`.
   - Ensure context cancellation, timeout propagation, and error wrapping use standard Connect error codes (`connect.CodeNotFound`, `connect.CodePermissionDenied`, etc.).

4. **Verify client and server integration**:
   - Add table-driven tests under `pkg/service/server/` or `pkg/client/` using Testify.
   - Run dependency checks to ensure front ends or clients do not violate boundary rules:
     ```bash
     bazel run //tools:check_deps
     ```
