package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/factoriato/guild-server/internal/access"
	"github.com/factoriato/guild-server/internal/audit"
	"github.com/factoriato/guild-server/internal/auth"
	"github.com/factoriato/guild-server/internal/db"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/httpx"
	rc "github.com/factoriato/guild-server/internal/remoteconfig"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/factoriato/guild-server/services/squire/internal/api"
)

// configErr maps validation errors to 400/413.
func configErr(err error) error {
	var ve *rc.Error
	if errors.As(err, &ve) {
		status := http.StatusBadRequest
		if ve.Code == "value_too_large" || ve.Code == "config_too_large" || ve.Code == "too_many_keys" {
			status = http.StatusRequestEntityTooLarge
		}
		return httpx.Errf(status, ve.Code, "%s", ve.Message)
	}
	return err
}

func toEntry(e rc.Entry) api.ConfigEntry {
	var v any
	_ = json.Unmarshal(e.Value, &v)
	return api.ConfigEntry{Type: api.ConfigType(e.Type), Value: v}
}

func toEntries(items rc.Items) map[string]api.ConfigEntry {
	out := make(map[string]api.ConfigEntry, len(items))
	for k, e := range items {
		out[k] = toEntry(e)
	}
	return out
}

func (h *Handlers) configState(ctx context.Context, q *dbq.Queries, s scope.Scope) (api.ConfigState, error) {
	out := api.ConfigState{}
	lim := struct {
		MaxConfigBytes *int `json:"max_config_bytes,omitempty"`
		MaxKeys        *int `json:"max_keys,omitempty"`
		MaxValueBytes  *int `json:"max_value_bytes,omitempty"`
	}{ptr(rc.MaxConfigBytes), ptr(rc.MaxKeys), ptr(rc.MaxValueBytes)}
	out.Limits = &lim
	v, err := q.LatestConfigVersion(ctx, dbq.LatestConfigVersionParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
	if err != nil && !db.IsNoRows(err) {
		return out, err
	}
	if err == nil {
		items, _ := rc.Decode(v.Items)
		cv := toVersion(v, items)
		out.Live = &cv
		out.LiveVersion = int(v.Version)
	}
	d, err := q.GetConfigDraft(ctx, dbq.GetConfigDraftParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
	if err != nil && !db.IsNoRows(err) {
		return out, err
	}
	if err == nil {
		items, _ := rc.Decode(d.Items)
		var changes []rc.Change
		_ = json.Unmarshal(d.Changes, &changes)
		cd := api.ConfigDraft{BaseVersion: int(d.BaseVersion), Items: toEntries(items), Stale: int(d.BaseVersion) != out.LiveVersion, Changes: make([]api.DraftChange, 0, len(changes))}
		for _, c := range changes {
			cd.Changes = append(cd.Changes, api.DraftChange{Key: c.Key, Op: api.DraftChangeOp(c.Op), AuthorName: c.AuthorName, At: c.At})
		}
		out.Draft = &cd
	}
	return out, nil
}

func ptr[T any](v T) *T { return &v }

func toVersion(v dbq.SquireConfigVersion, items rc.Items) api.ConfigVersion {
	return api.ConfigVersion{Version: int(v.Version), Items: toEntries(items), Message: v.Message, Source: api.ConfigVersionSource(v.Source),
		PublishedByName: v.PublishedByName, PublishedAt: v.PublishedAt}
}

func (h *Handlers) GetConfigState(ctx context.Context, _ api.GetConfigStateRequestObject) (api.GetConfigStateResponseObject, error) {
	st, err := h.configState(ctx, h.q, currentScope(ctx))
	if err != nil {
		return nil, err
	}
	return api.GetConfigState200JSONResponse(st), nil
}

// editDraft loads (or starts) the draft, applies fn and saves it.
func (h *Handlers) editDraft(ctx context.Context, fn func(items rc.Items) (rc.Change, error)) (api.ConfigState, error) {
	if err := access.Require(ctx, auth.ActEditDraft); err != nil {
		return api.ConfigState{}, err
	}
	s, p := currentScope(ctx), principal(ctx)
	var out api.ConfigState
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		if err := q.LockEnvironmentConfig(ctx, dbq.LockEnvironmentConfigParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID}); err != nil {
			return err
		}
		var base int32
		var items rc.Items
		var changes []rc.Change
		d, err := q.GetConfigDraftForUpdate(ctx, dbq.GetConfigDraftForUpdateParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
		switch {
		case db.IsNoRows(err):
			base, items, err = rc.Live(ctx, q, s)
			if err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			base = d.BaseVersion
			if items, err = rc.Decode(d.Items); err != nil {
				return err
			}
			_ = json.Unmarshal(d.Changes, &changes)
		}
		c, err := fn(items)
		if err != nil {
			return err
		}
		if err := rc.ValidateItems(items); err != nil {
			return configErr(err)
		}
		c.Author, c.AuthorName, c.At = p.UserID, p.Name, time.Now().UTC()
		changes = append(changes, c)
		ib, _ := json.Marshal(items)
		cb, _ := json.Marshal(changes)
		if _, err := q.UpsertConfigDraft(ctx, dbq.UpsertConfigDraftParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, BaseVersion: base, Items: ib, Changes: cb}); err != nil {
			return err
		}
		if err := audit.Record(ctx, q, audit.Entry{Action: "config.draft_" + c.Op, Target: c.Key}); err != nil {
			return err
		}
		out, err = h.configState(ctx, q, s)
		return err
	})
	return out, err
}

