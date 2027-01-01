// Package health runs the readiness checks behind /<service>/readyz.
//
// Readiness reports only what was observed just now: each dependency is
// checked on request with a short timeout and reported as ok or failed.
package health

import (
	"context"
	"sync"
	"time"

	"github.com/factoriato/guild-server/internal/apitypes"
	"github.com/factoriato/guild-server/internal/version"
)

// Check tests one dependency.
type Check struct {
	Name string
	Run  func(ctx context.Context) error
}

// Result is the observed state of one dependency.
type Result struct {
	Name      string `json:"name"`
	OK        bool   `json:"ok"`
	LatencyMS int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
}

// RunAll runs every check in parallel, each with the given timeout.
func RunAll(ctx context.Context, timeout time.Duration, checks []Check) (results []Result, ok bool) {
	results = make([]Result, len(checks))
	var wg sync.WaitGroup
	for i, c := range checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			start := time.Now()
			err := c.Run(cctx)
			r := Result{Name: c.Name, OK: err == nil, LatencyMS: time.Since(start).Milliseconds()}
			if err != nil {
				r.Error = err.Error()
			}
			results[i] = r
		}()
	}
	wg.Wait()
	ok = true
	for _, r := range results {
		ok = ok && r.OK
	}
	return results, ok
}

// Ready runs the checks and converts them to the contract type.
func Ready(ctx context.Context, checks []Check) (apitypes.Ready, bool) {
	results, ok := RunAll(ctx, 3*time.Second, checks)
	out := apitypes.Ready{Ready: ok, Checks: make([]apitypes.DependencyCheck, 0, len(results))}
	for _, r := range results {
		dc := apitypes.DependencyCheck{Name: r.Name, Ok: r.OK, LatencyMs: r.LatencyMS}
		if r.Error != "" {
			e := r.Error
			dc.Error = &e
		}
		out.Checks = append(out.Checks, dc)
	}
	return out, ok
}

// VersionInfo returns the build information for a service.
func VersionInfo(service string) apitypes.Version {
	return apitypes.Version{Service: service, Version: version.Version, Commit: version.Commit}
}
