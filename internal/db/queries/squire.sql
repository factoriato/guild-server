-- Squire queries (sqlc). Every query on a scoped table filters on the full
-- scope; internal/db/scopecheck_test.go enforces it.

-- name: ActiveSigningKey :one
SELECT * FROM core.signing_keys WHERE retired_at IS NULL ORDER BY created_at DESC LIMIT 1;

-- name: InsertSigningKey :exec
INSERT INTO core.signing_keys (kid, public_key, private_key_enc) VALUES ($1, $2, $3);

-- name: ListSigningKeys :many
SELECT kid, public_key FROM core.signing_keys WHERE retired_at IS NULL OR retired_at > now() - interval '1 day';

-- ---------- players ----------

-- name: CreatePlayer :one
INSERT INTO squire.players (org_id, game_id, env_id, id, device_id, custom_id, platform, app_version)
VALUES (@org_id, @game_id, @env_id, @id, @device_id, @custom_id, @platform, @app_version)
RETURNING *;

-- name: GetPlayer :one
SELECT * FROM squire.players WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: GetPlayerForUpdate :one
SELECT * FROM squire.players WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id FOR UPDATE;

-- name: GetPlayerByDevice :one
SELECT * FROM squire.players WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND device_id = @device_id;

-- name: GetPlayerByCustomID :one
SELECT * FROM squire.players WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND custom_id = @custom_id;

-- name: TouchPlayer :exec
UPDATE squire.players SET last_seen_at = now(),
  platform = CASE WHEN @platform::text = '' THEN platform ELSE @platform END,
  app_version = CASE WHEN @app_version::text = '' THEN app_version ELSE @app_version END
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: LinkCustomID :execrows
UPDATE squire.players SET custom_id = @custom_id
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id AND (custom_id IS NULL OR custom_id = @custom_id);

-- name: UpdateProfile :one
UPDATE squire.players SET display_name = @display_name, avatar = @avatar, profile_data = @profile_data, storage_bytes = @storage_bytes
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id
RETURNING *;

-- name: SetStorageBytes :exec
UPDATE squire.players SET storage_bytes = @storage_bytes
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: BanPlayer :execrows
UPDATE squire.players SET banned_at = now(), ban_reason = @reason
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: UnbanPlayer :execrows
UPDATE squire.players SET banned_at = NULL, ban_reason = ''
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: ResetPlayer :exec
UPDATE squire.players SET display_name = '', avatar = '', profile_data = '{}', storage_bytes = 0
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: DeletePlayer :execrows
DELETE FROM squire.players WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: SearchPlayers :many
SELECT * FROM squire.players
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id
  AND (@query::text = '' OR id = @query OR custom_id = @query OR display_name ILIKE '%' || @query || '%')
  AND (sqlc.narg(before)::timestamptz IS NULL OR created_at < sqlc.narg(before))
ORDER BY created_at DESC
LIMIT @lim;

-- name: CountPlayers :one
SELECT count(*) FROM squire.players WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id;

-- name: CountPlayersSeenSince :one
SELECT count(*) FROM squire.players WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND last_seen_at >= @since;

-- name: ListAnonPurgeCandidates :many
-- Anonymous = no device binding and no custom ID (TECH_SPEC §5.2).
SELECT p.org_id, p.game_id, p.env_id, p.id FROM squire.players p
JOIN core.games g ON g.id = p.game_id AND g.org_id = p.org_id
WHERE g.anon_purge_days IS NOT NULL
  AND p.device_id IS NULL AND p.custom_id IS NULL
  AND p.last_seen_at < now() - make_interval(days => g.anon_purge_days)
LIMIT @lim;

-- name: SumStorageBytesByEnv :many
SELECT org_id, game_id, env_id, sum(storage_bytes)::bigint AS total FROM squire.players GROUP BY org_id, game_id, env_id;

-- name: OrgStorageBytes :one
SELECT coalesce(sum(storage_bytes), 0)::bigint FROM squire.players WHERE org_id = @org_id;

-- ---------- deletion requests ----------

-- name: InsertDeletionRequest :exec
INSERT INTO core.deletion_requests (org_id, game_id, env_id, player_id, reason, postgres_done_at)
VALUES (@org_id, @game_id, @env_id, @player_id, @reason, now())
ON CONFLICT (env_id, player_id) DO NOTHING;

-- name: GetDeletionRequest :one
SELECT * FROM core.deletion_requests WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND player_id = @player_id;

-- name: OpenDeletionRequests :many
SELECT * FROM core.deletion_requests
WHERE clickhouse_done_at IS NULL OR objects_done_at IS NULL
ORDER BY requested_at LIMIT @lim;

