// Package jobs runs scheduled background work in-process (TECH_SPEC §1).
// Each run takes a Postgres advisory lock named after the job, so with
// several replicas only one runs a job at a time.
package jobs

import (
	"context"
	"hash/fnv"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Job is one scheduled task.
type Job struct {
	Name     string
	Every    time.Duration
	Run      func(ctx context.Context) error
	Timeout  time.Duration // default: Every
	RunFirst bool          // run once at startup
}

// Scheduler runs jobs.
type Scheduler struct {
	pool *pgxpool.Pool
	log  *slog.Logger
	jobs []Job
	// One job at a time per process: a running job holds one connection for
	// its lock and needs others for its work, so parallel jobs could exhaust
	// the pool and deadlock.
	mu sync.Mutex
}

// New returns a scheduler.
func New(pool *pgxpool.Pool, log *slog.Logger) *Scheduler { return &Scheduler{pool: pool, log: log} }

// Add registers a job.
func (s *Scheduler) Add(j Job) { s.jobs = append(s.jobs, j) }

// Start runs every job on its interval until ctx ends.
func (s *Scheduler) Start(ctx context.Context) {
	for _, j := range s.jobs {
		go s.loop(ctx, j)
	}
}

func (s *Scheduler) loop(ctx context.Context, j Job) {
	if j.RunFirst {
		s.RunNow(ctx, j)
	}
	t := time.NewTicker(j.Every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.RunNow(ctx, j)
		}
	}
}

// RunNow runs j once if no other replica holds its lock. It reports
// whether the job ran.
func (s *Scheduler) RunNow(ctx context.Context, j Job) bool {
	timeout := j.Timeout
	if timeout == 0 {
		timeout = j.Every
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		s.log.Warn("job skipped", "job", j.Name, "error", err.Error())
		return false
	}
	defer conn.Release()
	key := lockKey(j.Name)
	var got bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", key).Scan(&got); err != nil || !got {
		return false
	}
	defer conn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", key) //nolint:errcheck
	start := time.Now()
	if err := j.Run(ctx); err != nil {
		s.log.Error("job failed", "job", j.Name, "error", err.Error(), "duration", time.Since(start).String())
		return true
	}
	s.log.Debug("job done", "job", j.Name, "duration", time.Since(start).String())
	return true
}

func lockKey(name string) int64 {
	h := fnv.New64a()
	h.Write([]byte("guild.job." + name))
	return int64(h.Sum64())
}
