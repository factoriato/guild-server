# Architecture decision records

One file per decision that deviates from, or makes concrete, `docs/IMPLEMENTATION_PROMPT.md` §4 or `docs/TECH_SPEC.md`. Format: context, decision, consequences. Numbered in order; never renumber.

| ADR | Title |
|---|---|
| [0001](0001-go-module-path-and-public-layout.md) | Go module path and public repository layout |
| [0002](0002-clickhouse-partitioning.md) | ClickHouse: partition by day, tenant in the sort key |
| [0003](0003-gateway-and-path-prefixes.md) | One gateway and service path prefixes |
| [0004](0004-one-postgres-database.md) | One Postgres database with a schema per product |
| [0005](0005-seaweedfs-instead-of-minio.md) | SeaweedFS instead of MinIO for local object storage |
