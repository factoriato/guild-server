package lantern

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/minio/minio-go/v7"
)

func scopeOf(org, game, env string) scope.Scope {
	return scope.Scope{OrgID: org, GameID: game, EnvID: env}
}

// Retention deletes data older than each environment's tier allows, and all
// data of environments that no longer exist (deleted games). Row TTLs do
// the same over time; this job makes tier reductions and deletions take
// effect within a day (TECH_SPEC §6.2, §8.1).
func (l *Lantern) Retention(ctx context.Context) error {
	tiers, err := l.allTiers(ctx)
	if err != nil {
		return err
	}
	today := l.now().UTC().Truncate(24 * time.Hour)
	byTier := map[string][]string{}
	var all []string
	for _, t := range tiers {
		byTier[t.tier] = append(byTier[t.tier], t.env)
		all = append(all, t.env)
	}
	type target struct {
		table, dayCol string
		pick          func(Tier) int
		extra         string
	}
	targets := []target{
		// Experiment-tagged events follow their own retention (TECH_SPEC §6.5).
		{"events", "day", func(t Tier) int { return t.Raw }, " AND experiment_id = ''"},
		{"crashes", "day", func(t Tier) int { return t.Crashes }, ""},
		{"summaries_daily", "day", func(t Tier) int { return t.Summaries }, ""},
		{"event_counts_daily", "day", func(t Tier) int { return t.Summaries }, ""},
		{"release_health_daily", "day", func(t Tier) int { return t.Summaries }, ""},
		{"crash_groups_daily", "day", func(t Tier) int { return t.Summaries }, ""},
		{"funnel_daily", "day", func(t Tier) int { return t.Summaries }, ""},
		{"retention_cohorts", "cohort_day", func(t Tier) int { return t.Summaries }, ""},
	}
	for _, tg := range targets {
		for name, envs := range byTier {
			cutoff := today.AddDate(0, 0, -tg.pick(Tiers[name]))
			if err := l.ch.Exec(ctx, fmt.Sprintf("DELETE FROM %s WHERE env_id IN ? AND %s < ?%s", l.table(tg.table), tg.dayCol, tg.extra), envs, cutoff); err != nil {
				return fmt.Errorf("retention %s: %w", tg.table, err)
			}
		}
		// Environments that no longer exist.
		q := fmt.Sprintf("DELETE FROM %s WHERE 1", l.table(tg.table))
		args := []any{}
		if len(all) > 0 {
			q = fmt.Sprintf("DELETE FROM %s WHERE env_id NOT IN ?", l.table(tg.table))
			args = append(args, all)
		}
		if err := l.ch.Exec(ctx, q, args...); err != nil {
			return fmt.Errorf("retention %s (deleted environments): %w", tg.table, err)
		}
	}
	return l.crashObjectRetention(ctx, tiers, today)
}

// crashObjectRetention deletes payloads past the crash retention. Keys are
// <org>/<game>/<env>/<signature>/<day>/<report>.json.gz.
func (l *Lantern) crashObjectRetention(ctx context.Context, tiers []envTier, today time.Time) error {
	cut := map[string]time.Time{}
	for _, t := range tiers {
		cut[t.env] = today.AddDate(0, 0, -Tiers[t.tier].Crashes)
	}
	objs := l.store.Client.ListObjects(ctx, BucketCrashes, minio.ListObjectsOptions{Recursive: true})
	toDelete := make(chan minio.ObjectInfo, 100)
	errc := l.store.Client.RemoveObjects(ctx, BucketCrashes, toDelete, minio.RemoveObjectsOptions{})
	go func() {
		defer close(toDelete)
		for o := range objs {
			if o.Err != nil {
				return
			}
			parts := strings.Split(o.Key, "/")
			if len(parts) != 6 {
				continue
			}
			day, err := time.Parse(time.DateOnly, parts[4])
			c, known := cut[parts[2]]
			if !known || (err == nil && day.Before(c)) {
				toDelete <- o
			}
		}
	}()
	for e := range errc {
		return fmt.Errorf("delete crash object %s: %w", e.ObjectName, e.Err)
	}
	return nil
}

// ProcessDeletions completes open player deletion requests in ClickHouse and
// object storage, in batches (TECH_SPEC §8.2).
func (l *Lantern) ProcessDeletions(ctx context.Context) (int, error) {
	reqs, err := l.q.OpenDeletionRequests(ctx, DeletionBatchSize)
	if err != nil || len(reqs) == 0 {
		return 0, err
	}
	type group struct {
		s       scope.Scope
		players []string
		reqs    []dbq.CoreDeletionRequest
	}
	groups := map[string]*group{}
	for _, r := range reqs {
		g := groups[r.EnvID]
		if g == nil {
			g = &group{s: scopeOf(r.OrgID, r.GameID, r.EnvID)}
			groups[r.EnvID] = g
		}
		g.players = append(g.players, r.PlayerID)
		g.reqs = append(g.reqs, r)
		l.forgetPlayer(r.EnvID, r.PlayerID)
	}
	for _, g := range groups {
		where := "org_id = ? AND game_id = ? AND env_id = ? AND player_id IN ?"
		args := []any{g.s.OrgID, g.s.GameID, g.s.EnvID, g.players}
		// Objects first: their keys are found through the crash rows.
		rows, err := l.ch.Query(ctx, "SELECT object_key FROM "+l.table("crashes")+" WHERE "+where+" AND payload_stored", args...)
		if err != nil {
			return 0, err
		}
		var keys []string
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				rows.Close()
				return 0, err
			}
			keys = append(keys, k)
		}
		rows.Close()
		for _, k := range keys {
			if err := l.store.Client.RemoveObject(ctx, BucketCrashes, k, minio.RemoveObjectOptions{}); err != nil {
				return 0, fmt.Errorf("delete crash object: %w", err)
			}
		}
		for _, tbl := range []string{"events", "crashes"} {
			if err := l.ch.Exec(ctx, "DELETE FROM "+l.table(tbl)+" WHERE "+where, args...); err != nil {
				return 0, fmt.Errorf("delete %s: %w", tbl, err)
			}
		}
		for _, r := range g.reqs {
			if err := l.q.MarkDeletionDone(ctx, dbq.MarkDeletionDoneParams{ID: r.ID, Clickhouse: true, Objects: true}); err != nil {
				return 0, err
			}
		}
	}
	return len(reqs), nil
}

// CheckDeletionSLA reports requests older than 25 days (promise: 30).
func (l *Lantern) CheckDeletionSLA(ctx context.Context) error {
	late, err := l.q.OverdueDeletionRequests(ctx)
	if err != nil {
		return err
	}
	for _, r := range late {
		l.log.Error("player deletion overdue", "org", r.OrgID, "game", r.GameID, "env", r.EnvID, "player", r.PlayerID, "requested_at", r.RequestedAt)
	}
	return nil
}
