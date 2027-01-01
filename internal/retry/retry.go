// Package retry retries startup connections while dependencies come up.
package retry

import (
	"context"
	"log/slog"
	"time"
)

// Do calls fn until it succeeds or the deadline passes, backing off from
// 500 ms to 5 s between attempts.
func Do[T any](ctx context.Context, log *slog.Logger, what string, deadline time.Duration, fn func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	wait := 500 * time.Millisecond
	for {
		v, err := fn(ctx)
		if err == nil {
			return v, nil
		}
		log.Warn("waiting for dependency", "dependency", what, "error", err.Error())
		select {
		case <-ctx.Done():
			var zero T
			return zero, err
		case <-time.After(wait):
		}
		wait = min(wait*2, 5*time.Second)
	}
}
