// Command lantern runs Lantern analytics: ingestion, summaries, crashes,
// retention and export (TECH_SPEC §6).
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
	"github.com/factoriato/guild-server/internal/objstore"
	"github.com/factoriato/guild-server/internal/retry"
	"github.com/factoriato/guild-server/services/lantern/internal/app"
	"github.com/factoriato/guild-server/services/lantern/internal/lantern"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "objects-backup" || os.Args[1] == "objects-restore") {
		os.Exit(objectsMain(os.Args[1]))
	}
	httpx.HealthcheckMain("http://127.0.0.1:8081/lantern/healthz")
	log := httpx.Logger("lantern")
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
	chDSN, err := config.Secret("LANTERN_CLICKHOUSE_URL")
	if err != nil {
		return err
	}
	masterKey, err := config.Secret("GUILD_MASTER_KEY")
	if err != nil {
		return err
	}
	objCfg := objstore.Config{Endpoint: config.String("GUILD_S3_ENDPOINT", "http://localhost:8333"), Region: config.String("GUILD_S3_REGION", "us-east-1")}
	if objCfg.AccessKey, err = config.Secret("GUILD_S3_ACCESS_KEY"); err != nil {
		return err
	}
	if objCfg.SecretKey, err = config.Secret("GUILD_S3_SECRET_KEY"); err != nil {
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
	ch, err := retry.Do(ctx, log, "clickhouse", time.Minute, func(ctx context.Context) (driver.Conn, error) { return chx.Open(ctx, chDSN) })
	if err != nil {
		return err
	}
	defer ch.Close()
	database := config.String("LANTERN_CLICKHOUSE_DB", "lantern")
	if err := chx.Migrate(ctx, ch, database, config.String("LANTERN_STORAGE_POLICY", ""), log); err != nil {
		return err
	}
	store, err := objstore.Open(objCfg)
	if err != nil {
		return err
	}
	if _, err := retry.Do(ctx, log, "object storage", time.Minute, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, store.EnsureBuckets(ctx, objstore.BucketCrashes, objstore.BucketExports, objstore.BucketLanternCold)
	}); err != nil {
		return err
	}
	a, err := app.New(ctx, pool, ch, store, log, app.Config{
		Lantern:        lantern.Config{Database: database, MasterKey: masterKey},
		PublicURL:      config.String("GUILD_PUBLIC_URL", "http://localhost:8700"),
		AllowedOrigins: strings.Split(config.String("GUILD_ALLOWED_ORIGINS", ""), ","),
		ProbeInterval:  config.Duration("GUILD_PROBE_INTERVAL", 30*time.Second),
	})
	if err != nil {
		return err
	}
	a.Start(ctx)
	return httpx.Serve(ctx, log, httpx.NewServer(config.String("LANTERN_ADDR", ":8081"), a.Handler))
}
