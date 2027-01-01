//go:build integration

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/factoriato/guild-server/internal/assign"
	"github.com/factoriato/guild-server/internal/db/dbq"
	rc "github.com/factoriato/guild-server/internal/remoteconfig"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/factoriato/guild-server/internal/testutil"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

const masterKey = "test-master-key-0123456789"

type xenv struct {
	t     *testing.T
	srv   *httptest.Server
	app   *App
	pool  *pgxpool.Pool
	ch    driver.Conn
	db    string
	tn    *testutil.Tenant
	owner *testutil.Client
	s     scope.Scope
}

func newX(t *testing.T) *xenv {
	pool := testutil.Postgres(t)
	ch, dbName := testutil.ClickHouse(t)
	srv := httptest.NewUnstartedServer(nil)
	base := "http://" + srv.Listener.Addr().String()
	a := New(pool, ch, testutil.Logger(), Config{ClickHouseDB: dbName, PublicURL: base})
	srv.Config.Handler = a.Handler
	srv.Start()
	t.Cleanup(srv.Close)
	tn := testutil.NewTenant(t, pool, masterKey)
	x := &xenv{t: t, srv: srv, app: a, pool: pool, ch: ch, db: dbName, tn: tn, owner: tn.Member(srv.URL, "owner"),
		s: scope.Scope{OrgID: tn.Org, GameID: tn.Game, EnvID: tn.Prod}}
	// Live config v1 in Production.
	ctx := context.Background()
	items := rc.Items{
		"cabin_chaos_level":    {Type: "int", Value: json.RawMessage("3")},
		"winter_event_enabled": {Type: "bool", Value: json.RawMessage("false")},
		"enemy_spawn_rate":     {Type: "float", Value: json.RawMessage("1.0")},
	}
	if _, err := rc.Publish(ctx, dbq.New(pool), x.s, items, "console", "Initial", rc.Actor{ID: "usr_test", Name: "Alex M."}, false); err != nil {
		t.Fatal(err)
	}
	return x
}

func (x *xenv) path(suffix string) string {
	return x.tn.API("crossroads", x.tn.Prod, "/experiments"+suffix)
}

type experiment struct {
	ID            string
	Key           string
	State         string
	AllocationPct float64 `json:"allocation_pct"`
	PauseReason   string  `json:"pause_reason"`
}

// exposures inserts exposure events, and goal events for the players the
// callback picks, straight into Lantern's table.
func (x *xenv) exposures(expID, salt string, alloc float64, variants []assign.Variant, n int, day time.Time, goal func(variant string, i int) []string) map[string]int {
	ctx := context.Background()
	b, err := x.ch.PrepareBatch(ctx, "INSERT INTO "+x.db+".events")
	if err != nil {
		x.t.Fatal(err)
	}
	counts := map[string]int{}
	for i := range n {
		pid := fmt.Sprintf("p_%08x", i+1)
		v := assign.Assign(salt, pid, alloc, variants)
		if v == "" {
			v = "control" // rollout holdout
		}
		counts[v]++
		ts := day.Add(time.Duration(i%600) * time.Second)
		add := func(name, session string, t time.Time) {
			b.Append(x.tn.Org, x.tn.Game, x.tn.Prod, t.Truncate(24*time.Hour), t, t, uuid.New(), name, pid, session, "1.4.1", "311", "windows", "", name == "experiment_exposure",
				float32(1), map[bool]string{true: expID, false: ""}[name == "experiment_exposure"], map[bool]string{true: v, false: ""}[name == "experiment_exposure"], map[string]string{}, uint16(90))
		}
		add("experiment_exposure", "s0", ts)
		for _, g := range goal(v, i) {
			add(g, "s1", ts.Add(time.Minute))
		}
	}
	if err := b.Send(); err != nil {
		x.t.Fatal(err)
	}
	return counts
}

