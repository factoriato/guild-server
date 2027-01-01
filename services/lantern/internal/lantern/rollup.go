package lantern

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/factoriato/guild-server/internal/db/dbq"
)

// retentionArrays returns parallel env ID and day arrays for ClickHouse's
// transform(), so one INSERT … SELECT stamps each tenant's summary retention.
func (l *Lantern) retentionArrays(ctx context.Context, pick func(Tier) int) ([]string, []uint16, error) {
	tiers, err := l.allTiers(ctx)
	if err != nil {
		return nil, nil, err
	}
	ids := make([]string, 0, len(tiers))
	days := make([]uint16, 0, len(tiers))
	for _, t := range tiers {
		ids = append(ids, t.env)
		days = append(days, uint16(pick(Tiers[t.tier])))
	}
	return ids, days, nil
}

// Rollup recomputes every daily summary for day (UTC) across all tenants.
// It's idempotent: summaries are ReplacingMergeTree(computed_at) and every
// read uses FINAL (TECH_SPEC §6.3).
func (l *Lantern) Rollup(ctx context.Context, day time.Time) error {
	d := day.UTC().Format(time.DateOnly)
	ids, days, err := l.retentionArrays(ctx, func(t Tier) int { return t.Summaries })
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	ret := "transform(env_id, ?, ?, toUInt16(30))"
	ev := l.table("events") + " FINAL"
	stmts := []struct {
		name, sql string
	}{
		{"summaries_daily", `INSERT INTO ` + l.table("summaries_daily") + `
			WITH toDate(?) AS d
			SELECT org_id, game_id, env_id, d,
			  uniqExactIf(player_id, day = d), uniqExact(player_id),
			  uniqExactIf(player_id, name = 'install' AND day = d),
			  uniqExactIf((player_id, session_id), name = 'session_start' AND day = d),
			  sumIf(toFloat64OrZero(properties['duration_seconds']), name = 'session_end' AND day = d),
			  sumIf(sample_weight, day = d), maxIf(sample_weight > 1, day = d),
			  now64(3), ` + ret + `
			FROM ` + ev + ` WHERE day BETWEEN d - 29 AND d
			GROUP BY org_id, game_id, env_id HAVING uniqExactIf(player_id, day = d) > 0`},
		{"event_counts_daily", `INSERT INTO ` + l.table("event_counts_daily") + `
			WITH toDate(?) AS d
			SELECT org_id, game_id, env_id, d, name, sum(sample_weight), count(), uniqExact(player_id), any(core), max(sample_weight > 1), now64(3), ` + ret + `
			FROM ` + ev + ` WHERE day = d GROUP BY org_id, game_id, env_id, name`},
		{"release_health_daily", `INSERT INTO ` + l.table("release_health_daily") + `
			WITH toDate(?) AS d
			SELECT org_id, game_id, env_id, d, build, app_version,
			  uniqExactIf((player_id, session_id), name = 'session_start'), uniqExactIf((player_id, session_id), name = 'crash'),
			  countIf(name = 'crash'), uniqExact(player_id), now64(3), ` + ret + `
			FROM ` + ev + ` WHERE day = d AND name IN ('session_start', 'crash')
			GROUP BY org_id, game_id, env_id, build, app_version`},
		{"crash_groups_daily", `INSERT INTO ` + l.table("crash_groups_daily") + `
			WITH toDate(?) AS d
			SELECT org_id, game_id, env_id, d, signature, any(exception_type), any(message), any(top_frame),
			  count(), uniqExact(player_id), groupUniqArray(10)(build), now64(3), ` + ret + `
			FROM ` + l.table("crashes") + ` FINAL WHERE day = d GROUP BY org_id, game_id, env_id, signature`},
		{"retention_cohorts", `INSERT INTO ` + l.table("retention_cohorts") + `
			WITH toDate(?) AS d
			SELECT i.org_id, i.game_id, i.env_id, i.cohort_day, toUInt16(dateDiff('day', i.cohort_day, a.day)),
			  uniqExact(i.player_id), now64(3), transform(i.env_id, ?, ?, toUInt16(30))
			FROM (SELECT org_id, game_id, env_id, player_id, min(day) AS cohort_day FROM ` + ev + `
			      WHERE name = 'install' AND day BETWEEN d - 60 AND d GROUP BY org_id, game_id, env_id, player_id) AS i
			INNER JOIN (SELECT DISTINCT org_id, game_id, env_id, player_id, day FROM ` + ev + ` WHERE day BETWEEN d - 30 AND d) AS a
			  ON i.org_id = a.org_id AND i.game_id = a.game_id AND i.env_id = a.env_id AND i.player_id = a.player_id
			WHERE i.cohort_day BETWEEN d - 30 AND d AND a.day >= i.cohort_day
			GROUP BY i.org_id, i.game_id, i.env_id, i.cohort_day, a.day`},
	}
	for _, st := range stmts {
		if err := l.ch.Exec(ctx, st.sql, d, ids, days); err != nil {
			return fmt.Errorf("rollup %s %s: %w", st.name, d, err)
		}
	}
	return l.rollupFunnels(ctx, day)
}

