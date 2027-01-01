package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/factoriato/guild-server/internal/audit"
	"github.com/factoriato/guild-server/internal/auth"
	"github.com/factoriato/guild-server/internal/db"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/httpx"
	"github.com/factoriato/guild-server/internal/ids"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/factoriato/guild-server/internal/tokens"
	"github.com/factoriato/guild-server/services/squire/internal/api"
)

const (
	accessTTL  = 15 * time.Minute
	refreshTTL = 30 * 24 * time.Hour
	// MaxPlayerBytes is the per-player total: storage plus profile data (PRD §1.3).
	MaxPlayerBytes = 1024 * 1024
	// MaxValueBytes is the per-key limit (PRD §1.3).
	MaxValueBytes = 256 * 1024
)

func toPlayer(p dbq.SquirePlayer) api.Player {
	out := api.Player{
		Id: p.ID, DisplayName: p.DisplayName, Avatar: p.Avatar, Data: map[string]any{},
		CustomId: p.CustomID, Anonymous: p.DeviceID == nil && p.CustomID == nil,
		StorageBytes: p.StorageBytes, CreatedAt: p.CreatedAt, LastSeenAt: p.LastSeenAt, Banned: p.BannedAt != nil,
	}
	_ = json.Unmarshal(p.ProfileData, &out.Data)
	if p.Platform != "" {
		out.Platform = &p.Platform
	}
	if p.AppVersion != "" {
		out.AppVersion = &p.AppVersion
	}
	if p.BannedAt != nil && p.BanReason != "" {
		out.BanReason = &p.BanReason
	}
	return out
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// PlayerCheck rejects deleted and banned players after token verification.
func (h *Handlers) PlayerCheck(ctx context.Context, s scope.Scope, playerID string) error {
	p, err := h.q.GetPlayer(ctx, dbq.GetPlayerParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: playerID})
	if db.IsNoRows(err) {
		return httpx.Errf(http.StatusUnauthorized, "player_not_found", "This player no longer exists. Sign in again.")
	}
	if err != nil {
		return err
	}
	if p.BannedAt != nil {
		return httpx.Errf(http.StatusForbidden, "player_banned", "This player is banned.")
	}
	return nil
}

func (h *Handlers) issueTokens(ctx context.Context, q *dbq.Queries, s scope.Scope, p dbq.SquirePlayer, family string, created bool) (api.Tokens, error) {
	now := time.Now()
	access, err := h.tokens.Sign(tokens.Claims{Sub: p.ID, Org: s.OrgID, Game: s.GameID, Env: s.EnvID, Aud: tokens.AudPlayer, Iat: now.Unix(), Exp: now.Add(accessTTL).Unix()})
	if err != nil {
		return api.Tokens{}, err
	}
	if family == "" {
		family = ids.Random(16)
	}
	refresh := "rt_" + ids.Token(43)
	if err := q.InsertRefreshToken(ctx, dbq.InsertRefreshTokenParams{
		TokenHash: auth.HashToken(refresh), OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID,
		PlayerID: p.ID, FamilyID: family, ExpiresAt: now.Add(refreshTTL),
	}); err != nil {
		return api.Tokens{}, err
	}
	return api.Tokens{PlayerId: p.ID, AccessToken: access, ExpiresIn: int(accessTTL.Seconds()), RefreshToken: refresh, Created: created, Player: toPlayer(p)}, nil
}

// createPlayer inserts a player with a fresh p_ ID, retrying the rare collision.
func createPlayer(ctx context.Context, q *dbq.Queries, s scope.Scope, deviceID, customID *string, platform, appVersion string) (dbq.SquirePlayer, error) {
	var p dbq.SquirePlayer
	var err error
	for range 5 {
		p, err = q.CreatePlayer(ctx, dbq.CreatePlayerParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: ids.Player(),
			DeviceID: deviceID, CustomID: customID, Platform: trunc(platform, 32), AppVersion: trunc(appVersion, 32)})
		if !db.IsUniqueViolation(err, "players_pkey") {
			return p, err
		}
	}
	return p, err
}

