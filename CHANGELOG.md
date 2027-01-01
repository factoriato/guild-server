# Changelog

All notable changes to Guild. Versions follow [Semantic Versioning](https://semver.org/); until 1.0, minor versions may change APIs, and each entry says when you need to act. **Action needed** marks steps required when upgrading a self-hosted server.

## 0.1.0 (1 Jan 2027)

The first release: the whole suite, self-hosted.

### Squire (game backend)

- Players:
  - anonymous, device and custom-ID sign-in;
  - EdDSA player tokens with a JWKS endpoint, and refresh tokens;
  - profiles;
  - ban, reset, export and delete from the console.
- Player storage: up to 256 KB per key and 1 MB per player, with versions and optimistic writes. Global data is read-only for game clients.
- Remote Config: drafts, review and publish, version history, rollback and ETags.
- Leaderboards: reset daily, weekly, monthly or never; top scores and scores around a player. Switched on per game.
- Co-op Sessions:
  - six-character lobby codes, 2–8 players;
  - a UDP relay with host hand-over to the lowest remaining slot;
  - relay telemetry in the console.
- Organizations, games, and Development and Production environments. Roles (Owner, Admin, Developer, Viewer), invites, public and server keys, and an audit log.
- Observed health: probes every 30 s, usage metering, optional per-organization limits.
- Retention jobs, the player deletion pipeline and an optional purge of inactive anonymous players.

### Lantern (analytics)

- Event ingestion with gzip, per-event limits (8 KB, 50 properties, 1 KB per property) and an event catalog.
- Daily and monthly active players, D1/D7/D30 retention, funnels and top events, all read from daily summaries.
- Crash and error reports: grouping by signature, payloads in object storage (sampled after 1,000 a day per group), and release health per build.
- Retention per environment: Development 7/30/7 days; Production `starter` or `pro`.
- Export of raw events to your own S3-compatible bucket. No IP addresses are stored.

### Crossroads (experiments)

- Experiments on Remote Config keys:
  - deterministic assignment, shared with the SDKs through test vectors;
  - audiences by platform, version range and new players;
  - goals and guardrails.
- Results with confidence intervals and sample-size estimates. "Conclusive" needs 95% confidence and the planned sample size.
- Ship (merges into the current Remote Config draft), pause, resume, stop and rollback.
- Rollouts in steps, with a holdout measured as control. Guardrails pause rollouts.
- Events tagged with an experiment are kept until 90 days after it ends.

### Console

- React console for all three products, with one address for console, SDK and API; the gateway is in the console image.
- Accessibility and layout checks at 390, 1000 and 1440 px in CI.

### SDKs

- Unity (`com.factoriato.guild`, Unity 2022.3+):
  - engine-free core tested with .NET;
  - UnityWebRequest transport and PlayerPrefs persistence;
  - crash capture;
  - a Netcode for GameObjects transport over the relay;
  - sample.
- Godot (`addons/guild`, Godot 4.3+): the same API in GDScript, with `GuildRelayPeer` for high-level multiplayer, headless tests and a sample.
- Both SDKs have:
  - an offline event queue (5,000 events or 2 MB; core events kept), sent in batches with backoff;
  - consent handling;
  - reliable ordered delivery over the relay.

### Self-hosting

- Docker Compose kit with the `./guild` helper: `up`, `down`, `status`, `logs`, `backup`, `restore`.
- Live backups (PostgreSQL dump, ClickHouse rows, crash and export objects, `.env`) and a checked restore. CI tests the round trip.
- Measured sizing: about 610 MiB idle, about 22,400 events/s on 4 vCPUs. Recommended minimum: 2 vCPUs, 4 GB RAM, 20 GB disk.

### Known limits

- No managed hosting yet; no real email (invites go to the log and Mailpit).
- No direct peer-to-peer connections; co-op traffic always goes through the relay.
- Usage limits can only be set with SQL.
- The Unity adapter and Netcode transport are tested by hand with the sample, not in CI, which has no Unity.
