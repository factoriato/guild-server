# Tech spec: Guild v1

Status: v1.0, 1 Jan 2027. This is the concrete version of PRD §9 for the v1 build scope (PRD §6). Where this spec and the PRD disagree, the PRD wins and this spec gets fixed. Deviations from `docs/IMPLEMENTATION_PROMPT.md` §4 are recorded as ADRs in `docs/adr/`.

## 1. Services

One Go module (`github.com/factoriato/guild-server`, see ADR 0001) at the repository root. Each service is one static binary and one container image built from the shared `Dockerfile`.

| Service | Binary | Port (default) | Owns |
|---|---|---|---|
| **squire** | `services/squire/cmd/squire` | HTTP 8080 | Developer accounts, sessions, organizations, members, invites, games, environments, API keys, audit log, quotas, probes, players, storage, Remote Config, Leaderboards, Co-op lobbies, module switches |
| **lantern** | `services/lantern/cmd/lantern` | HTTP 8081 | Event ingestion, schema registry, daily summaries, funnels, crashes, release health, retention jobs, export |
| **crossroads** | `services/crossroads/cmd/crossroads` | HTTP 8082 | Experiments, rollouts, assignment, results, guardrails |
| **relay** | `services/relay/cmd/relay` | UDP 7777, HTTP 8083 | Co-op Sessions UDP relay, per-session telemetry |
| **console** | `apps/console` (nginx image) | HTTP 8700 | Console SPA and the **gateway**: routes `/squire/*`, `/lantern/*`, `/crossroads/*` and `/relay/*` to the services, so the console and the SDKs need one base URL (ADR 0003) |

Every service exposes:
- `GET /<service>/healthz`: liveness. It returns `200 {"status":"ok"}` once the process is serving.
- `GET /<service>/readyz`: readiness. It returns `200` only when its own dependencies (Postgres, ClickHouse, object storage) answer, with per-dependency results.
- `GET /<service>/version`: build version and commit.

Each service runs its own scheduled jobs in-process (retention, rollups, deletion, probes), coordinated with Postgres advisory locks so only one replica runs a job at a time, and one job at a time per process (a job holds a connection for its lock while its work uses others; parallel jobs could exhaust the pool). Each process uses a pool of 20 Postgres connections unless `pool_max_conns` is set in the URL. There's no separate worker or queue in v1.

Configuration comes only from environment variables, prefixed per product (`GUILD_*` for shared settings, `SQUIRE_*`, `LANTERN_*`, `CROSSROADS_*`, `RELAY_*` where the setting belongs to one service). `deploy/compose/.env.example` lists every variable with its default. Secrets never have defaults in code; a missing secret is a startup error, except in `GUILD_MODE=dev`, where generated values are logged once.

## 2. Storage layout

| Store | Used for | Notes |
|---|---|---|
| **PostgreSQL 16**, one database `guild` | Accounts, orgs, games, keys, audit, quotas, probes, players, storage, config, leaderboards, lobbies, experiments, Lantern metadata (schema registry, funnels, export jobs) | Schemas `core`, `squire`, `lantern`, `crossroads` (ADR 0004). Migrations are versioned SQL in `internal/db/migrations`, embedded in every binary and applied at startup under an advisory lock (goose). Queries use `sqlc`. |
| **ClickHouse** | Lantern events, crash metadata, summaries, experiment exposure | Database `lantern`. Sorted by tenant, game, environment; partitioned by day; TTL per row; older parts moved to object storage (ADR 0002). |
| **S3-compatible object storage** (MinIO locally) | Crash payloads, exports, backups, ClickHouse cold tier | Buckets `guild-crashes`, `guild-exports`, `guild-backups`, `guild-lantern-cold`. Every key starts with `<org>/<game>/<env>/`. |

No Redis. Caches are in-process with short TTLs and always keyed by scope.

## 3. Scope model

Everything customer-owned belongs to exactly one **scope**: `org_id / game_id / env_id`.

- IDs are prefixed random strings: `org_…`, `gam_…`, `env_…`, `usr_…` (developer), `key_…`, `lb_…`, `exp_…`. Players use `p_` + 8 hex (BRIEF), unique per environment. A game also has a human project ID such as `sc-7c2e91` (slug prefix + 6 hex).
- An environment is `development` or `production`; every game gets both on creation.
- **Tables:** every scoped table has `org_id`, `game_id` and `env_id` columns (or `org_id`/`game_id` for game-level rows such as module switches), a foreign key to the environment, and indexes that start with the scope.
- **Queries:** every sqlc query on a scoped table takes the full scope as parameters. `internal/db/scopecheck_test.go` parses `queries/*.sql` and fails the build if a query on a scoped table lacks `org_id =` and `env_id =` (or `game_id =` for game-level tables).
- **Middleware:** `internal/scope` resolves the scope once per request and puts a `scope.Scope` in the context. Handlers never read IDs from the body to pick a scope.
  - Console requests: the path carries `/orgs/{org}/games/{game}/envs/{env}/…`. The middleware checks that the session user is a member of `org`, that `game` belongs to `org` and `env` to `game`, and evaluates the role permission. Any mismatch returns `404 not_found` (not 403), so IDs from other tenants can't be probed.
  - Game client requests: the public key (`X-Guild-Key: pk_…`) identifies the game and environment. It's **not** identity. Player calls also need a player access token whose `org`, `game`, `env` claims must equal the key's scope; a mismatch returns `401 scope_mismatch`.
  - Server key requests: `Authorization: Bearer sk_…` resolves to a scope and a server role.
