package platform

import (
	"context"
	"time"

	"github.com/factoriato/guild-server/internal/audit"
	"github.com/factoriato/guild-server/internal/db"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/jobs"
	"github.com/factoriato/guild-server/internal/probes"
	"github.com/factoriato/guild-server/internal/quotas"
	"github.com/factoriato/guild-server/internal/scope"
)

// RetentionJobs keeps core tables within their retention (TECH_SPEC §8.1).
func (h *Handlers) RetentionJobs() []jobs.Job {
	daily := 24 * time.Hour
	return []jobs.Job{
		{Name: "sessions-purge", Every: time.Hour, RunFirst: true, Run: func(ctx context.Context) error {
			_, err := h.q.DeleteExpiredSessions(ctx)
			return err
		}},
		{Name: "invites-purge", Every: daily, RunFirst: true, Run: func(ctx context.Context) error {
			_, err := h.q.DeleteStaleInvites(ctx)
			return err
		}},
		{Name: "audit-retention", Every: daily, RunFirst: true, Run: func(ctx context.Context) error {
			_, err := h.q.DeleteAuditBefore(ctx, time.Now().AddDate(0, 0, -audit.RetentionDays))
			return err
		}},
		{Name: "usage-retention", Every: daily, RunFirst: true, Run: func(ctx context.Context) error {
			_, err := h.q.DeleteUsageBefore(ctx, time.Now().UTC().AddDate(0, 0, -quotas.UsageRetentionDays))
			return err
		}},
		{Name: "probe-retention", Every: daily, RunFirst: true, Run: func(ctx context.Context) error {
			_, err := h.q.DeleteProbeResultsBefore(ctx, time.Now().AddDate(0, 0, -probes.RetentionDays))
			return err
		}},
		{Name: "refresh-token-purge", Every: daily, RunFirst: true, Run: func(ctx context.Context) error {
			_, err := h.q.DeleteExpiredRefreshTokens(ctx)
			return err
		}},
		{Name: "leaderboard-retention", Every: daily, RunFirst: true, Run: func(ctx context.Context) error {
			_, err := h.q.DeleteOldScores(ctx)
			return err
		}},
		{Name: "coop-retention", Every: daily, RunFirst: true, Run: func(ctx context.Context) error {
			if _, err := h.q.DeleteOldSessionStats(ctx); err != nil {
				return err
			}
			_, err := h.q.DeleteOldLobbies(ctx)
			return err
		}},
		{Name: "coop-expire", Every: time.Hour, RunFirst: true, Run: func(ctx context.Context) error {
			_, err := h.q.CloseStaleLobbies(ctx)
			return err
		}},
		{Name: "anon-purge", Every: daily, RunFirst: true, Timeout: time.Hour, Run: h.AnonPurge},
		{Name: "storage-metering", Every: time.Hour, RunFirst: true, Run: func(ctx context.Context) error {
			rows, err := h.q.SumStorageBytesByEnv(ctx)
			if err != nil {
				return err
			}
			for _, r := range rows {
				h.meter.Set(scope.Scope{OrgID: r.OrgID, GameID: r.GameID, EnvID: r.EnvID}, quotas.StorageBytes, r.Total)
			}
			return h.meter.Flush(ctx)
		}},
	}
}

// AnonPurge deletes anonymous players inactive longer than their game's
// anon_purge_days (off by default) through the deletion pipeline.
func (h *Handlers) AnonPurge(ctx context.Context) error {
	for {
		rows, err := h.q.ListAnonPurgeCandidates(ctx, 500)
		if err != nil || len(rows) == 0 {
			return err
		}
		for _, r := range rows {
			s := scope.Scope{OrgID: r.OrgID, GameID: r.GameID, EnvID: r.EnvID}
			pctx := scope.WithPrincipal(ctx, scope.Principal{Kind: "system", Name: "anon-purge"})
			if err := db.Tx(pctx, h.pool, func(q *dbq.Queries) error {
				return deletePlayerEverywhere(pctx, q, s, r.ID, "anon_purge")
			}); err != nil {
				return err
			}
		}
	}
}