func (h *Handlers) SetDraftKey(ctx context.Context, req api.SetDraftKeyRequestObject) (api.SetDraftKeyResponseObject, error) {
	raw, _ := json.Marshal(req.Body.Value)
	entry, err := rc.ValidateEntry(req.Key, rc.Entry{Type: string(req.Body.Type), Value: raw})
	if err != nil {
		return nil, configErr(err)
	}
	st, err := h.editDraft(ctx, func(items rc.Items) (rc.Change, error) {
		items[req.Key] = entry
		return rc.Change{Key: req.Key, Op: "set"}, nil
	})
	if err != nil {
		return nil, err
	}
	return api.SetDraftKey200JSONResponse(st), nil
}

func (h *Handlers) RemoveDraftKey(ctx context.Context, req api.RemoveDraftKeyRequestObject) (api.RemoveDraftKeyResponseObject, error) {
	st, err := h.editDraft(ctx, func(items rc.Items) (rc.Change, error) {
		if _, ok := items[req.Key]; !ok {
			return rc.Change{}, httpx.ErrNotFound
		}
		delete(items, req.Key)
		return rc.Change{Key: req.Key, Op: "delete"}, nil
	})
	if err != nil {
		return nil, err
	}
	return api.RemoveDraftKey200JSONResponse(st), nil
}

func (h *Handlers) DiscardDraft(ctx context.Context, _ api.DiscardDraftRequestObject) (api.DiscardDraftResponseObject, error) {
	if err := access.Require(ctx, auth.ActEditDraft); err != nil {
		return nil, err
	}
	s := currentScope(ctx)
	var out api.ConfigState
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		if err := q.DeleteConfigDraft(ctx, dbq.DeleteConfigDraftParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID}); err != nil {
			return err
		}
		if err := audit.Record(ctx, q, audit.Entry{Action: "config.draft_discard"}); err != nil {
			return err
		}
		var err error
		out, err = h.configState(ctx, q, s)
		return err
	})
	if err != nil {
		return nil, err
	}
	return api.DiscardDraft200JSONResponse(out), nil
}

func (h *Handlers) RebaseDraft(ctx context.Context, _ api.RebaseDraftRequestObject) (api.RebaseDraftResponseObject, error) {
	if err := access.Require(ctx, auth.ActEditDraft); err != nil {
		return nil, err
	}
	s := currentScope(ctx)
	var out api.ConfigState
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		if err := q.LockEnvironmentConfig(ctx, dbq.LockEnvironmentConfigParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID}); err != nil {
			return err
		}
		d, err := q.GetConfigDraftForUpdate(ctx, dbq.GetConfigDraftForUpdateParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
		if db.IsNoRows(err) {
			return conflict("no_draft", "There's no draft to rebase.")
		}
		if err != nil {
			return err
		}
		liveV, live, err := rc.Live(ctx, q, s)
		if err != nil {
			return err
		}
		var base rc.Items
		if d.BaseVersion > 0 {
			bv, err := q.GetConfigVersion(ctx, dbq.GetConfigVersionParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Version: d.BaseVersion})
			if err != nil {
				return err
			}
			base, _ = rc.Decode(bv.Items)
		} else {
			base = rc.Items{}
		}
		draft, _ := rc.Decode(d.Items)
		var changes []rc.Change
		_ = json.Unmarshal(d.Changes, &changes)
		rebased, conflicts := rc.Rebase(base, draft, live, changes)
		rb, _ := json.Marshal(rebased)
		if _, err := q.UpsertConfigDraft(ctx, dbq.UpsertConfigDraftParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, BaseVersion: liveV, Items: rb, Changes: d.Changes}); err != nil {
			return err
		}
		if err := audit.Record(ctx, q, audit.Entry{Action: "config.draft_rebase", After: map[string]any{"onto": liveV, "conflicts": conflicts}}); err != nil {
			return err
		}
		out, err = h.configState(ctx, q, s)
		return err
	})
	if err != nil {
		return nil, err
	}
	return api.RebaseDraft200JSONResponse(out), nil
}

