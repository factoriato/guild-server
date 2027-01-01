// Package access authenticates requests and resolves their scope, for every
// service (TECH_SPEC §3, §4). It's the only place a scope is derived from a
// credential or a path; cross-scope access fails closed with 404.
package access

import (
	"context"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/factoriato/guild-server/internal/auth"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/httpx"
	"github.com/factoriato/guild-server/internal/ids"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/factoriato/guild-server/internal/tokens"
	"github.com/jackc/pgx/v5"
)

const (
	SessionCookie = "guild_session"
	CSRFCookie    = "guild_csrf"
	CSRFHeader    = "X-Guild-CSRF"
	KeyHeader     = "X-Guild-Key"

	sessionTTL = 14 * 24 * time.Hour
)

// StrictHandlerFunc matches every generated package's StrictHandlerFunc.
type StrictHandlerFunc = func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error)

// Config for the access layer.
type Config struct {
	Q *dbq.Queries
	// PublicURL is GUILD_PUBLIC_URL; its origin is always allowed and its
	// scheme decides whether cookies are Secure.
	PublicURL string
	// ExtraOrigins are more allowed origins (e.g. the Vite dev server).
	ExtraOrigins []string
}

// Access resolves principals and scopes.
type Access struct {
	q       *dbq.Queries
	origins map[string]bool
	secure  bool
	keys    *keyCache
}

// New returns an Access.
func New(cfg Config) *Access {
	a := &Access{q: cfg.Q, origins: map[string]bool{}, keys: newKeyCache(10 * time.Second)}
	if u, err := url.Parse(cfg.PublicURL); err == nil && u.Host != "" {
		a.origins[u.Scheme+"://"+u.Host] = true
		a.secure = u.Scheme == "https"
	}
	for _, o := range cfg.ExtraOrigins {
		if o = strings.TrimRight(strings.TrimSpace(o), "/"); o != "" {
			a.origins[o] = true
		}
	}
	return a
}

type ctxKey int

const (
	writerKey ctxKey = iota
	requestKey
)

// Writer returns the response writer of the current request, so handlers
// can set cookies before the generated code writes the response.
func Writer(ctx context.Context) http.ResponseWriter {
	w, _ := ctx.Value(writerKey).(http.ResponseWriter)
	return w
}

// Request returns the current request (for cookies, IP, user agent).
func Request(ctx context.Context) *http.Request {
	r, _ := ctx.Value(requestKey).(*http.Request)
	return r
}

func withHTTP(ctx context.Context, w http.ResponseWriter, r *http.Request) context.Context {
	return context.WithValue(context.WithValue(ctx, writerKey, w), requestKey, r)
}

// ConsoleOptions configures the console middleware of one service.
type ConsoleOptions struct {
	// Public operations need no session (sign-in, setup, health…).
	Public map[string]bool
	// Game operations are called by game clients or servers with keys;
	// they're handled by the game middleware, not here.
	Game map[string]bool
}

// ConsoleMiddleware authenticates console requests by session cookie,
// checks CSRF on mutations, and resolves {org}/{game}/{env} path values into
// a verified scope. Returns a function assignable to any generated
// StrictMiddlewareFunc.
func (a *Access) ConsoleMiddleware(opts ConsoleOptions) func(f StrictHandlerFunc, op string) StrictHandlerFunc {
	return func(f StrictHandlerFunc, op string) StrictHandlerFunc {
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
			ctx = withHTTP(ctx, w, r)
			if opts.Game[op] {
				return f(ctx, w, r, req)
			}
			a.ensureCSRFCookie(w, r)
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				if err := a.checkCSRF(r); err != nil {
					return nil, err
				}
			}
			p, err := a.sessionPrincipal(ctx, r)
			if err != nil {
				return nil, err
			}
			if p == nil {
				if opts.Public[op] {
					return f(ctx, w, r, req)
				}
				return nil, httpx.ErrUnauthorized
			}
			ctx = scope.WithPrincipal(ctx, *p)
			ctx, err = a.resolvePathScope(ctx, r, *p)
			if err != nil {
				return nil, err
			}
			return f(ctx, w, r, req)
		}
	}
}

