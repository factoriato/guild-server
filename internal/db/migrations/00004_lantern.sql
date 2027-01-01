-- +goose Up
-- Lantern metadata in Postgres (TECH_SPEC §6). Events live in ClickHouse.

CREATE TABLE lantern.event_schemas (
  org_id     text NOT NULL,
  game_id    text NOT NULL,
  env_id     text NOT NULL,
  name       text NOT NULL,
  properties jsonb NOT NULL DEFAULT '{}',
  core       boolean NOT NULL DEFAULT false,
  status     text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'blocked')),
  first_seen timestamptz NOT NULL DEFAULT now(),
  last_seen  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (env_id, name),
  FOREIGN KEY (org_id, game_id, env_id) REFERENCES core.environments (org_id, game_id, id) ON DELETE CASCADE
);

CREATE TABLE lantern.funnels (
  org_id         text NOT NULL,
  game_id        text NOT NULL,
  env_id         text NOT NULL,
  id             text NOT NULL,
  name           text NOT NULL,
  steps          jsonb NOT NULL,
  window_seconds integer NOT NULL CHECK (window_seconds BETWEEN 60 AND 604800),
  created_by     text NOT NULL,
  created_at     timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (env_id, id),
  FOREIGN KEY (org_id, game_id, env_id) REFERENCES core.environments (org_id, game_id, id) ON DELETE CASCADE
);

CREATE TABLE lantern.export_destinations (
  org_id         text NOT NULL,
  game_id        text NOT NULL,
  env_id         text NOT NULL,
  endpoint       text NOT NULL,
  bucket         text NOT NULL,
  prefix         text NOT NULL DEFAULT '',
  region         text NOT NULL DEFAULT 'us-east-1',
  access_key     text NOT NULL,
  secret_key_enc bytea NOT NULL,
  enabled        boolean NOT NULL DEFAULT true,
  updated_by     text NOT NULL,
  updated_at     timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (env_id),
  FOREIGN KEY (org_id, game_id, env_id) REFERENCES core.environments (org_id, game_id, id) ON DELETE CASCADE
);

CREATE TABLE lantern.export_runs (
  id          bigserial PRIMARY KEY,
  org_id      text NOT NULL,
  game_id     text NOT NULL,
  env_id      text NOT NULL,
  day         date NOT NULL,
  status      text NOT NULL CHECK (status IN ('running', 'done', 'failed')),
  manual      boolean NOT NULL DEFAULT false,
  events      bigint NOT NULL DEFAULT 0,
  bytes       bigint NOT NULL DEFAULT 0,
  object_key  text NOT NULL DEFAULT '',
  error       text NOT NULL DEFAULT '',
  started_at  timestamptz NOT NULL DEFAULT now(),
  finished_at timestamptz,
  FOREIGN KEY (org_id, game_id, env_id) REFERENCES core.environments (org_id, game_id, id) ON DELETE CASCADE
);
CREATE INDEX export_runs_env_idx ON lantern.export_runs (env_id, day DESC);
CREATE INDEX export_runs_started_idx ON lantern.export_runs (started_at);

-- +goose Down
DROP TABLE lantern.export_runs;
DROP TABLE lantern.export_destinations;
DROP TABLE lantern.funnels;
DROP TABLE lantern.event_schemas;