-- name: MarkDeletionDone :exec
UPDATE core.deletion_requests
SET clickhouse_done_at = coalesce(clickhouse_done_at, CASE WHEN @clickhouse::bool THEN now() END),
    objects_done_at = coalesce(objects_done_at, CASE WHEN @objects::bool THEN now() END)
WHERE id = @id;

-- name: OverdueDeletionRequests :many
SELECT * FROM core.deletion_requests
WHERE (clickhouse_done_at IS NULL OR objects_done_at IS NULL) AND requested_at < now() - interval '25 days';

-- ---------- refresh tokens ----------

-- name: InsertRefreshToken :exec
INSERT INTO squire.refresh_tokens (token_hash, org_id, game_id, env_id, player_id, family_id, expires_at)
VALUES (@token_hash, @org_id, @game_id, @env_id, @player_id, @family_id, @expires_at);

-- name: GetRefreshToken :one
SELECT * FROM squire.refresh_tokens WHERE token_hash = $1;

-- name: UseRefreshToken :execrows
UPDATE squire.refresh_tokens SET used_at = now()
WHERE token_hash = @token_hash AND used_at IS NULL AND revoked_at IS NULL AND expires_at > now();

-- name: RevokeRefreshFamily :exec
UPDATE squire.refresh_tokens SET revoked_at = now()
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND family_id = @family_id AND revoked_at IS NULL;

-- name: RevokePlayerRefreshTokens :exec
UPDATE squire.refresh_tokens SET revoked_at = now()
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND player_id = @player_id AND revoked_at IS NULL;

-- name: DeleteExpiredRefreshTokens :execrows
DELETE FROM squire.refresh_tokens WHERE expires_at < now() - interval '1 day';

-- ---------- player storage ----------

-- name: ListPlayerStorage :many
SELECT key, size_bytes, version, updated_at FROM squire.player_storage
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND player_id = @player_id
ORDER BY key;

-- name: GetPlayerStorage :one
SELECT * FROM squire.player_storage
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND player_id = @player_id AND key = @key;

-- name: InsertPlayerStorage :one
INSERT INTO squire.player_storage (org_id, game_id, env_id, player_id, key, value, size_bytes)
VALUES (@org_id, @game_id, @env_id, @player_id, @key, @value, @size_bytes)
RETURNING *;

-- name: UpdatePlayerStorage :one
UPDATE squire.player_storage SET value = @value, size_bytes = @size_bytes, version = version + 1, updated_at = now()
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND player_id = @player_id AND key = @key
RETURNING *;

-- name: DeletePlayerStorage :one
DELETE FROM squire.player_storage
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND player_id = @player_id AND key = @key
RETURNING size_bytes;

-- name: DeleteAllPlayerStorage :exec
DELETE FROM squire.player_storage
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND player_id = @player_id;

-- name: ExportPlayerStorage :many
SELECT key, value, version, updated_at FROM squire.player_storage
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND player_id = @player_id
ORDER BY key;

-- ---------- global storage ----------

-- name: ListGlobalStorage :many
SELECT key, size_bytes, version, updated_at, updated_by FROM squire.global_storage
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id ORDER BY key;

-- name: GetGlobalStorage :one
SELECT * FROM squire.global_storage WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND key = @key;

-- name: UpsertGlobalStorage :one
INSERT INTO squire.global_storage (org_id, game_id, env_id, key, value, size_bytes, updated_by)
VALUES (@org_id, @game_id, @env_id, @key, @value, @size_bytes, @updated_by)
ON CONFLICT (env_id, key) DO UPDATE SET value = EXCLUDED.value, size_bytes = EXCLUDED.size_bytes,
  version = squire.global_storage.version + 1, updated_at = now(), updated_by = EXCLUDED.updated_by
RETURNING *;

-- name: DeleteGlobalStorage :execrows
DELETE FROM squire.global_storage WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND key = @key;

-- ---------- remote config ----------

-- name: LatestConfigVersion :one
SELECT * FROM squire.config_versions WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id
ORDER BY version DESC LIMIT 1;

-- name: GetConfigVersion :one
SELECT * FROM squire.config_versions WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND version = @version;

-- name: ListConfigVersions :many
SELECT version, message, source, published_by, published_by_name, published_at FROM squire.config_versions
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id
ORDER BY version DESC LIMIT @lim;

-- name: InsertConfigVersion :one
INSERT INTO squire.config_versions (org_id, game_id, env_id, version, items, message, source, published_by, published_by_name)
VALUES (@org_id, @game_id, @env_id, @version, @items, @message, @source, @published_by, @published_by_name)
RETURNING *;

-- name: GetConfigDraft :one
SELECT * FROM squire.config_drafts WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id;

