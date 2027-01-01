package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/factoriato/guild-server/internal/access"
	"github.com/factoriato/guild-server/internal/audit"
	"github.com/factoriato/guild-server/internal/auth"
	"github.com/factoriato/guild-server/internal/db"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/httpx"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/factoriato/guild-server/services/squire/internal/api"
)

var storageKeyRe = regexp.MustCompile(`^[a-z0-9_.-]{1,128}$`)

// encodeValue validates a storage key and value and returns compact JSON.
func encodeValue(key string, v any) ([]byte, error) {
	if !storageKeyRe.MatchString(key) {
		return nil, badRequest("invalid_key", "Keys use a–z, 0–9, _ . - (up to 128 characters); module keys start with '<module>.'.")
	}
	if v == nil {
		return nil, badRequest("missing_value", "Send {\"value\": …}. To remove a key, use DELETE.")
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, badRequest("invalid_value", "The value isn't valid JSON.")
	}
	var buf bytes.Buffer
	_ = json.Compact(&buf, raw)
	if buf.Len() > MaxValueBytes {
		return nil, httpx.Errf(http.StatusRequestEntityTooLarge, "value_too_large",
			"A key can hold up to 256 KB; this value is %d bytes. Split it across keys.", buf.Len()).
			WithDetails(map[string]any{"limit_bytes": MaxValueBytes, "size_bytes": buf.Len()})
	}
	return buf.Bytes(), nil
}

func parseVersion(h *string) (int64, bool, error) {
	if h == nil || *h == "" {
		return 0, false, nil
	}
	v, err := strconv.ParseInt(strings.Trim(strings.TrimPrefix(*h, "W/"), `"`), 10, 64)
	if err != nil {
		return 0, false, badRequest("invalid_if_match", "If-Match must be the version number.")
	}
	return v, true, nil
}

func versionConflict(current int64) error {
	return httpx.Errf(http.StatusConflict, "version_conflict", "The value changed since you read it (current version %d). Read it again and retry.", current).
		WithDetails(map[string]any{"current_version": current})
}

func toItem(key string, value []byte, version int64, at time.Time) api.StorageItem {
	return api.StorageItem{Key: key, Value: json.RawMessage(value), Version: version, UpdatedAt: at}
}

// orgStorageCheck enforces the org's storage limit when one is set
// (self-hosted default: unlimited, still metered).
func (h *Handlers) orgStorageCheck(ctx context.Context, q *dbq.Queries, org string, delta int64) error {
	if delta <= 0 {
		return nil
	}
	limits, err := q.ListOrgLimits(ctx, org)
	if err != nil {
		return err
	}
	for _, l := range limits {
		if l.Metric == "storage_bytes" {
			used, err := q.OrgStorageBytes(ctx, org)
			if err != nil {
				return err
			}
			if used+delta > l.Lim {
				return httpx.Errf(http.StatusInsufficientStorage, "storage_quota_exceeded", "The organization reached its storage quota.")
			}
		}
	}
	return nil
}

func (h *Handlers) ListMyStorage(ctx context.Context, _ api.ListMyStorageRequestObject) (api.ListMyStorageResponseObject, error) {
	s, p := currentScope(ctx), principal(ctx)
	rows, err := h.q.ListPlayerStorage(ctx, dbq.ListPlayerStorageParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, PlayerID: p.PlayerID})
	if err != nil {
		return nil, err
	}
	out := make(api.ListMyStorage200JSONResponse, 0, len(rows))
	for _, r := range rows {
		out = append(out, api.StorageMeta{Key: r.Key, SizeBytes: int(r.SizeBytes), Version: r.Version, UpdatedAt: r.UpdatedAt})
	}
	return out, nil
}

func (h *Handlers) GetMyStorage(ctx context.Context, req api.GetMyStorageRequestObject) (api.GetMyStorageResponseObject, error) {
	s, p := currentScope(ctx), principal(ctx)
	r, err := h.q.GetPlayerStorage(ctx, dbq.GetPlayerStorageParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, PlayerID: p.PlayerID, Key: req.Key})
	if db.IsNoRows(err) {
		return nil, httpx.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return api.GetMyStorage200JSONResponse(toItem(r.Key, r.Value, r.Version, r.UpdatedAt)), nil
}