- **Tokens, cache keys, storage keys and events** all carry the scope: JWT claims `org`, `game`, `env`; cache keys `"<org>/<game>/<env>/…"`; object keys `<org>/<game>/<env>/…`; ClickHouse rows `org_id, game_id, env_id`.
- **Tests:** `internal/scope` and every service have cross-org, cross-game and cross-environment tests that expect the fail-closed response.

## 4. Accounts, roles and keys

### 4.1 Developers
- Email and password, hashed with **argon2id** (m=64 MiB, t=3, p=2, 16-byte salt, 32-byte key), parameters stored with the hash so they can be raised later.
- Sessions: random 32-byte token in an `httpOnly`, `Secure` (except on `http://localhost`), `SameSite=Lax` cookie `guild_session`. Only the SHA-256 of the token is stored in `core.sessions`. Lifetime is 14 days, sliding; sign-out and password change revoke sessions.
- CSRF: every console mutation needs the header `X-Guild-CSRF` equal to the `guild_csrf` cookie (double submit) and an `Origin` that matches `GUILD_PUBLIC_URL`.
- Rate limits: sign-in 10/min per IP and per email, in-process token buckets.
- **First-run setup:** when `core.users` is empty, `POST /squire/api/setup` creates the owner account and first organization. It's refused once any user exists. In production mode it also needs `GUILD_SETUP_TOKEN`, printed in the server log at first start.
- Sign-up after setup is **invite-only** by default; `GUILD_SIGNUP=open` lets anyone create an account (with no organization until they create one).
- Invites: an Owner or Admin invites an email with a role; the invite is a random token (hash stored), valid 7 days, accepted by signing up or signing in with that email. Emails go to the log and to Mailpit in Compose (`GUILD_SMTP_URL`); no real email is sent in v1.

### 4.2 Roles (from `console-billing.html`)

Roles apply to every game in the organization.

| Permission | Owner | Admin | Developer | Viewer |
|---|---|---|---|---|
| Read dashboards, players, config, experiments | ✓ | ✓ | ✓ | ✓ |
| Export player data | ✓ | ✓ | ✓ | — |
| Edit Development (config, storage, players, leaderboards, lobbies, experiments) | ✓ | ✓ | ✓ | — |
| Edit Remote Config **drafts** in Production | ✓ | ✓ | ✓ | — |
| **Publish** Remote Config, start/ship experiments, change rollouts in Production | ✓ | ✓ | — | — |
| Other Production writes (ban, reset, delete player, end session) | ✓ | ✓ | — | — |
| Public client keys (create, revoke) | ✓ | ✓ | Development only | — |
| **Server keys** (create, revoke) | ✓ | ✓ | — | — |
| Switch built-in modules on or off | ✓ | ✓ | Development only | — |
| Games and environments settings, retention tier | ✓ | ✓ | — | — |
| Members and invites | ✓ | ✓ (not Owners) | — | — |
| Delete organization, transfer ownership | ✓ | — | — | — |

The matrix lives in one place, `internal/auth/permissions.go`, as `Can(role, action, envKind) bool`. The console reads it from `GET /squire/api/me/permissions` so the UI hides or disables what the API would refuse. A table-driven test covers every cell.

### 4.3 API keys
- **Public client key** `pk_dev_…` / `pk_live_…`: 24 random base62 chars, shown in full any time (it ships in game builds). It identifies game and environment only.
- **Server key** `sk_dev_…` / `sk_live_…`: 32 random chars, shown once, stored as SHA-256. Server keys can call server-only endpoints (global storage writes, validated score submission, player admin).
- Revocation is immediate (checked on each request; the in-process key cache has a 10 s TTL).

### 4.4 Audit log
Every change to accounts, members, games, environments, keys, module switches, config publishes, experiments, player admin actions and retention settings writes one row to `core.audit_log` in the same transaction: `at, org_id, game_id, env_id, actor (usr_… | key_… | system), action, target, before, after (jsonb, secrets redacted), ip`. Retention is 1 year (job `audit-retention`, daily).

## 5. Squire

### 5.1 Player auth
- `POST /squire/v1/auth/anonymous` creates a player and returns tokens.
- `POST /squire/v1/auth/device {device_id}` signs in or creates the player bound to that device ID (unique per environment).
- `POST /squire/v1/auth/refresh {refresh_token}` rotates the refresh token. Reusing an old refresh token revokes the whole family (theft detection).
- `POST /squire/v1/auth/link {custom_id}` links a custom ID (unique per environment) to the signed-in player; `POST /squire/v1/auth/custom {custom_id}` signs in with it (server key required, since the game server vouches for the ID).
- Access token: JWT signed with **Ed25519 (EdDSA)**, 15 minutes, claims `sub` (player ID), `org`, `game`, `env`, `iat`, `exp`, `jti`, `kid`. Refresh token: 32 random bytes, 30 days, stored hashed in `squire.refresh_tokens` with a family ID.
- Signing keys live in `core.signing_keys` (private key encrypted with `GUILD_MASTER_KEY` using AES-256-GCM). Lantern, Crossroads and the relay verify with public keys from `GET /squire/.well-known/jwks.json`, cached for 5 minutes.
- **Ban** (Production: Owner/Admin): sets `banned_at` and reason, revokes refresh tokens; further calls return `403 player_banned`. **Reset** deletes storage and profile data but keeps the ID.

