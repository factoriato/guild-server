-- +goose Up
-- Squire core and built-in modules (TECH_SPEC §5, §8.2).

-- Ed25519 keys for player access tokens and relay allocations. Private keys
-- are encrypted with GUILD_MASTER_KEY (AES-256-GCM).
CREATE TABLE core.signing_keys (
  kid             text PRIMARY KEY,
  public_key      bytea NOT NULL,
  private_key_enc bytea NOT NULL,
  created_at      timestamptz NOT NULL DEFAULT now(),
  retired_at      timestamptz
);

-- Player deletion pipeline (TECH_SPEC §8.2). Postgres rows go in the
-- request transaction; Lantern's batch job finishes ClickHouse and objects.
CREATE TABLE core.deletion_requests (
  id                 bigserial PRIMARY KEY,
  org_id             text NOT NULL,
  game_id            text NOT NULL,
  env_id             text NOT NULL,
  player_id          text NOT NULL,
  reason             text NOT NULL CHECK (reason IN ('player', 'console', 'anon_purge', 'server')),
  requested_at       timestamptz NOT NULL DEFAULT now(),
  postgres_done_at   timestamptz,
  clickhouse_done_at timestamptz,
  objects_done_at    timestamptz,
  UNIQUE (env_id, player_id)
);
CREATE INDEX deletion_open_idx ON core.deletion_requests (requested_at) WHERE clickhouse_done_at IS NULL OR objects_done_at IS NULL;

CREATE TABLE squire.players (
  org_id        text NOT NULL,
  game_id       text NOT NULL,
  env_id        text NOT NULL,
  id            text NOT NULL,
  device_id     text,
  custom_id     text,
  display_name  text NOT NULL DEFAULT '',
  avatar        text NOT NULL DEFAULT '',
  profile_data  jsonb NOT NULL DEFAULT '{}',
  storage_bytes bigint NOT NULL DEFAULT 0,
  platform      text NOT NULL DEFAULT '',
  app_version   text NOT NULL DEFAULT '',
  created_at    timestamptz NOT NULL DEFAULT now(),
  last_seen_at  timestamptz NOT NULL DEFAULT now(),
  banned_at     timestamptz,
  ban_reason    text NOT NULL DEFAULT '',
  PRIMARY KEY (env_id, id),
  FOREIGN KEY (org_id, game_id, env_id) REFERENCES core.environments (org_id, game_id, id) ON DELETE CASCADE,
  UNIQUE (env_id, device_id),
  UNIQUE (env_id, custom_id)
);
CREATE INDEX players_seen_idx ON squire.players (env_id, last_seen_at);
CREATE INDEX players_created_idx ON squire.players (env_id, created_at DESC);

CREATE TABLE squire.refresh_tokens (
  token_hash bytea PRIMARY KEY,
  org_id     text NOT NULL,
  game_id    text NOT NULL,
  env_id     text NOT NULL,
  player_id  text NOT NULL,
  family_id  text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz NOT NULL,
  used_at    timestamptz,
  revoked_at timestamptz,
  FOREIGN KEY (env_id, player_id) REFERENCES squire.players (env_id, id) ON DELETE CASCADE
);
CREATE INDEX refresh_family_idx ON squire.refresh_tokens (env_id, family_id);
CREATE INDEX refresh_expiry_idx ON squire.refresh_tokens (expires_at);

CREATE TABLE squire.player_storage (
  org_id     text NOT NULL,
  game_id    text NOT NULL,
  env_id     text NOT NULL,
  player_id  text NOT NULL,
  key        text NOT NULL,
  value      jsonb NOT NULL,
  size_bytes integer NOT NULL,
  version    bigint NOT NULL DEFAULT 1,
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (env_id, player_id, key),
  FOREIGN KEY (env_id, player_id) REFERENCES squire.players (env_id, id) ON DELETE CASCADE
);

CREATE TABLE squire.global_storage (
  org_id     text NOT NULL,
  game_id    text NOT NULL,
  env_id     text NOT NULL,
  key        text NOT NULL,
  value      jsonb NOT NULL,
  size_bytes integer NOT NULL,
  version    bigint NOT NULL DEFAULT 1,
  updated_at timestamptz NOT NULL DEFAULT now(),
  updated_by text NOT NULL DEFAULT '',
  PRIMARY KEY (env_id, key),
  FOREIGN KEY (org_id, game_id, env_id) REFERENCES core.environments (org_id, game_id, id) ON DELETE CASCADE
);

-- Remote Config: immutable versions and one draft per environment.
-- items = {"key": {"type": "int", "value": 3}}
CREATE TABLE squire.config_versions (
  org_id            text NOT NULL,
  game_id           text NOT NULL,
  env_id            text NOT NULL,
  version           integer NOT NULL,
  items             jsonb NOT NULL,
  message           text NOT NULL DEFAULT '',
  source            text NOT NULL CHECK (source IN ('console', 'crossroads', 'rollback')),
  published_by      text NOT NULL,
  published_by_name text NOT NULL DEFAULT '',
  published_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (env_id, version),
  FOREIGN KEY (org_id, game_id, env_id) REFERENCES core.environments (org_id, game_id, id) ON DELETE CASCADE
);

-- changes = [{"key","op":"set|delete","author","author_name","at"}]
CREATE TABLE squire.config_drafts (
  org_id       text NOT NULL,
  game_id      text NOT NULL,
  env_id       text NOT NULL,
  base_version integer NOT NULL,
  items        jsonb NOT NULL,
  changes      jsonb NOT NULL DEFAULT '[]',
  updated_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (env_id),
  FOREIGN KEY (org_id, game_id, env_id) REFERENCES core.environments (org_id, game_id, id) ON DELETE CASCADE
);

