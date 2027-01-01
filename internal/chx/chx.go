// Package chx connects to ClickHouse and applies Lantern's embedded
// migrations (TECH_SPEC §6.2).
//
// ClickHouse has no transactional DDL, so migrations are written to be
// idempotent (IF NOT EXISTS) and recorded in lantern.schema_migrations once
// they succeed. Only Lantern runs them.
package chx

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strconv"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Open connects to ClickHouse using a DSN such as
// clickhouse://user:pass@host:9000/lantern.
func Open(ctx context.Context, dsn string) (driver.Conn, error) {
	opts, err := clickhouse.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse clickhouse dsn: %w", err)
	}
	conn, err := clickhouse.Open(opts)
	if err != nil {
		return nil, fmt.Errorf("connect clickhouse: %w", err)
	}
	if err := conn.Ping(ctx); err != nil {
		conn.Close()
		return nil, fmt.Errorf("ping clickhouse: %w", err)
	}
	return conn, nil
}

// Migrate applies pending migrations in file-name order. Statements in one
// file are separated by a line containing only "-- ;". storagePolicy is the
// tiered policy name from the server config ("tiered" in Compose); empty
// means no object-storage tier (tests, small installs).
func Migrate(ctx context.Context, conn driver.Conn, database, storagePolicy string, log *slog.Logger) error {
	cold, settings := "", ""
	if storagePolicy != "" {
		cold = "day + INTERVAL 30 DAY TO VOLUME 'cold',"
		settings = "SETTINGS storage_policy = '" + storagePolicy + "'"
	}
	if err := conn.Exec(ctx, "CREATE DATABASE IF NOT EXISTS "+database); err != nil {
		return err
	}
	if err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+database+`.schema_migrations
		(version UInt32, applied_at DateTime DEFAULT now()) ENGINE = MergeTree ORDER BY version`); err != nil {
		return err
	}
	applied := map[uint32]bool{}
	rows, err := conn.Query(ctx, "SELECT version FROM "+database+".schema_migrations")
	if err != nil {
		return err
	}
	for rows.Next() {
		var v uint32
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			return err
		}
		applied[v] = true
	}
	rows.Close()

	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(files)
	for _, f := range files {
		base := strings.TrimPrefix(f, "migrations/")
		v, err := strconv.ParseUint(strings.SplitN(base, "_", 2)[0], 10, 32)
		if err != nil {
			return fmt.Errorf("migration %s: bad version prefix", base)
		}
		if applied[uint32(v)] {
			continue
		}
		body, err := migrations.ReadFile(f)
		if err != nil {
			return err
		}
		for _, stmt := range strings.Split(string(body), "\n-- ;\n") {
			stmt = strings.NewReplacer("{db}", database, "{cold}", cold, "{settings}", settings).Replace(stmt)
			stmt = strings.TrimSpace(stmt)
			if stmt == "" || isComment(stmt) {
				continue
			}
			if err := conn.Exec(ctx, stmt); err != nil {
				return fmt.Errorf("migration %s: %w", base, err)
			}
		}
		if err := conn.Exec(ctx, "INSERT INTO "+database+".schema_migrations (version) VALUES (?)", uint32(v)); err != nil {
			return err
		}
		log.Info("clickhouse migration applied", "file", base)
	}
	return nil
}

func isComment(stmt string) bool {
	for _, line := range strings.Split(stmt, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "--") {
			return false
		}
	}
	return true
}
