# 0001: Go module path and public repository layout

Status: accepted, 1 Jan 2027.

## Context
The servers are developed in the private monorepo `factoriato/guild` and published to the public `factoriato/guild-server` (IMPLEMENTATION_PROMPT §M8). Go import paths must resolve in the public repository, where people build and contribute.

## Decision
- The Go module is at the monorepo root with the path **`github.com/factoriato/guild-server`**.
- The publish workflow copies `go.mod`, `go.sum`, `services/`, `internal/`, `contracts/`, `apps/console/`, `deploy/`, `Dockerfile` and the self-hosting docs to the root of `guild-server` with the same layout, so every import path is unchanged.
- `internal/` and `contracts/` are published with the servers. The prompt's table lists `services/`, `apps/console/` and `deploy/`, but the services can't build without the shared packages and the contracts they're generated from.

## Consequences
- `go install github.com/factoriato/guild-server/services/squire/cmd/squire@vX` works once the repository is public.
- Nothing under `internal/` or `services/` may import code that isn't published (SDKs, website, design).
