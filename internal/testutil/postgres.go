// Package testutil provides real dependencies for integration tests.
//
// Tests run against real services (TECH_SPEC §12):
//
//	GUILD_TEST_POSTGRES_URL=postgres://postgres:pw@localhost:55432/postgres?sslmode=disable
//
// Without the variable, integration tests are skipped locally; CI sets
// GUILD_TEST_REQUIRE=1 so a missing dependency fails instead.
package testutil

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/factoriato/guild-server/internal/db"
	"github.com/factoriato/guild-server/internal/ids"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Logger discards output unless GUILD_TEST_LOG=1.
func Logger() *slog.Logger {
	if os.Getenv("GUILD_TEST_LOG") == "1" {
		return slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func need(t testing.TB, env string) string {
	t.Helper()
	v := os.Getenv(env)
	if v == "" {
		if os.Getenv("GUILD_TEST_REQUIRE") == "1" {
			t.Fatalf("%s is required (GUILD_TEST_REQUIRE=1)", env)
		}
		t.Skipf("%s not set; skipping integration test", env)
	}
	return v
}

// Postgres creates a fresh database with all migrations applied and drops
// it when the test ends.
func Postgres(t testing.TB) *pgxpool.Pool {
	t.Helper()
	admin := need(t, "GUILD_TEST_POSTGRES_URL")
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	name := "guild_test_" + strings.ReplaceAll(ids.Random(12), "-", "")
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create database: %v", err)
	}
	u, _ := url.Parse(admin)
	u.Path = "/" + name
	pool, err := db.Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, pool, Logger()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		_, _ = conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		conn.Close(context.Background())
	})
	return pool
}
