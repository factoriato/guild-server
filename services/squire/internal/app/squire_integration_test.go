//go:build integration

package app

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/testutil"
	"github.com/factoriato/guild-server/internal/tokens"
	"github.com/factoriato/guild-server/services/squire/internal/platform"
)

// world is an owner with a game, keys for both environments and helpers.
type world struct {
	*env
	owner *testutil.Client
	org   string
	game  game
	pk    map[string]string // env kind → public key
}

func newWorld(t *testing.T) *world {
	e := newEnv(t)
	c, org, g := e.owner()
	w := &world{env: e, owner: c, org: org, game: g, pk: map[string]string{}}
	for _, kind := range []string{"development", "production"} {
		var ks []key
		c.Must(200, "GET", w.api(kind, "/keys"), nil).JSON(t, &ks)
		w.pk[kind] = ks[0].Display
	}
	return w
}

func (w *world) api(kind, suffix string) string {
	return "/squire/api/orgs/" + w.org + "/games/" + w.game.ID + "/envs/" + w.game.env(kind) + suffix
}

type tokensResp struct {
	PlayerID     string `json:"player_id"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	Created      bool   `json:"created"`
}

// player signs in anonymously and returns a client that sends the key and token.
func (w *world) player(kind string) (*testutil.Client, tokensResp) {
	c := testutil.NewClient(w.t, w.srv.URL)
	c.Headers["X-Guild-Key"] = w.pk[kind]
	var tk tokensResp
	c.Must(200, "POST", "/squire/v1/auth/anonymous", map[string]any{"platform": "windows", "app_version": "1.4.1"}).JSON(w.t, &tk)
	c.Headers["Authorization"] = "Bearer " + tk.AccessToken
	return c, tk
}

func (w *world) serverKey(kind string) *testutil.Client {
	var sk key
	w.owner.Must(201, "POST", w.api(kind, "/keys"), map[string]any{"kind": "server", "name": "game server"}).JSON(w.t, &sk)
	c := testutil.NewClient(w.t, w.srv.URL)
	c.Headers["Authorization"] = "Bearer " + *sk.Secret
	return c
}

func (w *world) enable(module string) {
	w.owner.Must(200, "PUT", "/squire/api/orgs/"+w.org+"/games/"+w.game.ID+"/modules/"+module, map[string]any{"enabled": true})
}

func TestPlayerAuth(t *testing.T) {
	w := newWorld(t)
	c := testutil.NewClient(t, w.srv.URL)
	c.Headers["X-Guild-Key"] = w.pk["development"]

	var a, b tokensResp
	c.Must(200, "POST", "/squire/v1/auth/device", map[string]any{"device_id": "device-0001-skyward"}).JSON(t, &a)
	c.Must(200, "POST", "/squire/v1/auth/device", map[string]any{"device_id": "device-0001-skyward"}).JSON(t, &b)
	if !a.Created || b.Created || a.PlayerID != b.PlayerID || !strings.HasPrefix(a.PlayerID, "p_") || len(a.PlayerID) != 10 {
		t.Fatalf("device sign-in: %+v / %+v", a, b)
	}

	// Refresh rotates; reusing the old token revokes the family.
	var r1 tokensResp
	c.Must(200, "POST", "/squire/v1/auth/refresh", map[string]any{"refresh_token": a.RefreshToken}).JSON(t, &r1)
	if r1.RefreshToken == a.RefreshToken || r1.PlayerID != a.PlayerID {
		t.Fatal("refresh must rotate the token")
	}
	if r := c.Do("POST", "/squire/v1/auth/refresh", map[string]any{"refresh_token": a.RefreshToken}); r.Code() != "refresh_reused" {
		t.Fatalf("reuse: %d %s", r.Status, r.Body)
	}
	if r := c.Do("POST", "/squire/v1/auth/refresh", map[string]any{"refresh_token": r1.RefreshToken}); r.Code() != "invalid_refresh_token" {
		t.Fatalf("family must be revoked after reuse: %s", r.Body)
	}

	// Sign-out revokes.
	c.Must(204, "POST", "/squire/v1/auth/signout", map[string]any{"refresh_token": b.RefreshToken})
	if r := c.Do("POST", "/squire/v1/auth/refresh", map[string]any{"refresh_token": b.RefreshToken}); r.Status != 401 {
		t.Fatalf("signed-out refresh: %d", r.Status)
	}

	// A refresh token from Development doesn't work with the Production key.
	var d tokensResp
	c.Must(200, "POST", "/squire/v1/auth/anonymous", map[string]any{}).JSON(t, &d)
	prod := testutil.NewClient(t, w.srv.URL)
	prod.Headers["X-Guild-Key"] = w.pk["production"]
	prod.Must(401, "POST", "/squire/v1/auth/refresh", map[string]any{"refresh_token": d.RefreshToken})
	// An access token from Development is rejected with the Production key.
	prod.Headers["Authorization"] = "Bearer " + d.AccessToken
	if r := prod.Do("GET", "/squire/v1/players/me", nil); r.Code() != "scope_mismatch" {
		t.Fatalf("cross-env token: %d %s", r.Status, r.Body)
	}
	// No token at all.
	delete(prod.Headers, "Authorization")
	if r := prod.Do("GET", "/squire/v1/players/me", nil); r.Code() != "player_token_required" {
		t.Fatalf("no token: %s", r.Body)
	}
	// A forged token (other key) is invalid.
	prod.Headers["Authorization"] = "Bearer eyJhbGciOiJFZERTQSIsImtpZCI6IngifQ.e30.AAAA"
	if r := prod.Do("GET", "/squire/v1/players/me", nil); r.Code() != "invalid_token" {
		t.Fatalf("forged: %s", r.Body)
	}

	// Link a custom ID; a second player can't take it.
	p1, _ := w.player("development")
	p1.Must(200, "POST", "/squire/v1/auth/link", map[string]any{"custom_id": "steam:7656119"})
	p2, _ := w.player("development")
	if r := p2.Do("POST", "/squire/v1/auth/link", map[string]any{"custom_id": "steam:7656119"}); r.Code() != "custom_id_taken" {
		t.Fatalf("custom id taken: %s", r.Body)
	}
	// Custom sign-in needs a server key, and finds the linked player.
	if r := c.Do("POST", "/squire/v1/server/auth/custom", map[string]any{"custom_id": "steam:7656119"}); r.Status != 401 && r.Code() != "server_key_required" {
		t.Fatalf("custom sign-in with a public key: %d %s", r.Status, r.Body)
	}
	srv := w.serverKey("development")
	var cs tokensResp
	srv.Must(200, "POST", "/squire/v1/server/auth/custom", map[string]any{"custom_id": "steam:7656119"}).JSON(t, &cs)
	var me struct{ ID string }
	p1.Must(200, "GET", "/squire/v1/players/me", nil).JSON(t, &me)
	if cs.Created || cs.PlayerID != me.ID {
		t.Fatalf("custom sign-in found %s, want %s", cs.PlayerID, me.ID)
	}

	// Ban blocks calls and refresh; unban restores.
	p3, t3 := w.player("development")
	w.owner.Must(200, "POST", w.api("development", "/players/"+t3.PlayerID+"/ban"), map[string]any{"reason": "cheating"})
	if r := p3.Do("GET", "/squire/v1/players/me", nil); r.Code() != "player_banned" {
		t.Fatalf("banned player: %s", r.Body)
	}
	if r := c.Do("POST", "/squire/v1/auth/refresh", map[string]any{"refresh_token": t3.RefreshToken}); r.Status != 401 && r.Status != 403 {
		t.Fatalf("banned refresh: %d", r.Status)
	}
	w.owner.Must(200, "POST", w.api("development", "/players/"+t3.PlayerID+"/unban"), nil)
	p3.Must(200, "GET", "/squire/v1/players/me", nil)

	// JWKS verifies issued tokens.
	if _, err := tokens.Verify(context.Background(), d.AccessToken, tokens.AudPlayer, w.app.Platform.Signer().PublicKey, time.Now()); err != nil {
		t.Fatalf("issued token doesn't verify: %v", err)
	}
	var jwks struct{ Keys []tokens.JWK }
	testutil.NewClient(t, w.srv.URL).Must(200, "GET", "/squire/.well-known/jwks.json", nil).JSON(t, &jwks)
	if len(jwks.Keys) != 1 || jwks.Keys[0].Crv != "Ed25519" {
		t.Fatalf("jwks: %+v", jwks)
	}
}

func TestStorageLimitsAndVersions(t *testing.T) {
	w := newWorld(t)
	p, _ := w.player("development")
	p.Must(200, "PUT", "/squire/v1/players/me/storage/save.slot1", map[string]any{"value": map[string]any{"level": 3, "coins": 120}})
	var it struct {
		Value   map[string]any
		Version int64
	}
	p.Must(200, "GET", "/squire/v1/players/me/storage/save.slot1", nil).JSON(t, &it)
	if it.Version != 1 || it.Value["level"].(float64) != 3 {
		t.Fatalf("read back: %+v", it)
	}
	// Optimistic versioning.
	p.Headers["If-Match"] = "1"
	p.Must(200, "PUT", "/squire/v1/players/me/storage/save.slot1", map[string]any{"value": map[string]any{"level": 4}})
	r := p.Do("PUT", "/squire/v1/players/me/storage/save.slot1", map[string]any{"value": map[string]any{"level": 5}})
	if r.Code() != "version_conflict" || !strings.Contains(string(r.Body), `"current_version":2`) {
		t.Fatalf("stale If-Match: %d %s", r.Status, r.Body)
	}
	delete(p.Headers, "If-Match")
	p.Headers["If-None-Match"] = "*"
	if r := p.Do("PUT", "/squire/v1/players/me/storage/save.slot1", map[string]any{"value": 1}); r.Code() != "version_conflict" {
		t.Fatalf("If-None-Match on existing key: %s", r.Body)
	}
	delete(p.Headers, "If-None-Match")
	if r := p.Do("PUT", "/squire/v1/players/me/storage/Bad Key", map[string]any{"value": 1}); r.Status != 400 {
		t.Fatalf("bad key: %d", r.Status)
	}

	// 256 KB per key.
	big := strings.Repeat("a", 256*1024)
	if r := p.Do("PUT", "/squire/v1/players/me/storage/too.big", map[string]any{"value": big}); r.Code() != "value_too_large" || r.Status != 413 {
		t.Fatalf("oversized value: %d %s", r.Status, r.Body)
	}
	// 1 MB per player: four keys of ~250 KB fit, the fifth doesn't.
	chunk := strings.Repeat("b", 250*1024)
	for i := range 4 {
		p.Must(200, "PUT", fmt.Sprintf("/squire/v1/players/me/storage/chunk.%d", i), map[string]any{"value": chunk})
	}
	if r := p.Do("PUT", "/squire/v1/players/me/storage/chunk.4", map[string]any{"value": chunk}); r.Code() != "player_quota_exceeded" || r.Status != 413 {
		t.Fatalf("player quota: %d %s", r.Status, r.Body)
	}
	// Deleting frees space.
	p.Must(204, "DELETE", "/squire/v1/players/me/storage/chunk.0", nil)
	p.Must(200, "PUT", "/squire/v1/players/me/storage/chunk.4", map[string]any{"value": chunk})
	var list []struct{ Key string }
	p.Must(200, "GET", "/squire/v1/players/me/storage", nil).JSON(t, &list)
	if len(list) != 5 {
		t.Fatalf("keys: %+v", list)
	}
	// Profile data counts toward the same 1 MB.
	if r := p.Do("PATCH", "/squire/v1/players/me", map[string]any{"data": map[string]any{"bio": chunk}}); r.Code() != "player_quota_exceeded" {
		t.Fatalf("profile over quota: %s", r.Body)
	}
	p.Must(200, "PATCH", "/squire/v1/players/me", map[string]any{"display_name": "Captain Ana"})

	// Another player can't read this player's storage: each sees their own.
	other, _ := w.player("development")
	other.Must(404, "GET", "/squire/v1/players/me/storage/save.slot1", nil)

	// Global storage: console and server keys write, clients read.
	w.owner.Must(200, "PUT", w.api("development", "/global/shop.week"), map[string]any{"value": map[string]any{"week": 52}})
	p.Must(200, "GET", "/squire/v1/global/shop.week", nil)
	w.serverKey("development").Must(200, "PUT", "/squire/v1/server/global/events.winter", map[string]any{"value": true})
	if r := p.Do("PUT", "/squire/v1/server/global/events.winter", map[string]any{"value": false}); r.Status == 200 {
		t.Fatal("a game client must not write global storage")
	}
	// Production key can't see Development's global data.
	prodClient := testutil.NewClient(t, w.srv.URL)
	prodClient.Headers["X-Guild-Key"] = w.pk["production"]
	prodClient.Must(404, "GET", "/squire/v1/global/shop.week", nil)
	// Viewer can't write global storage from the console.
	jun := w.invite(w.owner, w.org, "jun@skyward.example", "Jun K.", "viewer")
	jun.Must(403, "PUT", w.api("development", "/global/x"), map[string]any{"value": 1})
}

func TestRemoteConfigFlow(t *testing.T) {
	w := newWorld(t)
	marco := w.invite(w.owner, w.org, "marco@skyward.example", "Marco T.", "developer")
	prodCfg := func(s string) string { return w.api("production", "/config"+s) }

	// Developer can draft in Production but not publish.
	marco.Must(200, "PUT", prodCfg("/draft/keys/enemy_spawn_rate"), map[string]any{"type": "float", "value": 1.0})
	marco.Must(200, "PUT", prodCfg("/draft/keys/cabin_chaos_level"), map[string]any{"type": "int", "value": 3})
	if r := marco.Do("PUT", prodCfg("/draft/keys/cabin_chaos_level"), map[string]any{"type": "int", "value": "three"}); r.Code() != "type_mismatch" {
		t.Fatalf("type check: %s", r.Body)
	}
	marco.Must(403, "POST", prodCfg("/publish"), map[string]any{"message": "x", "base_version": 0})
	var st struct {
		LiveVersion int `json:"live_version"`
		Draft       struct {
			BaseVersion int  `json:"base_version"`
			Stale       bool `json:"stale"`
			Changes     []struct{ Key, Op string }
		}
	}
	w.owner.Must(200, "POST", prodCfg("/publish"), map[string]any{"message": "Initial tuning", "base_version": 0}).JSON(t, &st)
	if st.LiveVersion != 1 {
		t.Fatalf("live version %d", st.LiveVersion)
	}

	// Client fetch with ETag and 304.
	client := testutil.NewClient(t, w.srv.URL)
	client.Headers["X-Guild-Key"] = w.pk["production"]
	r := client.Must(200, "GET", "/squire/v1/config", nil)
	var cfg struct {
		Version int
		Values  map[string]any
	}
	r.JSON(t, &cfg)
	if cfg.Version != 1 || cfg.Values["cabin_chaos_level"].(float64) != 3 || r.Header.Get("Cache-Control") != "private, max-age=60" {
		t.Fatalf("client config: %+v %v", cfg, r.Header)
	}
	client.Headers["If-None-Match"] = r.Header.Get("ETag")
	client.Must(304, "GET", "/squire/v1/config", nil)
	// Development is separate.
	dev := testutil.NewClient(t, w.srv.URL)
	dev.Headers["X-Guild-Key"] = w.pk["development"]
	cfg.Values = nil // JSON decoding merges into an existing map
	dev.Must(200, "GET", "/squire/v1/config", nil).JSON(t, &cfg)
	if cfg.Version != 0 || len(cfg.Values) != 0 {
		t.Fatalf("development must not see production config: %+v", cfg)
	}

	// Draft v2: change one key, add one, remove one.
	marco.Must(200, "PUT", prodCfg("/draft/keys/enemy_spawn_rate"), map[string]any{"type": "float", "value": 1.15})
	marco.Must(200, "PUT", prodCfg("/draft/keys/winter_event_enabled"), map[string]any{"type": "bool", "value": true})
	marco.Must(200, "DELETE", prodCfg("/draft/keys/cabin_chaos_level"), nil).JSON(t, &st)
	if len(st.Draft.Changes) != 3 || st.Draft.BaseVersion != 1 {
		t.Fatalf("draft: %+v", st.Draft)
	}
	var diff struct {
		Entries []struct{ Key, Change string }
	}
	w.owner.Must(200, "GET", prodCfg("/diff?from=live&to=draft"), nil).JSON(t, &diff)
	if len(diff.Entries) != 3 {
		t.Fatalf("diff: %+v", diff)
	}

	// Someone rolls back meanwhile: the draft is stale and publishing is refused.
	w.owner.Must(200, "POST", prodCfg("/rollback"), map[string]any{"version": 1}).JSON(t, &st)
	if st.LiveVersion != 2 || !st.Draft.Stale {
		t.Fatalf("after rollback: %+v", st)
	}
	if r := w.owner.Do("POST", prodCfg("/publish"), map[string]any{"message": "Holiday tuning", "base_version": 2}); r.Code() != "draft_stale" {
		t.Fatalf("stale publish: %s", r.Body)
	}
	w.owner.Must(200, "POST", prodCfg("/draft/rebase"), nil).JSON(t, &st)
	if st.Draft.Stale || st.Draft.BaseVersion != 2 {
		t.Fatalf("after rebase: %+v", st.Draft)
	}
	w.owner.Must(200, "POST", prodCfg("/publish"), map[string]any{"message": "Holiday tuning", "base_version": 2}).JSON(t, &st)
	client.Headers["If-None-Match"] = ""
	cfg.Values = nil
	client.Must(200, "GET", "/squire/v1/config", nil).JSON(t, &cfg)
	if cfg.Version != 3 || cfg.Values["enemy_spawn_rate"].(float64) != 1.15 || cfg.Values["cabin_chaos_level"] != nil || cfg.Values["winter_event_enabled"] != true {
		t.Fatalf("v3: %+v", cfg)
	}
	var versions []struct {
		Version int
		Source  string
	}
	w.owner.Must(200, "GET", prodCfg("/versions"), nil).JSON(t, &versions)
	if len(versions) != 3 || versions[1].Source != "rollback" {
		t.Fatalf("history: %+v", versions)
	}
	// Viewer can read but not draft.
	jun := w.invite(w.owner, w.org, "jun@skyward.example", "Jun K.", "viewer")
	jun.Must(200, "GET", prodCfg(""), nil)
	jun.Must(403, "PUT", prodCfg("/draft/keys/x"), map[string]any{"type": "int", "value": 1})
	// Cross-org: another org can't read this config.
	bea := w.client()
	bea.Must(201, "POST", "/squire/api/auth/signup", map[string]any{"email": "bea@other.example", "password": "correct horse battery", "name": "Bea"})
	bea.Must(404, "GET", prodCfg(""), nil)
}

func TestLeaderboards(t *testing.T) {
	w := newWorld(t)
	boards := w.api("development", "/leaderboards")
	w.owner.Must(201, "POST", boards, map[string]any{"id": "distance", "name": "Distance", "min_score": 0, "max_score": 100000})
	p1, t1 := w.player("development")
	if r := p1.Do("POST", "/squire/v1/leaderboards/distance/scores", map[string]any{"score": 10}); r.Code() != "module_disabled" {
		t.Fatalf("disabled module: %s", r.Body)
	}
	marco := w.invite(w.owner, w.org, "marco@skyward.example", "Marco T.", "developer")
	marco.Must(403, "PUT", "/squire/api/orgs/"+w.org+"/games/"+w.game.ID+"/modules/leaderboards", map[string]any{"enabled": true})
	w.enable("leaderboards")

	var res struct {
		Score    int64
		Rank     int64
		Improved bool
	}
	p1.Must(200, "POST", "/squire/v1/leaderboards/distance/scores", map[string]any{"score": 500}).JSON(t, &res)
	p1.Must(200, "POST", "/squire/v1/leaderboards/distance/scores", map[string]any{"score": 300}).JSON(t, &res)
	if res.Score != 500 || res.Improved {
		t.Fatalf("best operator kept %d (improved=%v)", res.Score, res.Improved)
	}
	if r := p1.Do("POST", "/squire/v1/leaderboards/distance/scores", map[string]any{"score": 200000}); r.Code() != "score_out_of_range" {
		t.Fatalf("range: %s", r.Body)
	}
	if r := p1.Do("POST", "/squire/v1/leaderboards/distance/scores", map[string]any{"score": 1, "metadata": map[string]any{"x": strings.Repeat("m", 2000)}}); r.Code() != "metadata_too_large" {
		t.Fatalf("metadata: %s", r.Body)
	}
	for i := range 6 {
		pi, _ := w.player("development")
		pi.Must(200, "POST", "/squire/v1/leaderboards/distance/scores", map[string]any{"score": 100 * (i + 1)})
	}
	var top struct {
		Total   int64
		Entries []struct {
			Rank     int64
			PlayerID string `json:"player_id"`
			Score    int64
		}
	}
	p1.Must(200, "GET", "/squire/v1/leaderboards/distance/top?limit=3", nil).JSON(t, &top)
	if top.Total != 7 || len(top.Entries) != 3 || top.Entries[0].Score != 600 || top.Entries[1].Score != 500 || top.Entries[1].Rank != 2 {
		t.Fatalf("top: %+v", top)
	}
	p1.Must(200, "GET", "/squire/v1/leaderboards/distance/around?radius=1", nil).JSON(t, &top)
	if len(top.Entries) != 3 {
		t.Fatalf("around: %+v", top)
	}
	found := false
	for _, e := range top.Entries {
		found = found || e.PlayerID == t1.PlayerID
	}
	if !found {
		t.Fatal("around must include the player")
	}

	// server_only boards refuse client submissions, accept server keys.
	w.owner.Must(201, "POST", boards, map[string]any{"id": "ranked", "name": "Ranked", "validation": "server_only"})
	if r := p1.Do("POST", "/squire/v1/leaderboards/ranked/scores", map[string]any{"score": 1}); r.Code() != "server_only_board" {
		t.Fatalf("server_only: %s", r.Body)
	}
	w.serverKey("development").Must(200, "POST", "/squire/v1/server/leaderboards/ranked/scores", map[string]any{"player_id": t1.PlayerID, "score": 42})

	// Weekly reset uses ISO week periods.
	w.owner.Must(201, "POST", boards, map[string]any{"id": "weekly", "name": "Weekly", "reset": "weekly"})
	p1.Must(200, "POST", "/squire/v1/leaderboards/weekly/scores", map[string]any{"score": 1})
	var page struct{ Period string }
	w.owner.Must(200, "GET", boards+"/weekly/entries", nil).JSON(t, &page)
	if page.Period != platform.Period("weekly", time.Now()) || !strings.Contains(page.Period, "-W") {
		t.Fatalf("period: %s", page.Period)
	}
	// Production doesn't see Development's boards.
	pp, _ := w.player("production")
	pp.Must(404, "GET", "/squire/v1/leaderboards/distance/top", nil)
	// Console removes an entry; deletion needs the typed ID.
	w.owner.Must(204, "DELETE", boards+"/distance/entries/"+t1.PlayerID, nil)
	if r := w.owner.Do("DELETE", boards+"/distance", map[string]any{"confirm": "dist"}); r.Code() != "confirmation_mismatch" {
		t.Fatalf("confirm: %s", r.Body)
	}
	w.owner.Must(204, "DELETE", boards+"/distance", map[string]any{"confirm": "distance"})
}

func TestCoopSessions(t *testing.T) {
	w := newWorld(t)
	host, th := w.player("development")
	guest, tg := w.player("development")
	if r := host.Do("POST", "/squire/v1/coop/lobbies", map[string]any{}); r.Code() != "module_disabled" {
		t.Fatalf("disabled: %s", r.Body)
	}
	w.enable("coop_sessions")

	type lobby struct {
		ID           string
		Code         string
		State        string
		HostPlayerID string `json:"host_player_id"`
		Members      []struct {
			PlayerID string `json:"player_id"`
			Slot     int
		}
		Relay *struct {
			Token string
			Slot  int
			Host  string
			Port  int
		}
	}
	var l lobby
	host.Must(201, "POST", "/squire/v1/coop/lobbies", map[string]any{"max_players": 2}).JSON(t, &l)
	if len(l.Code) != 6 || strings.ContainsAny(l.Code, "0O1I") || l.HostPlayerID != th.PlayerID {
		t.Fatalf("lobby: %+v", l)
	}
	guest.Must(404, "GET", "/squire/v1/coop/lobbies/"+l.ID, nil) // not a member yet
	if r := guest.Do("POST", "/squire/v1/coop/join", map[string]any{"code": "ZZZZZZ"}); r.Code() != "lobby_not_found" {
		t.Fatalf("bad code: %s", r.Body)
	}
	guest.Must(200, "POST", "/squire/v1/coop/join", map[string]any{"code": strings.ToLower(l.Code)}).JSON(t, &l)
	if len(l.Members) != 2 || l.Members[1].Slot != 1 {
		t.Fatalf("after join: %+v", l)
	}
	third, _ := w.player("development")
	if r := third.Do("POST", "/squire/v1/coop/join", map[string]any{"code": l.Code}); r.Code() != "lobby_full" {
		t.Fatalf("full: %s", r.Body)
	}
	guest.Must(403, "POST", "/squire/v1/coop/lobbies/"+l.ID+"/start", nil)
	host.Must(200, "POST", "/squire/v1/coop/lobbies/"+l.ID+"/start", nil).JSON(t, &l)
	if l.State != "in_game" || l.Relay == nil || l.Relay.Slot != 0 || l.Relay.Port != 7777 {
		t.Fatalf("start: %+v", l)
	}
	claims, err := tokens.Verify(context.Background(), l.Relay.Token, tokens.AudRelay, w.app.Platform.Signer().PublicKey, time.Now())
	if err != nil || claims.Lobby != l.ID || *claims.Slot != 0 || claims.Sub != th.PlayerID {
		t.Fatalf("relay token: %v %+v", err, claims)
	}
	guest.Must(200, "GET", "/squire/v1/coop/lobbies/"+l.ID, nil).JSON(t, &l)
	if l.Relay == nil || l.Relay.Slot != 1 {
		t.Fatal("members get their own allocation once started")
	}
	// Another environment's player can't see the lobby.
	pp, _ := w.player("production")
	pp.Must(404, "GET", "/squire/v1/coop/lobbies/"+l.ID, nil)

	// Relay telemetry (internal token only).
	in := testutil.NewClient(t, w.srv.URL)
	report := map[string]any{"region": "local", "reports": []map[string]any{
		{"org_id": w.org, "game_id": w.game.ID, "env_id": w.game.env("development"), "lobby_id": l.ID, "player_id": th.PlayerID, "rtt_ms": 38, "loss_pct": 0.5, "bytes_in": 1000, "bytes_out": 2000},
		{"org_id": w.org, "game_id": w.game.ID, "env_id": w.game.env("development"), "lobby_id": l.ID, "player_id": tg.PlayerID, "rtt_ms": 96, "loss_pct": 1.5, "bytes_in": 500, "bytes_out": 700},
	}}
	in.Must(401, "POST", "/squire/internal/relay/report", report)
	in.Headers["X-Guild-Internal"] = "internal-test-token"
	in.Must(204, "POST", "/squire/internal/relay/report", report)
	var sum struct {
		Players      int64
		Sessions     int64
		RttP95Ms     float64 `json:"rtt_p95_ms"`
		RelayedShare float64 `json:"relayed_share"`
		RelayBytes   int64   `json:"relay_bytes"`
		Samples      int64
	}
	w.owner.Must(200, "GET", w.api("development", "/coop/summary"), nil).JSON(t, &sum)
	if sum.Players != 2 || sum.Sessions != 1 || sum.RelayBytes != 4200 || sum.RelayedShare != 1 || sum.RttP95Ms < 90 {
		t.Fatalf("summary: %+v", sum)
	}

	// Host leaves: the guest becomes host.
	host.Must(204, "POST", "/squire/v1/coop/lobbies/"+l.ID+"/leave", nil)
	guest.Must(200, "GET", "/squire/v1/coop/lobbies/"+l.ID, nil).JSON(t, &l)
	if l.HostPlayerID != tg.PlayerID {
		t.Fatalf("host migration: host is %s", l.HostPlayerID)
	}
	// Relay-observed host change is accepted too.
	in.Must(204, "POST", "/squire/internal/relay/event", map[string]any{"org_id": w.org, "game_id": w.game.ID, "env_id": w.game.env("development"),
		"lobby_id": l.ID, "type": "host_changed", "player_id": tg.PlayerID})

	// Console drill-down and ending the session with the typed code.
	var detail struct {
		Lobby lobby
		Stats []struct {
			RttMs int `json:"rtt_ms"`
		}
	}
	w.owner.Must(200, "GET", w.api("development", "/coop/lobbies/"+l.ID), nil).JSON(t, &detail)
	if len(detail.Stats) != 2 {
		t.Fatalf("stats: %+v", detail.Stats)
	}
	marco := w.invite(w.owner, w.org, "marco@skyward.example", "Marco T.", "developer")
	marco.Must(403, "POST", w.api("production", "/coop/lobbies/"+l.ID+"/end"), map[string]any{"confirm": l.Code})
	if r := w.owner.Do("POST", w.api("development", "/coop/lobbies/"+l.ID+"/end"), map[string]any{"confirm": "WRONG1"}); r.Code() != "confirmation_mismatch" {
		t.Fatalf("end confirm: %s", r.Body)
	}
	w.owner.Must(204, "POST", w.api("development", "/coop/lobbies/"+l.ID+"/end"), map[string]any{"confirm": l.Code})
	var rows []struct{ State string }
	w.owner.Must(200, "GET", w.api("development", "/coop/lobbies?state=closed"), nil).JSON(t, &rows)
	if len(rows) != 1 {
		t.Fatalf("closed lobbies: %+v", rows)
	}
}

// Deleting a player removes every Postgres row at once and opens a deletion
// request for Lantern's stores (PRD §1.3).
func TestPlayerDeletion(t *testing.T) {
	w := newWorld(t)
	w.enable("leaderboards")
	w.owner.Must(201, "POST", w.api("development", "/leaderboards"), map[string]any{"id": "distance", "name": "Distance"})
	p, tk := w.player("development")
	p.Must(200, "PUT", "/squire/v1/players/me/storage/save", map[string]any{"value": 1})
	p.Must(200, "POST", "/squire/v1/leaderboards/distance/scores", map[string]any{"score": 5})

	path := w.api("development", "/players/"+tk.PlayerID)
	jun := w.invite(w.owner, w.org, "jun@skyward.example", "Jun K.", "viewer")
	jun.Must(403, "DELETE", path, map[string]any{"confirm": tk.PlayerID})
	jun.Must(403, "GET", path+"/export", nil)
	var exp struct{ Storage []struct{ Key string } }
	w.owner.Must(200, "GET", path+"/export", nil).JSON(t, &exp)
	if len(exp.Storage) != 1 {
		t.Fatalf("export: %+v", exp)
	}
	if r := w.owner.Do("DELETE", path, map[string]any{"confirm": "p_wrong"}); r.Code() != "confirmation_mismatch" {
		t.Fatalf("confirm: %s", r.Body)
	}
	w.owner.Must(204, "DELETE", path, map[string]any{"confirm": tk.PlayerID})
	w.owner.Must(404, "GET", path, nil)
	if r := p.Do("GET", "/squire/v1/players/me", nil); r.Code() != "player_not_found" {
		t.Fatalf("deleted player's token: %s", r.Body)
	}
	ctx := context.Background()
	pool := w.app.pool
	for _, tbl := range []string{"squire.players WHERE id", "squire.player_storage WHERE player_id", "squire.leaderboard_scores WHERE player_id", "squire.refresh_tokens WHERE player_id"} {
		var n int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+tbl+" = $1", tk.PlayerID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s: %d rows left", tbl, n)
		}
	}
	var pgDone *time.Time
	if err := pool.QueryRow(ctx, "SELECT postgres_done_at FROM core.deletion_requests WHERE player_id = $1", tk.PlayerID).Scan(&pgDone); err != nil || pgDone == nil {
		t.Fatalf("deletion request: %v %v", err, pgDone)
	}
	// A player can delete themselves.
	p2, t2 := w.player("development")
	p2.Must(204, "DELETE", "/squire/v1/players/me", nil)
	w.owner.Must(404, "GET", w.api("development", "/players/"+t2.PlayerID), nil)
}

func TestAnonPurgeAndSquireRetention(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	pool := w.app.pool
	_, anon := w.player("development")
	dc := testutil.NewClient(t, w.srv.URL)
	dc.Headers["X-Guild-Key"] = w.pk["development"]
	var dev tokensResp
	dc.Must(200, "POST", "/squire/v1/auth/device", map[string]any{"device_id": "device-keep-0001"}).JSON(t, &dev)
	if _, err := pool.Exec(ctx, "UPDATE squire.players SET last_seen_at = now() - interval '400 days'"); err != nil {
		t.Fatal(err)
	}
	// Off by default: nothing is purged.
	if err := w.app.Platform.AnonPurge(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = pool.QueryRow(ctx, "SELECT count(*) FROM squire.players").Scan(&n)
	if n != 2 {
		t.Fatalf("purge ran while off: %d players", n)
	}
	if r := w.owner.Do("PATCH", "/squire/api/orgs/"+w.org+"/games/"+w.game.ID, map[string]any{"anon_purge_days": 7}); r.Code() != "purge_too_short" {
		t.Fatalf("minimum: %s", r.Body)
	}
	w.owner.Must(200, "PATCH", "/squire/api/orgs/"+w.org+"/games/"+w.game.ID, map[string]any{"anon_purge_days": 365})
	if err := w.app.Platform.AnonPurge(ctx); err != nil {
		t.Fatal(err)
	}
	var ids []string
	rows, _ := pool.Query(ctx, "SELECT id FROM squire.players")
	for rows.Next() {
		var id string
		rows.Scan(&id)
		ids = append(ids, id)
	}
	if len(ids) != 1 || ids[0] != dev.PlayerID {
		t.Fatalf("after purge: %v (anonymous %s should be gone, device player kept)", ids, anon.PlayerID)
	}
	var reason string
	_ = pool.QueryRow(ctx, "SELECT reason FROM core.deletion_requests WHERE player_id = $1", anon.PlayerID).Scan(&reason)
	if reason != "anon_purge" {
		t.Fatalf("deletion request reason %q", reason)
	}

	// Old leaderboard periods, session stats and closed lobbies expire.
	w.enable("leaderboards")
	w.owner.Must(201, "POST", w.api("development", "/leaderboards"), map[string]any{"id": "daily", "name": "Daily", "reset": "daily"})
	exec := func(sql string, args ...any) {
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO squire.leaderboard_scores (org_id, game_id, env_id, board_id, period, player_id, score, updated_at)
		VALUES ($1, $2, $3, 'daily', '2026-09-01', $4, 1, now() - interval '91 days')`, w.org, w.game.ID, w.game.env("development"), dev.PlayerID)
	exec(`INSERT INTO squire.coop_session_stats (org_id, game_id, env_id, lobby_id, player_id, at, rtt_ms, loss_pct, bytes_in, bytes_out, path)
		VALUES ($1, $2, $3, 'lob_old', $4, now() - interval '31 days', 10, 0, 1, 1, 'relayed')`, w.org, w.game.ID, w.game.env("development"), dev.PlayerID)
	exec(`INSERT INTO squire.coop_lobbies (org_id, game_id, env_id, id, code, host_player_id, max_players, state, region, closed_at)
		VALUES ($1, $2, $3, 'lob_old', 'ABCDEF', $4, 4, 'closed', 'local', now() - interval '31 days')`, w.org, w.game.ID, w.game.env("development"), dev.PlayerID)
	for _, j := range w.app.Platform.RetentionJobs() {
		w.app.Jobs.RunNow(ctx, j)
	}
	for _, q := range []string{
		"SELECT count(*) FROM squire.leaderboard_scores",
		"SELECT count(*) FROM squire.coop_session_stats",
		"SELECT count(*) FROM squire.coop_lobbies",
	} {
		var c int
		_ = pool.QueryRow(ctx, q).Scan(&c)
		if c != 0 {
			t.Errorf("%s = %d after retention", q, c)
		}
	}
	// Storage metering recorded a gauge.
	var gauge int
	_ = pool.QueryRow(ctx, "SELECT count(*) FROM core.usage_daily WHERE metric = 'storage_bytes'").Scan(&gauge)
	if gauge == 0 {
		t.Error("storage metering wrote nothing")
	}
	_ = http.StatusOK
}