func TestExperimentLifecycleResultsAndShip(t *testing.T) {
	x := newX(t)
	ctx := context.Background()
	body := map[string]any{"key": "cabin_chaos_v2", "name": "Cabin chaos level 5", "kind": "experiment", "config_key": "cabin_chaos_level",
		"variants":     []map[string]any{{"id": "control", "name": "Control", "weight": 5000}, {"id": "b", "name": "Level 5", "value": 5, "weight": 5000}},
		"primary_goal": "conversion:level_complete", "guardrails": []map[string]any{{"metric": "crash_free_sessions", "max_drop": 0.01}}, "min_detectable_effect": 0.1}

	dev := x.tn.Member(x.srv.URL, "developer")
	dev.Must(403, "POST", x.path(""), body)
	if r := x.owner.Do("POST", x.path(""), map[string]any{"key": "bad", "name": "x", "kind": "experiment", "config_key": "missing_key", "primary_goal": "retention_d1"}); r.Code() != "config_key_missing" {
		t.Fatalf("missing key: %s", r.Body)
	}
	bad := map[string]any{}
	for k, v := range body {
		bad[k] = v
	}
	bad["variants"] = []map[string]any{{"id": "control", "weight": 5000}, {"id": "b", "value": "five", "weight": 5000}}
	if r := x.owner.Do("POST", x.path(""), bad); r.Code() != "invalid_value" {
		t.Fatalf("type check: %s", r.Body)
	}
	var e experiment
	x.owner.Must(201, "POST", x.path(""), body).JSON(t, &e)
	dev.Must(403, "POST", x.path("/"+e.ID+"/start"), nil) // Developer can't start in Production
	x.owner.Must(200, "POST", x.path("/"+e.ID+"/start"), nil).JSON(t, &e)
	if e.State != "running" {
		t.Fatalf("state %s", e.State)
	}
	// The snapshot Squire serves now has the experiment.
	snap, err := x.tn.Q.GetLiveSnapshot(ctx, dbq.GetLiveSnapshotParams{OrgID: x.s.OrgID, GameID: x.s.GameID, EnvID: x.s.EnvID})
	if err != nil {
		t.Fatal(err)
	}
	var exps []struct {
		ID        string
		Salt      string
		ConfigKey string `json:"config_key"`
		Variants  []struct {
			ID    string
			Value json.RawMessage
		}
	}
	json.Unmarshal(snap.Experiments, &exps)
	if len(exps) != 1 || exps[0].ConfigKey != "cabin_chaos_level" || string(exps[0].Variants[0].Value) != "3" || string(exps[0].Variants[1].Value) != "5" {
		t.Fatalf("snapshot: %s", snap.Experiments)
	}
	// One live experiment per key.
	body2 := map[string]any{}
	for k, v := range body {
		body2[k] = v
	}
	body2["key"] = "cabin_chaos_v3"
	var e2 experiment
	x.owner.Must(201, "POST", x.path(""), body2).JSON(t, &e2)
	if r := x.owner.Do("POST", x.path("/"+e2.ID+"/start"), nil); r.Code() != "key_in_experiment" {
		t.Fatalf("second live experiment on a key: %s", r.Body)
	}

	// 4,000 exposed players: control converts 20%, variant b 24%.
	row, _ := x.tn.Q.GetExperiment(ctx, dbq.GetExperimentParams{OrgID: x.s.OrgID, GameID: x.s.GameID, EnvID: x.s.EnvID, ID: e.ID})
	variants := []assign.Variant{{ID: "control", Weight: 5000}, {ID: "b", Weight: 5000}}
	day := time.Now().UTC().Truncate(24 * time.Hour).Add(time.Hour)
	counts := x.exposures(e.ID, row.Salt, 100, variants, 4000, day, func(v string, i int) []string {
		rate := 20
		if v == "b" {
			rate = 24
		}
		if (i*7919)%100 < rate {
			return []string{"level_complete", "session_start"}
		}
		return []string{"session_start"}
	})
	if counts["control"] < 1800 || counts["b"] < 1800 {
		t.Fatalf("assignment split: %v", counts)
	}
	if err := x.app.C.RollupResults(ctx); err != nil {
		t.Fatal(err)
	}
	var res struct {
		Enrolled []struct {
			Variant string
			Players int64
		}
		Metrics []struct {
			Metric  string
			Role    string
			Control struct {
				Players int64
				Mean    float64
			}
			Variants []struct {
				Variant    string
				Players    int64
				Mean       float64
				Lift       float64
				Confidence float64
				Conclusive *bool
			}
			SampleSize *float64 `json:"sample_size_per_variant"`
			Breached   *bool
		}
	}
	x.owner.Must(200, "GET", x.path("/"+e.ID+"/results"), nil).JSON(t, &res)
	pm := res.Metrics[0]
	if pm.Role != "primary" || pm.Control.Players != int64(counts["control"]) || pm.Variants[0].Players != int64(counts["b"]) {
		t.Fatalf("primary metric: %+v", pm)
	}
	if pm.Control.Mean < 0.17 || pm.Control.Mean > 0.23 || pm.Variants[0].Mean < 0.21 || pm.Variants[0].Mean > 0.27 || pm.Variants[0].Lift < 0.05 {
		t.Fatalf("rates: control %.3f, b %.3f, lift %.3f", pm.Control.Mean, pm.Variants[0].Mean, pm.Variants[0].Lift)
	}
	if pm.SampleSize == nil || *pm.SampleSize < 1000 || pm.Variants[0].Confidence <= 0 {
		t.Fatalf("sample size / confidence missing: %+v", pm)
	}
	if len(res.Metrics) != 2 || res.Metrics[1].Metric != "crash_free_sessions" || res.Metrics[1].Breached == nil || *res.Metrics[1].Breached {
		t.Fatalf("guardrail: %+v", res.Metrics)
	}

	// Ship b while a draft is pending: new version published, draft kept and rebased.
	q := dbq.New(x.pool)
	draft, _ := json.Marshal(rc.Items{"cabin_chaos_level": {Type: "int", Value: json.RawMessage("3")}, "winter_event_enabled": {Type: "bool", Value: json.RawMessage("false")},
		"enemy_spawn_rate": {Type: "float", Value: json.RawMessage("1.15")}})
	changes, _ := json.Marshal([]rc.Change{{Key: "enemy_spawn_rate", Op: "set", AuthorName: "Ana L."}})
	if _, err := q.UpsertConfigDraft(ctx, dbq.UpsertConfigDraftParams{OrgID: x.s.OrgID, GameID: x.s.GameID, EnvID: x.s.EnvID, BaseVersion: 1, Items: draft, Changes: changes}); err != nil {
		t.Fatal(err)
	}
	dev.Must(403, "POST", x.path("/"+e.ID+"/ship"), map[string]any{"variant": "b"})
	var ship struct {
		ConfigVersion int  `json:"config_version"`
		DraftRebased  bool `json:"draft_rebased"`
		Experiment    experiment
	}
	x.owner.Must(200, "POST", x.path("/"+e.ID+"/ship"), map[string]any{"variant": "b"}).JSON(t, &ship)
	if ship.ConfigVersion != 2 || !ship.DraftRebased || ship.Experiment.State != "shipped" {
		t.Fatalf("ship: %+v", ship)
	}
	liveV, live, _ := rc.Live(ctx, q, x.s)
	if liveV != 2 || string(live["cabin_chaos_level"].Value) != "5" || string(live["enemy_spawn_rate"].Value) != "1.0" {
		t.Fatalf("live after ship: v%d %v", liveV, live)
	}
	d, _ := q.GetConfigDraft(ctx, dbq.GetConfigDraftParams{OrgID: x.s.OrgID, GameID: x.s.GameID, EnvID: x.s.EnvID})
	di, _ := rc.Decode(d.Items)
	if d.BaseVersion != 2 || string(di["enemy_spawn_rate"].Value) != "1.15" || string(di["cabin_chaos_level"].Value) != "5" {
		t.Fatalf("draft after ship must keep Ana's change on top of v2: base %d %v", d.BaseVersion, di)
	}
	v2, _ := q.GetConfigVersion(ctx, dbq.GetConfigVersionParams{OrgID: x.s.OrgID, GameID: x.s.GameID, EnvID: x.s.EnvID, Version: 2})
	if v2.Source != "crossroads" {
		t.Fatalf("version source %s", v2.Source)
	}
	snap, _ = x.tn.Q.GetLiveSnapshot(ctx, dbq.GetLiveSnapshotParams{OrgID: x.s.OrgID, GameID: x.s.GameID, EnvID: x.s.EnvID})
	if string(snap.Experiments) != "[]" {
		t.Fatalf("snapshot after ship: %s", snap.Experiments)
	}

	// Cross-scope and roles.
	other := testutil.NewTenant(t, x.pool, masterKey).Member(x.srv.URL, "owner")
	other.Must(404, "GET", x.path("/"+e.ID), nil)
	viewer := x.tn.Member(x.srv.URL, "viewer")
	viewer.Must(200, "GET", x.path("/"+e.ID+"/results"), nil)
	viewer.Must(403, "POST", x.path("/"+e2.ID+"/start"), nil)
	// Developer can run experiments in Development.
	devPath := x.tn.API("crossroads", x.tn.Dev, "/experiments")
	if _, err := rc.Publish(ctx, q, scope.Scope{OrgID: x.tn.Org, GameID: x.tn.Game, EnvID: x.tn.Dev}, rc.Items{"cabin_chaos_level": {Type: "int", Value: json.RawMessage("3")}}, "console", "", rc.Actor{}, false); err != nil {
		t.Fatal(err)
	}
	var de experiment
	dev.Must(201, "POST", devPath, body).JSON(t, &de)
	dev.Must(200, "POST", devPath+"/"+de.ID+"/start", nil)
}