func (h *Handlers) checkBanned(p dbq.SquirePlayer) error {
	if p.BannedAt != nil {
		return httpx.Errf(http.StatusForbidden, "player_banned", "This player is banned.")
	}
	return nil
}

func (h *Handlers) SignInAnonymously(ctx context.Context, req api.SignInAnonymouslyRequestObject) (api.SignInAnonymouslyResponseObject, error) {
	s := currentScope(ctx)
	var info api.ClientInfo
	if req.Body != nil {
		info = *req.Body
	}
	var out api.Tokens
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		p, err := createPlayer(ctx, q, s, nil, nil, str(info.Platform), str(info.AppVersion))
		if err != nil {
			return err
		}
		out, err = h.issueTokens(ctx, q, s, p, "", true)
		return err
	})
	if err != nil {
		return nil, err
	}
	return api.SignInAnonymously200JSONResponse(out), nil
}

func (h *Handlers) SignInWithDevice(ctx context.Context, req api.SignInWithDeviceRequestObject) (api.SignInWithDeviceResponseObject, error) {
	s := currentScope(ctx)
	b := req.Body
	dev := strings.TrimSpace(b.DeviceId)
	if len(dev) < 8 || len(dev) > 128 {
		return nil, badRequest("invalid_device_id", "device_id must be 8–128 characters.")
	}
	out, err := h.signInBy(ctx, s, func(q *dbq.Queries) (dbq.SquirePlayer, error) {
		return q.GetPlayerByDevice(ctx, dbq.GetPlayerByDeviceParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, DeviceID: &dev})
	}, func(q *dbq.Queries) (dbq.SquirePlayer, error) {
		return createPlayer(ctx, q, s, &dev, nil, str(b.Platform), str(b.AppVersion))
	}, str(b.Platform), str(b.AppVersion))
	if err != nil {
		return nil, err
	}
	return api.SignInWithDevice200JSONResponse(out), nil
}

func (h *Handlers) SignInWithCustomId(ctx context.Context, req api.SignInWithCustomIdRequestObject) (api.SignInWithCustomIdResponseObject, error) {
	s := currentScope(ctx)
	b := req.Body
	cid := strings.TrimSpace(b.CustomId)
	if cid == "" || len(cid) > 128 {
		return nil, badRequest("invalid_custom_id", "custom_id must be 1–128 characters.")
	}
	out, err := h.signInBy(ctx, s, func(q *dbq.Queries) (dbq.SquirePlayer, error) {
		return q.GetPlayerByCustomID(ctx, dbq.GetPlayerByCustomIDParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, CustomID: &cid})
	}, func(q *dbq.Queries) (dbq.SquirePlayer, error) {
		return createPlayer(ctx, q, s, nil, &cid, str(b.Platform), str(b.AppVersion))
	}, str(b.Platform), str(b.AppVersion))
	if err != nil {
		return nil, err
	}
	return api.SignInWithCustomId200JSONResponse(out), nil
}

// signInBy finds a player or creates one, handling a concurrent create.
func (h *Handlers) signInBy(ctx context.Context, s scope.Scope, find, create func(q *dbq.Queries) (dbq.SquirePlayer, error), platform, appVersion string) (api.Tokens, error) {
	var out api.Tokens
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		created := false
		p, err := find(q)
		if db.IsNoRows(err) {
			p, err = create(q)
			created = err == nil
		}
		if err != nil {
			return err
		}
		if err := h.checkBanned(p); err != nil {
			return err
		}
		if !created {
			_ = q.TouchPlayer(ctx, dbq.TouchPlayerParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: p.ID, Platform: trunc(platform, 32), AppVersion: trunc(appVersion, 32)})
		}
		out, err = h.issueTokens(ctx, q, s, p, "", created)
		return err
	})
	if db.IsUniqueViolation(err) {
		// Another request created the same device/custom player first.
		return h.signInBy(ctx, s, find, func(*dbq.Queries) (dbq.SquirePlayer, error) { return dbq.SquirePlayer{}, err }, platform, appVersion)
	}
	return out, err
}