// Running experiments ride along with the config (TECH_SPEC §7.3).
func TestConfigCarriesExperimentSnapshot(t *testing.T) {
	w := newWorld(t)
	client := testutil.NewClient(t, w.srv.URL)
	client.Headers["X-Guild-Key"] = w.pk["production"]
	r1 := client.Must(200, "GET", "/squire/v1/config", nil)
	snap := `[{"id":"exp_1","key":"cabin_chaos_v2","kind":"experiment","config_key":"cabin_chaos_level","salt":"s","allocation_pct":100,"audience":{},"variants":[{"id":"control","weight":5000,"value":3,"control":true},{"id":"b","weight":5000,"value":5}]}]`
	if err := w.q.UpsertLiveSnapshot(context.Background(), dbq.UpsertLiveSnapshotParams{OrgID: w.org, GameID: w.game.ID, EnvID: w.game.env("production"), Hash: "abc123", Experiments: []byte(snap)}); err != nil {
		t.Fatal(err)
	}
	r2 := client.Must(200, "GET", "/squire/v1/config", nil)
	var cfg struct{ Experiments []struct{ Key string } }
	r2.JSON(t, &cfg)
	if len(cfg.Experiments) != 1 || cfg.Experiments[0].Key != "cabin_chaos_v2" {
		t.Fatalf("experiments: %s", r2.Body)
	}
	if r1.Header.Get("ETag") == r2.Header.Get("ETag") {
		t.Fatal("the ETag must change when experiments change")
	}
}