// resolvePathScope verifies membership and that game and env belong to org.
func (a *Access) resolvePathScope(ctx context.Context, r *http.Request, p scope.Principal) (context.Context, error) {
	org, game, env := r.PathValue("org"), r.PathValue("game"), r.PathValue("env")
	if org == "" {
		if game != "" || env != "" {
			return ctx, httpx.ErrNotFound
		}
		return ctx, nil
	}
	m, err := a.q.GetMembership(ctx, dbq.GetMembershipParams{OrgID: org, UserID: p.UserID})
	if err != nil {
		return ctx, notFoundOr(err)
	}
	p.Role = auth.Role(m.Role)
	s := scope.Scope{OrgID: org}
	if game != "" {
		if _, err := a.q.GetGame(ctx, dbq.GetGameParams{OrgID: org, GameID: game}); err != nil {
			return ctx, notFoundOr(err)
		}
		s.GameID = game
	} else if env != "" {
		return ctx, httpx.ErrNotFound
	}
	if env != "" {
		e, err := a.q.GetEnvironment(ctx, dbq.GetEnvironmentParams{OrgID: org, GameID: game, EnvID: env})
		if err != nil {
			return ctx, notFoundOr(err)
		}
		s.EnvID = env
		s.EnvKind = auth.EnvKind(e.Kind)
	}
	ctx = scope.WithPrincipal(ctx, p)
	return scope.With(ctx, s), nil
}

func notFoundOr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.ErrNotFound
	}
	return err
}

// Require checks that the caller's role allows action in the request's
// scope. Use it at the top of every console handler that isn't a plain read.
func Require(ctx context.Context, action auth.Action) error {
	p, ok := scope.PrincipalFrom(ctx)
	if !ok || p.Kind != scope.KindUser {
		return httpx.ErrUnauthorized
	}
	s, _ := scope.From(ctx)
	if !auth.Can(p.Role, action, s.EnvKind) {
		return httpx.ErrForbidden.WithDetails(map[string]any{"action": string(action), "role": string(p.Role)})
	}
	return nil
}

// --- sessions ---

// StartSession creates a session for userID and sets the cookie.
func (a *Access) StartSession(ctx context.Context, r *http.Request, userID string) error {
	token := ids.Token(43)
	if err := a.q.CreateSession(ctx, dbq.CreateSessionParams{
		TokenHash: auth.HashToken(token),
		UserID:    userID,
		ExpiresAt: time.Now().Add(sessionTTL),
		Ip:        ClientIP(r),
		UserAgent: truncate(r.UserAgent(), 256),
	}); err != nil {
		return err
	}
	if w := Writer(ctx); w != nil {
		http.SetCookie(w, &http.Cookie{
			Name: SessionCookie, Value: token, Path: "/", HttpOnly: true, Secure: a.secure,
			SameSite: http.SameSiteLaxMode, MaxAge: int(sessionTTL.Seconds()),
		})
	}
	return a.q.TouchUser(ctx, userID)
}

// EndSession deletes the current session and clears the cookie.
func (a *Access) EndSession(ctx context.Context, r *http.Request) error {
	if c, err := r.Cookie(SessionCookie); err == nil {
		if err := a.q.DeleteSession(ctx, auth.HashToken(c.Value)); err != nil {
			return err
		}
	}
	if w := Writer(ctx); w != nil {
		http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: "/", HttpOnly: true, Secure: a.secure, MaxAge: -1})
	}
	return nil
}

