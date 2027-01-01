// Package app assembles Squire: handlers, middleware, routes and background
// work. cmd/squire runs it; integration tests start it against a test database.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/factoriato/guild-server/internal/access"
	"github.com/factoriato/guild-server/internal/apitypes"
	"github.com/factoriato/guild-server/internal/db"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/health"
	"github.com/factoriato/guild-server/internal/httpx"
	"github.com/factoriato/guild-server/internal/jobs"
	"github.com/factoriato/guild-server/internal/mail"
	"github.com/factoriato/guild-server/internal/probes"
	"github.com/factoriato/guild-server/internal/quotas"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/factoriato/guild-server/internal/tokens"
	"github.com/factoriato/guild-server/services/squire/internal/api"
	"github.com/factoriato/guild-server/services/squire/internal/platform"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Config for one Squire instance.
type Config struct {
	Platform       platform.Config
	AllowedOrigins []string
	SMTPURL        string
	MailFrom       string
	RelayURL       string // internal relay URL for probes; empty = don't probe
	ProbeInterval  time.Duration
	MasterKey      string // GUILD_MASTER_KEY: encrypts signing keys
}

// App is an assembled Squire.
type App struct {
	Handler  http.Handler
	Platform *platform.Handlers
	Meter    *quotas.Meter
	Jobs     *jobs.Scheduler
	Probes   *probes.Runner
	pool     *pgxpool.Pool
	cfg      Config
}

// New builds the app. Call Start to run background work.
func New(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger, cfg Config) (*App, error) {
	q := dbq.New(pool)
	acc := access.New(access.Config{Q: q, PublicURL: cfg.Platform.PublicURL, ExtraOrigins: cfg.AllowedOrigins})
	meter := quotas.New(q, log)
	mailer := mail.New(cfg.SMTPURL, cfg.MailFrom, log)
	signer, err := tokens.NewSigner(q, cfg.MasterKey)
	if err != nil {
		return nil, err
	}
	if err := signer.Init(ctx); err != nil {
		return nil, err
	}
	h := platform.New(pool, acc, meter, mailer, signer, log, cfg.Platform)
	// Crossroads' published snapshot rides along with the config (TECH_SPEC §7.3).
	h.Experiments = func(ctx context.Context, s scope.Scope) ([]map[string]any, string, error) {
		snap, err := q.GetLiveSnapshot(ctx, dbq.GetLiveSnapshotParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
		if db.IsNoRows(err) {
			return []map[string]any{}, "0", nil
		}
		if err != nil {
			return nil, "", err
		}
		var exps []map[string]any
		if err := json.Unmarshal(snap.Experiments, &exps); err != nil {
			return nil, "", err
		}
		return exps, snap.Hash, nil
	}
	if err := h.PrepareSetup(ctx); err != nil {
		return nil, err
	}
	srv := &server{Handlers: h, checks: []health.Check{
		{Name: "postgres", Run: func(ctx context.Context) error { return pool.Ping(ctx) }},
	}}
	strict := api.NewStrictHandlerWithOptions(srv,
		[]api.StrictMiddlewareFunc{
			acc.GameMiddleware(access.GameOptions{
				Key: platform.KeyOps, Player: platform.PlayerOps, Server: platform.ServerOps, Internal: platform.InternalOps,
				InternalToken: cfg.Platform.InternalToken, Verify: signer.PublicKey, Meter: meter, PlayerCheck: h.PlayerCheck,
			}),
			acc.ConsoleMiddleware(access.ConsoleOptions{Public: platform.PublicOps, Game: platform.GameOps()}),
		},
		api.StrictHTTPServerOptions{RequestErrorHandlerFunc: httpx.WriteRequestError, ResponseErrorHandlerFunc: httpx.WriteAPIError})
	mux := http.NewServeMux()
	api.HandlerWithOptions(strict, api.StdHTTPServerOptions{BaseRouter: mux, ErrorHandlerFunc: httpx.WriteRequestError})

	runner := probes.NewRunner(q, log, func() []probes.Probe {
		ps := []probes.Probe{{Component: "squire.postgres", Run: func(ctx context.Context) error { return pool.Ping(ctx) }}}
		if cfg.RelayURL != "" {
			ps = append(ps, probes.Probe{Component: "relay", Run: func(ctx context.Context) error { return httpGetOK(ctx, cfg.RelayURL+"/relay/readyz") }})
		}
		return ps
	})
	sched := jobs.New(pool, log)
	for _, j := range h.RetentionJobs() {
		sched.Add(j)
	}
	return &App{Handler: mux, Platform: h, Meter: meter, Jobs: sched, Probes: runner, pool: pool, cfg: cfg}, nil
}

// Start runs usage flushing, probes and scheduled jobs until ctx ends.
func (a *App) Start(ctx context.Context) {
	go a.Meter.Run(ctx, 10*time.Second)
	interval := a.cfg.ProbeInterval
	if interval == 0 {
		interval = 30 * time.Second
	}
	go a.Probes.Run(ctx, interval)
	a.Jobs.Start(ctx)
}

// server implements api.StrictServerInterface by embedding each area's handlers.
type server struct {
	*platform.Handlers
	checks []health.Check
}

var _ api.StrictServerInterface = (*server)(nil)

func (s *server) GetHealth(ctx context.Context, _ api.GetHealthRequestObject) (api.GetHealthResponseObject, error) {
	return api.GetHealth200JSONResponse{HealthJSONResponse: apitypes.HealthJSONResponse{Status: apitypes.Ok}}, nil
}

func (s *server) GetReady(ctx context.Context, _ api.GetReadyRequestObject) (api.GetReadyResponseObject, error) {
	r, ok := health.Ready(ctx, s.checks)
	if !ok {
		return api.GetReady503JSONResponse{NotReadyJSONResponse: apitypes.NotReadyJSONResponse(r)}, nil
	}
	return api.GetReady200JSONResponse{ReadyJSONResponse: apitypes.ReadyJSONResponse(r)}, nil
}

func (s *server) GetVersion(ctx context.Context, _ api.GetVersionRequestObject) (api.GetVersionResponseObject, error) {
	return api.GetVersion200JSONResponse{VersionJSONResponse: apitypes.VersionJSONResponse(health.VersionInfo("squire"))}, nil
}

func httpGetOK(ctx context.Context, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errors.New(res.Status)
	}
	return nil
}