func (h *Handlers) PutMyStorage(ctx context.Context, req api.PutMyStorageRequestObject) (api.PutMyStorageResponseObject, error) {
	s, p := currentScope(ctx), principal(ctx)
	raw, err := encodeValue(req.Key, req.Body.Value)
	if err != nil {
		return nil, err
	}
	want, hasIfMatch, err := parseVersion(req.Params.IfMatch)
	if err != nil {
		return nil, err
	}
	mustBeNew := req.Params.IfNoneMatch != nil && *req.Params.IfNoneMatch == "*"
	var out dbq.SquirePlayerStorage
	err = db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		// Lock the player row: it carries the running total for the 1 MB check.
		pl, err := q.GetPlayerForUpdate(ctx, dbq.GetPlayerForUpdateParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: p.PlayerID})
		if err != nil {
			return err
		}
		cur, err := q.GetPlayerStorage(ctx, dbq.GetPlayerStorageParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, PlayerID: p.PlayerID, Key: req.Key})
		exists := err == nil
		if err != nil && !db.IsNoRows(err) {
			return err
		}
		switch {
		case exists && mustBeNew:
			return versionConflict(cur.Version)
		case hasIfMatch && (!exists || cur.Version != want):
			return versionConflict(cur.Version)
		}
		delta := int64(len(raw))
		if exists {
			delta -= int64(cur.SizeBytes)
		}
		total := pl.StorageBytes + delta
		if total > MaxPlayerBytes {
			return playerQuotaError(total)
		}
		if err := h.orgStorageCheck(ctx, q, s.OrgID, delta); err != nil {
			return err
		}
		if exists {
			out, err = q.UpdatePlayerStorage(ctx, dbq.UpdatePlayerStorageParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, PlayerID: p.PlayerID, Key: req.Key, Value: raw, SizeBytes: int32(len(raw))})
		} else {
			out, err = q.InsertPlayerStorage(ctx, dbq.InsertPlayerStorageParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, PlayerID: p.PlayerID, Key: req.Key, Value: raw, SizeBytes: int32(len(raw))})
		}
		if err != nil {
			return err
		}
		return q.SetStorageBytes(ctx, dbq.SetStorageBytesParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: p.PlayerID, StorageBytes: total})
	})
	if err != nil {
		return nil, err
	}
	return api.PutMyStorage200JSONResponse(toItem(out.Key, out.Value, out.Version, out.UpdatedAt)), nil
}

func (h *Handlers) DeleteMyStorage(ctx context.Context, req api.DeleteMyStorageRequestObject) (api.DeleteMyStorageResponseObject, error) {
	s, p := currentScope(ctx), principal(ctx)
	want, hasIfMatch, err := parseVersion(req.Params.IfMatch)
	if err != nil {
		return nil, err
	}
	err = db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		pl, err := q.GetPlayerForUpdate(ctx, dbq.GetPlayerForUpdateParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: p.PlayerID})
		if err != nil {
			return err
		}
		k := dbq.GetPlayerStorageParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, PlayerID: p.PlayerID, Key: req.Key}
		cur, err := q.GetPlayerStorage(ctx, k)
		if db.IsNoRows(err) {
			return httpx.ErrNotFound
		}
		if err != nil {
			return err
		}
		if hasIfMatch && cur.Version != want {
			return versionConflict(cur.Version)
		}
		size, err := q.DeletePlayerStorage(ctx, dbq.DeletePlayerStorageParams(k))
		if err != nil {
			return err
		}
		return q.SetStorageBytes(ctx, dbq.SetStorageBytesParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: p.PlayerID, StorageBytes: max(0, pl.StorageBytes-int64(size))})
	})
	if err != nil {
		return nil, err
	}
	return api.DeleteMyStorage204Response{}, nil
}

