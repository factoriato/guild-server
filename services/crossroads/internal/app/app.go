// Package app assembles Crossroads for cmd/crossroads and integration tests.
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
	"github.com/factoriato/guild-server/internal/probes"
	"github.com/factoriato/guild-server/services/crossroads/internal/api"
	"github.com/factoriato/guild-server/services/crossroads/internal/crossroads"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Config for one Crossroads instance.
type Config struct {
	ClickHouseDB   string
	PublicURL      string
	AllowedOrigins []string
	ProbeInterval  time.Duration
}

// App is an assembled Crossroads.
type App struct {
	Handler http.Handler
	C       *crossroads.Crossroads
	Jobs    *jobs.Scheduler
	Probes  *probes.Runner
	List    []jobs.Job
	cfg     Config
}

// New builds Crossroads. ch may be nil (results unavailable).
func New(pool *pgxpool.Pool, ch driver.Conn, log *slog.Logger, cfg Config) *App {
	q := dbq.New(pool)
	c := crossroads.New(pool, ch, cfg.ClickHouseDB, log)
	c.Checks = []health.Check{{Name: "postgres", Run: func(ctx context.Context) error { return pool.Ping(ctx) }}}
	if ch != nil {
		c.Checks = append(c.Checks, health.Check{Name: "clickhouse", Run: func(ctx context.Context) error { return ch.Ping(ctx) }})
	}
	acc := access.New(access.Config{Q: q, PublicURL: cfg.PublicURL, ExtraOrigins: cfg.AllowedOrigins})
	strict := api.NewStrictHandlerWithOptions(c, []api.StrictMiddlewareFunc{
		acc.ConsoleMiddleware(access.ConsoleOptions{Public: crossroads.PublicOps}),
	}, api.StrictHTTPServerOptions{RequestErrorHandlerFunc: httpx.WriteRequestError, ResponseErrorHandlerFunc: httpx.WriteAPIError})
	mux := http.NewServeMux()
	api.HandlerWithOptions(strict, api.StdHTTPServerOptions{BaseRouter: mux, ErrorHandlerFunc: httpx.WriteRequestError})
	a := &App{Handler: mux, C: c, Jobs: jobs.New(pool, log), cfg: cfg}
	a.Probes = probes.NewRunner(q, log, func() []probes.Probe {
		return []probes.Probe{{Component: "crossroads.postgres", Run: func(ctx context.Context) error { return pool.Ping(ctx) }}}
	})
	a.List = []jobs.Job{
		{Name: "crossroads-results", Every: 15 * time.Minute, RunFirst: true, Timeout: 10 * time.Minute, Run: c.RollupResults},
		{Name: "guardrail-check", Every: 15 * time.Minute, RunFirst: true, Run: c.CheckGuardrails},
		{Name: "experiment-retention", Every: 24 * time.Hour, RunFirst: true, Timeout: time.Hour, Run: c.RestampRetention},
	}
	for _, j := range a.List {
		a.Jobs.Add(j)
	}
	return a
}

// Start runs probes and jobs until ctx ends.
func (a *App) Start(ctx context.Context) {
	interval := a.cfg.ProbeInterval
	if interval == 0 {
		interval = 30 * time.Second
	}
	go a.Probes.Run(ctx, interval)
	a.Jobs.Start(ctx)
}