func (h *Handlers) loadItems(ctx context.Context, s scope.Scope, ref string) (rc.Items, error) {
	if ref == "draft" {
		d, err := h.q.GetConfigDraft(ctx, dbq.GetConfigDraftParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
		if db.IsNoRows(err) {
			return nil, httpx.ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		return rc.Decode(d.Items)
	}
	if ref == "live" {
		_, items, err := rc.Live(ctx, h.q, s)
		return items, err
	}
	n, err := strconv.Atoi(ref)
	if err != nil || n < 0 {
		return nil, badRequest("invalid_version", "Use a version number, 'live' or 'draft'.")
	}
	if n == 0 {
		return rc.Items{}, nil
	}
	v, err := h.q.GetConfigVersion(ctx, dbq.GetConfigVersionParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Version: int32(n)})
	if db.IsNoRows(err) {
		return nil, httpx.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return rc.Decode(v.Items)
}

func (h *Handlers) DiffConfig(ctx context.Context, req api.DiffConfigRequestObject) (api.DiffConfigResponseObject, error) {
	s := currentScope(ctx)
	a, err := h.loadItems(ctx, s, req.Params.From)
	if err != nil {
		return nil, err
	}
	b, err := h.loadItems(ctx, s, req.Params.To)
	if err != nil {
		return nil, err
	}
	out := api.DiffConfig200JSONResponse{From: req.Params.From, To: req.Params.To, Entries: []api.ConfigDiffEntry{}}
	for _, d := range rc.Diff(a, b) {
		e := api.ConfigDiffEntry{Key: d.Key, Change: api.ConfigDiffEntryChange(d.Change)}
		if d.Before != nil {
			v := toEntry(*d.Before)
			e.Before = &v
		}
		if d.After != nil {
			v := toEntry(*d.After)
			e.After = &v
		}
		out.Entries = append(out.Entries, e)
	}
	return out, nil
}

func (h *Handlers) PublishConfig(ctx context.Context, req api.PublishConfigRequestObject) (api.PublishConfigResponseObject, error) {
	if err := access.Require(ctx, auth.ActPublish); err != nil {
		return nil, err
	}
	s, p := currentScope(ctx), principal(ctx)
	var out api.ConfigState
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		if err := q.LockEnvironmentConfig(ctx, dbq.LockEnvironmentConfigParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID}); err != nil {
			return err
		}
		d, err := q.GetConfigDraftForUpdate(ctx, dbq.GetConfigDraftForUpdateParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
		if db.IsNoRows(err) {
			return conflict("no_draft", "There's nothing to publish: the draft is empty.")
		}
		if err != nil {
			return err
		}
		liveV, _, err := rc.Live(ctx, q, s)
		if err != nil {
			return err
		}
		if d.BaseVersion != liveV || int32(req.Body.BaseVersion) != liveV {
			return httpx.Errf(http.StatusConflict, "draft_stale", "Version %d was published after this draft started. Review the rebase, then publish.", liveV).
				WithDetails(map[string]any{"live_version": liveV, "draft_base_version": d.BaseVersion})
		}
		items, err := rc.Decode(d.Items)
		if err != nil {
			return err
		}
		v, err := rc.Publish(ctx, q, s, items, "console", req.Body.Message, rc.Actor{ID: p.UserID, Name: p.Name}, false)
		if err != nil {
			return configErr(err)
		}
		if err := q.DeleteConfigDraft(ctx, dbq.DeleteConfigDraftParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID}); err != nil {
			return err
		}
		if err := audit.Record(ctx, q, audit.Entry{Action: "config.publish", Target: fmt.Sprintf("v%d", v.Version), After: map[string]any{"message": req.Body.Message}}); err != nil {
			return err
		}
		out, err = h.configState(ctx, q, s)
		return err
	})
	if err != nil {
		return nil, err
	}
	return api.PublishConfig200JSONResponse(out), nil
}

