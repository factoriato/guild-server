package platform

import (
	"context"
	"net/http"
	"strings"

	"github.com/factoriato/guild-server/internal/access"
	"github.com/factoriato/guild-server/internal/audit"
	"github.com/factoriato/guild-server/internal/auth"
	"github.com/factoriato/guild-server/internal/db"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/httpx"
	"github.com/factoriato/guild-server/internal/ids"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/factoriato/guild-server/services/squire/internal/api"
)

func toEnv(e dbq.CoreEnvironment) api.Environment {
	return api.Environment{Id: e.ID, Kind: api.EnvKind(e.Kind), LanternTier: api.LanternTier(e.LanternTier), CreatedAt: e.CreatedAt}
}

func toGame(g dbq.CoreGame, envs []dbq.CoreEnvironment) api.Game {
	out := api.Game{Id: g.ID, Name: g.Name, ProjectId: g.ProjectID, CreatedAt: g.CreatedAt, Environments: make([]api.Environment, 0, len(envs))}
	if g.AnonPurgeDays != nil {
		d := int(*g.AnonPurgeDays)
		out.AnonPurgeDays = &d
	}
	for _, e := range envs {
		out.Environments = append(out.Environments, toEnv(e))
	}
	return out
}

func (h *Handlers) loadGame(ctx context.Context, q *dbq.Queries, org, game string) (api.Game, error) {
	g, err := q.GetGame(ctx, dbq.GetGameParams{OrgID: org, GameID: game})
	if db.IsNoRows(err) {
		return api.Game{}, httpx.ErrNotFound
	}
	if err != nil {
		return api.Game{}, err
	}
	envs, err := q.ListEnvironments(ctx, dbq.ListEnvironmentsParams{OrgID: org, GameID: game})
	if err != nil {
		return api.Game{}, err
	}
	return toGame(g, envs), nil
}

func (h *Handlers) ListGames(ctx context.Context, _ api.ListGamesRequestObject) (api.ListGamesResponseObject, error) {
	s := currentScope(ctx)
	games, err := h.q.ListGames(ctx, s.OrgID)
	if err != nil {
		return nil, err
	}
	out := make(api.ListGames200JSONResponse, 0, len(games))
	for _, g := range games {
		envs, err := h.q.ListEnvironments(ctx, dbq.ListEnvironmentsParams{OrgID: s.OrgID, GameID: g.ID})
		if err != nil {
			return nil, err
		}
		out = append(out, toGame(g, envs))
	}
	return out, nil
}

func (h *Handlers) CreateGame(ctx context.Context, req api.CreateGameRequestObject) (api.CreateGameResponseObject, error) {
	if err := access.Require(ctx, auth.ActManageGame); err != nil {
		return nil, err
	}
	name, ok := cleanName(req.Body.Name, 64)
	if !ok {
		return nil, badRequest("invalid_name", "Game name must be 1–64 characters.")
	}
	s := currentScope(ctx)
	gameID := ids.New("gam")
	var out api.Game
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		var g dbq.CoreGame
		var err error
		for range 5 { // project IDs are short; retry the rare collision
			g, err = q.CreateGame(ctx, dbq.CreateGameParams{ID: gameID, OrgID: s.OrgID, Name: name, ProjectID: ids.ProjectID(name)})
			if !db.IsUniqueViolation(err, "games_project_id_key") {
				break
			}
		}
		if err != nil {
			return err
		}
		envs := []dbq.CoreEnvironment{}
		for _, kind := range []auth.EnvKind{auth.Development, auth.Production} {
			tier := "free"
			if kind == auth.Production {
				tier = h.cfg.DefaultProductionTier
			}
			e, err := q.CreateEnvironment(ctx, dbq.CreateEnvironmentParams{ID: ids.New("env"), OrgID: s.OrgID, GameID: gameID, Kind: string(kind), LanternTier: tier})
			if err != nil {
				return err
			}
			envs = append(envs, e)
			es := scope.Scope{OrgID: s.OrgID, GameID: gameID, EnvID: e.ID, EnvKind: kind}
			if _, err := createKey(ctx, q, es, api.Public, "Default", principal(ctx).UserID); err != nil {
				return err
			}
		}
		out = toGame(g, envs)
		return audit.Record(ctx, q, audit.Entry{Action: "game.create", Target: gameID,
			After: map[string]string{"name": name, "project_id": g.ProjectID}, Scope: &scope.Scope{OrgID: s.OrgID, GameID: gameID}})
	})
	if err != nil {
		return nil, err
	}
	return api.CreateGame201JSONResponse(out), nil
}

