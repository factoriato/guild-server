# Guild server

The server side of [Guild](https://factoriato.com/guild/), an open-source live-ops suite for Unity and Godot games:

- **Squire**: players, cloud saves, Remote Config, Leaderboards and Co-op Sessions (lobbies and a UDP relay);
- **Lantern**: analytics, crash reports and release health;
- **Crossroads**: experiments and gradual rollouts.

It includes the web console, and everything runs on one server with Docker Compose.

The SDKs live in [guild-unity](https://github.com/factoriato/guild-unity) and [guild-godot](https://github.com/factoriato/guild-godot).

## Run it

Needs Docker 24+ with Compose v2.

```sh
git clone https://github.com/factoriato/guild-server.git
cd guild-server/deploy/compose
./guild up                             # writes .env with random secrets, builds, starts, waits until healthy
./guild logs squire | grep setup_token # enter it at http://localhost:8700 to create the owner account
```

[docs/self-hosting.md](docs/self-hosting.md) covers:
- requirements (measured);
- TLS and the relay port;
- settings;
- **backups and restore** (`./guild backup`, `./guild restore`);
- upgrades and troubleshooting.

## Layout

| Path | What |
|---|---|
| `services/` | Go services: `squire`, `lantern`, `crossroads`, `relay` |
| `internal/` | Shared Go packages: scopes, auth, database, object storage, health probes, assignment |
| `contracts/` | OpenAPI 3.1 contracts (the source of truth), the event schema and shared SDK test vectors |
| `apps/console/` | The console (React, TypeScript, Vite); its nginx image is also the gateway |
| `deploy/compose/` | Docker Compose for the whole suite and the `./guild` helper |
| `docs/` | Self-hosting, the SDK guide, the API reference (`docs/api/`), the technical design and decisions (`docs/adr/`) |
| `e2e/` | Playwright journeys for the console |

## Develop

- Go 1.27, Node 22, Docker.
- Unit tests: `go test ./...`
- Integration tests need PostgreSQL, ClickHouse and S3-compatible storage; they're skipped unless configured: `go test -tags integration ./...` with `GUILD_TEST_POSTGRES_URL`, `GUILD_TEST_CLICKHOUSE_URL` and `GUILD_TEST_S3_*` set (see `internal/testutil/fixtures.go`).
- Console: `cd apps/console && npm ci && npm run build`. After changing a contract, run `npm run gen:api`.
- Database queries are generated with sqlc: `go generate ./...`.
- End to end: `e2e/run.sh` starts a fresh stack (**it deletes the local stack's data**) and runs the console journeys. `deploy/compose/tests/backup-restore.sh` proves backup and restore.

## Licence

AGPL-3.0 (see `LICENSE`). If you run a modified Guild server for others over a network, you must offer them your changes. The SDKs are MIT-licensed, so games can ship them freely. The Guild names and logos are not covered by these licences; see [TRADEMARKS.md](TRADEMARKS.md).