-- name: GetConfigDraftForUpdate :one
SELECT * FROM squire.config_drafts WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id FOR UPDATE;

-- name: UpsertConfigDraft :one
INSERT INTO squire.config_drafts (org_id, game_id, env_id, base_version, items, changes)
VALUES (@org_id, @game_id, @env_id, @base_version, @items, @changes)
ON CONFLICT (env_id) DO UPDATE SET base_version = EXCLUDED.base_version, items = EXCLUDED.items,
  changes = EXCLUDED.changes, updated_at = now()
RETURNING *;

-- name: DeleteConfigDraft :exec
DELETE FROM squire.config_drafts WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id;

-- name: LockEnvironmentConfig :exec
-- Serializes publishes per environment.
SELECT pg_advisory_xact_lock(hashtext('config:' || @org_id::text || '/' || @game_id::text || '/' || @env_id::text));

-- ---------- leaderboards ----------

-- name: CreateLeaderboard :one
INSERT INTO squire.leaderboards (org_id, game_id, env_id, id, name, sort, score_op, reset_schedule, validation, min_score, max_score)
VALUES (@org_id, @game_id, @env_id, @id, @name, @sort, @score_op, @reset_schedule, @validation, @min_score, @max_score)
RETURNING *;

-- name: ListLeaderboards :many
SELECT * FROM squire.leaderboards WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id ORDER BY created_at;

-- name: GetLeaderboard :one
SELECT * FROM squire.leaderboards WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: UpdateLeaderboard :one
UPDATE squire.leaderboards SET name = @name, validation = @validation, min_score = @min_score, max_score = @max_score
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id
RETURNING *;

-- name: DeleteLeaderboard :execrows
DELETE FROM squire.leaderboards WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: GetScore :one
SELECT * FROM squire.leaderboard_scores
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND board_id = @board_id AND period = @period AND player_id = @player_id;

-- name: UpsertScore :one
INSERT INTO squire.leaderboard_scores (org_id, game_id, env_id, board_id, period, player_id, score, metadata)
VALUES (@org_id, @game_id, @env_id, @board_id, @period, @player_id, @score, @metadata)
ON CONFLICT (env_id, board_id, period, player_id) DO UPDATE SET score = EXCLUDED.score, metadata = EXCLUDED.metadata, updated_at = now()
RETURNING *;

-- name: TopScores :many
SELECT s.player_id, s.score, s.metadata, s.updated_at, p.display_name,
  (rank() OVER (ORDER BY CASE WHEN @asc::bool THEN s.score ELSE -s.score END))::bigint AS rank
FROM squire.leaderboard_scores s
JOIN squire.players p ON p.env_id = s.env_id AND p.id = s.player_id
WHERE s.org_id = @org_id AND s.game_id = @game_id AND s.env_id = @env_id AND s.board_id = @board_id AND s.period = @period
ORDER BY rank, s.updated_at
LIMIT @lim OFFSET @off;

-- name: PlayerRank :one
SELECT (count(*) + 1)::bigint AS rank FROM squire.leaderboard_scores
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND board_id = @board_id AND period = @period
  AND CASE WHEN @asc::bool THEN score < @score ELSE score > @score END;

-- name: CountScores :one
SELECT count(*) FROM squire.leaderboard_scores
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND board_id = @board_id AND period = @period;

-- name: DeleteScore :execrows
DELETE FROM squire.leaderboard_scores
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND board_id = @board_id AND period = @period AND player_id = @player_id;

-- name: DeleteOldScores :execrows
-- Past periods are kept 90 days (TECH_SPEC §5.4).
DELETE FROM squire.leaderboard_scores WHERE period <> 'all' AND updated_at < now() - interval '90 days';

-- ---------- modules ----------

-- name: ListGameModules :many
SELECT * FROM squire.game_modules WHERE org_id = @org_id AND game_id = @game_id;

-- name: SetGameModule :one
INSERT INTO squire.game_modules (org_id, game_id, module, enabled, changed_by)
VALUES (@org_id, @game_id, @module, @enabled, @changed_by)
ON CONFLICT (game_id, module) DO UPDATE SET enabled = EXCLUDED.enabled, changed_by = EXCLUDED.changed_by, changed_at = now()
RETURNING *;

-- ---------- co-op ----------

-- name: CreateLobby :one
INSERT INTO squire.coop_lobbies (org_id, game_id, env_id, id, code, host_player_id, max_players, state, region, metadata)
VALUES (@org_id, @game_id, @env_id, @id, @code, @host_player_id, @max_players, 'open', @region, @metadata)
RETURNING *;

-- name: GetLobby :one
SELECT * FROM squire.coop_lobbies WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: GetLobbyForUpdate :one
SELECT * FROM squire.coop_lobbies WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id FOR UPDATE;

