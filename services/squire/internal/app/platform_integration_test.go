//go:build integration

package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/testutil"
	"github.com/factoriato/guild-server/services/squire/internal/platform"
)

type env struct {
	t   *testing.T
	srv *httptest.Server
	app *App
	q   *dbq.Queries
}

func newEnv(t *testing.T, mutate ...func(*Config)) *env {
	t.Helper()
	pool := testutil.Postgres(t)
	srv := httptest.NewUnstartedServer(nil)
	base := "http://" + srv.Listener.Addr().String()
	cfg := Config{Platform: platform.Config{PublicURL: base, DevMode: true, OpenSignup: true, InternalToken: "internal-test-token", RelayPublicHost: "127.0.0.1", RelayPublicPort: 7777},
		MasterKey: "test-master-key-0123456789"}
	for _, m := range mutate {
		m(&cfg)
	}
	a, err := New(context.Background(), pool, testutil.Logger(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = a.Handler
	srv.Start()
	t.Cleanup(srv.Close)
	return &env{t: t, srv: srv, app: a, q: dbq.New(pool)}
}

func (e *env) client() *testutil.Client {
	c := testutil.NewClient(e.t, e.srv.URL)
	c.Must(200, "GET", "/squire/api/setup", nil) // gets the CSRF cookie
	return c
}

type me struct {
	User struct{ ID, Email, Name string }
	Orgs []struct{ ID, Name, Role string }
}

type game struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	ProjectID    string `json:"project_id"`
	Environments []struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	} `json:"environments"`
}

func (g game) env(kind string) string {
	for _, e := range g.Environments {
		if e.Kind == kind {
			return e.ID
		}
	}
	return ""
}

type key struct {
	ID      string  `json:"id"`
	Kind    string  `json:"kind"`
	Display string  `json:"display"`
	Secret  *string `json:"secret"`
}

// owner runs first-run setup and creates a game.
func (e *env) owner() (*testutil.Client, string, game) {
	c := e.client()
	var m me
	c.Must(201, "POST", "/squire/api/setup", map[string]any{
		"email": "alex@skyward.example", "password": "correct horse battery", "name": "Alex M.", "org_name": "Skyward Studio",
	}).JSON(e.t, &m)
	org := m.Orgs[0].ID
	var g game
	c.Must(201, "POST", "/squire/api/orgs/"+org+"/games", map[string]any{"name": "Skyward Crew"}).JSON(e.t, &g)
	return c, org, g
}

// invite adds a member with role and returns their client.
func (e *env) invite(owner *testutil.Client, org, email, name, role string) *testutil.Client {
	var inv struct{ Link string }
	owner.Must(201, "POST", "/squire/api/orgs/"+org+"/invites", map[string]any{"email": email, "role": role}).JSON(e.t, &inv)
	token := inv.Link[strings.LastIndex(inv.Link, "/")+1:]
	c := e.client()
	c.Must(201, "POST", "/squire/api/auth/signup", map[string]any{"email": email, "password": "another long password", "name": name, "invite_token": token})
	return c
}

func TestSetupSignInAndSignOut(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	var st struct{ Needed bool }
	c.Must(200, "GET", "/squire/api/setup", nil).JSON(t, &st)
	if !st.Needed {
		t.Fatal("setup should be needed on an empty database")
	}
	c.Must(201, "POST", "/squire/api/setup", map[string]any{"email": "alex@skyward.example", "password": "correct horse battery", "name": "Alex M.", "org_name": "Skyward Studio"})
	if r := e.client().Do("POST", "/squire/api/setup", map[string]any{"email": "x@y.example", "password": "correct horse battery", "name": "X", "org_name": "Y"}); r.Status != 409 {
		t.Fatalf("second setup: %d %s", r.Status, r.Body)
	}
	var m me
	c.Must(200, "GET", "/squire/api/me", nil).JSON(t, &m)
	if m.User.Name != "Alex M." || len(m.Orgs) != 1 || m.Orgs[0].Role != "owner" {
		t.Fatalf("unexpected me: %+v", m)
	}
	c.Must(204, "POST", "/squire/api/auth/signout", nil)
	c.Must(401, "GET", "/squire/api/me", nil)

	c2 := e.client()
	if r := c2.Do("POST", "/squire/api/auth/signin", map[string]any{"email": "alex@skyward.example", "password": "wrong password!!"}); r.Code() != "invalid_credentials" {
		t.Fatalf("wrong password: %s", r.Body)
	}
	c2.Must(200, "POST", "/squire/api/auth/signin", map[string]any{"email": "ALEX@skyward.example", "password": "correct horse battery"})
	c2.Must(200, "GET", "/squire/api/me", nil)
}

