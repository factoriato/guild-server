// Package platform implements Squire's console API for accounts,
// organizations, members, invites, games, environments, API keys, usage,
// health and the audit log (TECH_SPEC §3, §4, §8.3, §8.4).
package platform

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/factoriato/guild-server/internal/access"
	"github.com/factoriato/guild-server/internal/auth"
	"github.com/factoriato/guild-server/internal/config"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/httpx"
	"github.com/factoriato/guild-server/internal/ids"
	"github.com/factoriato/guild-server/internal/mail"
	"github.com/factoriato/guild-server/internal/quotas"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/factoriato/guild-server/internal/tokens"
	"github.com/factoriato/guild-server/services/squire/internal/api"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Config for the platform handlers.
type Config struct {
	PublicURL string
	// OpenSignup lets anyone create an account (GUILD_SIGNUP=open). The
	// default is invite-only after first-run setup.
	OpenSignup bool
	// DevMode relaxes the setup token (GUILD_MODE=dev).
	DevMode bool
	// SetupToken, when set, is required by first-run setup. Generated at
	// startup in production mode if empty.
	SetupToken string
	// DefaultProductionTier for new Production environments (TECH_SPEC §6.5).
	DefaultProductionTier string
	// Co-op relay (TECH_SPEC §5.5): one region in v1.
	RelayRegion     string
	RelayPublicHost string
	RelayPublicPort int
	// RelayInternalURL lets Squire tell the relay to kick or end sessions.
	RelayInternalURL string
	InternalToken    string
}

// Handlers implements the platform part of api.StrictServerInterface.
type Handlers struct {
	pool   *pgxpool.Pool
	q      *dbq.Queries
	access *access.Access
	meter  *quotas.Meter
	mailer *mail.Mailer
	log    *slog.Logger
	cfg    Config

	signinIP    *auth.Limiter
	signinEmail *auth.Limiter
	setupMu     sync.Mutex

	tokens *tokens.Store
	// Experiments returns Crossroads' published snapshot for an environment
	// (TECH_SPEC §7.3): the experiments and a hash for the ETag.
	Experiments func(ctx context.Context, s scope.Scope) ([]map[string]any, string, error)
}

// New returns the handlers.
func New(pool *pgxpool.Pool, acc *access.Access, meter *quotas.Meter, mailer *mail.Mailer, tok *tokens.Store, log *slog.Logger, cfg Config) *Handlers {
	if cfg.DefaultProductionTier == "" {
		cfg.DefaultProductionTier = "starter"
	}
	if cfg.RelayRegion == "" {
		cfg.RelayRegion = "local"
	}
	return &Handlers{
		pool: pool, q: dbq.New(pool), access: acc, meter: meter, mailer: mailer, log: log, cfg: cfg, tokens: tok,
		signinIP:    auth.NewLimiter(10, time.Minute),
		signinEmail: auth.NewLimiter(10, time.Minute),
	}
}

// PrepareSetup generates and logs a setup token when no user exists yet and
// none is configured (production mode only).
func (h *Handlers) PrepareSetup(ctx context.Context) error {
	n, err := h.q.CountUsers(ctx)
	if err != nil || n > 0 {
		return err
	}
	if h.cfg.DevMode {
		h.log.Info("first-run setup is open: create the owner account in the console")
		return nil
	}
	if h.cfg.SetupToken == "" {
		h.cfg.SetupToken = ids.Token(24)
	}
	h.log.Info("first-run setup: open the console and enter this setup token", "setup_token", h.cfg.SetupToken)
	return nil
}

// PublicOps need no session.
var PublicOps = map[string]bool{
	"GetHealth": true, "GetReady": true, "GetVersion": true, "GetJwks": true,
	"GetSetup": true, "RunSetup": true, "SignUp": true, "SignIn": true, "PreviewInvite": true,
}