### 5.2 Profile and storage

| Limit | Value | Error |
|---|---|---|
| Value per key | ≤ 256 KB (serialized JSON) | `413 value_too_large` |
| Total per player | ≤ 1 MB (all keys, including module keys) | `413 player_quota_exceeded` |
| Key name | `^[a-z0-9_.-]{1,128}$`; module keys use `<module>.` | `400 invalid_key` |
| Per-org storage quota | From the plan (self-hosted default: unlimited, still metered) | `507 storage_quota_exceeded` |

- `squire.player_storage (org_id, game_id, env_id, player_id, key, value jsonb, size_bytes, version bigint, updated_at)`. `squire.players` keeps `storage_bytes` updated in the same transaction, so the per-player check is one row read.
- Writes take an optional `If-Match: <version>`; a mismatch returns `409 version_conflict` with the current version. New keys accept `If-None-Match: *`.
- **Global storage** `squire.global_storage` (scope, key, value, version): game clients can read it; only server keys and console users can write it.
- **Profile:** `display_name` (≤ 32 chars), `avatar` (≤ 256 chars) and `data` (a jsonb object counted in the per-player limit).
- **Anonymous-player purge:** per game setting `anon_purge_days`, default **off** (null), suggested value 365 days (PRD §1.3; the owner confirms the default). When set, the daily job `anon-purge` deletes anonymous players (no device, no custom ID link) with `last_seen_at` older than the setting, through the normal deletion pipeline (§8.2).

### 5.3 Remote Config
- Typed keys: `string`, `int`, `float`, `bool`, `json`; key names like storage keys; ≤ 500 keys per environment; a value ≤ 64 KB, a whole config ≤ 1 MB.
- `squire.config_versions (scope, version int, values jsonb, published_by, published_at, message, source: console|crossroads|rollback)`, immutable.
- `squire.config_drafts (scope, base_version, values jsonb, changes jsonb [{key, op, author, at}])`, one per environment.
- **Publish:** the draft is checked against the current version. If `base_version` is older, the publish is refused with `409 draft_stale` and the console shows the rebase. Publishing creates version N+1 and clears the draft. Publishing to Production needs the permission in §4.2.
- **Diff:** `GET …/config/diff?from=&to=` (versions or `draft`).
- **Rollback** creates a new version equal to an old one (`source=rollback`); history is never rewritten.
- **Client fetch:** `GET /squire/v1/config` returns `{version, values, experiments}` with `ETag: "v<version>-e<experiments hash>"` and `Cache-Control: private, max-age=60`; `If-None-Match` returns `304`. The `experiments` section is Crossroads' published snapshot (§7.3).
- Crossroads "Ship variant" calls the same publish code path with `source=crossroads` and **rebases** the pending draft (keeps its changes, moves `base_version` to the new version, and reports any key conflicts).

### 5.4 Leaderboards
- `squire.leaderboards (scope, id, name, sort asc|desc, operator best|latest|sum, reset none|daily|weekly|monthly, reset_at_utc, validation: client|server_only, min, max)`.
- `squire.leaderboard_scores (scope, board_id, period, player_id, score bigint, metadata jsonb ≤ 1 KB, updated_at)` with an index on `(board_id, period, score)`.
- Submit: `POST /squire/v1/leaderboards/{id}/scores`. `server_only` boards accept only server keys. Scores outside `[min, max]` return `422 score_out_of_range`.
- Read: `GET …/top?limit≤100`, `GET …/around?player=me&radius≤25`, with rank computed by a window function over the period index.
- Resets are periods, not deletes: the current period key comes from the schedule. Past periods are kept for 90 days, then deleted by `leaderboard-retention`.

### 5.5 Co-op Sessions
- **Lobbies** `squire.coop_lobbies (scope, id, code, host_player_id, max_players 2–8, state open|in_game|closed, region, created_at, closed_at, metadata ≤ 4 KB)` and `squire.coop_members (lobby_id, player_id, slot, joined_at, left_at, connection direct|relayed|unknown)`.
- **Join codes:** 6 characters from `ABCDEFGHJKLMNPQRSTUVWXYZ23456789` (no 0/O/1/I), unique among open lobbies in the environment. Invite links are `<GUILD_PUBLIC_URL>/join/<code>` with the project ID; the game resolves them with `JoinByCode`.
- `POST /squire/v1/coop/lobbies`, `POST /squire/v1/coop/join {code}`, `POST …/lobbies/{id}/leave`, `POST …/lobbies/{id}/start`, `GET …/lobbies/{id}` (state and members), `POST …/lobbies/{id}/kick` (host or console).
- Host-authoritative: the host's slot is 0. When the host leaves or times out, the remaining member with the lowest slot becomes host (host migration). Slots are handed out in join order, so this is normally the longest-joined member, and Squire and the relay apply the same rule without coordinating.
- **Relay allocation:** `start` (or joining an `in_game` lobby) returns `{relay: {region, address, port}, token}`. The token is an EdDSA-signed JWT with `lobby`, `slot`, `player`, scope and a 60 s expiry. It's used only to bind; after that the relay session lives as long as the client keeps sending.
- Regions: v1 ships one region, configured as `RELAY_REGION` (default `local`) and `SQUIRE_RELAY_PUBLIC_ADDR`. The data model and allocation take a region list so more can be added.
- Sessions and telemetry: the relay reports per-member stats every 10 s to `POST /squire/internal/relay/report` (authenticated with `GUILD_INTERNAL_TOKEN`, which is never exposed through the gateway). Squire keeps `squire.coop_session_stats (scope, lobby_id, player_id, at, rtt_ms, loss_pct, bytes_in, bytes_out, path)` for 30 days, and the console reads aggregates.
- Console: live lobbies and players, RTT p50/p95, loss, direct vs relayed share, relay bytes, drill-down, kick and end session.

