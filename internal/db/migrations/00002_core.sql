-- +goose Up
-- Platform foundation (TECH_SPEC §3, §4, §8.3, §8.4).
-- Scoped tables carry org_id/game_id/env_id and composite foreign keys, so a
-- row can never point at an environment of another game or organization.

CREATE TABLE core.users (
  id             text PRIMARY KEY,
  email          text NOT NULL,
  name           text NOT NULL,
  password_hash  text NOT NULL,
  created_at     timestamptz NOT NULL DEFAULT now(),
  last_active_at timestamptz
);
CREATE UNIQUE INDEX users_email_uq ON core.users (lower(email));

CREATE TABLE core.sessions (
  token_hash   bytea PRIMARY KEY,
  user_id      text NOT NULL REFERENCES core.users(id) ON DELETE CASCADE,
  created_at   timestamptz NOT NULL DEFAULT now(),
  last_seen_at timestamptz NOT NULL DEFAULT now(),
  expires_at   timestamptz NOT NULL,
  ip           text NOT NULL DEFAULT '',
  user_agent   text NOT NULL DEFAULT ''
);
CREATE INDEX sessions_user_idx ON core.sessions (user_id);
CREATE INDEX sessions_expiry_idx ON core.sessions (expires_at);

CREATE TABLE core.orgs (
  id         text PRIMARY KEY,
  name       text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE core.memberships (
  org_id     text NOT NULL REFERENCES core.orgs(id) ON DELETE CASCADE,
  user_id    text NOT NULL REFERENCES core.users(id) ON DELETE CASCADE,
  role       text NOT NULL CHECK (role IN ('owner', 'admin', 'developer', 'viewer')),
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, user_id)
);
CREATE INDEX memberships_user_idx ON core.memberships (user_id);
-- One Owner per organization (console-billing.html).
CREATE UNIQUE INDEX memberships_one_owner_uq ON core.memberships (org_id) WHERE role = 'owner';

CREATE TABLE core.invites (
  id          text PRIMARY KEY,
  org_id      text NOT NULL REFERENCES core.orgs(id) ON DELETE CASCADE,
  email       text NOT NULL,
  role        text NOT NULL CHECK (role IN ('admin', 'developer', 'viewer')),
  token_hash  bytea NOT NULL UNIQUE,
  invited_by  text NOT NULL REFERENCES core.users(id) ON DELETE CASCADE,
  created_at  timestamptz NOT NULL DEFAULT now(),
  expires_at  timestamptz NOT NULL,
  accepted_at timestamptz,
  revoked_at  timestamptz
);
CREATE INDEX invites_org_idx ON core.invites (org_id);

CREATE TABLE core.games (
  id              text PRIMARY KEY,
  org_id          text NOT NULL REFERENCES core.orgs(id) ON DELETE CASCADE,
  name            text NOT NULL,
  project_id      text NOT NULL UNIQUE,
  anon_purge_days integer CHECK (anon_purge_days IS NULL OR anon_purge_days >= 30),
  created_at      timestamptz NOT NULL DEFAULT now(),
  UNIQUE (org_id, id)
);

CREATE TABLE core.environments (
  id           text PRIMARY KEY,
  org_id       text NOT NULL,
  game_id      text NOT NULL,
  kind         text NOT NULL CHECK (kind IN ('development', 'production')),
  lantern_tier text NOT NULL CHECK (lantern_tier IN ('free', 'starter', 'pro')),
  created_at   timestamptz NOT NULL DEFAULT now(),
  FOREIGN KEY (org_id, game_id) REFERENCES core.games (org_id, id) ON DELETE CASCADE,
  UNIQUE (game_id, kind),
  UNIQUE (org_id, game_id, id)
);

CREATE TABLE core.api_keys (
  id           text PRIMARY KEY,
  org_id       text NOT NULL,
  game_id      text NOT NULL,
  env_id       text NOT NULL,
  kind         text NOT NULL CHECK (kind IN ('public', 'server')),
  name         text NOT NULL,
  -- Public keys are stored in full (they ship in game builds); server keys
  -- only as SHA-256. display is what the console shows (e.g. sk_live_…aTz0).
  public_value text UNIQUE,
  secret_hash  bytea UNIQUE,
  display      text NOT NULL,
  created_by   text NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now(),
  last_used_at timestamptz,
  revoked_at   timestamptz,
  FOREIGN KEY (org_id, game_id, env_id) REFERENCES core.environments (org_id, game_id, id) ON DELETE CASCADE,
  CHECK ((kind = 'public' AND public_value IS NOT NULL) OR (kind = 'server' AND secret_hash IS NOT NULL))
);
CREATE INDEX api_keys_scope_idx ON core.api_keys (org_id, game_id, env_id);

CREATE TABLE core.audit_log (
  id         bigserial PRIMARY KEY,
  at         timestamptz NOT NULL DEFAULT now(),
  org_id     text NOT NULL,
  game_id    text,
  env_id     text,
  actor_type text NOT NULL CHECK (actor_type IN ('user', 'key', 'system')),
  actor_id   text NOT NULL,
  actor_name text NOT NULL DEFAULT '',
  action     text NOT NULL,
  target     text NOT NULL DEFAULT '',
  before     jsonb,
  after      jsonb,
  ip         text NOT NULL DEFAULT ''
);
CREATE INDEX audit_org_idx ON core.audit_log (org_id, at DESC);
CREATE INDEX audit_at_idx ON core.audit_log (at);

CREATE TABLE core.usage_daily (
  org_id  text NOT NULL,
  game_id text NOT NULL,
  env_id  text NOT NULL,
  day     date NOT NULL,
  metric  text NOT NULL,
  value   bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, game_id, env_id, day, metric)
);
CREATE INDEX usage_day_idx ON core.usage_daily (day);

CREATE TABLE core.org_limits (
  org_id text NOT NULL REFERENCES core.orgs(id) ON DELETE CASCADE,
  metric text NOT NULL,
  lim    bigint NOT NULL,
  PRIMARY KEY (org_id, metric)
);

CREATE TABLE core.probe_results (
  id         bigserial PRIMARY KEY,
  component  text NOT NULL,
  org_id     text NOT NULL DEFAULT '',
  game_id    text NOT NULL DEFAULT '',
  env_id     text NOT NULL DEFAULT '',
  at         timestamptz NOT NULL DEFAULT now(),
  ok         boolean NOT NULL,
  latency_ms integer NOT NULL,
  error      text NOT NULL DEFAULT ''
);
CREATE INDEX probe_component_idx ON core.probe_results (component, org_id, game_id, env_id, at DESC);
CREATE INDEX probe_at_idx ON core.probe_results (at);

-- +goose Down
DROP TABLE core.probe_results;
DROP TABLE core.org_limits;
DROP TABLE core.usage_daily;
DROP TABLE core.audit_log;
DROP TABLE core.api_keys;
DROP TABLE core.environments;
DROP TABLE core.games;
DROP TABLE core.invites;
DROP TABLE core.memberships;
DROP TABLE core.orgs;
DROP TABLE core.sessions;
DROP TABLE core.users;
