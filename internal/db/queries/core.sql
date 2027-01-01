-- Core platform queries (sqlc). Every query on a scoped table filters on the
-- full scope; internal/db/scopecheck_test.go enforces it.

-- name: CountUsers :one
SELECT count(*) FROM core.users;

-- name: CreateUser :one
INSERT INTO core.users (id, email, name, password_hash)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetUserByEmail :one
SELECT * FROM core.users WHERE lower(email) = lower(@email);

-- name: GetUser :one
SELECT * FROM core.users WHERE id = $1;

-- name: TouchUser :exec
UPDATE core.users SET last_active_at = now() WHERE id = $1;

-- name: CreateSession :exec
INSERT INTO core.sessions (token_hash, user_id, expires_at, ip, user_agent)
VALUES ($1, $2, $3, $4, $5);

-- name: GetSession :one
SELECT s.token_hash, s.user_id, s.expires_at, s.last_seen_at, u.email, u.name
FROM core.sessions s JOIN core.users u ON u.id = s.user_id
WHERE s.token_hash = $1 AND s.expires_at > now();

-- name: ExtendSession :exec
UPDATE core.sessions SET last_seen_at = now(), expires_at = $2 WHERE token_hash = $1;

-- name: DeleteSession :exec
DELETE FROM core.sessions WHERE token_hash = $1;

-- name: DeleteExpiredSessions :execrows
DELETE FROM core.sessions WHERE expires_at < now();

-- name: CreateOrg :one
INSERT INTO core.orgs (id, name) VALUES ($1, $2) RETURNING *;

-- name: GetOrg :one
SELECT * FROM core.orgs WHERE id = @org_id;

-- name: UpdateOrgName :exec
UPDATE core.orgs SET name = @name WHERE id = @org_id;

-- name: DeleteOrg :exec
DELETE FROM core.orgs WHERE id = @org_id;

-- name: AddMember :exec
INSERT INTO core.memberships (org_id, user_id, role) VALUES (@org_id, @user_id, @role);

-- name: GetMembership :one
SELECT * FROM core.memberships WHERE org_id = @org_id AND user_id = @user_id;

-- name: ListMyOrgs :many
SELECT o.id, o.name, m.role, o.created_at
FROM core.memberships m JOIN core.orgs o ON o.id = m.org_id
WHERE m.user_id = $1
ORDER BY o.created_at;

-- name: ListMembers :many
SELECT m.user_id, m.role, m.created_at, u.email, u.name, u.last_active_at
FROM core.memberships m JOIN core.users u ON u.id = m.user_id
WHERE m.org_id = @org_id
ORDER BY m.created_at;

-- name: UpdateMemberRole :execrows
UPDATE core.memberships SET role = @role WHERE org_id = @org_id AND user_id = @user_id;

-- name: RemoveMember :execrows
DELETE FROM core.memberships WHERE org_id = @org_id AND user_id = @user_id;

-- name: CreateInvite :one
INSERT INTO core.invites (id, org_id, email, role, token_hash, invited_by, expires_at)
VALUES (@id, @org_id, @email, @role, @token_hash, @invited_by, @expires_at)
RETURNING *;

-- name: ListInvites :many
SELECT i.*, u.name AS invited_by_name
FROM core.invites i JOIN core.users u ON u.id = i.invited_by
WHERE i.org_id = @org_id AND i.accepted_at IS NULL AND i.revoked_at IS NULL
ORDER BY i.created_at DESC;

-- name: GetInviteByToken :one
SELECT i.*, o.name AS org_name
FROM core.invites i JOIN core.orgs o ON o.id = i.org_id
WHERE i.token_hash = $1;

-- name: AcceptInvite :execrows
UPDATE core.invites SET accepted_at = now()
WHERE org_id = @org_id AND id = @id AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > now();

-- name: RevokeInvite :execrows
UPDATE core.invites SET revoked_at = now()
WHERE org_id = @org_id AND id = @id AND accepted_at IS NULL AND revoked_at IS NULL;

-- name: DeleteStaleInvites :execrows
DELETE FROM core.invites WHERE expires_at < now() - interval '30 days';

-- name: CreateGame :one
INSERT INTO core.games (id, org_id, name, project_id)
VALUES (@id, @org_id, @name, @project_id)
RETURNING *;

-- name: ListGames :many
SELECT * FROM core.games WHERE org_id = @org_id ORDER BY created_at;

-- name: GetGame :one
SELECT * FROM core.games WHERE org_id = @org_id AND id = @game_id;

-- name: UpdateGame :one
UPDATE core.games SET name = @name, anon_purge_days = @anon_purge_days
WHERE org_id = @org_id AND id = @game_id
RETURNING *;

-- name: DeleteGame :execrows
DELETE FROM core.games WHERE org_id = @org_id AND id = @game_id;

-- name: CreateEnvironment :one
INSERT INTO core.environments (id, org_id, game_id, kind, lantern_tier)
VALUES (@id, @org_id, @game_id, @kind, @lantern_tier)
RETURNING *;

