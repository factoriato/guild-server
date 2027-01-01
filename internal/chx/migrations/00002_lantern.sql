-- Lantern tables (TECH_SPEC §6.2, ADR 0002). Tenant first in the sort key,
-- partitioned by day, per-row retention stamped on write.
-- {cold} is the "move to object storage after 30 days" TTL clause and
-- {settings} the storage policy, both empty when no tiered policy exists.
CREATE TABLE IF NOT EXISTS {db}.events (
  org_id LowCardinality(String), game_id LowCardinality(String), env_id LowCardinality(String),
  day Date, ts DateTime64(3, 'UTC'), received_at DateTime64(3, 'UTC'),
  event_id UUID, name LowCardinality(String), player_id String, session_id String,
  app_version LowCardinality(String), build LowCardinality(String), platform LowCardinality(String),
  country LowCardinality(String), core Bool, sample_weight Float32,
  experiment_id String, variant String,
  properties Map(String, String),
  retention_days UInt16
) ENGINE = ReplacingMergeTree(received_at)
PARTITION BY day
ORDER BY (org_id, game_id, env_id, day, name, event_id)
TTL {cold} day + toIntervalDay(retention_days) DELETE
{settings}
-- ;
CREATE TABLE IF NOT EXISTS {db}.crashes (
  org_id LowCardinality(String), game_id LowCardinality(String), env_id LowCardinality(String),
  day Date, ts DateTime64(3, 'UTC'), report_id UUID, signature String,
  exception_type String, message String, top_frame String,
  build LowCardinality(String), app_version LowCardinality(String), platform LowCardinality(String),
  player_id String, session_id String, object_key String, payload_stored Bool,
  retention_days UInt16
) ENGINE = ReplacingMergeTree
PARTITION BY day
ORDER BY (org_id, game_id, env_id, day, signature, report_id)
TTL {cold} day + toIntervalDay(retention_days) DELETE
{settings}
-- ;
CREATE TABLE IF NOT EXISTS {db}.summaries_daily (
  org_id LowCardinality(String), game_id LowCardinality(String), env_id LowCardinality(String),
  day Date, dau UInt64, mau UInt64, new_players UInt64, sessions UInt64, session_seconds Float64,
  events Float64, sampled Bool, computed_at DateTime64(3, 'UTC'), retention_days UInt16
) ENGINE = ReplacingMergeTree(computed_at)
ORDER BY (org_id, game_id, env_id, day)
TTL day + toIntervalDay(retention_days) DELETE
-- ;
CREATE TABLE IF NOT EXISTS {db}.retention_cohorts (
  org_id LowCardinality(String), game_id LowCardinality(String), env_id LowCardinality(String),
  cohort_day Date, day_n UInt16, players UInt64, computed_at DateTime64(3, 'UTC'), retention_days UInt16
) ENGINE = ReplacingMergeTree(computed_at)
ORDER BY (org_id, game_id, env_id, cohort_day, day_n)
TTL cohort_day + toIntervalDay(retention_days) DELETE
-- ;
CREATE TABLE IF NOT EXISTS {db}.event_counts_daily (
  org_id LowCardinality(String), game_id LowCardinality(String), env_id LowCardinality(String),
  day Date, name LowCardinality(String), events Float64, stored UInt64, players UInt64, core Bool, sampled Bool,
  computed_at DateTime64(3, 'UTC'), retention_days UInt16
) ENGINE = ReplacingMergeTree(computed_at)
ORDER BY (org_id, game_id, env_id, day, name)
TTL day + toIntervalDay(retention_days) DELETE
-- ;
CREATE TABLE IF NOT EXISTS {db}.release_health_daily (
  org_id LowCardinality(String), game_id LowCardinality(String), env_id LowCardinality(String),
  day Date, build LowCardinality(String), app_version LowCardinality(String),
  sessions UInt64, crashed_sessions UInt64, crashes UInt64, players UInt64,
  computed_at DateTime64(3, 'UTC'), retention_days UInt16
) ENGINE = ReplacingMergeTree(computed_at)
ORDER BY (org_id, game_id, env_id, day, build, app_version)
TTL day + toIntervalDay(retention_days) DELETE
-- ;
CREATE TABLE IF NOT EXISTS {db}.crash_groups_daily (
  org_id LowCardinality(String), game_id LowCardinality(String), env_id LowCardinality(String),
  day Date, signature String, exception_type String, message String, top_frame String,
  reports UInt64, players UInt64, builds Array(String),
  computed_at DateTime64(3, 'UTC'), retention_days UInt16
) ENGINE = ReplacingMergeTree(computed_at)
ORDER BY (org_id, game_id, env_id, day, signature)
TTL day + toIntervalDay(retention_days) DELETE
-- ;
CREATE TABLE IF NOT EXISTS {db}.funnel_daily (
  org_id LowCardinality(String), game_id LowCardinality(String), env_id LowCardinality(String),
  funnel_id String, day Date, step UInt8, players UInt64,
  computed_at DateTime64(3, 'UTC'), retention_days UInt16
) ENGINE = ReplacingMergeTree(computed_at)
ORDER BY (org_id, game_id, env_id, funnel_id, day, step)
TTL day + toIntervalDay(retention_days) DELETE
