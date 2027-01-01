// Package lantern implements Lantern: ingestion, schema registry, daily
// summaries, crashes, retention, player deletion and export (TECH_SPEC §6).
package lantern

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/objstore"
	"github.com/factoriato/guild-server/internal/quotas"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/factoriato/guild-server/internal/secretbox"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Tier retention in days (PRD §1.3, TECH_SPEC §6.5).
type Tier struct {
	Raw, Summaries, Crashes int
}

// Tiers maps tier names to retention.
var Tiers = map[string]Tier{
	"free":    {Raw: 7, Summaries: 30, Crashes: 7},
	"starter": {Raw: 90, Summaries: 395, Crashes: 90},
	"pro":     {Raw: 395, Summaries: 760, Crashes: 395},
}

// ExperimentMinRetention keeps experiment-tagged events while the
// experiment can still be running; Crossroads re-stamps rows to
// end + 90 days when an experiment ends (TECH_SPEC §6.5).
const ExperimentMinRetention = 395

// Limits from PRD §1.3.
const (
	MaxEventBytes     = 8 * 1024
	MaxProperties     = 50
	MaxPropertyBytes  = 1024
	MaxBatchEvents    = 500
	MaxBatchBytes     = 1024 * 1024
	MaxCrashBytes     = 1024 * 1024
	MaxCustomNames    = 500
	CrashStoreDaily   = 1000 // payloads stored per group per day before sampling
	CrashSampleEvery  = 100  // then 1 in 100
	DedupeCacheSize   = 100_000
	BucketCrashes     = objstore.BucketCrashes
	BucketExports     = objstore.BucketExports
	DeletionBatchSize = 1000
)

// CoreEvents are always kept, even over quota.
var CoreEvents = map[string]bool{
	"install": true, "session_start": true, "session_end": true, "purchase": true,
	"crash": true, "error": true, "experiment_exposure": true,
}

// Config for Lantern.
type Config struct {
	Database  string // ClickHouse database
	MasterKey string
}

// Lantern holds dependencies.
type Lantern struct {
	pool  *pgxpool.Pool
	q     *dbq.Queries
	ch    driver.Conn
	store *objstore.Store
	meter *quotas.Meter
	log   *slog.Logger
	cfg   Config
	box   *secretbox.Box
	now   func() time.Time

	dedupe  *lru
	tiersMu sync.Mutex
	tiers   map[string]envTier // env_id → tier
	tiersAt time.Time

	schemaMu sync.Mutex
	schemas  map[string]map[string]string // env_id → name → status

	crashMu     sync.Mutex
	crashCounts map[string]int // scope/day/signature → reports seen today

	playersMu sync.Mutex
	players   map[string]time.Time // env/player → verified until
}

type envTier struct {
	org, game, env, kind, tier string
}

// New returns Lantern.
func New(pool *pgxpool.Pool, ch driver.Conn, store *objstore.Store, meter *quotas.Meter, log *slog.Logger, cfg Config) (*Lantern, error) {
	if cfg.Database == "" {
		cfg.Database = "lantern"
	}
	box, err := secretbox.New(cfg.MasterKey, "lantern-export")
	if err != nil {
		return nil, err
	}
	return &Lantern{
		pool: pool, q: dbq.New(pool), ch: ch, store: store, meter: meter, log: log, cfg: cfg, box: box, now: time.Now,
		dedupe: newLRU(DedupeCacheSize), tiers: map[string]envTier{}, schemas: map[string]map[string]string{},
		crashCounts: map[string]int{}, players: map[string]time.Time{},
	}, nil
}

func (l *Lantern) table(name string) string { return l.cfg.Database + "." + name }

// tierFor returns an environment's tier, refreshing the cache every minute.
func (l *Lantern) tierFor(ctx context.Context, s scope.Scope) (Tier, string, error) {
	l.tiersMu.Lock()
	t, ok := l.tiers[s.EnvID]
	fresh := time.Since(l.tiersAt) < time.Minute
	l.tiersMu.Unlock()
	if !ok || !fresh {
		if err := l.loadTiers(ctx); err != nil {
			return Tier{}, "", err
		}
		l.tiersMu.Lock()
		t, ok = l.tiers[s.EnvID]
		l.tiersMu.Unlock()
	}
	name := t.tier
	if !ok || t.kind == "development" {
		name = "free" // Development is always Free (TECH_SPEC §6.5)
	}
	return Tiers[name], name, nil
}

func (l *Lantern) loadTiers(ctx context.Context) error {
	rows, err := l.q.ListEnvTiers(ctx)
	if err != nil {
		return err
	}
	m := make(map[string]envTier, len(rows))
	for _, r := range rows {
		m[r.EnvID] = envTier{org: r.OrgID, game: r.GameID, env: r.EnvID, kind: r.Kind, tier: r.LanternTier}
	}
	l.tiersMu.Lock()
	l.tiers, l.tiersAt = m, time.Now()
	l.tiersMu.Unlock()
	return nil
}

// allTiers returns every environment with its effective tier.
func (l *Lantern) allTiers(ctx context.Context) ([]envTier, error) {
	if err := l.loadTiers(ctx); err != nil {
		return nil, err
	}
	l.tiersMu.Lock()
	defer l.tiersMu.Unlock()
	out := make([]envTier, 0, len(l.tiers))
	for _, t := range l.tiers {
		if t.kind == "development" {
			t.tier = "free"
		}
		out = append(out, t)
	}
	return out, nil
}

// lru is a fixed-size set of recently seen event IDs.
type lru struct {
	mu   sync.Mutex
	set  map[string]struct{}
	ring []string
	pos  int
}

func newLRU(n int) *lru { return &lru{set: make(map[string]struct{}, n), ring: make([]string, n)} }

// seen reports whether k was added before, and adds it.
func (c *lru) seen(k string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.set[k]; ok {
		return true
	}
	if old := c.ring[c.pos]; old != "" {
		delete(c.set, old)
	}
	c.ring[c.pos] = k
	c.set[k] = struct{}{}
	c.pos = (c.pos + 1) % len(c.ring)
	return false
}