// Game-facing operations and how they authenticate (access.GameOptions).
var (
	KeyOps = map[string]bool{
		"Ping": true, "SignInAnonymously": true, "SignInWithDevice": true, "RefreshToken": true,
		"SignOutPlayer": true, "GetGlobal": true, "GetClientConfig": true,
	}
	PlayerOps = map[string]bool{
		"LinkCustomId": true, "GetMyPlayer": true, "UpdateMyPlayer": true, "DeleteMyPlayer": true,
		"ListMyStorage": true, "GetMyStorage": true, "PutMyStorage": true, "DeleteMyStorage": true,
		"SubmitScore": true, "GetTopScores": true, "GetScoresAround": true,
		"CreateLobby": true, "JoinLobby": true, "GetLobby": true, "LeaveLobby": true, "StartLobby": true, "KickFromLobby": true,
	}
	ServerOps   = map[string]bool{"SignInWithCustomId": true, "PutGlobalServer": true, "SubmitScoreServer": true}
	InternalOps = map[string]bool{"RelayReport": true, "RelayEvent": true}
)

// GameOps is every operation the console middleware must skip.
func GameOps() map[string]bool {
	out := map[string]bool{}
	for _, m := range []map[string]bool{KeyOps, PlayerOps, ServerOps, InternalOps} {
		for k := range m {
			out[k] = true
		}
	}
	return out
}

// --- helpers ---

func principal(ctx context.Context) scope.Principal {
	p, _ := scope.PrincipalFrom(ctx)
	return p
}

func currentScope(ctx context.Context) scope.Scope {
	s, _ := scope.From(ctx)
	return s
}

func badRequest(code, msg string) error { return httpx.Errf(http.StatusBadRequest, code, "%s", msg) }

func conflict(code, msg string) error { return httpx.Errf(http.StatusConflict, code, "%s", msg) }

func unprocessable(code, msg string) error {
	return httpx.Errf(http.StatusUnprocessableEntity, code, "%s", msg)
}

func cleanName(s string, max int) (string, bool) {
	s = strings.TrimSpace(s)
	return s, s != "" && len([]rune(s)) <= max
}

func normalizeEmail(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func validEmail(s string) bool {
	at := strings.LastIndex(s, "@")
	return at > 0 && at < len(s)-3 && strings.Contains(s[at:], ".") && len(s) <= 254 && !strings.ContainsAny(s, " \r\n")
}

func (h *Handlers) me(ctx context.Context, userID string) (api.Me, error) {
	u, err := h.q.GetUser(ctx, userID)
	if err != nil {
		return api.Me{}, err
	}
	orgs, err := h.q.ListMyOrgs(ctx, userID)
	if err != nil {
		return api.Me{}, err
	}
	out := api.Me{User: api.User{Id: u.ID, Email: u.Email, Name: u.Name}, Orgs: make([]api.OrgSummary, 0, len(orgs))}
	for _, o := range orgs {
		out.Orgs = append(out.Orgs, api.OrgSummary{Id: o.ID, Name: o.Name, Role: api.Role(o.Role)})
	}
	return out, nil
}

// SetupNeeded is used by config to decide defaults.
func (h *Handlers) setupNeeded(ctx context.Context) (bool, error) {
	n, err := h.q.CountUsers(ctx)
	return n == 0, err
}

func relayHost(addr string) string {
	h, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return h
}

func relayPort(addr string) int {
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return 7777
	}
	n, err := strconv.Atoi(p)
	if err != nil {
		return 7777
	}
	return n
}

// Signer exposes the token store (JWKS, tests).
func (h *Handlers) Signer() *tokens.Store { return h.tokens }

// FromEnv reads the platform config from the environment.
func FromEnv() Config {
	return Config{
		PublicURL:             config.String("GUILD_PUBLIC_URL", "http://localhost:8700"),
		OpenSignup:            config.String("GUILD_SIGNUP", "invite") == "open",
		DevMode:               config.DevMode(),
		SetupToken:            config.String("GUILD_SETUP_TOKEN", ""),
		DefaultProductionTier: config.String("LANTERN_DEFAULT_PRODUCTION_TIER", "starter"),
		RelayRegion:           config.String("RELAY_REGION", "local"),
		RelayPublicHost:       relayHost(config.String("SQUIRE_RELAY_PUBLIC_ADDR", "127.0.0.1:7777")),
		RelayPublicPort:       relayPort(config.String("SQUIRE_RELAY_PUBLIC_ADDR", "127.0.0.1:7777")),
		RelayInternalURL:      config.String("RELAY_INTERNAL_URL", "http://relay:8083"),
		InternalToken:         config.String("GUILD_INTERNAL_TOKEN", ""),
	}
}
