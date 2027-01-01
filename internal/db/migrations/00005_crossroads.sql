-- +goose Up
-- Crossroads (TECH_SPEC §7). Experiments are Remote Config keys with an
-- allocation and goals, not a second flag system.

CREATE TABLE crossroads.experiments (
  org_id            text NOT NULL,
  game_id           text NOT NULL,
  env_id            text NOT NULL,
  id                text NOT NULL,
  key               text NOT NULL,
  name              text NOT NULL,
  kind              text NOT NULL CHECK (kind IN ('experiment', 'rollout')),
  config_key        text NOT NULL,
  config_type       text NOT NULL,
  -- [{"id","name","value","weight"}]; the control's value is the live value at start.
  variants          jsonb NOT NULL,
  allocation_pct    numeric(5,2) NOT NULL CHECK (allocation_pct BETWEEN 0 AND 100),
  rollout_steps     jsonb NOT NULL DEFAULT '[]',
  audience          jsonb NOT NULL DEFAULT '{}',
  salt              text NOT NULL,
  primary_goal      text NOT NULL,
  secondary_goals   jsonb NOT NULL DEFAULT '[]',
  -- [{"metric","max_drop"}]
  guardrails        jsonb NOT NULL DEFAULT '[]',
  min_detectable_effect numeric(6,4) NOT NULL DEFAULT 0.05,
  state             text NOT NULL CHECK (state IN ('draft', 'running', 'paused', 'stopped', 'shipped')),
  pause_reason      text NOT NULL DEFAULT '',
  shipped_variant   text NOT NULL DEFAULT '',
  shipped_version   integer,
  created_by        text NOT NULL,
  created_at        timestamptz NOT NULL DEFAULT now(),
  started_at        timestamptz,
  ended_at          timestamptz,
  restamped_at      timestamptz,
  PRIMARY KEY (env_id, id),
  UNIQUE (env_id, key),
  FOREIGN KEY (org_id, game_id, env_id) REFERENCES core.environments (org_id, game_id, id) ON DELETE CASCADE
);
-- One live experiment or rollout per config key.
CREATE UNIQUE INDEX experiments_live_key_uq ON crossroads.experiments (env_id, config_key) WHERE state IN ('running', 'paused');
CREATE INDEX experiments_state_idx ON crossroads.experiments (state, ended_at);

-- What Squire serves with the config (TECH_SPEC §7.3).
CREATE TABLE crossroads.live_snapshots (
  org_id      text NOT NULL,
  game_id     text NOT NULL,
  env_id      text NOT NULL,
  hash        text NOT NULL,
  experiments jsonb NOT NULL,
  updated_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (env_id),
  FOREIGN KEY (org_id, game_id, env_id) REFERENCES core.environments (org_id, game_id, id) ON DELETE CASCADE
);

-- +goose Down
DROP TABLE crossroads.live_snapshots;
DROP TABLE crossroads.experiments;
