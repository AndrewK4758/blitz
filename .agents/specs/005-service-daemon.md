# 005. Service Daemon (`blitzd`)

Status: draft
Depends on: 001-overview.md, 002-monorepo-toolchain.md, 003-security-sandboxing.md, 004-engine-core.md

## Context
`blitzd` is a per-user background daemon that manages long-running agent workspaces, brokers approvals across multiple attached client interfaces, and executes scheduled autonomous jobs/workers.

## Goals
- Allow seamless switching between CLI and desktop interfaces for active sessions.
- Manage workspace sessions and state persistently across client disconnections.
- Run scheduled background jobs according to cron or periodic intervals.

## Non-goals
- Multi-tenant cloud hosting or remote network-exposed unauthenticated RPC.
- Running root or elevated system administration tasks.

## Requirements
- `SRV-01`: The service must communicate with clients over local domain sockets / named pipes using Connect-protocol gRPC APIs.
- `SRV-02`: Active sessions initiated in the CLI or desktop must be resumeable and observable from other attached front ends.
- `SRV-03`: The service must include an approval broker that routes approval requests to the currently active front end or desktop notification.
- `SRV-04`: Scheduled background workers configured via `WORKER.md` must execute tasks autonomously within sandboxed boundaries.
- `SRV-05`: The service must support OS login item management via `blitz service install` (systemd user unit on Linux, launchd agent on macOS).

## Done when
`blitzd` starts as a background service, accepts client connections over Connect RPC, maintains session state during client restarts, and runs scheduled workers accurately.

## Open questions
- Reconnect and state recovery latency on low-resource machines after sleep/wake cycles.
