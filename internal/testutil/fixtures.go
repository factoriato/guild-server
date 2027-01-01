package testutil

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/factoriato/guild-server/internal/auth"
	"github.com/factoriato/guild-server/internal/chx"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/ids"
	"github.com/factoriato/guild-server/internal/objstore"
	"github.com/factoriato/guild-server/internal/tokens"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ClickHouse creates a fresh database with Lantern's migrations (no tiered
// storage policy) and drops it afterwards. Returns the connection and name.
//
//	GUILD_TEST_CLICKHOUSE_URL=clickhouse://default:test@localhost:59000/default
func ClickHouse(t testing.TB) (driver.Conn, string) {
	t.Helper()
	dsn := need(t, "GUILD_TEST_CLICKHOUSE_URL")
	ctx := context.Background()
	conn, err := chx.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := "lantern_test_" + ids.Random(10)
	if err := chx.Migrate(ctx, conn, name, "", Logger()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name)
		conn.Close()
	})
	return conn, name
}

// ObjectStore returns a client for the test S3 endpoint with Guild's buckets.
//
//	GUILD_TEST_S3_ENDPOINT=http://localhost:58333 GUILD_TEST_S3_ACCESS_KEY=… GUILD_TEST_S3_SECRET_KEY=…
func ObjectStore(t testing.TB) (*objstore.Store, objstore.Config) {
	t.Helper()
	cfg := objstore.Config{Endpoint: need(t, "GUILD_TEST_S3_ENDPOINT"), Region: "us-east-1",
		AccessKey: need(t, "GUILD_TEST_S3_ACCESS_KEY"), SecretKey: need(t, "GUILD_TEST_S3_SECRET_KEY")}
	st, err := objstore.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureBuckets(context.Background(), objstore.BucketCrashes, objstore.BucketExports); err != nil {
		t.Fatal(err)
	}
	return st, cfg
}

// Tenant is an org with one game (Development + Production), a public key
// per environment and helpers to make members and players.
type Tenant struct {
	t      testing.TB
	Q      *dbq.Queries
	Org    string
	Game   string
	Dev    string
	Prod   string
	Keys   map[string]string // env ID → public key
	Signer *tokens.Store
}

// NewTenant inserts the rows directly (services under test don't need Squire).
func NewTenant(t testing.TB, pool *pgxpool.Pool, masterKey string) *Tenant {
	t.Helper()
	ctx := context.Background()
	q := dbq.New(pool)
	tn := &Tenant{t: t, Q: q, Org: ids.New("org"), Game: ids.New("gam"), Dev: ids.New("env"), Prod: ids.New("env"), Keys: map[string]string{}}
	must(t, func() error {
		_, err := q.CreateOrg(ctx, dbq.CreateOrgParams{ID: tn.Org, Name: "Skyward Studio"})
		return err
	})
	must(t, func() error {
		_, err := q.CreateGame(ctx, dbq.CreateGameParams{ID: tn.Game, OrgID: tn.Org, Name: "Skyward Crew", ProjectID: ids.ProjectID("Skyward Crew")})
		return err
	})
	for env, kind := range map[string]string{tn.Dev: "development", tn.Prod: "production"} {
		tier := "free"
		if kind == "production" {
			tier = "starter"
		}
		must(t, func() error {
			_, err := q.CreateEnvironment(ctx, dbq.CreateEnvironmentParams{ID: env, OrgID: tn.Org, GameID: tn.Game, Kind: kind, LanternTier: tier})
			return err
		})
		pk := "pk_test_" + ids.Token(24)
		must(t, func() error {
			_, err := q.CreateAPIKey(ctx, dbq.CreateAPIKeyParams{ID: ids.New("key"), OrgID: tn.Org, GameID: tn.Game, EnvID: env, Kind: "public", Name: "Default", PublicValue: &pk, Display: pk, CreatedBy: "usr_test"})
			return err
		})
		tn.Keys[env] = pk
	}
	signer, err := tokens.NewSigner(q, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	must(t, func() error { return signer.Init(ctx) })
	tn.Signer = signer
	return tn
}

func must(t testing.TB, fn func() error) {
	t.Helper()
	if err := fn(); err != nil {
		t.Fatal(err)
	}
}

// Member creates a user with role in the org and returns a console client
// with a live session and CSRF cookie for base.
func (tn *Tenant) Member(base, role string) *Client {
	t := tn.t
	ctx := context.Background()
	uid := ids.New("usr")
	must(t, func() error {
		_, err := tn.Q.CreateUser(ctx, dbq.CreateUserParams{ID: uid, Email: uid + "@skyward.example", Name: "Member " + role, PasswordHash: "x"})
		return err
	})
	must(t, func() error { return tn.Q.AddMember(ctx, dbq.AddMemberParams{OrgID: tn.Org, UserID: uid, Role: role}) })
	token := ids.Token(43)
	must(t, func() error {
		return tn.Q.CreateSession(ctx, dbq.CreateSessionParams{TokenHash: auth.HashToken(token), UserID: uid, ExpiresAt: time.Now().Add(time.Hour)})
	})
	c := NewClient(t, base)
	u, _ := url.Parse(base)
	csrf := ids.Token(32)
	c.HTTP.Jar.SetCookies(u, []*http.Cookie{{Name: "guild_session", Value: token, Path: "/"}, {Name: "guild_csrf", Value: csrf, Path: "/"}})
	return c
}

// Player creates a player in env and returns a game client with the public
// key and a signed access token.
func (tn *Tenant) Player(base, env string) (*Client, string) {
	t := tn.t
	ctx := context.Background()
	pid := ids.Player()
	must(t, func() error {
		_, err := tn.Q.CreatePlayer(ctx, dbq.CreatePlayerParams{OrgID: tn.Org, GameID: tn.Game, EnvID: env, ID: pid})
		return err
	})
	now := time.Now()
	tok, err := tn.Signer.Sign(tokens.Claims{Sub: pid, Org: tn.Org, Game: tn.Game, Env: env, Aud: tokens.AudPlayer, Iat: now.Unix(), Exp: now.Add(15 * time.Minute).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(t, base)
	c.Headers["X-Guild-Key"] = tn.Keys[env]
	c.Headers["Authorization"] = "Bearer " + tok
	return c, pid
}

// API returns a console path for env, e.g. tn.API("lantern", env, "/overview").
func (tn *Tenant) API(service, env, suffix string) string {
	return "/" + service + "/api/orgs/" + tn.Org + "/games/" + tn.Game + "/envs/" + env + suffix
}

// Kind returns "development" or "production" for an env ID.
func (tn *Tenant) Kind(env string) string {
	if env == tn.Dev {
		return "development"
	}
	return "production"
}

var _ = strings.TrimSpace
