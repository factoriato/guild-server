-- Crossroads queries (sqlc).

-- name: CreateExperiment :one
INSERT INTO crossroads.experiments (org_id, game_id, env_id, id, key, name, kind, config_key, config_type, variants, allocation_pct,
  rollout_steps, audience, salt, primary_goal, secondary_goals, guardrails, min_detectable_effect, state, created_by)
VALUES (@org_id, @game_id, @env_id, @id, @key, @name, @kind, @config_key, @config_type, @variants, @allocation_pct,
  @rollout_steps, @audience, @salt, @primary_goal, @secondary_goals, @guardrails, @min_detectable_effect, 'draft', @created_by)
RETURNING *;

-- name: ListExperiments :many
SELECT * FROM crossroads.experiments WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id ORDER BY created_at DESC;

-- name: GetExperiment :one
SELECT * FROM crossroads.experiments WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: GetExperimentForUpdate :one
SELECT * FROM crossroads.experiments WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id FOR UPDATE;

-- name: UpdateExperimentDraft :one
UPDATE crossroads.experiments SET name = @name, variants = @variants, allocation_pct = @allocation_pct, rollout_steps = @rollout_steps,
  audience = @audience, primary_goal = @primary_goal, secondary_goals = @secondary_goals, guardrails = @guardrails,
  min_detectable_effect = @min_detectable_effect
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id AND state = 'draft'
RETURNING *;

-- name: SetExperimentState :one
UPDATE crossroads.experiments SET state = @state, pause_reason = @pause_reason,
  started_at = CASE WHEN @state = 'running' AND started_at IS NULL THEN now() ELSE started_at END,
  ended_at = CASE WHEN @state IN ('stopped', 'shipped') THEN now() ELSE ended_at END
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id
RETURNING *;

-- name: SetExperimentVariants :exec
UPDATE crossroads.experiments SET variants = @variants
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: SetExperimentAllocation :one
UPDATE crossroads.experiments SET allocation_pct = @allocation_pct
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id
RETURNING *;

-- name: MarkShipped :one
UPDATE crossroads.experiments SET state = 'shipped', shipped_variant = @shipped_variant, shipped_version = @shipped_version, ended_at = now()
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id
RETURNING *;

-- name: DeleteExperiment :execrows
DELETE FROM crossroads.experiments WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id AND state IN ('draft', 'stopped', 'shipped');

-- name: LiveExperiments :many
SELECT * FROM crossroads.experiments WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND state = 'running' ORDER BY created_at;

-- name: ExperimentsForRollup :many
-- Running or paused, or ended within 90 days (results stay readable).
SELECT * FROM crossroads.experiments
WHERE state IN ('running', 'paused') OR (state IN ('stopped', 'shipped') AND ended_at > now() - interval '90 days');

-- name: ExperimentsToRestamp :many
SELECT * FROM crossroads.experiments WHERE state IN ('stopped', 'shipped') AND ended_at IS NOT NULL AND restamped_at IS NULL;

-- name: MarkRestamped :exec
UPDATE crossroads.experiments SET restamped_at = now()
WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id AND id = @id;

-- name: UpsertLiveSnapshot :exec
INSERT INTO crossroads.live_snapshots (org_id, game_id, env_id, hash, experiments)
VALUES (@org_id, @game_id, @env_id, @hash, @experiments)
ON CONFLICT (env_id) DO UPDATE SET hash = EXCLUDED.hash, experiments = EXCLUDED.experiments, updated_at = now();

-- name: GetLiveSnapshot :one
SELECT * FROM crossroads.live_snapshots WHERE org_id = @org_id AND game_id = @game_id AND env_id = @env_id;