### 5.6 Module switches
`squire.game_modules (org_id, game_id, module leaderboards|coop_sessions, enabled, changed_by, changed_at)`. Remote Config is always on. Leaderboards and Co-op Sessions are **off until switched on** for a game (no row = off), so nothing runs that a team didn't choose. Switches are per game, so only Owners and Admins change them (the Developer "Development only" cell doesn't apply to game-level switches). A disabled module's endpoints return `403 module_disabled`. There's no catalog or install flow; the table is the extension point for catalog modules later.

## 6. Lantern

### 6.1 Ingestion
- `POST /lantern/v1/events`, body `{"events":[…]}`, optionally `Content-Encoding: gzip`. Batch ≤ 500 events and ≤ 1 MB decompressed. Authentication: public key plus player access token (or server key for server-side events).
- **Event** (schema in `contracts/events/event.schema.json`):
  `event_id` (UUIDv7 from the SDK), `name` (`^[a-z][a-z0-9_]{0,63}$`), `ts` (client time, RFC 3339), `session_id`, `app_version`, `build`, `platform`, `sdk` (`unity/0.1.0`), `consent` (bool), `properties` (object). Scope and `player_id` come from the token, never from the body.
- **Limits:** event ≤ 8 KB serialized, ≤ 50 properties, property value ≤ 1 KB, property names like event names. Invalid events are rejected per event: the response lists `accepted`, `rejected: [{index, code}]` and `sampled`. A batch is never silently truncated.
- **Schema registry** `lantern.event_schemas (scope, name, properties {name: type}, first_seen, last_seen, core bool, status active|blocked)`. New names are registered on first sight; a game can block a name. More than 500 distinct custom names per environment returns `event_name_limit` for new names.
- **Core events** (always kept, even over quota): `install`, `session_start`, `session_end`, `purchase`, `crash`, `error`, `experiment_exposure`.
- **Dedupe:** events are stored in a `ReplacingMergeTree` keyed by `event_id` within the scope and day, and every summary query uses `FINAL` or `uniqExact(event_id)`. An in-process LRU (100k IDs per instance) drops obvious duplicates early.
- **Privacy:** Lantern never stores IP addresses, not even truncated. The country code is kept only when a trusted proxy in front of the gateway sets `CF-IPCountry` or `X-Country-Code`; otherwise it's empty. `consent=false` events are dropped, except a counter of dropped events per day. The SDK holds analytics until the game sets consent where the game says it's required.
- **Quota and sampling:** each org has a monthly event quota (self-hosted default: unlimited, metered). Over quota, core events are kept and custom events are kept at a sampling rate `r` (first 10% over quota keep 50%, then 10%); stored rows carry `sample_weight = 1/r` so counts stay unbiased. The console shows a "Sampled" badge with the rate on any chart that includes sampled days.

### 6.2 ClickHouse tables (database `lantern`)

```sql
CREATE TABLE events (
  org_id LowCardinality(String), game_id LowCardinality(String), env_id LowCardinality(String),
  day Date, ts DateTime64(3, 'UTC'), received_at DateTime64(3, 'UTC'),
  event_id UUID, name LowCardinality(String), player_id String, session_id String,
  app_version LowCardinality(String), build LowCardinality(String), platform LowCardinality(String),
  country LowCardinality(String), core Bool, sample_weight Float32,
  experiment_id String, variant String,
  properties Map(String, String),
  retention_days UInt16
) ENGINE = ReplacingMergeTree(received_at)
PARTITION BY day
ORDER BY (org_id, game_id, env_id, day, name, event_id)
TTL day + INTERVAL 30 DAY TO VOLUME 'cold',
    day + toIntervalDay(retention_days) DELETE
SETTINGS storage_policy = 'tiered';
```

- `retention_days` is stamped on write from the environment's tier, so the TTL deletes expired rows without a per-tenant job. When a tier shrinks, the job `lantern-retention` issues `ALTER TABLE … DELETE WHERE org_id = … AND day < …` for that tenant; when it grows, only new rows get the longer TTL (documented in the console).
- `crashes` (metadata: signature, group, message, top frames, build, object key, sampled), `summaries_daily` (DAU, new players, sessions, session length, MAU rolling 30 days), `retention_cohorts` (cohort day, day N, players), `funnel_daily`, `event_counts_daily`, `release_health_daily` (build, sessions, crash-free sessions, crashes), `experiment_daily` (experiment, variant, exposed players, goal values). Summaries are `ReplacingMergeTree(computed_at)` with their own `retention_days` column.

