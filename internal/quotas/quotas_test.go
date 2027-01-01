package quotas

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/scope"
)

type fakeStore struct {
	added  []dbq.AddUsageParams
	set    []dbq.SetUsageParams
	limits []dbq.ListOrgLimitsRow
	usage  []dbq.OrgUsageSinceRow
	fail   bool
}

func (f *fakeStore) AddUsage(_ context.Context, a dbq.AddUsageParams) error {
	if f.fail {
		return errors.New("db down")
	}
	f.added = append(f.added, a)
	return nil
}
func (f *fakeStore) SetUsage(_ context.Context, a dbq.SetUsageParams) error {
	f.set = append(f.set, a)
	return nil
}
func (f *fakeStore) OrgUsageSince(context.Context, dbq.OrgUsageSinceParams) ([]dbq.OrgUsageSinceRow, error) {
	return f.usage, nil
}
func (f *fakeStore) ListOrgLimits(context.Context, string) ([]dbq.ListOrgLimitsRow, error) {
	return f.limits, nil
}

var sc = scope.Scope{OrgID: "org_a", GameID: "gam_a", EnvID: "env_a"}

func TestFlushAggregatesPerScopeAndMetric(t *testing.T) {
	st := &fakeStore{}
	m := New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.Add(sc, Requests, 2)
	m.Add(sc, Requests, 3)
	m.Add(scope.Scope{OrgID: "org_b", GameID: "gam_b", EnvID: "env_b"}, Requests, 1)
	m.Set(sc, StorageBytes, 1024)
	if err := m.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(st.added) != 2 || len(st.set) != 1 {
		t.Fatalf("want 2 counter rows and 1 gauge, got %d and %d", len(st.added), len(st.set))
	}
	for _, a := range st.added {
		if a.OrgID == "org_a" && a.Value != 5 {
			t.Fatalf("org_a requests = %d, want 5", a.Value)
		}
	}
}

func TestFailedFlushIsRetried(t *testing.T) {
	st := &fakeStore{fail: true}
	m := New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.Add(sc, EventsIngested, 7)
	if err := m.Flush(context.Background()); err == nil {
		t.Fatal("want error")
	}
	st.fail = false
	if err := m.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(st.added) != 1 || st.added[0].Value != 7 {
		t.Fatalf("counts lost after a failed flush: %+v", st.added)
	}
}

func TestExceededCountsPendingAndUnlimitedByDefault(t *testing.T) {
	st := &fakeStore{}
	m := New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if over, _ := m.Exceeded(context.Background(), "org_a", Requests); over {
		t.Fatal("no limit means unlimited")
	}
	st.limits = []dbq.ListOrgLimitsRow{{Metric: Requests, Lim: 10}}
	st.usage = []dbq.OrgUsageSinceRow{{Metric: Requests, Total: 8}}
	m.Invalidate("org_a")
	if over, _ := m.Exceeded(context.Background(), "org_a", Requests); over {
		t.Fatal("8 of 10 is not over")
	}
	m.Add(sc, Requests, 2)
	if over, _ := m.Exceeded(context.Background(), "org_a", Requests); !over {
		t.Fatal("8 flushed + 2 pending reaches the limit of 10")
	}
	used, lim, _ := m.Usage(context.Background(), "org_a", Requests)
	if used != 10 || lim != 10 {
		t.Fatalf("usage = %d/%d", used, lim)
	}
}

func TestLimitsCachedForAMinute(t *testing.T) {
	st := &fakeStore{limits: []dbq.ListOrgLimitsRow{{Metric: Requests, Lim: 1}}, usage: []dbq.OrgUsageSinceRow{{Metric: Requests, Total: 5}}}
	m := New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Now()
	m.now = func() time.Time { return now }
	over, _ := m.Exceeded(context.Background(), "org_a", Requests)
	st.limits = nil
	over2, _ := m.Exceeded(context.Background(), "org_a", Requests)
	if !over || !over2 {
		t.Fatal("cached limit should still apply")
	}
	now = now.Add(2 * time.Minute)
	if over3, _ := m.Exceeded(context.Background(), "org_a", Requests); over3 {
		t.Fatal("limit removal should apply after the cache expires")
	}
}
