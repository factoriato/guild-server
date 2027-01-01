-- Crossroads result summaries (TECH_SPEC §7.4), computed from Lantern
-- events by Crossroads' results job. Cumulative per experiment, variant and
-- metric; replaced on every run.
CREATE TABLE IF NOT EXISTS {db}.experiment_results (
  org_id LowCardinality(String), game_id LowCardinality(String), env_id LowCardinality(String),
  experiment_id String, variant String, metric String,
  players UInt64, sum Float64, sum_sq Float64, binary Bool,
  computed_at DateTime64(3, 'UTC')
) ENGINE = ReplacingMergeTree(computed_at)
ORDER BY (org_id, game_id, env_id, experiment_id, variant, metric)
-- ;
CREATE TABLE IF NOT EXISTS {db}.experiment_enrollment_daily (
  org_id LowCardinality(String), game_id LowCardinality(String), env_id LowCardinality(String),
  experiment_id String, variant String, day Date, players UInt64,
  computed_at DateTime64(3, 'UTC')
) ENGINE = ReplacingMergeTree(computed_at)
ORDER BY (org_id, game_id, env_id, experiment_id, variant, day)
