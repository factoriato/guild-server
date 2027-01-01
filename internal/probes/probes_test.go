package probes

import (
	"testing"
	"time"
)

func TestCompute(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	ok := func(ago time.Duration, ms int) Result { return Result{At: now.Add(-ago), OK: true, LatencyMS: ms} }
	fail := func(ago time.Duration) Result { return Result{At: now.Add(-ago), OK: false, Error: "refused"} }

	cases := []struct {
		name string
		in   []Result
		want Status
	}{
		{"never probed", nil, Unknown},
		{"only stale results", []Result{ok(time.Hour, 5)}, Unknown},
		{"all ok", []Result{ok(30*time.Second, 5), ok(time.Minute, 7)}, Healthy},
		{"one failure in window", []Result{ok(30*time.Second, 5), fail(time.Minute), ok(90*time.Second, 5)}, Degraded},
		{"latest failed, too few to be down", []Result{fail(10 * time.Second)}, Degraded},
		{"three latest failed", []Result{fail(10 * time.Second), fail(40 * time.Second), fail(70 * time.Second), ok(100*time.Second, 5)}, Down},
		{"order doesn't matter", []Result{ok(100*time.Second, 5), fail(70 * time.Second), fail(10 * time.Second), fail(40 * time.Second)}, Down},
		{"recovered after failures", []Result{ok(5*time.Second, 5), fail(40 * time.Second), fail(70 * time.Second), fail(100 * time.Second)}, Degraded},
		{"slow p95", []Result{ok(10*time.Second, 900), ok(40*time.Second, 900)}, Degraded},
	}
	for _, c := range cases {
		if got := Compute(c.in, now, 500*time.Millisecond); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}
