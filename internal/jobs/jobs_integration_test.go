//go:build integration

package jobs

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/factoriato/guild-server/internal/testutil"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Many jobs starting at once must not exhaust a small pool (each holds a
// lock connection and needs another for its work).
func TestJobsDontDeadlockASmallPool(t *testing.T) {
	cfg := testutil.Postgres(t).Config()
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := New(pool, testutil.Logger())
	var ran atomic.Int32
	for i := range 6 {
		s.Add(Job{Name: "job" + string(rune('a'+i)), Every: time.Hour, RunFirst: true, Run: func(ctx context.Context) error {
			_, err := pool.Exec(ctx, "SELECT pg_sleep(0.05)")
			ran.Add(1)
			return err
		}})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	deadline := time.Now().Add(10 * time.Second)
	for ran.Load() < 6 {
		if time.Now().After(deadline) {
			t.Fatalf("only %d of 6 jobs ran", ran.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Lock a job from "another replica": RunNow must skip it.
	conn, _ := pool.Acquire(ctx)
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", lockKey("exclusive")); err != nil {
		t.Fatal(err)
	}
	if s.RunNow(ctx, Job{Name: "exclusive", Every: time.Minute, Run: func(context.Context) error { return nil }}) {
		t.Fatal("a job locked elsewhere must not run")
	}
}
