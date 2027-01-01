// Package app assembles Lantern for cmd/lantern and integration tests.
package app

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/factoriato/guild-server/internal/access"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/health"
	"github.com/factoriato/guild-server/internal/httpx"
	"github.com/factoriato/guild-server/internal/jobs"
	"github.com/factoriato/guild-server/internal/objstore"
	"github.com/factoriato/guild-server/internal/probes"
	"github.com/factoriato/guild-server/internal/quotas"
	"github.com/factoriato/guild-server/internal/tokens"
	"github.com/factoriato/guild-server/services/lantern/internal/api"
	"github.com/factoriato/guild-server/services/lantern/internal/lantern"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Config for one Lantern instance.
type Config struct {
	Lantern        lantern.Config
	PublicURL      string
	AllowedOrigins []string
	ProbeInterval  time.Duration
}

// App is an assembled Lantern.
type App struct {
	Handler http.Handler
	L       *lantern.Lantern
	Meter   *quotas.Meter
	Jobs    *jobs.Scheduler
	Probes  *probes.Runner
	list    []jobs.Job
	cfg     Config
}

// New builds Lantern.
func New(ctx context.Context, pool *pgxpool.Pool, ch driver.Conn, store *objstore.Store, log *slog.Logger, cfg Config) (*App, error) {
	q := dbq.New(pool)
	meter := quotas.New(q, log)
	l, err := lantern.New(pool, ch, store, meter, log, cfg.Lantern)
	if err != nil {
		return nil, err
	}
	acc := access.New(access.Config{Q: q, PublicURL: cfg.PublicURL, ExtraOrigins: cfg.AllowedOrigins})
	verifier := tokens.NewVerifier(q)
	h := &lantern.Handlers{L: l, Checks: []health.Check{
		{Name: "postgres", Run: func(ctx context.Context) error { return pool.Ping(ctx) }},
		{Name: "clickhouse", Run: func(ctx context.Context) error { return ch.Ping(ctx) }},
		{Name: "object_storage", Run: store.Ping},
	}}
	gameOps := map[string]bool{}
	for k := range lantern.PlayerOps {
		gameOps[k] = true
	}
	for k := range lantern.ServerOps {
		gameOps[k] = true
	}
	strict := api.NewStrictHandlerWithOptions(h, []api.StrictMiddlewareFunc{
		acc.GameMiddleware(access.GameOptions{Player: lantern.PlayerOps, Server: lantern.ServerOps, Verify: verifier.PublicKey, Meter: meter, PlayerCheck: l.PlayerCheck}),
		acc.ConsoleMiddleware(access.ConsoleOptions{Public: lantern.PublicOps, Game: gameOps}),
	}, api.StrictHTTPServerOptions{RequestErrorHandlerFunc: httpx.WriteRequestError, ResponseErrorHandlerFunc: httpx.WriteAPIError})
	mux := http.NewServeMux()
	api.HandlerWithOptions(strict, api.StdHTTPServerOptions{BaseRouter: mux, ErrorHandlerFunc: httpx.WriteRequestError})

	a := &App{Handler: httpx.BodyLimit(lantern.MaxBatchBytes, mux), L: l, Meter: meter, Jobs: jobs.New(pool, log), cfg: cfg}
	a.Probes = probes.NewRunner(q, log, func() []probes.Probe {
		return []probes.Probe{
			{Component: "lantern.clickhouse", Run: func(ctx context.Context) error { return ch.Ping(ctx) }},
			{Component: "lantern.object_storage", Run: store.Ping},
		}
	})
	a.list = []jobs.Job{
		{Name: "lantern-rollup", Every: 15 * time.Minute, RunFirst: true, Timeout: 10 * time.Minute, Run: func(ctx context.Context) error { return l.RollupRecent(ctx, 2) }},
		{Name: "lantern-rollup-week", Every: 24 * time.Hour, RunFirst: true, Timeout: time.Hour, Run: func(ctx context.Context) error { return l.RollupRecent(ctx, 7) }},
		{Name: "lantern-retention", Every: 24 * time.Hour, RunFirst: true, Timeout: time.Hour, Run: l.Retention},
		{Name: "deletion-batch", Every: 6 * time.Hour, RunFirst: true, Timeout: time.Hour, Run: func(ctx context.Context) error {
			for {
				n, err := l.ProcessDeletions(ctx)
				if err != nil || n < lantern.DeletionBatchSize {
					return err
				}
			}
		}},
		{Name: "deletion-sla", Every: 24 * time.Hour, RunFirst: true, Run: l.CheckDeletionSLA},
		{Name: "lantern-export", Every: time.Hour, RunFirst: true, Timeout: 50 * time.Minute, Run: l.ExportDue},
		{Name: "export-run-retention", Every: 24 * time.Hour, Run: func(ctx context.Context) error {
			_, err := q.DeleteOldExportRuns(ctx)
			return err
		}},
	}
	for _, j := range a.list {
		a.Jobs.Add(j)
	}
	return a, nil
}

// JobList returns the scheduled jobs (tests run them directly).
func (a *App) JobList() []jobs.Job { return a.list }

// Start runs metering, probes and jobs until ctx ends.
func (a *App) Start(ctx context.Context) {
	go a.Meter.Run(ctx, 10*time.Second)
	interval := a.cfg.ProbeInterval
	if interval == 0 {
		interval = 30 * time.Second
	}
	go a.Probes.Run(ctx, interval)
	a.Jobs.Start(ctx)
}
