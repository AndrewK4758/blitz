---
paths:
  - "apps/desktop/**"
  - "apps/tray/**"
---

Desktop and tray frontend components must never import `pkg/engine` or internal engine subsystems. All engine communication must route through the daemon Connect RPC protocol (`pkg/client/` or `@connectrpc/connect`). Verify boundaries using `bazel run //tools:check_deps`.
