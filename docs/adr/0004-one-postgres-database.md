# 0004: One Postgres database with a schema per product

Status: accepted, 1 Jan 2027.

## Context
Squire, Lantern and Crossroads share accounts, scope and player identity (PRD §1). Crossroads ships variants by publishing Remote Config versions, and Squire serves the running experiments with the config.

## Decision
- One database `guild` with schemas `core` (accounts, orgs, games, keys, audit, quotas, probes), `squire`, `lantern` (metadata) and `crossroads`.
- All migrations live in `internal/db/migrations` and are embedded in every binary; each service applies pending migrations at startup under goose's Postgres session lock.
- Cross-product reads go through shared Go packages (`internal/…`), not through another service's HTTP API, where they're on the request path (session checks, the config snapshot).

## Consequences
- One backup and restore covers all relational data.
- Services are deployed together at the same version (one release train, PRD §8.6). Splitting databases later is possible because each table belongs to one schema owner.