// --- global storage ---

func (h *Handlers) readGlobal(ctx context.Context, s scope.Scope, key string) (api.StorageItem, error) {
	r, err := h.q.GetGlobalStorage(ctx, dbq.GetGlobalStorageParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Key: key})
	if db.IsNoRows(err) {
		return api.StorageItem{}, httpx.ErrNotFound
	}
	if err != nil {
		return api.StorageItem{}, err
	}
	return toItem(r.Key, r.Value, r.Version, r.UpdatedAt), nil
}

func (h *Handlers) writeGlobal(ctx context.Context, key string, v any, by string) (api.StorageItem, error) {
	s := currentScope(ctx)
	raw, err := encodeValue(key, v)
	if err != nil {
		return api.StorageItem{}, err
	}
	var out dbq.SquireGlobalStorage
	err = db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		if err := h.orgStorageCheck(ctx, q, s.OrgID, int64(len(raw))); err != nil {
			return err
		}
		out, err = q.UpsertGlobalStorage(ctx, dbq.UpsertGlobalStorageParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Key: key, Value: raw, SizeBytes: int32(len(raw)), UpdatedBy: by})
		if err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "global_storage.write", Target: key, After: map[string]any{"version": out.Version, "size_bytes": len(raw)}})
	})
	if err != nil {
		return api.StorageItem{}, err
	}
	return toItem(out.Key, out.Value, out.Version, out.UpdatedAt), nil
}

func (h *Handlers) GetGlobal(ctx context.Context, req api.GetGlobalRequestObject) (api.GetGlobalResponseObject, error) {
	it, err := h.readGlobal(ctx, currentScope(ctx), req.Key)
	if err != nil {
		return nil, err
	}
	return api.GetGlobal200JSONResponse(it), nil
}

func (h *Handlers) PutGlobalServer(ctx context.Context, req api.PutGlobalServerRequestObject) (api.PutGlobalServerResponseObject, error) {
	it, err := h.writeGlobal(ctx, req.Key, req.Body.Value, principal(ctx).KeyID)
	if err != nil {
		return nil, err
	}
	return api.PutGlobalServer200JSONResponse(it), nil
}

func (h *Handlers) ListGlobal(ctx context.Context, _ api.ListGlobalRequestObject) (api.ListGlobalResponseObject, error) {
	s := currentScope(ctx)
	rows, err := h.q.ListGlobalStorage(ctx, dbq.ListGlobalStorageParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
	if err != nil {
		return nil, err
	}
	out := make(api.ListGlobal200JSONResponse, 0, len(rows))
	for _, r := range rows {
		out = append(out, api.StorageMeta{Key: r.Key, SizeBytes: int(r.SizeBytes), Version: r.Version, UpdatedAt: r.UpdatedAt})
	}
	return out, nil
}

func (h *Handlers) GetGlobalConsole(ctx context.Context, req api.GetGlobalConsoleRequestObject) (api.GetGlobalConsoleResponseObject, error) {
	it, err := h.readGlobal(ctx, currentScope(ctx), req.Key)
	if err != nil {
		return nil, err
	}
	return api.GetGlobalConsole200JSONResponse(it), nil
}

func (h *Handlers) PutGlobalConsole(ctx context.Context, req api.PutGlobalConsoleRequestObject) (api.PutGlobalConsoleResponseObject, error) {
	if err := access.Require(ctx, auth.ActEditData); err != nil {
		return nil, err
	}
	it, err := h.writeGlobal(ctx, req.Key, req.Body.Value, principal(ctx).UserID)
	if err != nil {
		return nil, err
	}
	return api.PutGlobalConsole200JSONResponse(it), nil
}

func (h *Handlers) DeleteGlobalConsole(ctx context.Context, req api.DeleteGlobalConsoleRequestObject) (api.DeleteGlobalConsoleResponseObject, error) {
	if err := access.Require(ctx, auth.ActEditData); err != nil {
		return nil, err
	}
	s := currentScope(ctx)
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		n, err := q.DeleteGlobalStorage(ctx, dbq.DeleteGlobalStorageParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Key: req.Key})
		if err != nil {
			return err
		}
		if n == 0 {
			return httpx.ErrNotFound
		}
		return audit.Record(ctx, q, audit.Entry{Action: "global_storage.delete", Target: req.Key})
	})
	if err != nil {
		return nil, err
	}
	return api.DeleteGlobalConsole204Response{}, nil
}

