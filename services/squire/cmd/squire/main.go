// Command squire runs the Squire game backend (TECH_SPEC §5).
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/factoriato/guild-server/internal/config"
	"github.com/factoriato/guild-server/internal/db"
	"github.com/factoriato/guild-server/internal/httpx"
	"github.com/factoriato/guild-server/internal/retry"
	"github.com/factoriato/guild-server/services/squire/internal/app"
	"github.com/factoriato/guild-server/services/squire/internal/platform"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	httpx.HealthcheckMain("http://127.0.0.1:8080/squire/healthz")
	log := httpx.Logger("squire")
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
	pool, err := retry.Do(ctx, log, "postgres", time.Minute, func(ctx context.Context) (*pgxpool.Pool, error) {
		return db.Open(ctx, pgURL)
	})
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, log); err != nil {
		return err
	}

	masterKey, err := config.Secret("GUILD_MASTER_KEY")
	if err != nil {
		return err
	}
	a, err := app.New(ctx, pool, log, app.Config{
		Platform:       platform.FromEnv(),
		AllowedOrigins: strings.Split(config.String("GUILD_ALLOWED_ORIGINS", ""), ","),
		SMTPURL:        config.String("GUILD_SMTP_URL", ""),
		MailFrom:       config.String("GUILD_MAIL_FROM", "Guild <guild@localhost>"),
		RelayURL:       config.String("RELAY_INTERNAL_URL", "http://relay:8083"),
		ProbeInterval:  config.Duration("GUILD_PROBE_INTERVAL", 30*time.Second),
		MasterKey:      masterKey,
	})
	if err != nil {
		return err
	}
	a.Start(ctx)
	return httpx.Serve(ctx, log, httpx.NewServer(config.String("SQUIRE_ADDR", ":8080"), a.Handler))
}