func (h *Handlers) RefreshToken(ctx context.Context, req api.RefreshTokenRequestObject) (api.RefreshTokenResponseObject, error) {
	s := currentScope(ctx)
	invalid := httpx.Errf(http.StatusUnauthorized, "invalid_refresh_token", "The refresh token is invalid or expired. Sign in again.")
	hash := auth.HashToken(req.Body.RefreshToken)
	var out api.Tokens
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		rt, err := q.GetRefreshToken(ctx, hash)
		if db.IsNoRows(err) {
			return invalid
		}
		if err != nil {
			return err
		}
		if rt.OrgID != s.OrgID || rt.GameID != s.GameID || rt.EnvID != s.EnvID {
			return invalid
		}
		if rt.UsedAt != nil && rt.RevokedAt == nil {
			// Reuse of a rotated token: assume theft and revoke the family.
			return q.RevokeRefreshFamily(ctx, dbq.RevokeRefreshFamilyParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, FamilyID: rt.FamilyID})
		}
		n, err := q.UseRefreshToken(ctx, hash)
		if err != nil {
			return err
		}
		if n == 0 {
			return invalid
		}
		p, err := q.GetPlayer(ctx, dbq.GetPlayerParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: rt.PlayerID})
		if err != nil {
			return invalid
		}
		if err := h.checkBanned(p); err != nil {
			return err
		}
		_ = q.TouchPlayer(ctx, dbq.TouchPlayerParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: p.ID})
		out, err = h.issueTokens(ctx, q, s, p, rt.FamilyID, false)
		return err
	})
	if err != nil {
		return nil, err
	}
	if out.AccessToken == "" {
		return nil, httpx.Errf(http.StatusUnauthorized, "refresh_reused", "This refresh token was already used; all sessions for it were revoked. Sign in again.")
	}
	return api.RefreshToken200JSONResponse(out), nil
}

func (h *Handlers) SignOutPlayer(ctx context.Context, req api.SignOutPlayerRequestObject) (api.SignOutPlayerResponseObject, error) {
	s := currentScope(ctx)
	rt, err := h.q.GetRefreshToken(ctx, auth.HashToken(req.Body.RefreshToken))
	if err == nil && rt.OrgID == s.OrgID && rt.GameID == s.GameID && rt.EnvID == s.EnvID {
		if err := h.q.RevokeRefreshFamily(ctx, dbq.RevokeRefreshFamilyParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, FamilyID: rt.FamilyID}); err != nil {
			return nil, err
		}
	}
	return api.SignOutPlayer204Response{}, nil
}

func (h *Handlers) LinkCustomId(ctx context.Context, req api.LinkCustomIdRequestObject) (api.LinkCustomIdResponseObject, error) {
	s, p := currentScope(ctx), principal(ctx)
	cid := strings.TrimSpace(req.Body.CustomId)
	if cid == "" || len(cid) > 128 {
		return nil, badRequest("invalid_custom_id", "custom_id must be 1–128 characters.")
	}
	n, err := h.q.LinkCustomID(ctx, dbq.LinkCustomIDParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: p.PlayerID, CustomID: &cid})
	if db.IsUniqueViolation(err) {
		return nil, conflict("custom_id_taken", "Another player already uses this custom ID.")
	}
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, conflict("already_linked", "This player is already linked to a different custom ID.")
	}
	pl, err := h.q.GetPlayer(ctx, dbq.GetPlayerParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: p.PlayerID})
	if err != nil {
		return nil, err
	}
	return api.LinkCustomId200JSONResponse(toPlayer(pl)), nil
}

func (h *Handlers) GetMyPlayer(ctx context.Context, _ api.GetMyPlayerRequestObject) (api.GetMyPlayerResponseObject, error) {
	s, p := currentScope(ctx), principal(ctx)
	pl, err := h.q.GetPlayer(ctx, dbq.GetPlayerParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: p.PlayerID})
	if err != nil {
		return nil, err
	}
	return api.GetMyPlayer200JSONResponse(toPlayer(pl)), nil
}

