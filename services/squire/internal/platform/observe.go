package platform

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/probes"
	"github.com/factoriato/guild-server/internal/quotas"
	"github.com/factoriato/guild-server/services/squire/internal/api"
	openapi_types "github.com/oapi-codegen/runtime/types"
)

// PlatformComponents are always listed, Unknown until probed.
var PlatformComponents = []string{
	"squire.postgres", "lantern.clickhouse", "lantern.object_storage", "crossroads.postgres", "relay",
}

var meteredMetrics = []string{quotas.Requests, quotas.EventsIngested, quotas.EventsSampledOut, quotas.StorageBytes, quotas.RelayBytes, quotas.CrashReports}

func (h *Handlers) GetUsage(ctx context.Context, req api.GetUsageRequestObject) (api.GetUsageResponseObject, error) {
	s := currentScope(ctx)
	days := 30
	if req.Params.Days != nil {
		days = *req.Params.Days
	}
	since := time.Now().UTC().AddDate(0, 0, -days+1).Truncate(24 * time.Hour)
	rows, err := h.q.ListUsage(ctx, dbq.ListUsageParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Since: since})
	if err != nil {
		return nil, err
	}
	out := api.GetUsage200JSONResponse{Days: make([]api.UsageDay, 0, len(rows)), Limits: []api.UsageLimit{}}
	for _, r := range rows {
		out.Days = append(out.Days, api.UsageDay{Day: openapi_types.Date{Time: r.Day}, Metric: r.Metric, Value: r.Value})
	}
	for _, m := range meteredMetrics {
		used, lim, err := h.meter.Usage(ctx, s.OrgID, m)
		if err != nil {
			return nil, err
		}
		out.Limits = append(out.Limits, api.UsageLimit{Metric: m, UsedThisMonth: used, Limit: lim})
	}
	return out, nil
}

func (h *Handlers) GetEnvHealth(ctx context.Context, _ api.GetEnvHealthRequestObject) (api.GetEnvHealthResponseObject, error) {
	s := currentScope(ctx)
	now := time.Now()
	rows, err := h.q.RecentProbeResults(ctx, dbq.RecentProbeResultsParams{Since: now.Add(-probes.Window), OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
	if err != nil {
		return nil, err
	}
	byComp := map[string][]probes.Result{}
	latest := map[string]dbq.RecentProbeResultsRow{}
	for _, r := range rows {
		byComp[r.Component] = append(byComp[r.Component], probes.Result{At: r.At, OK: r.Ok, LatencyMS: int(r.LatencyMs), Error: r.Error})
		if l, ok := latest[r.Component]; !ok || r.At.After(l.At) {
			latest[r.Component] = r
		}
	}
	names := append([]string{}, PlatformComponents...)
	for c := range byComp {
		if !contains(names, c) {
			names = append(names, c)
		}
	}
	sort.Strings(names)
	out := make(api.GetEnvHealth200JSONResponse, 0, len(names))
	for _, c := range names {
		st := probes.Compute(byComp[c], now, probes.SlowAfter[suffix(c)])
		ch := api.ComponentHealth{Component: c, Status: api.HealthStatus(st)}
		if l, ok := latest[c]; ok {
			at, lat := l.At, int(l.LatencyMs)
			ch.CheckedAt, ch.LatencyMs = &at, &lat
			if l.Error != "" {
				e := l.Error
				ch.Error = &e
			}
		}
		out = append(out, ch)
	}
	return out, nil
}

func (h *Handlers) ListAudit(ctx context.Context, req api.ListAuditRequestObject) (api.ListAuditResponseObject, error) {
	s := currentScope(ctx)
	limit := 50
	if req.Params.Limit != nil {
		limit = *req.Params.Limit
	}
	rows, err := h.q.ListAudit(ctx, dbq.ListAuditParams{OrgID: s.OrgID, GameID: req.Params.Game, BeforeID: req.Params.Before, Lim: int32(limit)})
	if err != nil {
		return nil, err
	}
	out := api.ListAudit200JSONResponse{Entries: make([]api.AuditEntry, 0, len(rows))}
	for _, r := range rows {
		e := api.AuditEntry{Id: r.ID, At: r.At, GameId: r.GameID, EnvId: r.EnvID, ActorType: api.AuditEntryActorType(r.ActorType),
			ActorId: r.ActorID, ActorName: r.ActorName, Action: r.Action, Target: r.Target}
		if len(r.Before) > 0 {
			e.Before = json.RawMessage(r.Before)
		}
		if len(r.After) > 0 {
			e.After = json.RawMessage(r.After)
		}
		out.Entries = append(out.Entries, e)
	}
	if len(rows) == limit {
		last := rows[len(rows)-1].ID
		out.NextBefore = &last
	}
	return out, nil
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// suffix returns the part after the last dot ("lantern.clickhouse" → "clickhouse").
func suffix(c string) string {
	for i := len(c) - 1; i >= 0; i-- {
		if c[i] == '.' {
			return c[i+1:]
		}
	}
	return c
}