func (h *Handlers) ListConfigVersions(ctx context.Context, _ api.ListConfigVersionsRequestObject) (api.ListConfigVersionsResponseObject, error) {
	s := currentScope(ctx)
	rows, err := h.q.ListConfigVersions(ctx, dbq.ListConfigVersionsParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Lim: 100})
	if err != nil {
		return nil, err
	}
	out := make(api.ListConfigVersions200JSONResponse, 0, len(rows))
	for _, r := range rows {
		out = append(out, api.ConfigVersionSummary{Version: int(r.Version), Message: r.Message, Source: api.ConfigVersionSummarySource(r.Source), PublishedByName: r.PublishedByName, PublishedAt: r.PublishedAt})
	}
	return out, nil
}

func (h *Handlers) GetConfigVersion(ctx context.Context, req api.GetConfigVersionRequestObject) (api.GetConfigVersionResponseObject, error) {
	s := currentScope(ctx)
	v, err := h.q.GetConfigVersion(ctx, dbq.GetConfigVersionParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Version: int32(req.Version)})
	if db.IsNoRows(err) {
		return nil, httpx.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	items, _ := rc.Decode(v.Items)
	return api.GetConfigVersion200JSONResponse(toVersion(v, items)), nil
}

func (h *Handlers) RollbackConfig(ctx context.Context, req api.RollbackConfigRequestObject) (api.RollbackConfigResponseObject, error) {
	if err := access.Require(ctx, auth.ActPublish); err != nil {
		return nil, err
	}
	s, p := currentScope(ctx), principal(ctx)
	var out api.ConfigState
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		old, err := q.GetConfigVersion(ctx, dbq.GetConfigVersionParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Version: int32(req.Body.Version)})
		if db.IsNoRows(err) {
			return httpx.ErrNotFound
		}
		if err != nil {
			return err
		}
		items, err := rc.Decode(old.Items)
		if err != nil {
			return err
		}
		msg := str(req.Body.Message)
		if msg == "" {
			msg = fmt.Sprintf("Rollback to v%d", old.Version)
		}
		v, err := rc.Publish(ctx, q, s, items, "rollback", msg, rc.Actor{ID: p.UserID, Name: p.Name}, false)
		if err != nil {
			return configErr(err)
		}
		if err := audit.Record(ctx, q, audit.Entry{Action: "config.rollback", Target: fmt.Sprintf("v%d", v.Version), After: map[string]any{"to": old.Version}}); err != nil {
			return err
		}
		out, err = h.configState(ctx, q, s)
		return err
	})
	if err != nil {
		return nil, err
	}
	return api.RollbackConfig200JSONResponse(out), nil
}

// --- client ---

func (h *Handlers) GetClientConfig(ctx context.Context, req api.GetClientConfigRequestObject) (api.GetClientConfigResponseObject, error) {
	s := currentScope(ctx)
	v, items, err := rc.Live(ctx, h.q, s)
	if err != nil {
		return nil, err
	}
	experiments := []map[string]any{}
	expHash := "0"
	if h.Experiments != nil {
		if experiments, expHash, err = h.Experiments(ctx, s); err != nil {
			return nil, err
		}
	}
	etag := fmt.Sprintf(`"v%d-e%s"`, v, expHash)
	cache := "private, max-age=60"
	if req.Params.IfNoneMatch != nil && *req.Params.IfNoneMatch == etag {
		if w := access.Writer(ctx); w != nil {
			w.Header().Set("ETag", etag)
			w.Header().Set("Cache-Control", cache)
		}
		return api.GetClientConfig304Response{}, nil
	}
	values := map[string]any{}
	for k, raw := range items.Values() {
		var val any
		_ = json.Unmarshal(raw, &val)
		values[k] = val
	}
	exps := make([]map[string]any, len(experiments))
	copy(exps, experiments)
	return api.GetClientConfig200JSONResponse{
		Body:    api.ClientConfig{Version: int(v), Values: values, Experiments: exps},
		Headers: api.GetClientConfig200ResponseHeaders{ETag: &etag, CacheControl: &cache},
	}, nil
}