// --- console: players ---

func (h *Handlers) getPlayerRow(ctx context.Context, q *dbq.Queries, id string) (dbq.SquirePlayer, error) {
	s := currentScope(ctx)
	p, err := q.GetPlayer(ctx, dbq.GetPlayerParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: id})
	if db.IsNoRows(err) {
		return p, httpx.ErrNotFound
	}
	return p, err
}

func (h *Handlers) ListPlayers(ctx context.Context, req api.ListPlayersRequestObject) (api.ListPlayersResponseObject, error) {
	s := currentScope(ctx)
	limit := 50
	if req.Params.Limit != nil {
		limit = *req.Params.Limit
	}
	rows, err := h.q.SearchPlayers(ctx, dbq.SearchPlayersParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID,
		Query: strings.TrimSpace(str(req.Params.Q)), Before: req.Params.Before, Lim: int32(limit)})
	if err != nil {
		return nil, err
	}
	total, err := h.q.CountPlayers(ctx, dbq.CountPlayersParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
	if err != nil {
		return nil, err
	}
	out := api.ListPlayers200JSONResponse{Players: make([]api.Player, 0, len(rows)), Total: total}
	for _, r := range rows {
		out.Players = append(out.Players, toPlayer(r))
	}
	if len(rows) == limit {
		last := rows[len(rows)-1].CreatedAt
		out.NextBefore = &last
	}
	return out, nil
}

func (h *Handlers) GetPlayer(ctx context.Context, req api.GetPlayerRequestObject) (api.GetPlayerResponseObject, error) {
	s := currentScope(ctx)
	p, err := h.getPlayerRow(ctx, h.q, req.Player)
	if err != nil {
		return nil, err
	}
	rows, err := h.q.ListPlayerStorage(ctx, dbq.ListPlayerStorageParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, PlayerID: p.ID})
	if err != nil {
		return nil, err
	}
	out := api.GetPlayer200JSONResponse{Player: toPlayer(p), Storage: make([]api.StorageMeta, 0, len(rows))}
	for _, r := range rows {
		out.Storage = append(out.Storage, api.StorageMeta{Key: r.Key, SizeBytes: int(r.SizeBytes), Version: r.Version, UpdatedAt: r.UpdatedAt})
	}
	return out, nil
}

func (h *Handlers) GetPlayerStorage(ctx context.Context, req api.GetPlayerStorageRequestObject) (api.GetPlayerStorageResponseObject, error) {
	s := currentScope(ctx)
	r, err := h.q.GetPlayerStorage(ctx, dbq.GetPlayerStorageParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, PlayerID: req.Player, Key: req.Key})
	if db.IsNoRows(err) {
		return nil, httpx.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return api.GetPlayerStorage200JSONResponse(toItem(r.Key, r.Value, r.Version, r.UpdatedAt)), nil
}

func (h *Handlers) playerAdmin(ctx context.Context, id, action string, fn func(q *dbq.Queries, p dbq.SquirePlayer) error) (api.Player, error) {
	if err := access.Require(ctx, auth.ActPlayerAdmin); err != nil {
		return api.Player{}, err
	}
	var out dbq.SquirePlayer
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		p, err := h.getPlayerRow(ctx, q, id)
		if err != nil {
			return err
		}
		if err := fn(q, p); err != nil {
			return err
		}
		if out, err = h.getPlayerRow(ctx, q, id); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: action, Target: id})
	})
	return toPlayer(out), err
}

