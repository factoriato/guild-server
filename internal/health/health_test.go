package health

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestReadyReportsEachCheck(t *testing.T) {
	r, ok := Ready(context.Background(), []Check{
		{Name: "up", Run: func(context.Context) error { return nil }},
		{Name: "down", Run: func(context.Context) error { return errors.New("refused") }},
	})
	if ok || r.Ready {
		t.Fatal("one failed check must make the service not ready")
	}
	if len(r.Checks) != 2 || !r.Checks[0].Ok || r.Checks[1].Ok || *r.Checks[1].Error != "refused" {
		t.Fatalf("unexpected checks: %+v", r.Checks)
	}
}

func TestRunAllTimesOut(t *testing.T) {
	res, ok := RunAll(context.Background(), 20*time.Millisecond, []Check{
		{Name: "slow", Run: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }},
	})
	if ok || res[0].OK {
		t.Fatal("a check that outlives the timeout must fail")
	}
}

func TestNoChecksIsReady(t *testing.T) {
	if _, ok := Ready(context.Background(), nil); !ok {
		t.Fatal("no dependencies means ready")
	}
}