CREATE TABLE squire.leaderboards (
  org_id     text NOT NULL,
  game_id    text NOT NULL,
  env_id     text NOT NULL,
  id         text NOT NULL,
  name       text NOT NULL,
  sort       text NOT NULL CHECK (sort IN ('desc', 'asc')),
  score_op   text NOT NULL CHECK (score_op IN ('best', 'latest', 'sum')),
  reset_schedule text NOT NULL CHECK (reset_schedule IN ('none', 'daily', 'weekly', 'monthly')),
  validation text NOT NULL CHECK (validation IN ('client', 'server_only')),
  min_score  bigint,
  max_score  bigint,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (env_id, id),
  FOREIGN KEY (org_id, game_id, env_id) REFERENCES core.environments (org_id, game_id, id) ON DELETE CASCADE
);

CREATE TABLE squire.leaderboard_scores (
  org_id     text NOT NULL,
  game_id    text NOT NULL,
  env_id     text NOT NULL,
  board_id   text NOT NULL,
  period     text NOT NULL,
  player_id  text NOT NULL,
  score      bigint NOT NULL,
  metadata   jsonb NOT NULL DEFAULT '{}',
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (env_id, board_id, period, player_id),
  FOREIGN KEY (env_id, board_id) REFERENCES squire.leaderboards (env_id, id) ON DELETE CASCADE,
  FOREIGN KEY (env_id, player_id) REFERENCES squire.players (env_id, id) ON DELETE CASCADE
);
CREATE INDEX scores_rank_idx ON squire.leaderboard_scores (env_id, board_id, period, score);
CREATE INDEX scores_updated_idx ON squire.leaderboard_scores (updated_at);

CREATE TABLE squire.game_modules (
  org_id     text NOT NULL,
  game_id    text NOT NULL,
  module     text NOT NULL CHECK (module IN ('leaderboards', 'coop_sessions')),
  enabled    boolean NOT NULL,
  changed_by text NOT NULL,
  changed_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (game_id, module),
  FOREIGN KEY (org_id, game_id) REFERENCES core.games (org_id, id) ON DELETE CASCADE
);

CREATE TABLE squire.coop_lobbies (
  org_id         text NOT NULL,
  game_id        text NOT NULL,
  env_id         text NOT NULL,
  id             text NOT NULL,
  code           text NOT NULL,
  host_player_id text NOT NULL,
  max_players    integer NOT NULL CHECK (max_players BETWEEN 2 AND 8),
  state          text NOT NULL CHECK (state IN ('open', 'in_game', 'closed')),
  region         text NOT NULL,
  metadata       jsonb NOT NULL DEFAULT '{}',
  created_at     timestamptz NOT NULL DEFAULT now(),
  started_at     timestamptz,
  closed_at      timestamptz,
  close_reason   text NOT NULL DEFAULT '',
  PRIMARY KEY (env_id, id),
  FOREIGN KEY (org_id, game_id, env_id) REFERENCES core.environments (org_id, game_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX coop_code_uq ON squire.coop_lobbies (env_id, code) WHERE state <> 'closed';
CREATE INDEX coop_state_idx ON squire.coop_lobbies (env_id, state, created_at DESC);
CREATE INDEX coop_closed_idx ON squire.coop_lobbies (closed_at) WHERE state = 'closed';

CREATE TABLE squire.coop_members (
  org_id     text NOT NULL,
  game_id    text NOT NULL,
  env_id     text NOT NULL,
  lobby_id   text NOT NULL,
  player_id  text NOT NULL,
  slot       integer NOT NULL CHECK (slot BETWEEN 0 AND 7),
  joined_at  timestamptz NOT NULL DEFAULT now(),
  left_at    timestamptz,
  connection text NOT NULL DEFAULT 'unknown' CHECK (connection IN ('direct', 'relayed', 'unknown')),
  PRIMARY KEY (env_id, lobby_id, player_id),
  FOREIGN KEY (env_id, lobby_id) REFERENCES squire.coop_lobbies (env_id, id) ON DELETE CASCADE,
  FOREIGN KEY (env_id, player_id) REFERENCES squire.players (env_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX coop_slot_uq ON squire.coop_members (env_id, lobby_id, slot) WHERE left_at IS NULL;

CREATE TABLE squire.coop_session_stats (
  org_id    text NOT NULL,
  game_id   text NOT NULL,
  env_id    text NOT NULL,
  lobby_id  text NOT NULL,
  player_id text NOT NULL,
  at        timestamptz NOT NULL DEFAULT now(),
  rtt_ms    integer NOT NULL,
  loss_pct  real NOT NULL,
  bytes_in  bigint NOT NULL,
  bytes_out bigint NOT NULL,
  path      text NOT NULL CHECK (path IN ('direct', 'relayed')),
  FOREIGN KEY (env_id, player_id) REFERENCES squire.players (env_id, id) ON DELETE CASCADE
);
CREATE INDEX coop_stats_idx ON squire.coop_session_stats (env_id, at DESC);
CREATE INDEX coop_stats_lobby_idx ON squire.coop_session_stats (env_id, lobby_id, at);

-- +goose Down
DROP TABLE squire.coop_session_stats;
DROP TABLE squire.coop_members;
DROP TABLE squire.coop_lobbies;
DROP TABLE squire.game_modules;
DROP TABLE squire.leaderboard_scores;
DROP TABLE squire.leaderboards;
DROP TABLE squire.config_drafts;
DROP TABLE squire.config_versions;
DROP TABLE squire.global_storage;
DROP TABLE squire.player_storage;
DROP TABLE squire.refresh_tokens;
DROP TABLE squire.players;
DROP TABLE core.deletion_requests;
DROP TABLE core.signing_keys;
