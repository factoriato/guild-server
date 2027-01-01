// Command crossroads runs Crossroads experiments and rollouts (TECH_SPEC §7).
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/factoriato/guild-server/internal/chx"
	"github.com/factoriato/guild-server/internal/config"
	"github.com/factoriato/guild-server/internal/db"
	"github.com/factoriato/guild-server/internal/httpx"
	"github.com/factoriato/guild-server/internal/retry"
	"github.com/factoriato/guild-server/services/crossroads/internal/app"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	httpx.HealthcheckMain("http://127.0.0.1:8082/crossroads/healthz")
	log := httpx.Logger("crossroads")
	slog.SetDefault(log)
	if err := run(context.Background(), log); err != nil {
		log.Error("exit", "error", err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	pgURL, err := config.Secret("GUILD_POSTGRES_URL")
	if err != nil {
		return err
	}
	pool, err := retry.Do(ctx, log, "postgres", time.Minute, func(ctx context.Context) (*pgxpool.Pool, error) { return db.Open(ctx, pgURL) })
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, log); err != nil {
		return err
	}
	// Results read Lantern's ClickHouse; without it Crossroads still manages
	// experiments and shows results as not available.
	var ch driver.Conn
	if dsn := config.String("LANTERN_CLICKHOUSE_URL", ""); dsn != "" {
		ch, err = retry.Do(ctx, log, "clickhouse", time.Minute, func(ctx context.Context) (driver.Conn, error) { return chx.Open(ctx, dsn) })
		if err != nil {
			return err
		}
		defer ch.Close()
	}
	a := app.New(pool, ch, log, app.Config{
		ClickHouseDB:   config.String("LANTERN_CLICKHOUSE_DB", "lantern"),
		PublicURL:      config.String("GUILD_PUBLIC_URL", "http://localhost:8700"),
		AllowedOrigins: strings.Split(config.String("GUILD_ALLOWED_ORIGINS", ""), ","),
		ProbeInterval:  config.Duration("GUILD_PROBE_INTERVAL", 30*time.Second),
	})
	a.Start(ctx)
	return httpx.Serve(ctx, log, httpx.NewServer(config.String("CROSSROADS_ADDR", ":8082"), a.Handler))
}