func (h *Handlers) UpdateMyPlayer(ctx context.Context, req api.UpdateMyPlayerRequestObject) (api.UpdateMyPlayerResponseObject, error) {
	s, p := currentScope(ctx), principal(ctx)
	var out dbq.SquirePlayer
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		pl, err := q.GetPlayerForUpdate(ctx, dbq.GetPlayerForUpdateParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: p.PlayerID})
		if err != nil {
			return err
		}
		params := dbq.UpdateProfileParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: p.PlayerID,
			DisplayName: pl.DisplayName, Avatar: pl.Avatar, ProfileData: pl.ProfileData, StorageBytes: pl.StorageBytes}
		if req.Body.DisplayName != nil {
			name := strings.TrimSpace(*req.Body.DisplayName)
			if len([]rune(name)) > 32 {
				return badRequest("invalid_display_name", "Display names are up to 32 characters.")
			}
			params.DisplayName = name
		}
		if req.Body.Avatar != nil {
			if len(*req.Body.Avatar) > 256 {
				return badRequest("invalid_avatar", "Avatars are up to 256 characters.")
			}
			params.Avatar = *req.Body.Avatar
		}
		if req.Body.Data != nil {
			raw, _ := json.Marshal(*req.Body.Data)
			if len(raw) > MaxValueBytes {
				return httpx.Errf(http.StatusRequestEntityTooLarge, "value_too_large", "Profile data is limited to 256 KB (this is %d bytes).", len(raw))
			}
			params.StorageBytes = pl.StorageBytes - int64(len(pl.ProfileData)) + int64(len(raw))
			if params.StorageBytes > MaxPlayerBytes {
				return playerQuotaError(params.StorageBytes)
			}
			params.ProfileData = raw
		}
		out, err = q.UpdateProfile(ctx, params)
		return err
	})
	if err != nil {
		return nil, err
	}
	return api.UpdateMyPlayer200JSONResponse(toPlayer(out)), nil
}

func playerQuotaError(total int64) error {
	return httpx.Errf(http.StatusRequestEntityTooLarge, "player_quota_exceeded",
		"Each player can store up to 1 MB in total; this write would make it %d bytes. Delete keys or store less.", total).
		WithDetails(map[string]any{"limit_bytes": MaxPlayerBytes, "would_be_bytes": total})
}

func (h *Handlers) DeleteMyPlayer(ctx context.Context, _ api.DeleteMyPlayerRequestObject) (api.DeleteMyPlayerResponseObject, error) {
	s, p := currentScope(ctx), principal(ctx)
	if err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		return deletePlayerEverywhere(ctx, q, s, p.PlayerID, "player")
	}); err != nil {
		return nil, err
	}
	return api.DeleteMyPlayer204Response{}, nil
}

// deletePlayerEverywhere removes every Postgres row for the player in the
// caller's transaction and opens a deletion request, which Lantern's batch
// job completes for ClickHouse and object storage (TECH_SPEC §8.2).
func deletePlayerEverywhere(ctx context.Context, q *dbq.Queries, s scope.Scope, playerID, reason string) error {
	if err := q.ClearLobbyHost(ctx, dbq.ClearLobbyHostParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, HostPlayerID: playerID}); err != nil {
		return err
	}
	if err := q.InsertDeletionRequest(ctx, dbq.InsertDeletionRequestParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, PlayerID: playerID, Reason: reason}); err != nil {
		return err
	}
	n, err := q.DeletePlayer(ctx, dbq.DeletePlayerParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: playerID})
	if err != nil {
		return err
	}
	if n == 0 && reason != "player" {
		return httpx.ErrNotFound
	}
	return audit.Record(ctx, q, audit.Entry{Action: "player.delete", Target: playerID, After: map[string]string{"reason": reason}, Scope: &s})
}