-- name: ListEnvironments :many
SELECT * FROM core.environments WHERE org_id = @org_id AND game_id = @game_id ORDER BY kind;

-- name: GetEnvironment :one
SELECT * FROM core.environments WHERE org_id = @org_id AND game_id = @game_id AND id = @env_id;

-- name: SetEnvironmentTier :one
UPDATE core.environments SET lantern_tier = @lantern_tier
WHERE org_id = @org_id AND game_id = @game_id AND id = @env_id
RETURNING *;

-- name: CreateAPIKey :one
INSERT INTO core.api_keys (id, org_id, game_id, env_id, kind, name, public_value, secret_hash, display, created_by)
VALUES (@id, @org_id, @game_id, @env_id, @kind, @name, @public_value, @secret_hash, @display, @created_by)
RETURNING *;

-- name: ListAPIKeys :many
SELECT * FROM core.api_keys
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND revoked_at IS NULL
ORDER BY created_at;

-- name: GetAPIKey :one
SELECT * FROM core.api_keys
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: RevokeAPIKey :execrows
UPDATE core.api_keys SET revoked_at = now()
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id AND revoked_at IS NULL;

-- Key resolution is the one place a scope is looked up from a credential.
-- name: ResolvePublicKey :one
SELECT k.id, k.org_id, k.game_id, k.env_id, e.kind AS env_kind
FROM core.api_keys k JOIN core.environments e ON e.id = k.env_id
WHERE k.public_value = $1 AND k.kind = 'public' AND k.revoked_at IS NULL;

-- name: ResolveServerKey :one
SELECT k.id, k.org_id, k.game_id, k.env_id, e.kind AS env_kind
FROM core.api_keys k JOIN core.environments e ON e.id = k.env_id
WHERE k.secret_hash = $1 AND k.kind = 'server' AND k.revoked_at IS NULL;

-- name: TouchAPIKey :exec
UPDATE core.api_keys SET last_used_at = now()
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: InsertAudit :exec
INSERT INTO core.audit_log (org_id, game_id, env_id, actor_type, actor_id, actor_name, action, target, before, after, ip)
VALUES (@org_id, @game_id, @env_id, @actor_type, @actor_id, @actor_name, @action, @target, @before, @after, @ip);

-- name: ListAudit :many
SELECT * FROM core.audit_log
WHERE org_id = @org_id
  AND (sqlc.narg(game_id)::text IS NULL OR game_id = sqlc.narg(game_id))
  AND (sqlc.narg(before_id)::bigint IS NULL OR id < sqlc.narg(before_id))
ORDER BY id DESC
LIMIT @lim;

-- name: DeleteAuditBefore :execrows
DELETE FROM core.audit_log WHERE at < @cutoff;

-- name: AddUsage :exec
INSERT INTO core.usage_daily (org_id, game_id, env_id, day, metric, value)
VALUES (@org_id, @game_id, @env_id, @day, @metric, @value)
ON CONFLICT (org_id, game_id, env_id, day, metric) DO UPDATE SET value = core.usage_daily.value + EXCLUDED.value;

-- name: SetUsage :exec
INSERT INTO core.usage_daily (org_id, game_id, env_id, day, metric, value)
VALUES (@org_id, @game_id, @env_id, @day, @metric, @value)
ON CONFLICT (org_id, game_id, env_id, day, metric) DO UPDATE SET value = EXCLUDED.value;

-- name: ListUsage :many
SELECT day, metric, value FROM core.usage_daily
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND day >= @since
ORDER BY day, metric;

-- name: OrgUsageSince :many
SELECT metric, sum(value)::bigint AS total FROM core.usage_daily
WHERE org_id = @org_id AND day >= @since
GROUP BY metric;

-- name: DeleteUsageBefore :execrows
DELETE FROM core.usage_daily WHERE day < @cutoff;

-- name: ListOrgLimits :many
SELECT metric, lim FROM core.org_limits WHERE org_id = @org_id;

-- name: SetOrgLimit :exec
INSERT INTO core.org_limits (org_id, metric, lim) VALUES (@org_id, @metric, @lim)
ON CONFLICT (org_id, metric) DO UPDATE SET lim = EXCLUDED.lim;

-- name: InsertProbeResult :exec
INSERT INTO core.probe_results (component, org_id, game_id, env_id, at, ok, latency_ms, error)
VALUES (@component, @org_id, @game_id, @env_id, @at, @ok, @latency_ms, @error);

-- name: RecentProbeResults :many
-- Platform components (org_id = '') plus this environment's own components.
SELECT component, org_id, game_id, env_id, at, ok, latency_ms, error FROM core.probe_results
WHERE at > @since
  AND ((org_id = '' AND game_id = '' AND env_id = '')
       OR (org_id = @org_id AND game_id = @game_id AND env_id = @env_id))
ORDER BY component, at DESC;

-- name: DeleteProbeResultsBefore :execrows
DELETE FROM core.probe_results WHERE at < @cutoff;