func (a *Access) sessionPrincipal(ctx context.Context, r *http.Request) (*scope.Principal, error) {
	c, err := r.Cookie(SessionCookie)
	if err != nil || c.Value == "" {
		return nil, nil
	}
	hash := auth.HashToken(c.Value)
	s, err := a.q.GetSession(ctx, hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Sliding expiry, written at most once an hour.
	if time.Since(s.LastSeenAt) > time.Hour {
		_ = a.q.ExtendSession(ctx, dbq.ExtendSessionParams{TokenHash: hash, ExpiresAt: time.Now().Add(sessionTTL)})
		_ = a.q.TouchUser(ctx, s.UserID)
	}
	return &scope.Principal{Kind: scope.KindUser, UserID: s.UserID, Name: s.Name, Email: s.Email, IP: ClientIP(r)}, nil
}

// --- CSRF (double submit + Origin) ---

func (a *Access) ensureCSRFCookie(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(CSRFCookie); err == nil && len(c.Value) >= 20 {
		return
	}
	v := ids.Token(32)
	http.SetCookie(w, &http.Cookie{Name: CSRFCookie, Value: v, Path: "/", Secure: a.secure, SameSite: http.SameSiteStrictMode})
}

func (a *Access) checkCSRF(r *http.Request) error {
	if o := r.Header.Get("Origin"); o != "" && !a.origins[o] {
		return httpx.ErrCSRF
	}
	c, err := r.Cookie(CSRFCookie)
	h := r.Header.Get(CSRFHeader)
	if err != nil || h == "" || subtle.ConstantTimeCompare([]byte(c.Value), []byte(h)) != 1 {
		return httpx.ErrCSRF
	}
	return nil
}

// --- keys (game clients and servers) ---

// KeyScope is what a key resolves to.
type KeyScope struct {
	KeyID string
	Scope scope.Scope
}

// ResolveKey authenticates a game request: a server key in
// "Authorization: Bearer sk_…", or a public key in X-Guild-Key. Public keys
// identify the game and environment only; they are never identity.
func (a *Access) ResolveKey(ctx context.Context, r *http.Request) (KeyScope, scope.PrincipalKind, error) {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer sk_") {
		ks, err := a.keys.get("s:"+h, func() (KeyScope, error) {
			row, err := a.q.ResolveServerKey(ctx, auth.HashToken(strings.TrimPrefix(h, "Bearer ")))
			if err != nil {
				return KeyScope{}, err
			}
			return KeyScope{KeyID: row.ID, Scope: scope.Scope{OrgID: row.OrgID, GameID: row.GameID, EnvID: row.EnvID, EnvKind: auth.EnvKind(row.EnvKind)}}, nil
		})
		if err != nil {
			return KeyScope{}, "", invalidKeyOr(err)
		}
		return ks, scope.KindServerKey, nil
	}
	ks, err := a.resolvePublicKey(ctx, r.Header.Get(KeyHeader))
	if err != nil {
		return KeyScope{}, "", err
	}
	return ks, scope.KindPublicKey, nil
}

func (a *Access) resolvePublicKey(ctx context.Context, pk string) (KeyScope, error) {
	if !strings.HasPrefix(pk, "pk_") {
		return KeyScope{}, httpx.Errf(http.StatusUnauthorized, "missing_key", "Send the game's public key in %s.", KeyHeader)
	}
	ks, err := a.keys.get("p:"+pk, func() (KeyScope, error) {
		row, err := a.q.ResolvePublicKey(ctx, &pk)
		if err != nil {
			return KeyScope{}, err
		}
		return KeyScope{KeyID: row.ID, Scope: scope.Scope{OrgID: row.OrgID, GameID: row.GameID, EnvID: row.EnvID, EnvKind: auth.EnvKind(row.EnvKind)}}, nil
	})
	if err != nil {
		return KeyScope{}, invalidKeyOr(err)
	}
	return ks, nil
}

// ForgetKeys drops cached key lookups (after a revocation in this process).
func (a *Access) ForgetKeys() { a.keys.clear() }

func invalidKeyOr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.Errf(http.StatusUnauthorized, "invalid_key", "This key doesn't exist or was revoked.")
	}
	return err
}

type keyCache struct {
	mu  sync.Mutex
	ttl time.Duration
	m   map[string]keyEntry
}

type keyEntry struct {
	v   KeyScope
	exp time.Time
}

func newKeyCache(ttl time.Duration) *keyCache {
	return &keyCache{ttl: ttl, m: map[string]keyEntry{}}
}

func (c *keyCache) get(k string, load func() (KeyScope, error)) (KeyScope, error) {
	c.mu.Lock()
	e, ok := c.m[k]
	c.mu.Unlock()
	if ok && time.Now().Before(e.exp) {
		return e.v, nil
	}
	v, err := load()
	if err != nil {
		return v, err
	}
	c.mu.Lock()
	if len(c.m) > 10_000 {
		c.m = map[string]keyEntry{}
	}
	c.m[k] = keyEntry{v: v, exp: time.Now().Add(c.ttl)}
	c.mu.Unlock()
	return v, nil
}

func (c *keyCache) clear() {
	c.mu.Lock()
	c.m = map[string]keyEntry{}
	c.mu.Unlock()
}