-- name: GetLobbyByCode :one
SELECT * FROM squire.coop_lobbies WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND code = @code AND state <> 'closed';

-- name: ListLobbies :many
SELECT l.*, (SELECT count(*) FROM squire.coop_members m WHERE m.env_id = l.env_id AND m.lobby_id = l.id AND m.left_at IS NULL)::bigint AS members
FROM squire.coop_lobbies l
WHERE l.org_id = @org_id AND l.game_id = @game_id AND l.env_id = @env_id
  AND (@state::text = '' OR l.state = @state)
ORDER BY l.created_at DESC LIMIT @lim;

-- name: SetLobbyState :exec
UPDATE squire.coop_lobbies SET state = @state,
  started_at = CASE WHEN @state = 'in_game' AND started_at IS NULL THEN now() ELSE started_at END,
  closed_at = CASE WHEN @state = 'closed' THEN now() ELSE closed_at END,
  close_reason = CASE WHEN @state = 'closed' THEN @close_reason ELSE close_reason END
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: SetLobbyHost :exec
UPDATE squire.coop_lobbies SET host_player_id = @host_player_id
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: ClearLobbyHost :exec
-- For player deletion: a deleted player can't stay recorded as a host.
UPDATE squire.coop_lobbies SET host_player_id = '', state = 'closed', closed_at = coalesce(closed_at, now()), close_reason = 'host_deleted'
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND host_player_id = @host_player_id;

-- name: ActiveLobbyMembers :many
SELECT m.*, p.display_name FROM squire.coop_members m
JOIN squire.players p ON p.env_id = m.env_id AND p.id = m.player_id
WHERE m.org_id = @org_id AND m.game_id = @game_id AND m.env_id = @env_id AND m.lobby_id = @lobby_id AND m.left_at IS NULL
ORDER BY m.joined_at;

-- name: AddLobbyMember :one
INSERT INTO squire.coop_members (org_id, game_id, env_id, lobby_id, player_id, slot)
VALUES (@org_id, @game_id, @env_id, @lobby_id, @player_id, @slot)
ON CONFLICT (env_id, lobby_id, player_id) DO UPDATE SET left_at = NULL, slot = EXCLUDED.slot, joined_at = now()
RETURNING *;

-- name: LeaveLobby :execrows
UPDATE squire.coop_members SET left_at = now()
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND lobby_id = @lobby_id AND player_id = @player_id AND left_at IS NULL;

-- name: SetMemberConnection :exec
UPDATE squire.coop_members SET connection = @connection
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND lobby_id = @lobby_id AND player_id = @player_id;

-- name: InsertSessionStat :exec
INSERT INTO squire.coop_session_stats (org_id, game_id, env_id, lobby_id, player_id, rtt_ms, loss_pct, bytes_in, bytes_out, path)
VALUES (@org_id, @game_id, @env_id, @lobby_id, @player_id, @rtt_ms, @loss_pct, @bytes_in, @bytes_out, @path);

-- name: LobbyStats :many
SELECT player_id, at, rtt_ms, loss_pct, bytes_in, bytes_out, path FROM squire.coop_session_stats
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND lobby_id = @lobby_id
ORDER BY at DESC LIMIT 500;

-- name: CoopSummary :one
SELECT
  count(DISTINCT player_id)::bigint AS players,
  count(DISTINCT lobby_id)::bigint AS sessions,
  coalesce(percentile_cont(0.5) WITHIN GROUP (ORDER BY rtt_ms), 0)::float8 AS rtt_p50,
  coalesce(percentile_cont(0.95) WITHIN GROUP (ORDER BY rtt_ms), 0)::float8 AS rtt_p95,
  coalesce(avg(loss_pct), 0)::float8 AS loss_avg,
  count(*) FILTER (WHERE path = 'relayed')::bigint AS relayed_samples,
  count(*)::bigint AS samples,
  coalesce(sum(bytes_in + bytes_out), 0)::bigint AS relay_bytes
FROM squire.coop_session_stats
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND at >= @since;

-- name: DeleteOldSessionStats :execrows
DELETE FROM squire.coop_session_stats WHERE at < now() - interval '30 days';

-- name: DeleteOldLobbies :execrows
DELETE FROM squire.coop_lobbies WHERE state = 'closed' AND closed_at < now() - interval '30 days';

-- name: CloseStaleLobbies :execrows
-- Open lobbies nobody started within 24 h, and games running for 24 h.
UPDATE squire.coop_lobbies SET state = 'closed', closed_at = now(), close_reason = 'expired'
WHERE state <> 'closed' AND created_at < now() - interval '24 hours';
