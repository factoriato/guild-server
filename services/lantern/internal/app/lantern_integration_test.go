//go:build integration

package app

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/ids"
	"github.com/factoriato/guild-server/internal/objstore"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/factoriato/guild-server/internal/testutil"
	"github.com/factoriato/guild-server/services/lantern/internal/lantern"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/minio/minio-go/v7"
)

const masterKey = "test-master-key-0123456789"

type lenv struct {
	t     *testing.T
	srv   *httptest.Server
	app   *App
	pool  *pgxpool.Pool
	ch    driver.Conn
	db    string
	store *objstore.Store
	s3cfg objstore.Config
	tn    *testutil.Tenant
	owner *testutil.Client
}

func newLantern(t *testing.T) *lenv {
	pool := testutil.Postgres(t)
	ch, dbName := testutil.ClickHouse(t)
	store, s3cfg := testutil.ObjectStore(t)
	srv := httptest.NewUnstartedServer(nil)
	base := "http://" + srv.Listener.Addr().String()
	a, err := New(context.Background(), pool, ch, store, testutil.Logger(), Config{Lantern: lantern.Config{Database: dbName, MasterKey: masterKey}, PublicURL: base})
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = a.Handler
	srv.Start()
	t.Cleanup(srv.Close)
	tn := testutil.NewTenant(t, pool, masterKey)
	return &lenv{t: t, srv: srv, app: a, pool: pool, ch: ch, db: dbName, store: store, s3cfg: s3cfg, tn: tn, owner: tn.Member(srv.URL, "owner")}
}

func ev(name string, ts time.Time, props map[string]any) map[string]any {
	m := map[string]any{"event_id": uuid.NewString(), "name": name, "ts": ts.UTC().Format(time.RFC3339Nano), "session_id": "s1", "app_version": "1.4.1", "build": "311", "platform": "windows"}
	if props != nil {
		m["properties"] = props
	}
	return m
}

