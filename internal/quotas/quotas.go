// Package quotas meters usage per tenant and enforces org limits
// (TECH_SPEC §8.3). Counting is in memory and flushed to core.usage_daily
// every 10 seconds; limits are monthly and cached for a minute.
package quotas

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/scope"
)

// Metric names.
const (
	Requests         = "requests"
	EventsIngested   = "events_ingested"
	EventsSampledOut = "events_sampled_out"
	StorageBytes     = "storage_bytes" // a gauge: Set, not Add
	RelayBytes       = "relay_bytes"
	CrashReports     = "crash_reports"
)

// UsageRetentionDays keeps 13 months of daily usage.
const UsageRetentionDays = 395

type counterKey struct {
	org, game, env string
	day            string // YYYY-MM-DD, UTC
	metric         string
}

// Store is the subset of dbq.Queries the meter uses.
type Store interface {
	AddUsage(ctx context.Context, arg dbq.AddUsageParams) error
	SetUsage(ctx context.Context, arg dbq.SetUsageParams) error
	OrgUsageSince(ctx context.Context, arg dbq.OrgUsageSinceParams) ([]dbq.OrgUsageSinceRow, error)
	ListOrgLimits(ctx context.Context, orgID string) ([]dbq.ListOrgLimitsRow, error)
}

// Meter counts usage and checks limits.
type Meter struct {
	store Store
	log   *slog.Logger
	now   func() time.Time

	mu       sync.Mutex
	pending  map[counterKey]int64
	gauges   map[counterKey]int64
	limits   map[string]orgLimits // by org
	limitTTL time.Duration
}

type orgLimits struct {
	loaded time.Time
	limits map[string]int64 // metric → monthly limit
	used   map[string]int64 // metric → flushed usage this month
}

// New returns a Meter.
func New(store Store, log *slog.Logger) *Meter {
	return &Meter{
		store: store, log: log, now: time.Now,
		pending: map[counterKey]int64{}, gauges: map[counterKey]int64{},
		limits: map[string]orgLimits{}, limitTTL: time.Minute,
	}
}

// Add counts n of metric in the scope.
func (m *Meter) Add(s scope.Scope, metric string, n int64) {
	if n == 0 || s.OrgID == "" {
		return
	}
	k := counterKey{s.OrgID, s.GameID, s.EnvID, m.now().UTC().Format(time.DateOnly), metric}
	m.mu.Lock()
	m.pending[k] += n
	m.mu.Unlock()
}

// Set records a gauge value (e.g. storage bytes) for today.
func (m *Meter) Set(s scope.Scope, metric string, v int64) {
	k := counterKey{s.OrgID, s.GameID, s.EnvID, m.now().UTC().Format(time.DateOnly), metric}
	m.mu.Lock()
	m.gauges[k] = v
	m.mu.Unlock()
}

// Flush writes pending counts. Failed writes are put back and retried.
func (m *Meter) Flush(ctx context.Context) error {
	m.mu.Lock()
	pending, gauges := m.pending, m.gauges
	m.pending, m.gauges = map[counterKey]int64{}, map[counterKey]int64{}
	m.mu.Unlock()

	var firstErr error
	for k, v := range pending {
		day, _ := time.Parse(time.DateOnly, k.day)
		err := m.store.AddUsage(ctx, dbq.AddUsageParams{OrgID: k.org, GameID: k.game, EnvID: k.env, Day: day, Metric: k.metric, Value: v})
		if err != nil {
			m.mu.Lock()
			m.pending[k] += v
			m.mu.Unlock()
			firstErr = err
		}
	}
	for k, v := range gauges {
		day, _ := time.Parse(time.DateOnly, k.day)
		if err := m.store.SetUsage(ctx, dbq.SetUsageParams{OrgID: k.org, GameID: k.game, EnvID: k.env, Day: day, Metric: k.metric, Value: v}); err != nil {
			m.mu.Lock()
			if _, newer := m.gauges[k]; !newer {
				m.gauges[k] = v
			}
			m.mu.Unlock()
			firstErr = err
		}
	}
	return firstErr
}

// Run flushes every interval until ctx ends, then flushes once more.
func (m *Meter) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = m.Flush(fctx)
			cancel()
			return
		case <-t.C:
			if err := m.Flush(ctx); err != nil {
				m.log.Warn("usage flush failed", "error", err.Error())
			}
		}
	}
}

// Exceeded reports whether the org is over its monthly limit for metric,
// counting flushed and pending usage. No limit row means unlimited
// (the self-hosted default; usage is still metered).
func (m *Meter) Exceeded(ctx context.Context, org, metric string) (bool, error) {
	l, err := m.orgLimits(ctx, org)
	if err != nil {
		return false, err
	}
	lim, ok := l.limits[metric]
	if !ok {
		return false, nil
	}
	used := l.used[metric]
	month := m.now().UTC().Format("2006-01")
	m.mu.Lock()
	for k, v := range m.pending {
		if k.org == org && k.metric == metric && k.day[:7] == month {
			used += v
		}
	}
	m.mu.Unlock()
	return used >= lim, nil
}

// Usage returns how much of metric the org used this month (flushed and
// pending) and its limit (-1 when unlimited).
func (m *Meter) Usage(ctx context.Context, org, metric string) (used, limit int64, err error) {
	l, err := m.orgLimits(ctx, org)
	if err != nil {
		return 0, 0, err
	}
	limit = -1
	if v, ok := l.limits[metric]; ok {
		limit = v
	}
	used = l.used[metric]
	month := m.now().UTC().Format("2006-01")
	m.mu.Lock()
	for k, v := range m.pending {
		if k.org == org && k.metric == metric && k.day[:7] == month {
			used += v
		}
	}
	m.mu.Unlock()
	return used, limit, nil
}

func (m *Meter) orgLimits(ctx context.Context, org string) (orgLimits, error) {
	m.mu.Lock()
	l, ok := m.limits[org]
	m.mu.Unlock()
	if ok && m.now().Sub(l.loaded) < m.limitTTL {
		return l, nil
	}
	rows, err := m.store.ListOrgLimits(ctx, org)
	if err != nil {
		return orgLimits{}, err
	}
	now := m.now().UTC()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	usage, err := m.store.OrgUsageSince(ctx, dbq.OrgUsageSinceParams{OrgID: org, Since: monthStart})
	if err != nil {
		return orgLimits{}, err
	}
	l = orgLimits{loaded: m.now(), limits: map[string]int64{}, used: map[string]int64{}}
	for _, r := range rows {
		l.limits[r.Metric] = r.Lim
	}
	for _, u := range usage {
		l.used[u.Metric] = u.Total
	}
	m.mu.Lock()
	m.limits[org] = l
	m.mu.Unlock()
	return l, nil
}

// Invalidate drops cached limits for org (after a limit change).
func (m *Meter) Invalidate(org string) {
	m.mu.Lock()
	delete(m.limits, org)
	m.mu.Unlock()
}
