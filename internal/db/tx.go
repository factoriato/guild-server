package db

import (
	"context"
	"errors"

	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Tx runs fn in a transaction and commits when it returns nil.
func Tx(ctx context.Context, pool *pgxpool.Pool, fn func(q *dbq.Queries) error) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return fn(dbq.New(tx))
	})
}

// IsUniqueViolation reports whether err is a unique constraint violation,
// optionally on a specific constraint or index name.
func IsUniqueViolation(err error, constraint ...string) bool {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "23505" {
		return false
	}
	if len(constraint) == 0 {
		return true
	}
	for _, c := range constraint {
		if pe.ConstraintName == c {
			return true
		}
	}
	return false
}

// IsNoRows reports whether err means no row matched.
func IsNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// IsForeignKeyViolation reports whether err is a foreign key violation.
func IsForeignKeyViolation(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23503"
}
