# Self-hosting Guild

Run the whole Guild suite on one server with Docker Compose:
- Squire, Lantern and Crossroads;
- the console, which is also the gateway;
- the co-op relay;
- PostgreSQL, ClickHouse and SeaweedFS.

Everything is in `deploy/compose/`, started by the `./guild` helper.

## Requirements

| | |
|---|---|
| Software | Linux (or macOS for testing) with Docker 24+ and Docker Compose v2, and `git` |
| Recommended minimum | **2 vCPUs, 4 GB RAM, 20 GB disk** |
| Network | TCP 443 through your TLS proxy (console, SDK, API); UDP 7777 for the co-op relay |
| Outbound | None needed at runtime. Building the images downloads Go modules, npm packages and base images. |

Measured on a 4-vCPU, 8 GB VM ([TECH_SPEC §13](TECH_SPEC.md#13-cost-and-capacity-figures)):
- The whole suite idles at about 610 MiB of memory.
- It sustained about **22,400 events/s** through the gateway with peak memory around 840 MiB. One minute at that rate is more than a day of events for a game with 12,500 daily players.
- Analytics take about 45 MB of disk per million events.

## Install

```sh
git clone https://github.com/factoriato/guild-server.git
cd guild-server/deploy/compose
./guild up
```

`./guild up` does three things:
1. The first time, it writes `.env` from `.env.example` with new random secrets.
2. It builds the images from the checkout.
3. It starts the stack and waits until every service is healthy (up to 5 minutes).

The console is at `http://localhost:8700` on the server.

**Back up `.env` right away.** `GUILD_MASTER_KEY` encrypts signing keys and export credentials; without it, a restored database can't use them.

| Command | What it does |
|---|---|
| `./guild up` | Create `.env` if needed, build, start, wait until healthy |
| `./guild status` | Service health |
| `./guild logs [service]` | Follow logs |
| `./guild down` | Stop. Data stays in the Docker volumes `guild_postgres`, `guild_clickhouse`, `guild_objects`. |
| `./guild backup [dir]` | Live backup (see below) |
| `./guild restore <dir>` | Restore a backup into this installation |

## First-run setup

Until the first account exists, the console asks for a setup token, which Squire prints in its log:

```sh
./guild logs squire | grep setup_token
```

Enter it, then create the owner account and organization. You can set `GUILD_SETUP_TOKEN` in `.env` beforehand instead.

After setup, sign-up is by invitation (`GUILD_SIGNUP=invite`): Owners and Admins invite people from **Members**. Guild doesn't send real email in this version. Invite links are written to the Squire log and to the bundled Mailpit inbox on `http://localhost:8025`, which only listens on the server itself.

## Put it on the internet

The gateway listens on `127.0.0.1:8700` only. Put a TLS proxy in front, set the public addresses in `.env`, and run `./guild up` again:

```sh
GUILD_PUBLIC_URL=https://guild.example.com
SQUIRE_RELAY_PUBLIC_ADDR=guild.example.com:7777
```

Caddy (it gets certificates by itself):

```
guild.example.com {
    reverse_proxy 127.0.0.1:8700
}
```

nginx:

```nginx
server {
    listen 443 ssl;
    server_name guild.example.com;
    ssl_certificate     /etc/ssl/guild.example.com/fullchain.pem;
    ssl_certificate_key /etc/ssl/guild.example.com/privkey.pem;
    client_max_body_size 2m;   # crash reports are up to 1 MB

    location / {
        proxy_pass http://127.0.0.1:8700;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto https;
    }
}
```

Open UDP 7777 in the firewall for the relay. Paths under `/*/internal/` are never routed by the gateway (ADR 0003).

## Settings

All settings are in `.env`, documented in `.env.example`. The most common:

| Setting | Default | Meaning |
|---|---|---|
| `GUILD_PUBLIC_URL` | `http://localhost:8700` | Address used by people, game builds and invite links |
| `GUILD_HTTP_BIND` / `GUILD_HTTP_PORT` | `127.0.0.1` / `8700` | Where the gateway listens |
| `GUILD_SIGNUP` | `invite` | `open` lets anyone who reaches the console sign up |
| `LANTERN_DEFAULT_PRODUCTION_TIER` | `starter` | Retention for new Production environments. `starter`: 90 days raw, 13 months summaries, 90 days crashes. `pro`: 13 months, 25 months and 13 months. Development environments keep 7 days raw, 30 days summaries and 7 days crashes. |
| `SQUIRE_RELAY_PUBLIC_ADDR` | `127.0.0.1:7777` | Relay address handed to game clients |
| `RELAY_UDP_PORT` / `RELAY_REGION` | `7777` / `local` | Relay port on the host, and the region name shown in the console |
| `GUILD_MODE` | `production` | `dev` relaxes cookie security on localhost and logs generated values. Don't use it on a server. |

Usage (requests, events, storage, relay traffic, crash reports) is metered per organization and shown under **Overview › Usage this month**. There are no limits by default. The console can't set limits yet; to cap an organization, add a row with SQL. Requests over a limit get `429 quota_exceeded`, events are sampled, and storage writes get `507`.

```sh
docker compose exec postgres psql -U guild -d guild -c \
  "INSERT INTO core.org_limits (org_id, metric, lim) VALUES ('org_…', 'requests', 50000000)
   ON CONFLICT (org_id, metric) DO UPDATE SET lim = EXCLUDED.lim"
```

Metrics are `requests`, `events_ingested`, `storage_bytes`, `relay_bytes` and `crash_reports`. The organization ID is in the console's address bar.

## Backups

`./guild backup [dir]` runs while Guild is running, with no downtime, and writes (default `backups/<UTC time>/`):

| File | Contents |
|---|---|
| `postgres.dump` | `pg_dump -Fc` of the `guild` database: accounts, games, keys, players, saves, config, leaderboards, lobbies, experiments, funnels, audit log |
| `clickhouse/<table>.native` | Every row of each Lantern table (events, crashes, summaries), including parts moved to the cold tier. `counts.txt` has each file's row count. |
| `objects.tar` | The crash-report and export buckets |
| `env` | A copy of `.env` |
| `SHA256SUMS` | Checksums, verified before a restore |

A backup contains `.env` and player data. Store it encrypted, off the server, for example `restic` or `borg` to another machine or bucket, and keep several days. Rows written while a backup runs may or may not be included; each file is internally consistent.

Automate it with cron, for example at 03:30 every day, keeping 14 days:

```cron
30 3 * * * cd /srv/guild-server/deploy/compose && ./guild backup >>/var/log/guild-backup.log 2>&1 && find backups -mindepth 1 -maxdepth 1 -mtime +14 -exec rm -rf {} +
```

## Restore

```sh
cd guild-server/deploy/compose
./guild restore /path/to/backups/20270101T033000Z
```

Restore **replaces** the data of this installation:
1. It verifies the checksums.
2. It checks that `.env` has the backup's `GUILD_MASTER_KEY`. With no `.env`, it uses the backup's copy; with a different key, it stops.
3. It starts the stack so the schema exists, then stops the Guild services.
4. It restores PostgreSQL (`pg_restore --clean`) and reloads every ClickHouse table, checking that the row counts match the backup.
5. It restores the objects and starts everything again.

To move to a new server, install Guild there (clone, no `./guild up` needed), copy the backup over, and run `./guild restore`.

`deploy/compose/tests/backup-restore.sh` proves the round trip. It backs up a running stack, deletes every volume and `.env`, restores, and compares:
- PostgreSQL row counts;
- ClickHouse row counts;
- stored objects;
- `.env`;
- a console sign-in.

CI runs it after the end-to-end journeys.

## Upgrades

1. Read the release notes ([CHANGELOG.md](../CHANGELOG.md)) for anything marked **Action needed**.
2. Back up: `./guild backup`.
3. Check out the new release and restart:

   ```sh
   git fetch --tags
   git checkout vX.Y.Z
   cd deploy/compose && ./guild up
   ```

Database migrations (PostgreSQL and ClickHouse) are embedded in the services and run at startup; every migration is forward-only. To go back, check out the previous release and restore the backup taken before the upgrade.

New settings arrive in `.env.example`. `./guild up` never overwrites an existing `.env`, so compare the two after upgrading:

```sh
diff <(grep -o '^[A-Z_]*=' .env.example) <(grep -o '^[A-Z_]*=' .env)
```

## Troubleshooting

| Symptom | Check |
|---|---|
| `./guild up` times out | `./guild status`, then `./guild logs <service>`. ClickHouse needs its `nofile` ulimit. On small hosts, first builds can take 10 minutes. |
| The console says "Enter the setup token" | `./guild logs squire \| grep setup_token`. The token is printed only while no account exists. |
| Games can't reach the server | `GUILD_PUBLIC_URL` must be the address players use, with `https://` behind your proxy. |
| Co-op lobbies start but players never connect | UDP 7777 must be open, and `SQUIRE_RELAY_PUBLIC_ADDR` must be reachable from players' networks. The console's Co-op page shows relay health. |
| A service shows "Down" on Overview | The console only shows what its probes observe, every 30 s. The service's log says why. |
| Disk filling up | Analytics retention is per environment (see Settings). Check `docker system df`; old images from previous builds can be removed with `docker image prune`. |

## What's running

| Service | Image | Role |
|---|---|---|
| `console` | built from `apps/console` | Web console and gateway on :8700 |
| `squire` | built from `services/squire` | Accounts, players, storage, Remote Config, Leaderboards, Co-op lobbies |
| `lantern` | built from `services/lantern` | Events, crashes, summaries, retention, exports |
| `crossroads` | built from `services/crossroads` | Experiments, rollouts, results, guardrails |
| `relay` | built from `services/relay` | Co-op UDP relay |
| `postgres` | `postgres:16-alpine` | Relational data (schemas `core`, `squire`, `lantern`, `crossroads`) |
| `clickhouse` | `clickhouse/clickhouse-server:26.8-alpine` | Analytics; parts older than 30 days move to the object store |
| `objects` | `chrislusf/seaweedfs:4.60` | S3-compatible storage: crash reports, exports, ClickHouse cold tier |
| `mailpit` | `axllent/mailpit:v1.35.1` | Catches outgoing email (invites) |