func TestRolloutStepsGuardrailPauseAndRollback(t *testing.T) {
	x := newX(t)
	ctx := context.Background()
	var e experiment
	x.owner.Must(201, "POST", x.path(""), map[string]any{"key": "winter_rollout", "name": "Winter event", "kind": "rollout", "config_key": "winter_event_enabled",
		"variants": []map[string]any{{"id": "rollout", "name": "On", "value": true}}, "primary_goal": "retention_d1",
		"guardrails": []map[string]any{{"metric": "crash_free_sessions", "max_drop": 0.01}}}).JSON(t, &e)
	x.owner.Must(200, "POST", x.path("/"+e.ID+"/start"), nil).JSON(t, &e)
	if e.AllocationPct != 1 {
		t.Fatalf("a rollout starts at the first step: %v", e.AllocationPct)
	}
	x.owner.Must(200, "POST", x.path("/"+e.ID+"/rollout"), map[string]any{"allocation_pct": 50}).JSON(t, &e)
	snap, _ := x.tn.Q.GetLiveSnapshot(ctx, dbq.GetLiveSnapshotParams{OrgID: x.s.OrgID, GameID: x.s.GameID, EnvID: x.s.EnvID})
	var exps []struct {
		AllocationPct float64 `json:"allocation_pct"`
		Kind          string
	}
	json.Unmarshal(snap.Experiments, &exps)
	if len(exps) != 1 || exps[0].AllocationPct != 50 || exps[0].Kind != "rollout" {
		t.Fatalf("snapshot: %s", snap.Experiments)
	}
	// The rollout arm crashes in 6% of sessions, the holdout in 1%.
	row, _ := x.tn.Q.GetExperiment(ctx, dbq.GetExperimentParams{OrgID: x.s.OrgID, GameID: x.s.GameID, EnvID: x.s.EnvID, ID: e.ID})
	day := time.Now().UTC().Truncate(24 * time.Hour).Add(time.Hour)
	x.exposures(e.ID, row.Salt, 50, []assign.Variant{{ID: "rollout", Weight: 10000}}, 3000, day, func(v string, i int) []string {
		rate := 1
		if v == "rollout" {
			rate = 6
		}
		if (i*7919)%100 < rate {
			return []string{"session_start", "crash"}
		}
		return []string{"session_start"}
	})
	if err := x.app.C.RollupResults(ctx); err != nil {
		t.Fatal(err)
	}
	if err := x.app.C.CheckGuardrails(ctx); err != nil {
		t.Fatal(err)
	}
	x.owner.Must(200, "GET", x.path("/"+e.ID), nil).JSON(t, &e)
	if e.State != "paused" || e.PauseReason != "guardrail: crash_free_sessions" {
		t.Fatalf("guardrail should pause the rollout: %+v", e)
	}
	snap, _ = x.tn.Q.GetLiveSnapshot(ctx, dbq.GetLiveSnapshotParams{OrgID: x.s.OrgID, GameID: x.s.GameID, EnvID: x.s.EnvID})
	if string(snap.Experiments) != "[]" {
		t.Fatal("a paused rollout must leave the snapshot (everyone gets the live value)")
	}
	x.owner.Must(200, "POST", x.path("/"+e.ID+"/rollback"), nil).JSON(t, &e)
	if e.State != "stopped" || e.AllocationPct != 0 || e.PauseReason != "rolled_back" {
		t.Fatalf("rollback: %+v", e)
	}
	// Deleting needs the typed key.
	if r := x.owner.Do("DELETE", x.path("/"+e.ID), map[string]any{"confirm": "winter"}); r.Code() != "confirmation_mismatch" {
		t.Fatalf("confirm: %s", r.Body)
	}
	x.owner.Must(204, "DELETE", x.path("/"+e.ID), map[string]any{"confirm": "winter_rollout"})
}