func (e *lenv) count(where string, args ...any) uint64 {
	e.t.Helper()
	var n uint64
	if err := e.ch.QueryRow(context.Background(), "SELECT count() FROM "+e.db+"."+where, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

type ingestResult struct {
	Accepted       int
	Duplicates     int
	SampledOut     int `json:"sampled_out"`
	ConsentDropped int `json:"consent_dropped"`
	Rejected       []struct {
		Index int
		Code  string
	}
}

func TestIngestLimitsDedupeConsent(t *testing.T) {
	e := newLantern(t)
	p, pid := e.tn.Player(e.srv.URL, e.tn.Dev)
	now := time.Now()
	props51 := map[string]any{}
	for i := range 51 {
		props51[fmt.Sprintf("p%d", i)] = i
	}
	dup := ev("level_complete", now, map[string]any{"level": 3})
	batch := []map[string]any{
		ev("session_start", now, nil),      // 0 ok
		dup,                                // 1 ok
		ev("level_complete", now, props51), // 2 too many properties
		ev("level_complete", now, map[string]any{"note": strings.Repeat("x", 1025)}), // 3 property too large
		ev("Bad-Name", now, nil), // 4 invalid name
		{"event_id": "not-a-uuid", "name": "x", "ts": now.Format(time.RFC3339)}, // 5 invalid id
		ev("big", now, map[string]any{"a": strings.Repeat("y", 1000), "b": strings.Repeat("y", 1000), "c": strings.Repeat("y", 1000),
			"d": strings.Repeat("y", 1000), "e": strings.Repeat("y", 1000), "f": strings.Repeat("y", 1000), "g": strings.Repeat("y", 1000),
			"h": strings.Repeat("y", 1000), "i": strings.Repeat("y", 1000)}), // 6 event > 8 KB
		dup, // 7 duplicate in the same batch
		func() map[string]any { m := ev("tutorial_step", now, nil); m["consent"] = false; return m }(), // 8 consent off
	}
	var r ingestResult
	p.Must(200, "POST", "/lantern/v1/events", map[string]any{"events": batch}).JSON(t, &r)
	codes := map[int]string{}
	for _, x := range r.Rejected {
		codes[x.Index] = x.Code
	}
	want := map[int]string{2: "too_many_properties", 3: "property_too_large", 4: "invalid_name", 5: "invalid_event_id", 6: "event_too_large"}
	for i, c := range want {
		if codes[i] != c {
			t.Errorf("event %d: got %q, want %q", i, codes[i], c)
		}
	}
	if r.Accepted != 2 || r.Duplicates != 1 || r.ConsentDropped != 1 {
		t.Fatalf("result: %+v", r)
	}
	// The duplicate again in a later batch, and from a fresh Lantern instance
	// (no in-memory cache): ReplacingMergeTree keeps one row.
	p.Must(200, "POST", "/lantern/v1/events", map[string]any{"events": []map[string]any{dup}})
	fresh, err := New(context.Background(), e.pool, e.ch, e.store, testutil.Logger(), Config{Lantern: lantern.Config{Database: e.db, MasterKey: masterKey}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.L.Ingest(context.Background(), scopeOf(e.tn, e.tn.Dev), pid, "", []lantern.Event{{EventID: dup["event_id"].(string), Name: "level_complete", TS: now}}); err != nil {
		t.Fatal(err)
	}
	if n := e.count("events FINAL WHERE event_id = ?", uuid.MustParse(dup["event_id"].(string))); n != 1 {
		t.Fatalf("duplicate stored %d times", n)
	}
	if n := e.count("events FINAL WHERE player_id = ?", pid); n != 2 {
		t.Fatalf("stored %d events, want 2", n)
	}

	// Batch size and body limits.
	many := make([]map[string]any, 501)
	for i := range many {
		many[i] = ev("x", now, nil)
	}
	if r := p.Do("POST", "/lantern/v1/events", map[string]any{"events": many}); r.Status != 413 {
		t.Fatalf("501 events: %d %s", r.Status, r.Body)
	}
	// Gzip bodies are accepted.
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	fmt.Fprintf(zw, `{"events":[{"event_id":"%s","name":"shop_open","ts":"%s"}]}`, uuid.NewString(), now.UTC().Format(time.RFC3339))
	zw.Close()
	req, _ := http.NewRequest("POST", e.srv.URL+"/lantern/v1/events", &gz)
	req.Header = http.Header{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}, "X-Guild-Key": {p.Headers["X-Guild-Key"]}, "Authorization": {p.Headers["Authorization"]}}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(string(body), `"accepted":1`) {
		t.Fatalf("gzip: %d %s", res.StatusCode, body)
	}

	// Cross-environment: a Development token with the Production key.
	p.Headers["X-Guild-Key"] = e.tn.Keys[e.tn.Prod]
	if r := p.Do("POST", "/lantern/v1/events", map[string]any{"events": []map[string]any{ev("x", now, nil)}}); r.Code() != "scope_mismatch" {
		t.Fatalf("cross-env: %s", r.Body)
	}
}

func scopeOf(tn *testutil.Tenant, env string) scope.Scope {
	return scope.Scope{OrgID: tn.Org, GameID: tn.Game, EnvID: env}
}

func TestSamplingOverQuotaKeepsCoreEvents(t *testing.T) {
	e := newLantern(t)
	ctx := context.Background()
	if err := e.tn.Q.SetOrgLimit(ctx, dbq.SetOrgLimitParams{OrgID: e.tn.Org, Metric: "events_ingested", Lim: 10}); err != nil {
		t.Fatal(err)
	}
	p, pid := e.tn.Player(e.srv.URL, e.tn.Prod)
	now := time.Now()
	send := func(name string, n int) ingestResult {
		evs := make([]map[string]any, n)
		for i := range evs {
			evs[i] = ev(name, now, nil)
		}
		var r ingestResult
		p.Must(200, "POST", "/lantern/v1/events", map[string]any{"events": evs}).JSON(t, &r)
		if err := e.app.Meter.Flush(ctx); err != nil {
			t.Fatal(err)
		}
		e.app.Meter.Invalidate(e.tn.Org)
		return r
	}
	if r := send("level_complete", 10); r.Accepted != 10 || r.SampledOut != 0 {
		t.Fatalf("under quota: %+v", r)
	}
	core := send("session_start", 50)
	custom := send("level_complete", 400)
	if core.Accepted != 50 || core.SampledOut != 0 {
		t.Fatalf("core events must all be kept over quota: %+v", core)
	}
	if custom.SampledOut == 0 || custom.Accepted == 0 || custom.Accepted > 100 {
		t.Fatalf("custom events over quota should be sampled to ~10%%: %+v", custom)
	}
	var w float32
	if err := e.ch.QueryRow(ctx, "SELECT max(sample_weight) FROM "+e.db+".events WHERE player_id = ? AND name = 'level_complete'", pid).Scan(&w); err != nil || w < 2 {
		t.Fatalf("sampled rows need sample_weight > 1, got %v (%v)", w, err)
	}
	var st struct {
		SamplingActive bool    `json:"sampling_active"`
		SamplingRate   float64 `json:"sampling_rate"`
		EventLimit     int64   `json:"event_limit"`
	}
	e.owner.Must(200, "GET", e.tn.API("lantern", e.tn.Prod, "/settings"), nil).JSON(t, &st)
	if !st.SamplingActive || st.SamplingRate >= 1 || st.EventLimit != 10 {
		t.Fatalf("settings: %+v", st)
	}
	// The summary says the day was sampled.
	if err := e.app.L.RollupRecent(ctx, 1); err != nil {
		t.Fatal(err)
	}
	var top []struct {
		Name    string
		Events  float64
		Sampled bool
	}
	e.owner.Must(200, "GET", e.tn.API("lantern", e.tn.Prod, "/events/top"), nil).JSON(t, &top)
	for _, x := range top {
		if x.Name == "level_complete" && (!x.Sampled || x.Events < 300) {
			t.Fatalf("weighted estimate should be near 410 and flagged sampled: %+v", x)
		}
	}
}

func TestSchemaRegistry(t *testing.T) {
	e := newLantern(t)
	p, _ := e.tn.Player(e.srv.URL, e.tn.Dev)
	now := time.Now()
	p.Must(200, "POST", "/lantern/v1/events", map[string]any{"events": []map[string]any{ev("debug_spam", now, map[string]any{"x": 1, "y": "a"})}})
	var list struct {
		Events []struct {
			Name       string
			Properties map[string]string
		}
	}
	e.owner.Must(200, "GET", e.tn.API("lantern", e.tn.Dev, "/schema"), nil).JSON(t, &list)
	if len(list.Events) != 1 || list.Events[0].Properties["x"] != "number" || list.Events[0].Properties["y"] != "string" {
		t.Fatalf("schema: %+v", list)
	}
	viewer := e.tn.Member(e.srv.URL, "viewer")
	viewer.Must(403, "PATCH", e.tn.API("lantern", e.tn.Dev, "/schema/debug_spam"), map[string]any{"status": "blocked"})
	e.owner.Must(204, "PATCH", e.tn.API("lantern", e.tn.Dev, "/schema/debug_spam"), map[string]any{"status": "blocked"})
	if r := e.owner.Do("PATCH", e.tn.API("lantern", e.tn.Dev, "/schema/session_start"), map[string]any{"status": "blocked"}); r.Status != 404 && r.Code() != "core_event" {
		t.Fatalf("core block: %d %s", r.Status, r.Body)
	}
	var r ingestResult
	p.Must(200, "POST", "/lantern/v1/events", map[string]any{"events": []map[string]any{ev("debug_spam", now, nil)}}).JSON(t, &r)
	if len(r.Rejected) != 1 || r.Rejected[0].Code != "blocked" {
		t.Fatalf("blocked event: %+v", r)
	}
	// Name limit: 500 custom names per environment.
	ctx := context.Background()
	for i := range lantern.MaxCustomNames {
		if err := e.tn.Q.UpsertEventSchema(ctx, dbq.UpsertEventSchemaParams{OrgID: e.tn.Org, GameID: e.tn.Game, EnvID: e.tn.Prod, Name: fmt.Sprintf("n%03d", i), Properties: []byte("{}")}); err != nil {
			t.Fatal(err)
		}
	}
	pp, _ := e.tn.Player(e.srv.URL, e.tn.Prod)
	pp.Must(200, "POST", "/lantern/v1/events", map[string]any{"events": []map[string]any{ev("one_too_many", now, nil), ev("session_start", now, nil)}}).JSON(t, &r)
	if len(r.Rejected) != 1 || r.Rejected[0].Code != "event_name_limit" || r.Accepted != 1 {
		t.Fatalf("name limit: %+v", r)
	}
}

func crash(id string, line int) map[string]any {
	return map[string]any{"report_id": id, "ts": time.Now().UTC().Format(time.RFC3339), "exception_type": "NullReferenceException",
		"message": "Object reference not set", "session_id": "s-crash", "build": "324", "app_version": "1.5.0-beta", "platform": "windows",
		"frames": []map[string]any{
			{"function": "CabinChaos.SpawnWave+<>c__DisplayClass12_0.<Run>b__3", "file": "CabinChaos.cs", "line": line, "module": "Assembly-CSharp"},
			{"function": "EnemySpawner.Update", "file": "EnemySpawner.cs", "line": line + 10, "module": "Assembly-CSharp"},
		}}
}

func TestCrashesGroupStoreAndSample(t *testing.T) {
	e := newLantern(t)
	ctx := context.Background()
	p, pid := e.tn.Player(e.srv.URL, e.tn.Prod)
	var a, b struct {
		Signature     string
		PayloadStored bool `json:"payload_stored"`
	}
	id1 := uuid.NewString()
	p.Must(200, "POST", "/lantern/v1/crashes", crash(id1, 120)).JSON(t, &a)
	p.Must(200, "POST", "/lantern/v1/crashes", crash(uuid.NewString(), 133)).JSON(t, &b)
	if a.Signature == "" || a.Signature != b.Signature || !a.PayloadStored {
		t.Fatalf("same crash with other line numbers must share a signature: %+v %+v", a, b)
	}
	// Payload is in object storage under the scoped key, readable from the console.
	var rep struct{ Payload map[string]any }
	e.owner.Must(200, "GET", e.tn.API("lantern", e.tn.Prod, "/crashes/"+a.Signature+"/reports/"+id1), nil).JSON(t, &rep)
	if rep.Payload["exception_type"] != "NullReferenceException" {
		t.Fatalf("payload: %+v", rep)
	}
	// Drill-downs read UUID columns back as their string form.
	if err := e.app.L.RollupRecent(ctx, 1); err != nil {
		t.Fatal(err)
	}
	var group struct {
		Samples []struct {
			ReportID string `json:"report_id"`
		}
	}
	e.owner.Must(200, "GET", e.tn.API("lantern", e.tn.Prod, "/crashes/"+a.Signature), nil).JSON(t, &group)
	found := false
	for _, s := range group.Samples {
		found = found || s.ReportID == id1
	}
	if !found {
		t.Fatalf("crash samples must include %s: %+v", id1, group)
	}
	var evs []struct {
		EventID string `json:"event_id"`
		Name    string
	}
	e.owner.Must(200, "GET", e.tn.API("lantern", e.tn.Prod, "/players/"+pid+"/events?limit=50"), nil).JSON(t, &evs)
	if len(evs) == 0 || uuid.Validate(evs[0].EventID) != nil {
		t.Fatalf("player events: %+v", evs)
	}
	// After 1,000 reports a day for the group, payloads are sampled.
	day := time.Now().UTC().Truncate(24 * time.Hour)
	batch, _ := e.ch.PrepareBatch(ctx, "INSERT INTO "+e.db+".crashes")
	for range lantern.CrashStoreDaily {
		batch.Append(e.tn.Org, e.tn.Game, e.tn.Prod, day, time.Now(), uuid.New(), a.Signature, "NullReferenceException", "", "", "324", "1.5.0-beta", "windows", "p_x", "s", "", false, uint16(90))
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
	fresh, _ := New(ctx, e.pool, e.ch, e.store, testutil.Logger(), Config{Lantern: lantern.Config{Database: e.db, MasterKey: masterKey}})
	stored := 0
	for range 20 {
		res, err := fresh.L.IngestCrash(ctx, scopeOf(e.tn, e.tn.Prod), "p_y", []byte(`{}`), lantern.CrashReport{ReportID: uuid.NewString(), ExceptionType: "NullReferenceException",
			Frames: []lantern.Frame{{Function: "CabinChaos.SpawnWave+<>c__DisplayClass12_0.<Run>b__3", Module: "Assembly-CSharp"}, {Function: "EnemySpawner.Update", Module: "Assembly-CSharp"}}})
		if err != nil {
			t.Fatal(err)
		}
		if res.PayloadStored {
			stored++
		}
	}
	if stored > 3 {
		t.Fatalf("after 1,000 reports only ~1 in 100 payloads are stored; stored %d of 20", stored)
	}
	// Reports over 1 MB are refused, never truncated.
	big := crash(uuid.NewString(), 1)
	big["message"] = strings.Repeat("m", 1100*1024)
	if r := p.Do("POST", "/lantern/v1/crashes", big); r.Status != 413 {
		t.Fatalf("big report: %d", r.Status)
	}
}

// Dashboards read only summaries: results survive deleting raw events.
func TestRollupsAndDashboardsReadSummaries(t *testing.T) {
	e := newLantern(t)
	ctx := context.Background()
	now := time.Now().UTC()
	day0 := now.Truncate(24*time.Hour).AddDate(0, 0, -2).Add(10 * time.Hour)
	// Three players install two days ago; two come back the next day.
	for i := range 3 {
		p, _ := e.tn.Player(e.srv.URL, e.tn.Prod)
		evs := []map[string]any{ev("install", day0, nil), ev("session_start", day0, nil), ev("session_end", day0.Add(10*time.Minute), map[string]any{"duration_seconds": 600}),
			ev("tutorial_start", day0, nil)}
		if i < 2 {
			evs = append(evs, ev("tutorial_done", day0.Add(time.Minute), nil))
		}
		if i < 2 {
			d1 := day0.AddDate(0, 0, 1)
			s := ev("session_start", d1, nil)
			s["session_id"] = fmt.Sprintf("d1-%d", i)
			evs = append(evs, s)
		}
		p.Must(200, "POST", "/lantern/v1/events", map[string]any{"events": evs})
		if i == 0 {
			c := crash(uuid.NewString(), 1)
			c["session_id"] = "s1"
			c["build"] = "311"
			c["app_version"] = "1.4.1"
			c["ts"] = day0.Format(time.RFC3339)
			p.Must(200, "POST", "/lantern/v1/crashes", c)
		}
	}
	e.owner.Must(201, "POST", e.tn.API("lantern", e.tn.Prod, "/funnels"), map[string]any{"name": "Tutorial", "steps": []string{"tutorial_start", "tutorial_done"}})
	if err := e.app.L.RollupRecent(ctx, 7); err != nil {
		t.Fatal(err)
	}
	check := func(label string) {
		var ov struct {
			Days []struct {
				Day        string
				Dau        int64
				NewPlayers int64 `json:"new_players"`
				Sessions   int64
				AvgSession float64 `json:"avg_session_seconds"`
			}
		}
		e.owner.Must(200, "GET", e.tn.API("lantern", e.tn.Prod, "/overview?days=7"), nil).JSON(t, &ov)
		if len(ov.Days) != 2 || ov.Days[0].Dau != 3 || ov.Days[0].NewPlayers != 3 || ov.Days[1].Dau != 2 || ov.Days[0].AvgSession != 600 {
			t.Fatalf("%s overview: %+v", label, ov.Days)
		}
		var ret struct {
			Cohorts []struct {
				Size int64
				D1   *float64
			}
		}
		e.owner.Must(200, "GET", e.tn.API("lantern", e.tn.Prod, "/retention?days=7"), nil).JSON(t, &ret)
		if len(ret.Cohorts) != 1 || ret.Cohorts[0].Size != 3 || ret.Cohorts[0].D1 == nil || *ret.Cohorts[0].D1 < 0.66 || *ret.Cohorts[0].D1 > 0.67 {
			t.Fatalf("%s retention: %+v", label, ret)
		}
		var rh []struct {
			Build             string
			Sessions          int64
			CrashFreeSessions float64 `json:"crash_free_sessions"`
		}
		e.owner.Must(200, "GET", e.tn.API("lantern", e.tn.Prod, "/release-health"), nil).JSON(t, &rh)
		found := false
		for _, b := range rh {
			if b.Build == "311" {
				found = true
				// 3 sessions on day 0 and 2 on day 1, one of which crashed.
				if b.Sessions != 5 || b.CrashFreeSessions < 0.79 || b.CrashFreeSessions > 0.81 {
					t.Fatalf("%s release health: %+v", label, b)
				}
			}
		}
		if !found {
			t.Fatalf("%s release health missing build 311: %+v", label, rh)
		}
		var groups []struct{ Reports int64 }
		e.owner.Must(200, "GET", e.tn.API("lantern", e.tn.Prod, "/crashes"), nil).JSON(t, &groups)
		if len(groups) != 1 || groups[0].Reports != 1 {
			t.Fatalf("%s crash groups: %+v", label, groups)
		}
		var funnels []struct{ ID string }
		e.owner.Must(200, "GET", e.tn.API("lantern", e.tn.Prod, "/funnels"), nil).JSON(t, &funnels)
		var fr struct {
			Steps []struct {
				Players    int64
				Conversion float64
			}
		}
		e.owner.Must(200, "GET", e.tn.API("lantern", e.tn.Prod, "/funnels/"+funnels[0].ID+"/results"), nil).JSON(t, &fr)
		if len(fr.Steps) != 2 || fr.Steps[0].Players != 3 || fr.Steps[1].Players != 2 {
			t.Fatalf("%s funnel: %+v", label, fr)
		}
	}
	check("before")
	// Remove all raw events: dashboards must not change.
	if err := e.ch.Exec(ctx, "TRUNCATE TABLE "+e.db+".events"); err != nil {
		t.Fatal(err)
	}
	if err := e.ch.Exec(ctx, "TRUNCATE TABLE "+e.db+".crashes"); err != nil {
		t.Fatal(err)
	}
	check("after deleting raw events")
	// Another org can't read these dashboards.
	other := testutil.NewTenant(t, e.pool, masterKey)
	stranger := other.Member(e.srv.URL, "owner")
	stranger.Must(404, "GET", e.tn.API("lantern", e.tn.Prod, "/overview"), nil)
	viewer := e.tn.Member(e.srv.URL, "viewer")
	viewer.Must(200, "GET", e.tn.API("lantern", e.tn.Prod, "/overview"), nil)
	viewer.Must(403, "POST", e.tn.API("lantern", e.tn.Prod, "/funnels"), map[string]any{"name": "x", "steps": []string{"a", "b"}})
}

// Retention expiry: data past the tier is actually gone (PRD §9).
func TestRetentionExpiry(t *testing.T) {
	e := newLantern(t)
	ctx := context.Background()
	today := time.Now().UTC().Truncate(24 * time.Hour)
	insert := func(env string, day time.Time, exp string, retention uint16) {
		b, _ := e.ch.PrepareBatch(ctx, "INSERT INTO "+e.db+".events")
		b.Append(e.tn.Org, e.tn.Game, env, day, day.Add(time.Hour), day, uuid.New(), "level_complete", "p_1", "s", "1", "1", "w", "", false, float32(1), exp, "", map[string]string{}, retention)
		if err := b.Send(); err != nil {
			t.Fatal(err)
		}
	}
	insert(e.tn.Dev, today.AddDate(0, 0, -8), "", 7)           // Free tier: gone
	insert(e.tn.Dev, today.AddDate(0, 0, -6), "", 7)           // kept
	insert(e.tn.Prod, today.AddDate(0, 0, -30), "", 90)        // Starter: kept
	insert(e.tn.Prod, today.AddDate(0, 0, -91), "", 90)        // gone
	insert(e.tn.Prod, today.AddDate(0, 0, -100), "exp_1", 395) // experiment data: kept
	insert("env_deleted", today, "", 90)                       // environment gone: deleted
	// Summaries beyond 30 days in Development.
	if err := e.ch.Exec(ctx, "INSERT INTO "+e.db+".summaries_daily VALUES (?, ?, ?, ?, 1, 1, 0, 0, 0, 0, false, now64(3), 30)", e.tn.Org, e.tn.Game, e.tn.Dev, today.AddDate(0, 0, -31)); err != nil {
		t.Fatal(err)
	}
	// A crash payload older than the Free crash retention.
	oldKey := objstore.Key(e.tn.Org, e.tn.Game, e.tn.Dev, "sig", today.AddDate(0, 0, -8).Format(time.DateOnly), "r.json.gz")
	newKey := objstore.Key(e.tn.Org, e.tn.Game, e.tn.Dev, "sig", today.Format(time.DateOnly), "r2.json.gz")
	for _, k := range []string{oldKey, newKey} {
		if _, err := e.store.Client.PutObject(ctx, objstore.BucketCrashes, k, strings.NewReader("x"), 1, minio.PutObjectOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.app.L.Retention(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.ch.Exec(ctx, "OPTIMIZE TABLE "+e.db+".events FINAL"); err != nil { // physically rewrite parts
		t.Fatal(err)
	}
	if n := e.count("events"); n != 3 {
		t.Fatalf("events left: %d, want 3 (dev -6d, prod -30d, experiment)", n)
	}
	if n := e.count("events WHERE env_id = 'env_deleted'"); n != 0 {
		t.Fatal("data of a deleted environment remains")
	}
	if n := e.count("summaries_daily"); n != 0 {
		t.Fatal("expired summaries remain")
	}
	if _, err := e.store.Client.StatObject(ctx, objstore.BucketCrashes, oldKey, minio.StatObjectOptions{}); err == nil {
		t.Fatal("expired crash payload remains")
	}
	if _, err := e.store.Client.StatObject(ctx, objstore.BucketCrashes, newKey, minio.StatObjectOptions{}); err != nil {
		t.Fatal("a current crash payload was deleted")
	}
	// Row TTL works on its own too: an expired row disappears on merge.
	insert(e.tn.Prod, today.AddDate(0, 0, -10), "", 5)
	if err := e.ch.Exec(ctx, "OPTIMIZE TABLE "+e.db+".events FINAL"); err != nil {
		t.Fatal(err)
	}
	if n := e.count("events WHERE retention_days = 5"); n != 0 {
		t.Fatal("row TTL didn't delete an expired row")
	}
}

// Deleting a player removes them from ClickHouse and object storage (PRD §1.3).
func TestPlayerDeletionAcrossStores(t *testing.T) {
	e := newLantern(t)
	ctx := context.Background()
	p, pid := e.tn.Player(e.srv.URL, e.tn.Prod)
	keepP, keepID := e.tn.Player(e.srv.URL, e.tn.Prod)
	now := time.Now()
	p.Must(200, "POST", "/lantern/v1/events", map[string]any{"events": []map[string]any{ev("session_start", now, nil), ev("level_complete", now, nil)}})
	keepP.Must(200, "POST", "/lantern/v1/events", map[string]any{"events": []map[string]any{ev("session_start", now, nil)}})
	var cr struct{ Signature string }
	p.Must(200, "POST", "/lantern/v1/crashes", crash(uuid.NewString(), 1)).JSON(t, &cr)
	var key string
	if err := e.ch.QueryRow(ctx, "SELECT object_key FROM "+e.db+".crashes WHERE player_id = ?", pid).Scan(&key); err != nil || key == "" {
		t.Fatalf("crash object: %v", err)
	}
	// Squire deletes Postgres rows and opens the request in one transaction.
	if _, err := e.pool.Exec(ctx, "DELETE FROM squire.players WHERE id = $1", pid); err != nil {
		t.Fatal(err)
	}
	if err := e.tn.Q.InsertDeletionRequest(ctx, dbq.InsertDeletionRequestParams{OrgID: e.tn.Org, GameID: e.tn.Game, EnvID: e.tn.Prod, PlayerID: pid, Reason: "console"}); err != nil {
		t.Fatal(err)
	}
	n, err := e.app.L.ProcessDeletions(ctx)
	if err != nil || n != 1 {
		t.Fatalf("processed %d: %v", n, err)
	}
	if c := e.count("events WHERE player_id = ?", pid); c != 0 {
		t.Fatalf("events left: %d", c)
	}
	if c := e.count("crashes WHERE player_id = ?", pid); c != 0 {
		t.Fatalf("crash rows left: %d", c)
	}
	if _, err := e.store.Client.StatObject(ctx, objstore.BucketCrashes, key, minio.StatObjectOptions{}); err == nil {
		t.Fatal("crash payload still in object storage")
	}
	if c := e.count("events WHERE player_id = ?", keepID); c != 1 {
		t.Fatal("another player's data was deleted")
	}
	req, err := e.tn.Q.GetDeletionRequest(ctx, dbq.GetDeletionRequestParams{OrgID: e.tn.Org, GameID: e.tn.Game, EnvID: e.tn.Prod, PlayerID: pid})
	if err != nil || req.ClickhouseDoneAt == nil || req.ObjectsDoneAt == nil {
		t.Fatalf("request not marked done: %+v %v", req, err)
	}
	// The deleted player's offline queue can't bring data back.
	if r := p.Do("POST", "/lantern/v1/events", map[string]any{"events": []map[string]any{ev("late", now, nil)}}); r.Code() != "player_not_found" {
		t.Fatalf("late events from a deleted player: %s", r.Body)
	}
}

func TestExportToCustomerBucket(t *testing.T) {
	e := newLantern(t)
	ctx := context.Background()
	bucket := "customer-" + strings.ToLower(ids.Random(8))
	if err := e.store.Client.MakeBucket(ctx, bucket, minio.MakeBucketOptions{}); err != nil {
		t.Fatal(err)
	}
	p, _ := e.tn.Player(e.srv.URL, e.tn.Prod)
	yesterday := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -1).Add(12 * time.Hour)
	p.Must(200, "POST", "/lantern/v1/events", map[string]any{"events": []map[string]any{ev("session_start", yesterday, nil), ev("purchase", yesterday, map[string]any{"sku": "skin_01"})}})
	path := e.tn.API("lantern", e.tn.Prod, "/export")
	dev := e.tn.Member(e.srv.URL, "developer")
	dest := map[string]any{"endpoint": e.s3cfg.Endpoint, "bucket": bucket, "prefix": "guild", "access_key": e.s3cfg.AccessKey, "secret_key": e.s3cfg.SecretKey}
	dev.Must(403, "PUT", path+"/destination", dest)
	r := e.owner.Must(200, "PUT", path+"/destination", dest)
	if strings.Contains(string(r.Body), e.s3cfg.SecretKey) {
		t.Fatal("the secret key must never be returned")
	}
	d := yesterday.Format(time.DateOnly)
	var runs []struct {
		Status, ObjectKey string
		Events            int64
	}
	e.owner.Must(200, "POST", path+"/runs", map[string]any{"from": d, "to": d}).JSON(t, &runs)
	if len(runs) != 1 || runs[0].Status != "done" || runs[0].Events != 2 {
		t.Fatalf("runs: %+v", runs)
	}
	obj, err := e.store.Client.GetObject(ctx, bucket, lantern.ExportKey("guild", e.tn.Game, e.tn.Prod, yesterday.Truncate(24*time.Hour)), minio.GetObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(obj)
	if err != nil {
		t.Fatalf("export isn't gzip: %v", err)
	}
	lines := 0
	sc := bufio.NewScanner(zr)
	for sc.Scan() {
		if !strings.Contains(sc.Text(), `"event_id"`) {
			t.Fatalf("bad line: %s", sc.Text())
		}
		lines++
	}
	if lines != 2 {
		t.Fatalf("exported %d lines", lines)
	}
	// The scheduled export picks up closed days not yet exported.
	if err := e.app.L.ExportDue(ctx); err != nil {
		t.Fatal(err)
	}
	e.owner.Must(200, "GET", path+"/runs", nil).JSON(t, &runs)
	if len(runs) < 2 {
		t.Fatalf("scheduled export didn't run: %+v", runs)
	}
}