func (h *Handlers) GetGame(ctx context.Context, _ api.GetGameRequestObject) (api.GetGameResponseObject, error) {
	s := currentScope(ctx)
	g, err := h.loadGame(ctx, h.q, s.OrgID, s.GameID)
	if err != nil {
		return nil, err
	}
	return api.GetGame200JSONResponse(g), nil
}

func (h *Handlers) UpdateGame(ctx context.Context, req api.UpdateGameRequestObject) (api.UpdateGameResponseObject, error) {
	if err := access.Require(ctx, auth.ActManageGame); err != nil {
		return nil, err
	}
	s := currentScope(ctx)
	var out api.Game
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		before, err := q.GetGame(ctx, dbq.GetGameParams{OrgID: s.OrgID, GameID: s.GameID})
		if err != nil {
			return err
		}
		params := dbq.UpdateGameParams{OrgID: s.OrgID, GameID: s.GameID, Name: before.Name, AnonPurgeDays: before.AnonPurgeDays}
		if req.Body.Name != nil {
			name, ok := cleanName(*req.Body.Name, 64)
			if !ok {
				return badRequest("invalid_name", "Game name must be 1–64 characters.")
			}
			params.Name = name
		}
		if req.Body.AnonPurgeDays != nil {
			d := *req.Body.AnonPurgeDays
			switch {
			case d == 0:
				params.AnonPurgeDays = nil
			case d < 30:
				return unprocessable("purge_too_short", "The anonymous-player purge must be at least 30 days, or 0 to turn it off.")
			default:
				v := int32(d)
				params.AnonPurgeDays = &v
			}
		}
		g, err := q.UpdateGame(ctx, params)
		if err != nil {
			return err
		}
		out, err = h.loadGame(ctx, q, s.OrgID, s.GameID)
		if err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "game.update", Target: s.GameID,
			Before: map[string]any{"name": before.Name, "anon_purge_days": before.AnonPurgeDays},
			After:  map[string]any{"name": g.Name, "anon_purge_days": g.AnonPurgeDays}})
	})
	if err != nil {
		return nil, err
	}
	return api.UpdateGame200JSONResponse(out), nil
}

func (h *Handlers) DeleteGame(ctx context.Context, req api.DeleteGameRequestObject) (api.DeleteGameResponseObject, error) {
	if err := access.Require(ctx, auth.ActManageGame); err != nil {
		return nil, err
	}
	s := currentScope(ctx)
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		g, err := q.GetGame(ctx, dbq.GetGameParams{OrgID: s.OrgID, GameID: s.GameID})
		if err != nil {
			return err
		}
		if strings.TrimSpace(req.Body.ConfirmName) != g.Name {
			return unprocessable("confirmation_mismatch", "Type the game's name exactly to confirm.")
		}
		if _, err := q.DeleteGame(ctx, dbq.DeleteGameParams{OrgID: s.OrgID, GameID: s.GameID}); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "game.delete", Target: s.GameID, Before: map[string]string{"name": g.Name, "project_id": g.ProjectID}})
	})
	if err != nil {
		return nil, err
	}
	h.access.ForgetKeys()
	return api.DeleteGame204Response{}, nil
}

func (h *Handlers) UpdateEnvironment(ctx context.Context, req api.UpdateEnvironmentRequestObject) (api.UpdateEnvironmentResponseObject, error) {
	if err := access.Require(ctx, auth.ActManageGame); err != nil {
		return nil, err
	}
	s := currentScope(ctx)
	tier := string(req.Body.LanternTier)
	if s.EnvKind == auth.Development && tier != "free" {
		return nil, unprocessable("development_is_free", "Development environments always use the Free retention tier (7 days raw, 30 days summaries).")
	}
	if s.EnvKind == auth.Production && tier == "free" {
		return nil, unprocessable("production_tier", "Production uses Starter or Pro retention.")
	}
	var out dbq.CoreEnvironment
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		before, err := q.GetEnvironment(ctx, dbq.GetEnvironmentParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
		if err != nil {
			return err
		}
		out, err = q.SetEnvironmentTier(ctx, dbq.SetEnvironmentTierParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, LanternTier: tier})
		if err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "environment.retention_tier", Target: s.EnvID,
			Before: map[string]string{"lantern_tier": before.LanternTier}, After: map[string]string{"lantern_tier": tier}})
	})
	if err != nil {
		return nil, err
	}
	return api.UpdateEnvironment200JSONResponse(toEnv(out)), nil
}

// --- keys ---

func keyPrefix(kind api.KeyKind, env auth.EnvKind) string {
	p := "pk_"
	if kind == api.Server {
		p = "sk_"
	}
	if env == auth.Production {
		return p + "live_"
	}
	return p + "dev_"
}

type newKey struct {
	row    dbq.CoreApiKey
	secret string
}

