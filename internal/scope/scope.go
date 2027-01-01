// Package scope carries the org/game/environment scope and the caller
// through a request (TECH_SPEC §3). Handlers read the scope from the
// context, never from the request body.
package scope

import (
	"context"
	"strings"

	"github.com/factoriato/guild-server/internal/auth"
)

// Scope identifies one environment of one game of one organization.
// GameID and EnvID are empty for org-level requests.
type Scope struct {
	OrgID   string
	GameID  string
	EnvID   string
	EnvKind auth.EnvKind
}

// Key builds a cache or storage key that starts with the scope.
func (s Scope) Key(parts ...string) string {
	return strings.Join(append([]string{s.OrgID, s.GameID, s.EnvID}, parts...), "/")
}

// Full reports whether the scope names an environment.
func (s Scope) Full() bool { return s.OrgID != "" && s.GameID != "" && s.EnvID != "" }

// PrincipalKind says who is calling.
type PrincipalKind string

const (
	KindUser      PrincipalKind = "user"       // console session
	KindServerKey PrincipalKind = "server_key" // sk_… key
	KindPublicKey PrincipalKind = "public_key" // pk_… key (game client, not identity)
	KindPlayer    PrincipalKind = "player"     // pk_… key + player access token
)

// Principal is the authenticated caller.
type Principal struct {
	Kind     PrincipalKind
	UserID   string
	Name     string
	Email    string
	Role     auth.Role // for users: their role in Scope.OrgID
	KeyID    string
	PlayerID string
	IP       string
}

// ActorType and ActorID are what the audit log records.
func (p Principal) ActorType() string {
	switch p.Kind {
	case KindUser:
		return "user"
	case KindServerKey, KindPublicKey, KindPlayer:
		return "key"
	}
	return "system"
}

// ActorID is the user or key ID.
func (p Principal) ActorID() string {
	if p.Kind == KindUser {
		return p.UserID
	}
	if p.KeyID != "" {
		return p.KeyID
	}
	return "system"
}

type ctxKey int

const (
	scopeKey ctxKey = iota
	principalKey
)

// With returns ctx carrying s.
func With(ctx context.Context, s Scope) context.Context { return context.WithValue(ctx, scopeKey, s) }

// From returns the scope in ctx.
func From(ctx context.Context) (Scope, bool) {
	s, ok := ctx.Value(scopeKey).(Scope)
	return s, ok
}

// WithPrincipal returns ctx carrying p.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey, p)
}

// PrincipalFrom returns the caller in ctx.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey).(Principal)
	return p, ok
}