// rollupFunnels computes, for players who hit step 1 on day, how far they
// got within the funnel window.
func (l *Lantern) rollupFunnels(ctx context.Context, day time.Time) error {
	funnels, err := l.q.ListAllFunnels(ctx)
	if err != nil {
		return err
	}
	d := day.UTC().Format(time.DateOnly)
	for _, f := range funnels {
		if err := l.rollupFunnel(ctx, f, d); err != nil {
			return fmt.Errorf("funnel %s: %w", f.ID, err)
		}
	}
	return nil
}

func (l *Lantern) rollupFunnel(ctx context.Context, f dbq.LanternFunnel, d string) error {
	var steps []string
	if err := json.Unmarshal(f.Steps, &steps); err != nil || len(steps) < 2 {
		return nil
	}
	tier, _, err := l.tierFor(ctx, scopeOf(f.OrgID, f.GameID, f.EnvID))
	if err != nil {
		return err
	}
	conds := make([]string, len(steps))
	args := []any{d}
	for i, st := range steps {
		if i == 0 {
			conds[i] = "name = ? AND day = d"
		} else {
			conds[i] = "name = ?"
		}
		args = append(args, st)
	}
	args = append(args, f.OrgID, f.GameID, f.EnvID, steps)
	windowDays := int(f.WindowSeconds)/86400 + 1
	q := fmt.Sprintf(`WITH toDate(?) AS d
		SELECT toUInt64(step), countIf(level >= step) FROM (
		  SELECT player_id, windowFunnel(%d)(toDateTime(ts), %s) AS level
		  FROM %s FINAL
		  WHERE org_id = ? AND game_id = ? AND env_id = ? AND day BETWEEN d AND d + %d AND name IN ?
		  GROUP BY player_id)
		ARRAY JOIN range(1, %d) AS step
		GROUP BY step ORDER BY step`, f.WindowSeconds, strings.Join(conds, ", "), l.table("events"), windowDays, len(steps)+1)
	rows, err := l.ch.Query(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	b, err := l.ch.PrepareBatch(ctx, "INSERT INTO "+l.table("funnel_daily"))
	if err != nil {
		return err
	}
	day, _ := time.Parse(time.DateOnly, d)
	now := l.now().UTC()
	for rows.Next() {
		var step uint64
		var players uint64
		if err := rows.Scan(&step, &players); err != nil {
			return err
		}
		if err := b.Append(f.OrgID, f.GameID, f.EnvID, f.ID, day, uint8(step), players, now, uint16(tier.Summaries)); err != nil {
			return err
		}
	}
	return b.Send()
}

// RollupRecent recomputes today and yesterday (every 15 minutes), or the
// last n days (daily, for late events).
func (l *Lantern) RollupRecent(ctx context.Context, n int) error {
	today := l.now().UTC().Truncate(24 * time.Hour)
	for i := range n {
		if err := l.Rollup(ctx, today.AddDate(0, 0, -i)); err != nil {
			return err
		}
	}
	return nil
}