func TestProductionSetupNeedsToken(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.Platform.DevMode = false; c.Platform.SetupToken = "tok-123" })
	c := e.client()
	body := map[string]any{"email": "alex@skyward.example", "password": "correct horse battery", "name": "Alex M.", "org_name": "Skyward Studio"}
	if r := c.Do("POST", "/squire/api/setup", body); r.Code() != "setup_token_invalid" {
		t.Fatalf("setup without token: %s", r.Body)
	}
	body["setup_token"] = "tok-123"
	c.Must(201, "POST", "/squire/api/setup", body)
}

func TestInviteOnlySignup(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.Platform.OpenSignup = false })
	e.owner()
	r := e.client().Do("POST", "/squire/api/auth/signup", map[string]any{"email": "stranger@elsewhere.example", "password": "correct horse battery", "name": "S"})
	if r.Code() != "invite_required" {
		t.Fatalf("signup without invite: %d %s", r.Status, r.Body)
	}
}

func TestCSRFAndAuthRequired(t *testing.T) {
	e := newEnv(t)
	c, org, _ := e.owner()
	c.NoCSRF = true
	if r := c.Do("POST", "/squire/api/orgs/"+org+"/games", map[string]any{"name": "X"}); r.Code() != "csrf_failed" {
		t.Fatalf("missing CSRF header: %d %s", r.Status, r.Body)
	}
	c.NoCSRF = false
	c.Headers["Origin"] = "https://evil.example"
	if r := c.Do("POST", "/squire/api/orgs/"+org+"/games", map[string]any{"name": "X"}); r.Code() != "csrf_failed" {
		t.Fatalf("foreign origin: %d %s", r.Status, r.Body)
	}
	delete(c.Headers, "Origin")
	anon := e.client()
	anon.Must(401, "GET", "/squire/api/orgs/"+org, nil)
	anon.Must(401, "GET", "/squire/api/orgs", nil)
}

// Cross-org, cross-game and cross-environment access fails closed (M1 check).
func TestScopeIsolation(t *testing.T) {
	e := newEnv(t)
	alex, orgA, gameA := e.owner()
	var otherA game
	alex.Must(201, "POST", "/squire/api/orgs/"+orgA+"/games", map[string]any{"name": "Harbor Tales"}).JSON(t, &otherA)

	bea := e.client()
	bea.Must(201, "POST", "/squire/api/auth/signup", map[string]any{"email": "bea@other.example", "password": "correct horse battery", "name": "Bea"})
	var orgB struct{ ID string }
	bea.Must(201, "POST", "/squire/api/orgs", map[string]any{"name": "Other Studio"}).JSON(t, &orgB)
	var gameB game
	bea.Must(201, "POST", "/squire/api/orgs/"+orgB.ID+"/games", map[string]any{"name": "Night Market"}).JSON(t, &gameB)

	devA, prodA := gameA.env("development"), gameA.env("production")
	var keysProdA []key
	alex.Must(200, "GET", "/squire/api/orgs/"+orgA+"/games/"+gameA.ID+"/envs/"+prodA+"/keys", nil).JSON(t, &keysProdA)

	cases := []struct {
		name   string
		c      *testutil.Client
		method string
		path   string
		body   any
	}{
		{"other org", bea, "GET", "/squire/api/orgs/" + orgA, nil},
		{"other org games", bea, "GET", "/squire/api/orgs/" + orgA + "/games", nil},
		{"other org members", bea, "GET", "/squire/api/orgs/" + orgA + "/members", nil},
		{"other org audit", bea, "GET", "/squire/api/orgs/" + orgA + "/audit", nil},
		{"other org create game", bea, "POST", "/squire/api/orgs/" + orgA + "/games", map[string]any{"name": "X"}},
		{"game of another org under own org", bea, "GET", "/squire/api/orgs/" + orgB.ID + "/games/" + gameA.ID, nil},
		{"own game, env of another org's game", bea, "GET", "/squire/api/orgs/" + orgB.ID + "/games/" + gameB.ID + "/envs/" + devA + "/keys", nil},
		{"env of another game in the same org", alex, "GET", "/squire/api/orgs/" + orgA + "/games/" + otherA.ID + "/envs/" + devA + "/keys", nil},
		{"key of another env", alex, "DELETE", "/squire/api/orgs/" + orgA + "/games/" + gameA.ID + "/envs/" + devA + "/keys/" + keysProdA[0].ID, nil},
		{"other org game under own org, delete", bea, "DELETE", "/squire/api/orgs/" + orgB.ID + "/games/" + gameA.ID, map[string]any{"confirm_name": "Skyward Crew"}},
		{"nonexistent org", alex, "GET", "/squire/api/orgs/org_doesnotexist", nil},
	}
	for _, c := range cases {
		if r := c.c.Do(c.method, c.path, c.body); r.Status != http.StatusNotFound {
			t.Errorf("%s: %s %s = %d, want 404: %s", c.name, c.method, c.path, r.Status, r.Body)
		}
	}
	// The key from Production still exists: the cross-env delete didn't touch it.
	var after []key
	alex.Must(200, "GET", "/squire/api/orgs/"+orgA+"/games/"+gameA.ID+"/envs/"+prodA+"/keys", nil).JSON(t, &after)
	if len(after) != len(keysProdA) {
		t.Fatal("cross-environment delete removed a key")
	}

	// A public key resolves to exactly its own scope.
	var devKeys []key
	alex.Must(200, "GET", "/squire/api/orgs/"+orgA+"/games/"+gameA.ID+"/envs/"+devA+"/keys", nil).JSON(t, &devKeys)
	game := testutil.NewClient(t, e.srv.URL)
	game.Headers["X-Guild-Key"] = devKeys[0].Display
	var ping struct {
		OrgID   string `json:"org_id"`
		GameID  string `json:"game_id"`
		EnvID   string `json:"env_id"`
		EnvKind string `json:"env_kind"`
	}
	game.Must(200, "GET", "/squire/v1/ping", nil).JSON(t, &ping)
	if ping.OrgID != orgA || ping.GameID != gameA.ID || ping.EnvID != devA || ping.EnvKind != "development" {
		t.Fatalf("public key resolved to the wrong scope: %+v", ping)
	}
	game.Headers["X-Guild-Key"] = "pk_dev_doesnotexist"
	if r := game.Do("GET", "/squire/v1/ping", nil); r.Code() != "invalid_key" {
		t.Fatalf("unknown key: %s", r.Body)
	}
}