### 6.3 Daily summaries
- The job `lantern-rollup` runs every 15 minutes for today and yesterday (UTC), and once a day for the last 7 days (late events). It's idempotent: it recomputes a whole day and replaces it.
- DAU = distinct players with any event that day; MAU = distinct players over the trailing 30 days. D1/D7/D30 cohorts use the `install` day (or first seen). Funnels are defined in the console (`lantern.funnels`: ordered steps, window ≤ 7 days) and computed with `windowFunnel`. Release health is crash-free sessions per build = 1 − sessions with a crash ÷ sessions.
- **Dashboards read only summary tables.** The API for dashboards has no code path to `events`; raw events are queried only by the drill-down endpoints, which refuse dates outside the raw window. A test enforces both.

### 6.4 Crashes and errors
- `POST /lantern/v1/crashes`: report ≤ 1 MB (`413 report_too_large`), with `message`, `stack` (frames), `build`, `platform`, `breadcrumbs` (≤ 50), device info without identifiers.
- **Signature** = SHA-256 of the exception type plus the top 5 normalized frames (addresses, line numbers and generated names stripped).
- Metadata goes to ClickHouse `crashes`; the full report goes to `guild-crashes/<org>/<game>/<env>/<signature>/<day>/<report_id>.json.gz`.
- **Sampling:** after 1,000 reports per group per day, further reports are counted (a `crash` core event still goes to `events`) but only 1 in 100 payloads is stored.
- Retention: crash metadata and objects follow the tier (90 days Starter, 13 months higher; Free/Development 7 days). Object expiry is a bucket lifecycle rule per day prefix plus the `crash-retention` job that deletes expired prefixes, since MinIO lifecycle rules don't key on tenant tiers.

### 6.5 Retention tiers (PRD §1.3 values)

| Tier | Applies to | Raw events | Summaries | Crashes |
|---|---|---|---|---|
| Free | Every **Development** environment | 7 days | 30 days | 7 days |
| Starter | Production, **self-hosted default** | 90 days | 13 months (395 days) | 90 days |
| Pro | Production when an Owner/Admin sets it | 13 months (395 days) | 25 months (760 days) | 13 months |

Experiment data (exposures and goal events tagged with `experiment_id`) is kept for the experiment's life plus 90 days, whatever the raw retention. While an experiment can still be running, its rows are stamped `retention_days` = max(tier, 395); the tier retention job skips experiment-tagged rows, and Crossroads' `experiment-retention` job re-stamps a finished experiment's rows to end + 90 days.

### 6.6 Export
- An Owner/Admin configures an S3-compatible destination per environment (`endpoint, bucket, prefix, region, access key, secret`; the secret is encrypted with `GUILD_MASTER_KEY`).
- The job `lantern-export` writes one gzip NDJSON file per day per environment, `<prefix>/<game>/<env>/events/dt=YYYY-MM-DD/part-0000.ndjson.gz`, after the day closes (UTC + 2 h), and records progress in `lantern.export_runs`. A manual "Export range" runs the same code.

## 7. Crossroads

### 7.1 Model
- `crossroads.experiments (scope, id, key, name, kind experiment|rollout, config_key, variants [{id, name, value, weight}], allocation_pct, audience {platforms[], min_version, max_version, new_players_days}, salt, primary_goal, secondary_goals[], guardrails[], min_detectable_effect, state draft|running|paused|stopped|shipped, started_at, ended_at, shipped_variant)`.
- Goals are Lantern metrics: `event_count:<name>`, `conversion:<name>` (share of exposed players with the event), `retention_d1|d7`, `crash_free_sessions`, `session_length`.
- A config key can be in at most one running experiment or rollout per environment.

### 7.2 Deterministic assignment
```
h      = SHA-256(utf8(salt + ":" + player_id))
bucket = uint64_be(h[0:8]) mod 10000          // 0..9999
in     = bucket < allocation_pct * 100
variant: walk variants in order with cumulative weights (sum = 10000) over
         bucket2 = uint64_be(h[8:16]) mod 10000
```
- The audience is checked first (platform in list, `min_version ≤ app_version ≤ max_version` by semantic version, first seen within N days).
- Shared test vectors live in `contracts/testvectors/assignment.json`; the Go, C# and GDScript implementations all run them.
- Players outside the allocation or audience get the config's current value and no exposure.

### 7.3 Delivery and exposure
- Crossroads writes a **published snapshot** of running experiments per environment to `crossroads.live_snapshots (scope, hash, experiments jsonb, updated_at)`. Squire includes it in `GET /squire/v1/config`, so the SDK assigns locally with no extra request.
- `GetVariant`/`GetConfig` in the SDK send an `experiment_exposure` core event once per experiment per session with `experiment_id` and `variant`.
- The control arm's value is the live config value (the snapshot copies it when published; the SDK reads the config value itself, so a later publish is picked up without a new snapshot).
- **Rollouts:** players in the audience but outside the current allocation are exposed as `control` (a holdout), so guardrails can compare the rollout arm with players on the current value. Experiments send no exposure for players outside the allocation.
- Paused experiments leave the snapshot: everyone gets the live value, and assignments resume unchanged (same salt) on resume.

