-- Lantern metadata queries (sqlc).

-- name: ListEnvTiers :many
-- Every environment's retention tier, for stamping rows and retention jobs.
SELECT org_id, game_id, id AS env_id, kind, lantern_tier FROM core.environments;

-- name: GetEnvTier :one
SELECT kind, lantern_tier FROM core.environments WHERE org_id = @org_id AND game_id = @game_id AND id = @env_id;

-- name: ListEventSchemas :many
SELECT * FROM lantern.event_schemas WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id ORDER BY name;

-- name: CountEventSchemas :one
SELECT count(*) FROM lantern.event_schemas WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND NOT core;

-- name: UpsertEventSchema :exec
INSERT INTO lantern.event_schemas (org_id, game_id, env_id, name, properties, core)
VALUES (@org_id, @game_id, @env_id, @name, @properties, @core)
ON CONFLICT (env_id, name) DO UPDATE SET last_seen = now(),
  properties = lantern.event_schemas.properties || EXCLUDED.properties;

-- name: SetEventSchemaStatus :execrows
UPDATE lantern.event_schemas SET status = @status
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND name = @name;

-- name: ListFunnels :many
SELECT * FROM lantern.funnels WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id ORDER BY created_at;

-- name: ListAllFunnels :many
SELECT * FROM lantern.funnels;

-- name: GetFunnel :one
SELECT * FROM lantern.funnels WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: CreateFunnel :one
INSERT INTO lantern.funnels (org_id, game_id, env_id, id, name, steps, window_seconds, created_by)
VALUES (@org_id, @game_id, @env_id, @id, @name, @steps, @window_seconds, @created_by)
RETURNING *;

-- name: DeleteFunnel :execrows
DELETE FROM lantern.funnels WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: GetExportDestination :one
SELECT * FROM lantern.export_destinations WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id;

-- name: ListEnabledExportDestinations :many
SELECT * FROM lantern.export_destinations WHERE enabled;

-- name: UpsertExportDestination :one
INSERT INTO lantern.export_destinations (org_id, game_id, env_id, endpoint, bucket, prefix, region, access_key, secret_key_enc, enabled, updated_by)
VALUES (@org_id, @game_id, @env_id, @endpoint, @bucket, @prefix, @region, @access_key, @secret_key_enc, @enabled, @updated_by)
ON CONFLICT (env_id) DO UPDATE SET endpoint = EXCLUDED.endpoint, bucket = EXCLUDED.bucket, prefix = EXCLUDED.prefix,
  region = EXCLUDED.region, access_key = EXCLUDED.access_key, secret_key_enc = EXCLUDED.secret_key_enc,
  enabled = EXCLUDED.enabled, updated_by = EXCLUDED.updated_by, updated_at = now()
RETURNING *;

-- name: DeleteExportDestination :execrows
DELETE FROM lantern.export_destinations WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id;

-- name: StartExportRun :one
INSERT INTO lantern.export_runs (org_id, game_id, env_id, day, status, manual)
VALUES (@org_id, @game_id, @env_id, @day, 'running', @manual)
RETURNING *;

-- name: FinishExportRun :exec
UPDATE lantern.export_runs SET status = @status, events = @events, bytes = @bytes, object_key = @object_key, error = @error, finished_at = now()
WHERE id = @id;

-- name: LastExportedDay :one
SELECT coalesce(max(day), '1970-01-01'::date)::date FROM lantern.export_runs
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND status = 'done' AND NOT manual;

-- name: ListExportRuns :many
SELECT * FROM lantern.export_runs WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id ORDER BY started_at DESC LIMIT 50;

-- name: DeleteOldExportRuns :execrows
DELETE FROM lantern.export_runs WHERE started_at < now() - interval '395 days';