// Role permissions match console-billing.html (M1 check).
func TestRolePermissions(t *testing.T) {
	e := newEnv(t)
	alex, org, g := e.owner()
	ana := e.invite(alex, org, "ana@skyward.example", "Ana L.", "admin")
	marco := e.invite(alex, org, "marco@skyward.example", "Marco T.", "developer")
	jun := e.invite(alex, org, "jun@skyward.example", "Jun K.", "viewer")
	dev, prod := g.env("development"), g.env("production")
	keys := func(env string) string {
		return "/squire/api/orgs/" + org + "/games/" + g.ID + "/envs/" + env + "/keys"
	}
	gamePath := "/squire/api/orgs/" + org + "/games/" + g.ID

	// Developer: no server keys anywhere, public keys only in Development, no game management.
	marco.Must(403, "POST", keys(dev), map[string]any{"kind": "server", "name": "tools"})
	marco.Must(403, "POST", keys(prod), map[string]any{"kind": "server", "name": "tools"})
	marco.Must(201, "POST", keys(dev), map[string]any{"kind": "public", "name": "QA build"})
	marco.Must(403, "POST", keys(prod), map[string]any{"kind": "public", "name": "QA build"})
	marco.Must(403, "POST", "/squire/api/orgs/"+org+"/games", map[string]any{"name": "New"})
	marco.Must(403, "PATCH", gamePath, map[string]any{"name": "Renamed"})
	marco.Must(403, "POST", "/squire/api/orgs/"+org+"/invites", map[string]any{"email": "x@skyward.example", "role": "viewer"})
	marco.Must(200, "GET", keys(prod), nil)

	// Viewer: read-only.
	jun.Must(200, "GET", gamePath, nil)
	jun.Must(200, "GET", keys(prod), nil)
	jun.Must(200, "GET", "/squire/api/orgs/"+org+"/members", nil)
	jun.Must(403, "POST", keys(dev), map[string]any{"kind": "public", "name": "x"})
	jun.Must(403, "PATCH", gamePath, map[string]any{"name": "Renamed"})
	jun.Must(403, "PATCH", "/squire/api/orgs/"+org+"/games/"+g.ID+"/envs/"+prod, map[string]any{"lantern_tier": "pro"})

	// Admin: server keys in Production, members, but not the Owner.
	var sk key
	ana.Must(201, "POST", keys(prod), map[string]any{"kind": "server", "name": "Game server tools"}).JSON(t, &sk)
	if sk.Secret == nil || !strings.HasPrefix(*sk.Secret, "sk_live_") || strings.Contains(sk.Display, (*sk.Secret)[8:20]) {
		t.Fatalf("server key must be shown once and masked after: %+v", sk)
	}
	var members []struct {
		UserID string `json:"user_id"`
		Role   string `json:"role"`
	}
	ana.Must(200, "GET", "/squire/api/orgs/"+org+"/members", nil).JSON(t, &members)
	var ownerID, junID string
	for _, m := range members {
		switch m.Role {
		case "owner":
			ownerID = m.UserID
		case "viewer":
			junID = m.UserID
		}
	}
	ana.Must(403, "PATCH", "/squire/api/orgs/"+org+"/members/"+ownerID, map[string]any{"role": "viewer"})
	ana.Must(403, "DELETE", "/squire/api/orgs/"+org+"/members/"+ownerID, nil)
	ana.Must(200, "PATCH", "/squire/api/orgs/"+org+"/members/"+junID, map[string]any{"role": "developer"})
	jun.Must(201, "POST", keys(dev), map[string]any{"kind": "public", "name": "now allowed"})

	// Permissions endpoint mirrors the matrix for the UI.
	var perms struct {
		Role    string
		Actions []struct {
			Action      string
			Development bool
			Production  bool
		}
	}
	marco.Must(200, "GET", "/squire/api/orgs/"+org+"/permissions", nil).JSON(t, &perms)
	for _, a := range perms.Actions {
		if a.Action == "publish" && (a.Production || !a.Development) {
			t.Fatalf("developer publish permission wrong: %+v", a)
		}
		if a.Action == "server_keys" && (a.Production || a.Development) {
			t.Fatalf("developer server_keys permission wrong: %+v", a)
		}
	}
}

