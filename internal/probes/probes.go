// Package probes runs health probes and derives observed status
// (TECH_SPEC §8.4). A component is Unknown until it has been probed; the
// console never shows a status that wasn't observed.
package probes

import (
	"context"
	"log/slog"
	"sort"
	"time"

	"github.com/factoriato/guild-server/internal/db/dbq"
)

// Status is an observed health state.
type Status string

const (
	Unknown  Status = "unknown"
	Healthy  Status = "healthy"
	Degraded Status = "degraded"
	Down     Status = "down"
)

// Window is how far back results count toward a status.
const Window = 10 * time.Minute

// RetentionDays keeps probe results for 30 days.
const RetentionDays = 30

// Probe checks one component. Scoped probes (a module for one game
// environment) set Org/Game/Env; platform probes leave them empty.
type Probe struct {
	Component string
	Org       string
	Game      string
	Env       string
	// SlowAfter marks a successful probe slower than this as degraded.
	SlowAfter time.Duration
	Run       func(ctx context.Context) error
}

// Result is one probe outcome.
type Result struct {
	At        time.Time
	OK        bool
	LatencyMS int
	Error     string
}

// Compute derives a status from results in any order (TECH_SPEC §8.4):
//   - Unknown: no results in the window
//   - Down: the latest 3 results all failed
//   - Degraded: any failure in the window, or p95 latency over slowAfter
//   - Healthy: otherwise
func Compute(results []Result, now time.Time, slowAfter time.Duration) Status {
	var in []Result
	for _, r := range results {
		if now.Sub(r.At) <= Window {
			in = append(in, r)
		}
	}
	if len(in) == 0 {
		return Unknown
	}
	sort.Slice(in, func(i, j int) bool { return in[i].At.After(in[j].At) })
	if len(in) >= 3 && !in[0].OK && !in[1].OK && !in[2].OK {
		return Down
	}
	if !in[0].OK && len(in) < 3 {
		// Too few results to call it down, but the latest one failed.
		return Degraded
	}
	lat := make([]int, 0, len(in))
	for _, r := range in {
		if !r.OK {
			return Degraded
		}
		lat = append(lat, r.LatencyMS)
	}
	if slowAfter > 0 {
		sort.Ints(lat)
		p95 := lat[(len(lat)*95+99)/100-1]
		if time.Duration(p95)*time.Millisecond > slowAfter {
			return Degraded
		}
	}
	return Healthy
}

// Runner executes probes on an interval and stores results.
type Runner struct {
	q      *dbq.Queries
	log    *slog.Logger
	probes func() []Probe
}

// NewRunner returns a runner; probes is called each round, so scoped
// probes can follow which modules are enabled.
func NewRunner(q *dbq.Queries, log *slog.Logger, probes func() []Probe) *Runner {
	return &Runner{q: q, log: log, probes: probes}
}

// RunOnce probes everything once.
func (r *Runner) RunOnce(ctx context.Context) {
	for _, p := range r.probes() {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		start := time.Now()
		err := p.Run(cctx)
		cancel()
		res := dbq.InsertProbeResultParams{
			Component: p.Component, OrgID: p.Org, GameID: p.Game, EnvID: p.Env,
			At: start, Ok: err == nil, LatencyMs: int32(time.Since(start).Milliseconds()),
		}
		if err != nil {
			res.Error = err.Error()
		}
		if werr := r.q.InsertProbeResult(ctx, res); werr != nil {
			r.log.Warn("probe result not stored", "component", p.Component, "error", werr.Error())
		}
	}
}

// Run probes every interval until ctx ends.
func (r *Runner) Run(ctx context.Context, interval time.Duration) {
	r.RunOnce(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.RunOnce(ctx)
		}
	}
}

// Thresholds per component for "slow" (degraded) successful probes.
var SlowAfter = map[string]time.Duration{
	"postgres":       500 * time.Millisecond,
	"clickhouse":     1 * time.Second,
	"object_storage": 1 * time.Second,
	"relay":          500 * time.Millisecond,
}