// Experiment data is kept for the experiment's life + 90 days (PRD §1.3).
func TestExperimentRetention(t *testing.T) {
	x := newX(t)
	ctx := context.Background()
	var e experiment
	x.owner.Must(201, "POST", x.path(""), map[string]any{"key": "old_test", "name": "Old", "kind": "experiment", "config_key": "cabin_chaos_level",
		"variants": []map[string]any{{"id": "control", "weight": 5000}, {"id": "b", "value": 4, "weight": 5000}}, "primary_goal": "retention_d1"}).JSON(t, &e)
	x.owner.Must(200, "POST", x.path("/"+e.ID+"/start"), nil)
	x.owner.Must(200, "POST", x.path("/"+e.ID+"/stop"), map[string]any{"confirm": "old_test"})
	// Pretend it ended 100 days ago; its events are from 120 and 95 days ago.
	if _, err := x.pool.Exec(ctx, "UPDATE crossroads.experiments SET ended_at = now() - interval '100 days' WHERE id = $1", e.ID); err != nil {
		t.Fatal(err)
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	b, _ := x.ch.PrepareBatch(ctx, "INSERT INTO "+x.db+".events")
	for _, ago := range []int{120, 95} {
		d := today.AddDate(0, 0, -ago)
		b.Append(x.tn.Org, x.tn.Game, x.tn.Prod, d, d, d, uuid.New(), "experiment_exposure", "p_1", "s", "1", "1", "w", "", true, float32(1), e.ID, "b", map[string]string{}, uint16(395))
	}
	b.Append(x.tn.Org, x.tn.Game, x.tn.Prod, today, today, today, uuid.New(), "experiment_exposure", "p_2", "s", "1", "1", "w", "", true, float32(1), "exp_other", "b", map[string]string{}, uint16(395))
	if err := b.Send(); err != nil {
		t.Fatal(err)
	}
	if err := x.app.C.RestampRetention(ctx); err != nil {
		t.Fatal(err)
	}
	if err := x.ch.Exec(ctx, "OPTIMIZE TABLE "+x.db+".events FINAL"); err != nil {
		t.Fatal(err)
	}
	var left, other uint64
	x.ch.QueryRow(ctx, "SELECT count() FROM "+x.db+".events WHERE experiment_id = ?", e.ID).Scan(&left)
	x.ch.QueryRow(ctx, "SELECT count() FROM "+x.db+".events WHERE experiment_id = 'exp_other'").Scan(&other)
	if left != 0 {
		t.Fatalf("data of an experiment that ended 100 days ago remains: %d rows", left)
	}
	if other != 1 {
		t.Fatal("another experiment's data was touched")
	}
}