func TestKeysQuotaAndAudit(t *testing.T) {
	e := newEnv(t)
	alex, org, g := e.owner()
	prod := g.env("production")
	keysPath := "/squire/api/orgs/" + org + "/games/" + g.ID + "/envs/" + prod + "/keys"

	var sk key
	alex.Must(201, "POST", keysPath, map[string]any{"kind": "server", "name": "Game server tools"}).JSON(t, &sk)
	server := testutil.NewClient(t, e.srv.URL)
	server.Headers["Authorization"] = "Bearer " + *sk.Secret
	server.Must(200, "GET", "/squire/v1/ping", nil)

	alex.Must(204, "DELETE", keysPath+"/"+sk.ID, nil)
	if r := server.Do("GET", "/squire/v1/ping", nil); r.Code() != "invalid_key" {
		t.Fatalf("revoked key still works: %d %s", r.Status, r.Body)
	}

	// Request quota: 3 per month for this org. The server ping above used one,
	// so two more pass and the next is refused.
	var pks []key
	alex.Must(200, "GET", keysPath, nil).JSON(t, &pks)
	if err := e.q.SetOrgLimit(context.Background(), dbq.SetOrgLimitParams{OrgID: org, Metric: "requests", Lim: 3}); err != nil {
		t.Fatal(err)
	}
	e.app.Meter.Invalidate(org)
	client := testutil.NewClient(t, e.srv.URL)
	client.Headers["X-Guild-Key"] = pks[0].Display
	client.Must(200, "GET", "/squire/v1/ping", nil)
	client.Must(200, "GET", "/squire/v1/ping", nil)
	if r := client.Do("GET", "/squire/v1/ping", nil); r.Status != 429 || r.Code() != "quota_exceeded" {
		t.Fatalf("over quota: %d %s", r.Status, r.Body)
	}
	if err := e.app.Meter.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	var usage struct {
		Days []struct {
			Metric string
			Value  int64
		}
	}
	alex.Must(200, "GET", "/squire/api/orgs/"+org+"/games/"+g.ID+"/envs/"+prod+"/usage", nil).JSON(t, &usage)
	var requests int64
	for _, d := range usage.Days {
		if d.Metric == "requests" {
			requests += d.Value
		}
	}
	if requests != 3 { // server ping + 2 allowed pings
		t.Fatalf("metered requests = %d, want 3", requests)
	}

	// Every change is in the audit log, without secrets.
	var page struct {
		Entries []struct {
			Action string
			After  map[string]any
		}
	}
	r := alex.Must(200, "GET", "/squire/api/orgs/"+org+"/audit", nil)
	r.JSON(t, &page)
	seen := map[string]bool{}
	for _, en := range page.Entries {
		seen[en.Action] = true
	}
	for _, want := range []string{"org.create", "game.create", "api_key.create", "api_key.revoke"} {
		if !seen[want] {
			t.Errorf("audit is missing %s", want)
		}
	}
	if strings.Contains(string(r.Body), *sk.Secret) {
		t.Fatal("server key secret leaked into the audit log")
	}
}