func (h *Handlers) BanPlayer(ctx context.Context, req api.BanPlayerRequestObject) (api.BanPlayerResponseObject, error) {
	s := currentScope(ctx)
	reason := strings.TrimSpace(req.Body.Reason)
	if reason == "" || len(reason) > 200 {
		return nil, badRequest("invalid_reason", "Give a reason (up to 200 characters).")
	}
	p, err := h.playerAdmin(ctx, req.Player, "player.ban", func(q *dbq.Queries, p dbq.SquirePlayer) error {
		if _, err := q.BanPlayer(ctx, dbq.BanPlayerParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: p.ID, Reason: reason}); err != nil {
			return err
		}
		return q.RevokePlayerRefreshTokens(ctx, dbq.RevokePlayerRefreshTokensParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, PlayerID: p.ID})
	})
	if err != nil {
		return nil, err
	}
	return api.BanPlayer200JSONResponse(p), nil
}

func (h *Handlers) UnbanPlayer(ctx context.Context, req api.UnbanPlayerRequestObject) (api.UnbanPlayerResponseObject, error) {
	s := currentScope(ctx)
	p, err := h.playerAdmin(ctx, req.Player, "player.unban", func(q *dbq.Queries, p dbq.SquirePlayer) error {
		_, err := q.UnbanPlayer(ctx, dbq.UnbanPlayerParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: p.ID})
		return err
	})
	if err != nil {
		return nil, err
	}
	return api.UnbanPlayer200JSONResponse(p), nil
}

func (h *Handlers) ResetPlayer(ctx context.Context, req api.ResetPlayerRequestObject) (api.ResetPlayerResponseObject, error) {
	s := currentScope(ctx)
	if req.Body.Confirm != req.Player {
		return nil, unprocessable("confirmation_mismatch", "Type the player ID exactly to confirm.")
	}
	p, err := h.playerAdmin(ctx, req.Player, "player.reset", func(q *dbq.Queries, p dbq.SquirePlayer) error {
		if err := q.DeleteAllPlayerStorage(ctx, dbq.DeleteAllPlayerStorageParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, PlayerID: p.ID}); err != nil {
			return err
		}
		return q.ResetPlayer(ctx, dbq.ResetPlayerParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: p.ID})
	})
	if err != nil {
		return nil, err
	}
	return api.ResetPlayer200JSONResponse(p), nil
}

func (h *Handlers) DeletePlayer(ctx context.Context, req api.DeletePlayerRequestObject) (api.DeletePlayerResponseObject, error) {
	if err := access.Require(ctx, auth.ActPlayerAdmin); err != nil {
		return nil, err
	}
	if req.Body.Confirm != req.Player {
		return nil, unprocessable("confirmation_mismatch", "Type the player ID exactly to confirm.")
	}
	s := currentScope(ctx)
	if err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		return deletePlayerEverywhere(ctx, q, s, req.Player, "console")
	}); err != nil {
		return nil, err
	}
	return api.DeletePlayer204Response{}, nil
}

func (h *Handlers) ExportPlayer(ctx context.Context, req api.ExportPlayerRequestObject) (api.ExportPlayerResponseObject, error) {
	if err := access.Require(ctx, auth.ActExportPlayers); err != nil {
		return nil, err
	}
	s := currentScope(ctx)
	p, err := h.getPlayerRow(ctx, h.q, req.Player)
	if err != nil {
		return nil, err
	}
	rows, err := h.q.ExportPlayerStorage(ctx, dbq.ExportPlayerStorageParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, PlayerID: p.ID})
	if err != nil {
		return nil, err
	}
	out := api.ExportPlayer200JSONResponse{Player: toPlayer(p), Storage: make([]api.StorageItem, 0, len(rows)), ExportedAt: time.Now().UTC()}
	for _, r := range rows {
		out.Storage = append(out.Storage, toItem(r.Key, r.Value, r.Version, r.UpdatedAt))
	}
	if err := audit.Record(ctx, h.q, audit.Entry{Action: "player.export", Target: p.ID}); err != nil {
		return nil, err
	}
	return out, nil
}