### 7.4 Results
- From the `experiment_results` and `experiment_enrollment_daily` summaries only (ClickHouse, recomputed every 15 minutes by the `crossroads-results` job from Lantern events: per player and arm, n, sum and sum of squares of each goal metric). For conversion goals: two-proportion z-test; for mean goals: Welch's t-test on per-player daily aggregates (sum and sum of squares stored in the summary).
- Reported per variant vs control: lift %, 95% confidence interval, confidence (1 − p, two-sided), and a sample-size estimate: `n = 2 (z_{1−α/2} + z_{1−β})² p(1−p) / δ²` with α = 0.05, power 0.8 and the configured minimum detectable effect; days left = remaining players ÷ enrolment per day.
- A result is conclusive only when confidence ≥ 95% **and** the sample size is reached.
- **Guardrails:** each guardrail metric has a threshold; a guardrail acts only once each arm has at least 100 players, so noise from a handful of players can't pause a rollout (for example crash-free sessions must not drop more than 1 point). The job `guardrail-check` (every 15 minutes) pauses a rollout, and flags an experiment, when a guardrail is breached with ≥ 95% confidence.
- The maths lives in `services/crossroads/internal/stats` with unit tests against published worked examples.

### 7.5 Ship and rollouts
- **Ship variant:** publishes a new Remote Config version with the variant's value (§5.3, draft rebased), stops the experiment and records `shipped_variant`.
- **Progressive rollout:** one variant vs current value with steps (default 1% → 5% → 25% → 50% → 100%), manual or timed advance, pause, and rollback (allocation 0 and the key's previous value). At 100% it offers "Ship".

## 8. Storage rules and jobs

### 8.1 Checklist (PRD §1.3 and §9), each with an automated test

| Data | Store | Write limit | Retention job | Deletion path | Test |
|---|---|---|---|---|---|
| Player storage, profile | Postgres | 256 KB/key, 1 MB/player, org quota | Anon purge (opt-in) | Player deletion | `services/squire/internal/storage/*_test.go` |
| Global storage | Postgres | 256 KB/key | none (until deleted) | Console delete; environment delete | same |
| Remote Config | Postgres | 64 KB/value, 1 MB/config, 500 keys | Versions kept (small); drafts until published | Environment delete | `remoteconfig/*_test.go` |
| Leaderboard scores | Postgres | 1 KB metadata | Past periods 90 days | Player deletion | `leaderboards/*_test.go` |
| Co-op lobbies and stats | Postgres | 4 KB metadata, 8 players | Closed lobbies 30 days, stats 30 days | Player deletion | `coop/*_test.go` |
| Lantern events | ClickHouse | 8 KB, 50 props, 1 KB/prop | Row TTL + tier job | Player deletion batch | `services/lantern/internal/…_test.go` |
| Summaries | ClickHouse | — | Row TTL per tier | (aggregates, no player IDs) | same |
| Crash metadata and payloads | ClickHouse + object storage | 1 MB/report, sampling after 1,000/day/group | TTL + `crash-retention` | Player deletion batch | same |
| Experiment data | ClickHouse | event quota | Experiment life + 90 days | Player deletion batch | `services/crossroads/…_test.go` |
| Audit log | Postgres | — | 1 year | Org delete | `internal/audit/*_test.go` |
| Sessions, invites, refresh tokens | Postgres | — | Expired rows purged daily | Revoke | `internal/auth/*_test.go` |
| Probe results, usage counters | Postgres | — | 30 days / 13 months | Org delete | `internal/probes`, `internal/quotas` tests |
| Exports | Customer bucket | — | Customer's | Customer's | `export_test.go` |
| Backups | Object storage | Don't count toward quota | 7 days (default, configurable) | Rotation | `deploy/backup` test |

### 8.2 Player deletion pipeline
1. `DELETE /squire/api/…/players/{id}` (console, Owner/Admin in Production) or `DELETE /squire/v1/players/me` (the player) writes `core.deletion_requests (scope, player_id, requested_at, postgres_done_at, clickhouse_done_at, objects_done_at)` and deletes all Postgres rows for the player **in the same transaction** (storage, profile, tokens, scores, lobby memberships, stats). Audit rows keep the player ID only as a pseudonymous reference.
2. The job `deletion-batch` (Lantern, every 6 hours) takes open requests in batches of up to 1,000 players per scope: it lists the player's crash object keys, deletes the objects, then runs `DELETE FROM lantern.events/crashes WHERE org_id=… AND game_id=… AND env_id=… AND player_id IN (…)` (lightweight deletes), and marks each store done.
3. The job `deletion-sla` alerts (log plus console "Needs attention") if any request is older than 25 days and not complete. The test drives the pipeline end to end and checks that every store returns zero rows or objects for the player.

### 8.3 Quotas and metering
- `core.usage_daily (org_id, game_id, env_id, day, metric, value)` for `requests`, `events_ingested`, `events_sampled_out`, `storage_bytes`, `relay_bytes`, `crash_reports`. Services count in memory and flush every 10 s with upserts; storage bytes come from the `players.storage_bytes` totals nightly.
- `core.org_limits (org_id, metric, limit)`; self-hosted defaults are unlimited (metered only). Enforcement returns `429 quota_exceeded` for requests, the sampling rule for events (§6.1) and `507` for storage.
- Cost figures per million events and per GB stored are recorded in §11 from the M3 measurement; the margin dashboard itself is out of v1 scope (no managed hosting).

### 8.4 Probes and health
- `internal/probes` runs checks every 30 s: Postgres, ClickHouse, object storage, relay UDP echo, and each enabled module's API (a synthetic read with an internal scope).
- Results go to `core.probe_results (component, scope nullable, at, ok, latency_ms, error)`, kept 30 days.
- Status from the last 10 minutes: **Unknown** if there are no results (never probed); **Down** if the last 3 failed; **Degraded** if any failed or p95 latency is over the component's threshold, or the module's error rate over real traffic is ≥ 1%; otherwise **Healthy**. The console shows the status with "checked <time>" and never shows a status it didn't observe.

## 9. API surface

Contract-first OpenAPI 3.1 in `contracts/openapi/`: `squire.yaml`, `lantern.yaml`, `crossroads.yaml`, with shared `components.yaml` (errors, scope, pagination). Go servers use `oapi-codegen` (strict server, `net/http` router); the console uses `openapi-typescript` plus a small fetch wrapper. Generated code is committed and CI fails if regeneration produces a diff.

- Game client API: `/<service>/v1/…` (public key, player token).
- Console API: `/<service>/api/orgs/{org}/games/{game}/envs/{env}/…` (session cookie + CSRF).
- Server API: `/<service>/v1/server/…` (server key).
- Errors: `{"error": {"code": "snake_case", "message": "human text", "details": {…}}}` with the status codes listed in this spec. Lists are cursor-paginated (`?cursor=&limit=`).
- The API reference is generated into `docs/api/` from the contracts (Redocly CLI, static HTML).

## 10. SDK architecture

Both SDKs expose the same API (`docs/sdk/README.md` documents them side by side) and use the same wire formats, limits and test vectors.

### 10.1 Unity (`sdk/unity`, UPM `com.factoriato.guild`, namespace `Factoriato.Guild`)
- `Runtime/Core/` is a plain `netstandard2.1` assembly (`Factoriato.Guild.Core`) with no UnityEngine references: HTTP through an `IHttpTransport` interface, JSON through a small built-in serializer (no third-party dependencies), storage of tokens and the event queue through `IPersistence`, time through `IClock`.
- `Runtime/Unity/` is a thin adapter: `UnityWebRequest` transport, main-thread dispatcher, `PlayerPrefs`/file persistence, `Application.logMessageReceived` crash capture, lifecycle hooks for session start/end, and `GuildSettings` (a ScriptableObject at `Assets/Guild/GuildSettings.asset`, with project ID, public key, endpoint and environment; no secrets).
- `Runtime/Netcode/` is an optional assembly (compiled only when `com.unity.netcode.gameobjects` is present) with a `GuildRelayTransport : NetworkTransport`.
- Entry points: `Guild.Squire.Auth`, `Guild.Squire.Storage`, `Guild.Squire.Profile`, `Guild.Squire.RemoteConfig`, `Guild.Squire.Leaderboards`, `Guild.Squire.Coop`, `Guild.Lantern`, `Guild.Crossroads`. Async APIs return `Task<T>` and finish on the main thread.
- Tests: `sdk/unity/Tests~/Core.Tests` (xUnit, `dotnet test`) against a fake transport and, in CI, the Compose stack.

### 10.2 Godot (`sdk/godot`, addon `addons/guild/`)
- An autoload singleton `Guild` with sub-objects `Guild.squire`, `Guild.lantern`, `Guild.crossroads`. Async calls are coroutines (`await Guild.squire.auth.sign_in_anonymously()`) returning a `GuildResult` (`ok`, `value`, `error`).
- Settings in a `GuildSettings` resource (`res://guild_settings.tres`), created from Project Settings.
- HTTP with `HTTPRequest` nodes managed by a small request pool; the event queue is persisted to `user://guild/queue.json`; error capture through a custom `Logger` (Godot 4.5+ `OS.add_logger`) with fallback to `push_error` wrappers on older versions.
- `GuildRelayPeer extends MultiplayerPeerExtension` over the relay's UDP protocol.
- Tests: GUT-free, a minimal test runner in `sdk/godot/tests/` run with `godot --headless --script`.

### 10.3 Shared behaviour
- Offline queue for Lantern: batches of ≤ 100 events or every 10 s, gzip, retry with exponential backoff (1 s → 5 min, jitter), queue cap 5,000 events or 2 MB on disk (oldest custom events dropped first, core events last). The same per-event limits as the server are checked before enqueueing.
- Remote Config: cached on disk; `Get<T>(key, default)` returns the cached value (or default) immediately; `Refresh()` uses `If-None-Match`.
- Tokens: the refresh token is stored locally; access tokens refresh 60 s before expiry.

## 11. Co-op relay protocol (UDP)

Little-endian header, 12 bytes:

| Offset | Size | Field |
|---|---|---|
| 0 | 2 | magic `0x4752` ("GR") |
| 2 | 1 | version (1) |
| 3 | 1 | type |
| 4 | 1 | from slot |
| 5 | 1 | to slot (`0xFF` = broadcast to all but sender) |
| 6 | 2 | flags (bit 0 reliable-hint, reserved for the transports) |
| 8 | 4 | sequence |

| Type | Direction | Body |
|---|---|---|
| `0x01 BIND` | client → relay | allocation token (JWT) |
| `0x02 BOUND` | relay → client | slot, host slot, member slots |
| `0x03 DATA` | both | game payload (≤ 1,200 bytes) |
| `0x04 PING` / `0x05 PONG` | both | send timestamp (µs) |
| `0x06 PEER_JOINED` / `0x07 PEER_LEFT` | relay → clients | slot |
| `0x08 HOST_CHANGED` | relay → clients | new host slot |
| `0x09 LEAVE` | client → relay | — |
| `0x0A ERROR` | relay → client | code (`bad_token`, `session_full`, `not_bound`) |
| `0x10–0x1F` | reserved | direct P2P: candidate exchange and punch-through (later milestone) |

- The relay verifies the token with Squire's JWKS and binds the sender's address to `(lobby, slot)`. Packets from an unbound address, or with a `from slot` that doesn't match the address, are dropped.
- Keepalive: PING every 1 s; a member with no packets for 5 s is removed and, if it was the host, the lowest remaining slot becomes host (`HOST_CHANGED`) and Squire is told. Squire can ask the relay to kick a slot or end a session (`POST /relay/internal/sessions/{lobby}/kick|end`, internal token).
- RTT comes from PING/PONG, loss from sequence gaps per sender; both go to the stats report. A DATA packet carries the game's own reliability (NGO / ENet-style layers run above it).
- Limits: 8 members per session, 1,200-byte payloads, 200 packets/s per member (excess dropped and counted).

### 11.1 Local development note (macOS)

Colima's port forwarding doesn't deliver UDP to the relay's published port, so a game running on the Mac host can't reach `127.0.0.1:7777`. Inside the Docker network, and on Linux hosts (including CI), the relay works as published. On macOS, start Colima with `colima start --network-address` and set `SQUIRE_RELAY_PUBLIC_ADDR` to the VM address (`colima ls`), or use Docker Desktop.

## 12. Test strategy

| Level | What | Where | Runs |
|---|---|---|---|
| Lint | `go vet`, `staticcheck`, `gofmt`; `tsc --noEmit`, ESLint; contract lint (Redocly); generated code up to date; forbidden strings (personal names, made-up domains, secrets) | CI `lint` job | every push |
| Unit | Go packages (auth, scope, permissions, assignment, stats, limits, signature), console components, SDK core (`dotnet test`, Godot headless) | next to the code | every push |
| Integration | Go tests against real Postgres, ClickHouse and MinIO (`GUILD_TEST_*` URLs; the CI job starts them as service containers) covering every endpoint with scope, limits and role checks, retention expiry and player deletion per store | `services/*/…_integration_test.go`, build tag `integration` | every push |
| Contract | Recorded requests from both SDKs replayed against the OpenAPI schemas; server responses validated against the schemas | `contracts/tests` | every push |
| End to end | Compose stack + seed; Playwright journeys (§M5) with axe and screenshots at 390/1000/1440 px; SDK first-success journeys (headless .NET client and Godot) | `e2e/` | every push to main, and PRs touching code |
| Relay | Two simulated clients bind, exchange data and survive host migration | `services/relay` integration test | every push |

Shared test vectors: `contracts/testvectors/` (assignment, crash signatures, join code alphabet, event limits).

## 13. Cost and capacity figures

Filled in from measurements in M3 (events/s per core, bytes per stored event, summary job time) and M8 (minimum hardware).

Measured 1 Jan 2027 with `GUILD_MEASURE=1 go test -tags integration -run TestMeasureCost ./services/lantern/internal/app/`: ClickHouse 26.8 in a 4-CPU, 8 GB Colima VM on an Apple-silicon laptop, one in-process client, batches of 500 events with 4 properties each (`services/lantern/internal/app/measure_integration_test.go`).

| Figure | Value |
|---|---|
| Ingest throughput (one client, one Lantern process) | **≈ 7,400 events/s** |
| Stored size per event (compressed, after merge) | **≈ 45 bytes** (193 bytes uncompressed) |
| Storage per million events | **≈ 45 MB** |
| Daily rollup for 200,000 events | ≈ 0.1 s |

For the PRD's reference game (12.5k DAU × ~100 events/player/day ≈ 1.25 M events/day) that is ≈ 56 MB/day, ≈ 1.7 GB/month of raw events, and well under 1% of one Lantern process's throughput on average. This matches the PRD estimate (2–4 GB/month). The first measurement was 1,300 events/s because the schema registry wrote to Postgres for every event; it now writes only when a name or property type is new.

### Minimum hardware (M8)

Measured 1 Jan 2027 on the Compose stack in a 4-vCPU, 8 GB Colima VM (Apple silicon), with `scripts/demo/load.py 16 60`: 16 clients sending gzipped batches of 500 events through the gateway for 60 s, memory and CPU sampled with `docker stats` every 2 s.

| Figure | Value |
|---|---|
| Whole suite, idle (after seeding a week of demo data) | ≈ 610 MiB |
| Sustained ingest through the gateway | **≈ 22,400 events/s** (1.35 M events in 60 s, no failed batches) |
| Peak memory under that load (sum of containers) | ≈ 840 MiB (ClickHouse 417, Squire 135, Postgres 83, Lantern 79, Crossroads 69, SeaweedFS 40) |
| Peak CPU | ClickHouse ≈ 1.1 cores, Lantern ≈ 0.8 cores |
| Backup of the demo stack (live, `./guild backup`) | ≈ 5 s, 640 KB |

One minute at that rate is more than the reference game's whole day (1.25 M events). **Recommended minimum: 2 vCPUs, 4 GB RAM, 20 GB disk**, which leaves room for ClickHouse merges, backups and the OS. Disk grows by ≈ 45 MB per million events, plus crash reports.