func TestDeleteGameNeedsTypedName(t *testing.T) {
	e := newEnv(t)
	alex, org, g := e.owner()
	path := "/squire/api/orgs/" + org + "/games/" + g.ID
	if r := alex.Do("DELETE", path, map[string]any{"confirm_name": "skyward"}); r.Code() != "confirmation_mismatch" {
		t.Fatalf("wrong name: %d %s", r.Status, r.Body)
	}
	alex.Must(204, "DELETE", path, map[string]any{"confirm_name": "Skyward Crew"})
	alex.Must(404, "GET", path, nil)
}

func TestRetentionTierRules(t *testing.T) {
	e := newEnv(t)
	alex, org, g := e.owner()
	base := "/squire/api/orgs/" + org + "/games/" + g.ID + "/envs/"
	if r := alex.Do("PATCH", base+g.env("development"), map[string]any{"lantern_tier": "pro"}); r.Code() != "development_is_free" {
		t.Fatalf("dev tier: %s", r.Body)
	}
	alex.Must(200, "PATCH", base+g.env("production"), map[string]any{"lantern_tier": "pro"})
}

func TestHealthIsObservedOnly(t *testing.T) {
	e := newEnv(t)
	alex, org, g := e.owner()
	path := "/squire/api/orgs/" + org + "/games/" + g.ID + "/envs/" + g.env("production") + "/health"
	var comps []struct {
		Component string
		Status    string
		CheckedAt *time.Time `json:"checked_at"`
	}
	alex.Must(200, "GET", path, nil).JSON(t, &comps)
	for _, c := range comps {
		if c.Status != "unknown" || c.CheckedAt != nil {
			t.Fatalf("before any probe, %s must be unknown: %+v", c.Component, c)
		}
	}
	e.app.Probes.RunOnce(context.Background())
	alex.Must(200, "GET", path, nil).JSON(t, &comps)
	status := map[string]string{}
	for _, c := range comps {
		status[c.Component] = c.Status
	}
	if status["squire.postgres"] != "healthy" || status["lantern.clickhouse"] != "unknown" {
		t.Fatalf("after one probe: %v", status)
	}
}

func TestRetentionJobsDeleteExpiredRows(t *testing.T) {
	e := newEnv(t)
	_, org, _ := e.owner()
	ctx := context.Background()
	pool := e.app.pool
	old := time.Now().AddDate(-1, 0, -2)
	if _, err := pool.Exec(ctx, `INSERT INTO core.audit_log (at, org_id, actor_type, actor_id, action) VALUES ($1, $2, 'system', 'system', 'old.entry')`, old, org); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO core.probe_results (component, at, ok, latency_ms) VALUES ('squire.postgres', $1, true, 1)`, time.Now().AddDate(0, 0, -31)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO core.usage_daily (org_id, game_id, env_id, day, metric, value) VALUES ($1, 'g', 'e', $2, 'requests', 1)`, org, time.Now().AddDate(0, 0, -400)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE core.sessions SET expires_at = now() - interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	for _, j := range e.app.Platform.RetentionJobs() {
		if !e.app.Jobs.RunNow(ctx, j) {
			t.Fatalf("job %s didn't run", j.Name)
		}
	}
	for _, c := range []struct{ name, sql string }{
		{"audit older than 1 year", `SELECT count(*) FROM core.audit_log WHERE action = 'old.entry'`},
		{"probe results older than 30 days", `SELECT count(*) FROM core.probe_results WHERE at < now() - interval '30 days'`},
		{"usage older than 13 months", `SELECT count(*) FROM core.usage_daily WHERE day < now() - interval '395 days'`},
		{"expired sessions", `SELECT count(*) FROM core.sessions`},
	} {
		var n int
		if err := pool.QueryRow(ctx, c.sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s: %d rows left", c.name, n)
		}
	}
	// Recent audit rows stay.
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM core.audit_log WHERE action = 'game.create'`).Scan(&n)
	if n != 1 {
		t.Fatal("retention deleted a recent audit row")
	}
}