// ClientIP returns the caller's IP, trusting X-Forwarded-For from the gateway.
func ClientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		return strings.TrimSpace(strings.Split(xff, ",")[0])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// Meter is what the game middleware needs from quotas.Meter.
type Meter interface {
	Add(s scope.Scope, metric string, n int64)
	Exceeded(ctx context.Context, org, metric string) (bool, error)
}

// GameOptions says how each game-facing operation authenticates.
type GameOptions struct {
	// Key operations need a public or server key.
	Key map[string]bool
	// Player operations need a public key plus a player access token whose
	// scope matches the key's.
	Player map[string]bool
	// Server operations need a server key.
	Server map[string]bool
	// Internal operations need X-Guild-Internal (service-to-service).
	Internal map[string]bool

	InternalToken string
	Verify        tokens.KeyFunc
	Meter         Meter
	// PlayerCheck runs after token verification (e.g. ban checks).
	PlayerCheck func(ctx context.Context, s scope.Scope, playerID string) error
}

// All reports whether op is handled by the game middleware.
func (o GameOptions) All(op string) bool {
	return o.Key[op] || o.Player[op] || o.Server[op] || o.Internal[op]
}

// GameMiddleware authenticates game-client, server-key and internal
// requests, puts the scope in the context, meters the request and enforces
// the org's request quota (429 quota_exceeded).
func (a *Access) GameMiddleware(o GameOptions) func(f StrictHandlerFunc, op string) StrictHandlerFunc {
	return func(f StrictHandlerFunc, op string) StrictHandlerFunc {
		if !o.All(op) {
			return f
		}
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
			ctx = withHTTP(ctx, w, r)
			if o.Internal[op] {
				got := r.Header.Get("X-Guild-Internal")
				if o.InternalToken == "" || subtle.ConstantTimeCompare([]byte(got), []byte(o.InternalToken)) != 1 {
					return nil, httpx.ErrUnauthorized
				}
				return f(scope.WithPrincipal(ctx, scope.Principal{Kind: "internal"}), w, r, req)
			}
			var ks KeyScope
			var kind scope.PrincipalKind
			var err error
			if o.Player[op] {
				// The Authorization header carries the player token here, so
				// only the public key identifies the game.
				ks, err = a.resolvePublicKey(ctx, r.Header.Get(KeyHeader))
				kind = scope.KindPlayer
			} else {
				ks, kind, err = a.ResolveKey(ctx, r)
			}
			if err != nil {
				return nil, err
			}
			if o.Server[op] && kind != scope.KindServerKey {
				return nil, httpx.Errf(http.StatusForbidden, "server_key_required", "This call needs a server key (Authorization: Bearer sk_…). Never ship server keys in game builds.")
			}
			p := scope.Principal{Kind: kind, KeyID: ks.KeyID, IP: ClientIP(r)}
			if o.Player[op] {
				raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
				if !ok || o.Verify == nil {
					return nil, httpx.Errf(http.StatusUnauthorized, "player_token_required", "Sign the player in first.")
				}
				c, err := tokens.Verify(ctx, raw, tokens.AudPlayer, o.Verify, time.Now())
				if errors.Is(err, tokens.ErrExpired) {
					return nil, httpx.Errf(http.StatusUnauthorized, "token_expired", "The access token expired. Refresh it.")
				}
				if err != nil {
					return nil, httpx.Errf(http.StatusUnauthorized, "invalid_token", "The access token is invalid.")
				}
				if c.Org != ks.Scope.OrgID || c.Game != ks.Scope.GameID || c.Env != ks.Scope.EnvID {
					return nil, httpx.Errf(http.StatusUnauthorized, "scope_mismatch", "The access token belongs to another game or environment.")
				}
				p.PlayerID = c.Sub
				if o.PlayerCheck != nil {
					if err := o.PlayerCheck(ctx, ks.Scope, c.Sub); err != nil {
						return nil, err
					}
				}
			}
			if o.Meter != nil {
				if over, err := o.Meter.Exceeded(ctx, ks.Scope.OrgID, "requests"); err != nil {
					return nil, err
				} else if over {
					return nil, httpx.Errf(http.StatusTooManyRequests, "quota_exceeded", "The organization reached its monthly request quota.")
				}
				o.Meter.Add(ks.Scope, "requests", 1)
			}
			ctx = scope.With(ctx, ks.Scope)
			ctx = scope.WithPrincipal(ctx, p)
			return f(ctx, w, r, req)
		}
	}
}