func createKey(ctx context.Context, q *dbq.Queries, s scope.Scope, kind api.KeyKind, name, createdBy string) (newKey, error) {
	params := dbq.CreateAPIKeyParams{ID: ids.New("key"), OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Kind: string(kind), Name: name, CreatedBy: createdBy}
	var secret string
	if kind == api.Public {
		v := keyPrefix(kind, s.EnvKind) + ids.Token(24)
		params.PublicValue = &v
		params.Display = v
	} else {
		secret = keyPrefix(kind, s.EnvKind) + ids.Token(32)
		params.SecretHash = auth.HashToken(secret)
		params.Display = keyPrefix(kind, s.EnvKind) + "…" + secret[len(secret)-4:]
	}
	row, err := q.CreateAPIKey(ctx, params)
	return newKey{row: row, secret: secret}, err
}

func toKey(k dbq.CoreApiKey) api.ApiKey {
	return api.ApiKey{Id: k.ID, Kind: api.KeyKind(k.Kind), Name: k.Name, Display: k.Display, CreatedAt: k.CreatedAt, LastUsedAt: k.LastUsedAt}
}

func keyAction(kind api.KeyKind) auth.Action {
	if kind == api.Server {
		return auth.ActServerKeys
	}
	return auth.ActPublicKeys
}

func (h *Handlers) ListKeys(ctx context.Context, _ api.ListKeysRequestObject) (api.ListKeysResponseObject, error) {
	s := currentScope(ctx)
	rows, err := h.q.ListAPIKeys(ctx, dbq.ListAPIKeysParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
	if err != nil {
		return nil, err
	}
	out := make(api.ListKeys200JSONResponse, 0, len(rows))
	for _, k := range rows {
		out = append(out, toKey(k))
	}
	return out, nil
}

func (h *Handlers) CreateKey(ctx context.Context, req api.CreateKeyRequestObject) (api.CreateKeyResponseObject, error) {
	kind := req.Body.Kind
	if kind != api.Public && kind != api.Server {
		return nil, badRequest("invalid_kind", "Key kind is public or server.")
	}
	if err := access.Require(ctx, keyAction(kind)); err != nil {
		return nil, err
	}
	name, ok := cleanName(req.Body.Name, 64)
	if !ok {
		return nil, badRequest("invalid_name", "Key name must be 1–64 characters.")
	}
	s := currentScope(ctx)
	var k newKey
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		var err error
		k, err = createKey(ctx, q, s, kind, name, principal(ctx).UserID)
		if err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "api_key.create", Target: k.row.ID,
			After: map[string]string{"kind": string(kind), "name": name, "display": k.row.Display}})
	})
	if err != nil {
		return nil, err
	}
	ak := toKey(k.row)
	out := api.CreateKey201JSONResponse{Id: ak.Id, Kind: ak.Kind, Name: ak.Name, Display: ak.Display, CreatedAt: ak.CreatedAt}
	if k.secret != "" {
		out.Secret = &k.secret
	}
	return out, nil
}

func (h *Handlers) RevokeKey(ctx context.Context, req api.RevokeKeyRequestObject) (api.RevokeKeyResponseObject, error) {
	s := currentScope(ctx)
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		k, err := q.GetAPIKey(ctx, dbq.GetAPIKeyParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: req.Key})
		if db.IsNoRows(err) {
			return httpx.ErrNotFound
		}
		if err != nil {
			return err
		}
		if err := access.Require(ctx, keyAction(api.KeyKind(k.Kind))); err != nil {
			return err
		}
		n, err := q.RevokeAPIKey(ctx, dbq.RevokeAPIKeyParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: req.Key})
		if err != nil {
			return err
		}
		if n == 0 {
			return httpx.Errf(http.StatusConflict, "already_revoked", "This key was already revoked.")
		}
		return audit.Record(ctx, q, audit.Entry{Action: "api_key.revoke", Target: k.ID, Before: map[string]string{"kind": k.Kind, "name": k.Name, "display": k.Display}})
	})
	if err != nil {
		return nil, err
	}
	h.access.ForgetKeys()
	return api.RevokeKey204Response{}, nil
}

// --- game client ---

func (h *Handlers) Ping(ctx context.Context, _ api.PingRequestObject) (api.PingResponseObject, error) {
	s, p := currentScope(ctx), principal(ctx)
	kind := api.Public
	if p.Kind == scope.KindServerKey {
		kind = api.Server
	}
	_ = h.q.TouchAPIKey(ctx, dbq.TouchAPIKeyParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: p.KeyID})
	return api.Ping200JSONResponse{OrgId: s.OrgID, GameId: s.GameID, EnvId: s.EnvID, EnvKind: api.EnvKind(s.EnvKind), KeyKind: kind}, nil
}
