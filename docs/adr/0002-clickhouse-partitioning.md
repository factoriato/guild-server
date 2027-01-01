# 0002: ClickHouse: partition by day, tenant in the sort key

Status: accepted, 1 Jan 2027.

## Context
IMPLEMENTATION_PROMPT §4 asks for ClickHouse tables "with TTLs and partitioning by tenant, game and day". In ClickHouse every partition is a separate set of parts on disk. Partitioning by `(org, game, day)` multiplies partitions by the number of tenants and games: 1,000 games × 400 days is 400,000 partitions, far above ClickHouse's guidance (keep partitions in the hundreds to low thousands). That makes inserts slow ("too many parts") and merges expensive.

## Decision
- `PARTITION BY day`.
- `ORDER BY (org_id, game_id, env_id, day, …)`: each tenant's data is stored contiguously, so per-tenant reads and deletes touch only that tenant's ranges.
- Retention per tenant uses a **per-row TTL** (`day + toIntervalDay(retention_days)`), with `retention_days` stamped on write from the environment's tier. A tier reduction runs a targeted `ALTER TABLE … DELETE` for that tenant (TECH_SPEC §6.2).
- Player deletion uses lightweight `DELETE … WHERE org_id AND game_id AND env_id AND player_id IN (…)` in batches (TECH_SPEC §8.2).

## Consequences
- Scope isolation still holds: every query filters on the leading sort-key columns, and tests enforce it.
- Dropping a whole tenant is a mutation, not a `DROP PARTITION`; this is rare (org deletion) and acceptable.
- Managed hosting with very large tenants could later give them dedicated tables or clusters without changing the API.
