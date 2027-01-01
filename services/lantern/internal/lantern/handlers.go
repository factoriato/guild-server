package lantern

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/factoriato/guild-server/internal/access"
	"github.com/factoriato/guild-server/internal/apitypes"
	"github.com/factoriato/guild-server/internal/audit"
	"github.com/factoriato/guild-server/internal/auth"
	"github.com/factoriato/guild-server/internal/db"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/health"
	"github.com/factoriato/guild-server/internal/httpx"
	"github.com/factoriato/guild-server/internal/ids"
	"github.com/factoriato/guild-server/internal/quotas"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/factoriato/guild-server/services/lantern/internal/api"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
)

// Handlers implements api.StrictServerInterface.
type Handlers struct {
	L      *Lantern
	Checks []health.Check
}

var _ api.StrictServerInterface = (*Handlers)(nil)

// Operation lists for the access middleware.
var (
	PublicOps = map[string]bool{"GetHealth": true, "GetReady": true, "GetVersion": true}
	PlayerOps = map[string]bool{"IngestEvents": true, "IngestCrash": true}
	ServerOps = map[string]bool{"IngestServerEvents": true}
)

func sc(ctx context.Context) scope.Scope { s, _ := scope.From(ctx); return s }

func pr(ctx context.Context) scope.Principal { p, _ := scope.PrincipalFrom(ctx); return p }

func date(t time.Time) openapi_types.Date { return openapi_types.Date{Time: t} }

func daysParam(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

// --- health ---

func (h *Handlers) GetHealth(ctx context.Context, _ api.GetHealthRequestObject) (api.GetHealthResponseObject, error) {
	return api.GetHealth200JSONResponse{HealthJSONResponse: apitypes.HealthJSONResponse{Status: apitypes.Ok}}, nil
}

func (h *Handlers) GetReady(ctx context.Context, _ api.GetReadyRequestObject) (api.GetReadyResponseObject, error) {
	r, ok := health.Ready(ctx, h.Checks)
	if !ok {
		return api.GetReady503JSONResponse{NotReadyJSONResponse: apitypes.NotReadyJSONResponse(r)}, nil
	}
	return api.GetReady200JSONResponse{ReadyJSONResponse: apitypes.ReadyJSONResponse(r)}, nil
}

func (h *Handlers) GetVersion(ctx context.Context, _ api.GetVersionRequestObject) (api.GetVersionResponseObject, error) {
	return api.GetVersion200JSONResponse{VersionJSONResponse: apitypes.VersionJSONResponse(health.VersionInfo("lantern"))}, nil
}

// --- ingestion ---

func decodeEvents(raw []map[string]any) ([]Event, []Rejection) {
	out := make([]Event, len(raw))
	var rej []Rejection
	for i, m := range raw {
		b, _ := json.Marshal(m)
		if err := json.Unmarshal(b, &out[i]); err != nil {
			rej = append(rej, Rejection{Index: i, Code: "invalid_event"})
			out[i] = Event{Name: "\x00invalid"} // validate() rejects it; index kept
		}
	}
	return out, rej
}

func toIngestResult(r Result, pre []Rejection) api.IngestResult {
	out := api.IngestResult{Accepted: r.Accepted, Duplicates: r.Duplicates, SampledOut: r.SampledOut, ConsentDropped: r.ConsentDropped, Rejected: []api.Rejection{}}
	seen := map[int]bool{}
	for _, x := range pre {
		out.Rejected = append(out.Rejected, api.Rejection{Index: x.Index, Code: x.Code})
		seen[x.Index] = true
	}
	for _, x := range r.Rejected {
		if !seen[x.Index] {
			out.Rejected = append(out.Rejected, api.Rejection{Index: x.Index, Code: x.Code})
		}
	}
	return out
}

func (h *Handlers) IngestEvents(ctx context.Context, req api.IngestEventsRequestObject) (api.IngestEventsResponseObject, error) {
	evs, pre := decodeEvents(req.Body.Events)
	res, err := h.L.Ingest(ctx, sc(ctx), pr(ctx).PlayerID, CountryFrom(access.Request(ctx)), evs)
	if err != nil {
		return nil, err
	}
	return api.IngestEvents200JSONResponse(toIngestResult(res, pre)), nil
}

func (h *Handlers) IngestServerEvents(ctx context.Context, req api.IngestServerEventsRequestObject) (api.IngestServerEventsResponseObject, error) {
	evs, pre := decodeEvents(req.Body.Events)
	res, err := h.L.Ingest(ctx, sc(ctx), "", "", evs)
	if err != nil {
		return nil, err
	}
	return api.IngestServerEvents200JSONResponse(toIngestResult(res, pre)), nil
}

func (h *Handlers) IngestCrash(ctx context.Context, req api.IngestCrashRequestObject) (api.IngestCrashResponseObject, error) {
	raw, _ := json.Marshal(req.Body)
	var rep CrashReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		return nil, httpx.Errf(http.StatusBadRequest, "invalid_report", "The crash report isn't valid.")
	}
	res, err := h.L.IngestCrash(ctx, sc(ctx), pr(ctx).PlayerID, raw, rep)
	if err != nil {
		return nil, err
	}
	return api.IngestCrash200JSONResponse{Signature: res.Signature, PayloadStored: res.PayloadStored, Duplicate: res.Duplicate}, nil
}

// --- dashboards: read only summary tables (TECH_SPEC §6.3) ---

func (h *Handlers) since(days int) time.Time {
	return h.L.now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -days+1)
}

const scopeWhere = "org_id = ? AND game_id = ? AND env_id = ?"

func scopeArgs(s scope.Scope, more ...any) []any {
	return append([]any{s.OrgID, s.GameID, s.EnvID}, more...)
}

func (h *Handlers) GetOverview(ctx context.Context, req api.GetOverviewRequestObject) (api.GetOverviewResponseObject, error) {
	s := sc(ctx)
	rows, err := h.L.ch.Query(ctx, "SELECT day, dau, mau, new_players, sessions, session_seconds, sampled, computed_at FROM "+h.L.table("summaries_daily")+
		" FINAL WHERE "+scopeWhere+" AND day >= ? ORDER BY day", scopeArgs(s, h.since(daysParam(req.Params.Days, 30)))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := api.GetOverview200JSONResponse{Days: []api.DayStat{}}
	var newest time.Time
	for rows.Next() {
		var d, computed time.Time
		var dau, mau, np, sessions uint64
		var secs float64
		var sampled bool
		if err := rows.Scan(&d, &dau, &mau, &np, &sessions, &secs, &sampled, &computed); err != nil {
			return nil, err
		}
		avg := float32(0)
		if sessions > 0 {
			avg = float32(secs / float64(sessions))
		}
		out.Days = append(out.Days, api.DayStat{Day: date(d), Dau: int64(dau), Mau: int64(mau), NewPlayers: int64(np), Sessions: int64(sessions), AvgSessionSeconds: avg, Sampled: sampled})
		if computed.After(newest) {
			newest = computed
		}
	}
	if !newest.IsZero() {
		out.ComputedAt, out.ComputedAtKnown = &newest, true
	}
	return out, rows.Err()
}

func (h *Handlers) GetRetention(ctx context.Context, req api.GetRetentionRequestObject) (api.GetRetentionResponseObject, error) {
	s := sc(ctx)
	rows, err := h.L.ch.Query(ctx, "SELECT cohort_day, day_n, players FROM "+h.L.table("retention_cohorts")+
		" FINAL WHERE "+scopeWhere+" AND cohort_day >= ? AND day_n IN (0, 1, 7, 30) ORDER BY cohort_day", scopeArgs(s, h.since(daysParam(req.Params.Days, 30)))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type c struct {
		day time.Time
		byN map[uint16]uint64
	}
	var order []time.Time
	cohorts := map[time.Time]*c{}
	for rows.Next() {
		var d time.Time
		var n uint16
		var players uint64
		if err := rows.Scan(&d, &n, &players); err != nil {
			return nil, err
		}
		if cohorts[d] == nil {
			cohorts[d] = &c{day: d, byN: map[uint16]uint64{}}
			order = append(order, d)
		}
		cohorts[d].byN[n] = players
	}
	today := h.L.now().UTC().Truncate(24 * time.Hour)
	out := api.GetRetention200JSONResponse{Cohorts: []api.Cohort{}}
	sums := map[uint16][2]float64{} // n → (retained, size) over cohorts that reached day n
	for _, d := range order {
		co := cohorts[d]
		size := co.byN[0]
		row := api.Cohort{CohortDay: date(d), Size: int64(size)}
		for _, n := range []uint16{1, 7, 30} {
			if size == 0 || today.Sub(d) < time.Duration(n)*24*time.Hour {
				continue // day n not reached yet: leave it out (honest UI)
			}
			v := float32(float64(co.byN[n]) / float64(size))
			switch n {
			case 1:
				row.D1 = &v
			case 7:
				row.D7 = &v
			case 30:
				row.D30 = &v
			}
			acc := sums[n]
			sums[n] = [2]float64{acc[0] + float64(co.byN[n]), acc[1] + float64(size)}
		}
		out.Cohorts = append(out.Cohorts, row)
	}
	avg := func(n uint16) *float32 {
		if a := sums[n]; a[1] > 0 {
			v := float32(a[0] / a[1])
			return &v
		}
		return nil
	}
	out.AvgD1, out.AvgD7, out.AvgD30 = avg(1), avg(7), avg(30)
	return out, rows.Err()
}

func (h *Handlers) GetTopEvents(ctx context.Context, req api.GetTopEventsRequestObject) (api.GetTopEventsResponseObject, error) {
	s := sc(ctx)
	rows, err := h.L.ch.Query(ctx, "SELECT name, sum(events), sum(players), any(core), max(sampled) FROM "+h.L.table("event_counts_daily")+
		" FINAL WHERE "+scopeWhere+" AND day >= ? GROUP BY name ORDER BY sum(events) DESC LIMIT 100", scopeArgs(s, h.since(daysParam(req.Params.Days, 7)))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := api.GetTopEvents200JSONResponse{}
	for rows.Next() {
		var e api.EventCount
		var events float64
		var players uint64
		if err := rows.Scan(&e.Name, &events, &players, &e.Core, &e.Sampled); err != nil {
			return nil, err
		}
		e.Events, e.Players = float32(events), int64(players)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (h *Handlers) GetReleaseHealth(ctx context.Context, req api.GetReleaseHealthRequestObject) (api.GetReleaseHealthResponseObject, error) {
	s := sc(ctx)
	rows, err := h.L.ch.Query(ctx, "SELECT build, app_version, sum(sessions), sum(crashed_sessions), sum(crashes) FROM "+h.L.table("release_health_daily")+
		" FINAL WHERE "+scopeWhere+" AND day >= ? GROUP BY build, app_version ORDER BY app_version DESC, build DESC", scopeArgs(s, h.since(daysParam(req.Params.Days, 14)))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := api.GetReleaseHealth200JSONResponse{}
	for rows.Next() {
		var b api.BuildHealth
		var sessions, crashed, crashes uint64
		if err := rows.Scan(&b.Build, &b.AppVersion, &sessions, &crashed, &crashes); err != nil {
			return nil, err
		}
		b.Sessions, b.CrashedSessions, b.Crashes = int64(sessions), int64(crashed), int64(crashes)
		b.CrashFreeSessions = 1
		if sessions > 0 {
			b.CrashFreeSessions = float32(1 - float64(min(crashed, sessions))/float64(sessions))
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (h *Handlers) crashGroups(ctx context.Context, s scope.Scope, days int, signature string) ([]api.CrashGroup, error) {
	q := "SELECT signature, any(exception_type), any(message), any(top_frame), sum(reports), sum(players), arrayDistinct(arrayFlatten(groupArray(builds))), min(day), max(day) FROM " +
		h.L.table("crash_groups_daily") + " FINAL WHERE " + scopeWhere + " AND day >= ?"
	args := scopeArgs(s, h.since(days))
	if signature != "" {
		q += " AND signature = ?"
		args = append(args, signature)
	}
	rows, err := h.L.ch.Query(ctx, q+" GROUP BY signature ORDER BY sum(reports) DESC LIMIT 200", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []api.CrashGroup{}
	for rows.Next() {
		var g api.CrashGroup
		var reports, players uint64
		var first, last time.Time
		if err := rows.Scan(&g.Signature, &g.ExceptionType, &g.Message, &g.TopFrame, &reports, &players, &g.Builds, &first, &last); err != nil {
			return nil, err
		}
		g.Reports, g.Players, g.FirstSeen, g.LastSeen = int64(reports), int64(players), date(first), date(last)
		out = append(out, g)
	}
	return out, rows.Err()
}

func (h *Handlers) ListCrashGroups(ctx context.Context, req api.ListCrashGroupsRequestObject) (api.ListCrashGroupsResponseObject, error) {
	g, err := h.crashGroups(ctx, sc(ctx), daysParam(req.Params.Days, 7), "")
	if err != nil {
		return nil, err
	}
	return api.ListCrashGroups200JSONResponse(g), nil
}

func (h *Handlers) GetCrashGroup(ctx context.Context, req api.GetCrashGroupRequestObject) (api.GetCrashGroupResponseObject, error) {
	s := sc(ctx)
	groups, err := h.crashGroups(ctx, s, daysParam(req.Params.Days, 30), req.Signature)
	if err != nil {
		return nil, err
	}
	if len(groups) == 0 {
		return nil, httpx.ErrNotFound
	}
	tier, _, err := h.L.tierFor(ctx, s)
	if err != nil {
		return nil, err
	}
	// Recent reports: raw rows, only inside the crash retention window.
	rows, err := h.L.ch.Query(ctx, "SELECT report_id, ts, build, app_version, platform, payload_stored FROM "+h.L.table("crashes")+
		" FINAL WHERE "+scopeWhere+" AND signature = ? AND day >= ? ORDER BY ts DESC LIMIT 20", scopeArgs(s, req.Signature, h.since(tier.Crashes))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := api.GetCrashGroup200JSONResponse{Group: groups[0], Samples: []api.CrashSample{}}
	for rows.Next() {
		var cs api.CrashSample
		var id uuid.UUID
		if err := rows.Scan(&id, &cs.Ts, &cs.Build, &cs.AppVersion, &cs.Platform, &cs.PayloadStored); err != nil {
			return nil, err
		}
		cs.ReportId = id.String()
		out.Samples = append(out.Samples, cs)
	}
	return out, rows.Err()
}

func (h *Handlers) GetCrashReport(ctx context.Context, req api.GetCrashReportRequestObject) (api.GetCrashReportResponseObject, error) {
	s := sc(ctx)
	var key string
	err := h.L.ch.QueryRow(ctx, "SELECT object_key FROM "+h.L.table("crashes")+" FINAL WHERE "+scopeWhere+" AND signature = ? AND toString(report_id) = ? AND payload_stored LIMIT 1",
		scopeArgs(s, req.Signature, req.Report)...).Scan(&key)
	if err != nil || key == "" || !strings.HasPrefix(key, s.Key()+"/") {
		return nil, httpx.ErrNotFound
	}
	payload, err := h.L.CrashPayload(ctx, key)
	if err != nil {
		return nil, httpx.ErrNotFound
	}
	return api.GetCrashReport200JSONResponse{ReportId: req.Report, Payload: payload}, nil
}

// --- funnels ---

func toFunnel(f dbq.LanternFunnel) api.Funnel {
	var steps []string
	_ = json.Unmarshal(f.Steps, &steps)
	return api.Funnel{Id: f.ID, Name: f.Name, Steps: steps, WindowSeconds: int(f.WindowSeconds), CreatedAt: f.CreatedAt}
}

func (h *Handlers) ListFunnels(ctx context.Context, _ api.ListFunnelsRequestObject) (api.ListFunnelsResponseObject, error) {
	s := sc(ctx)
	rows, err := h.L.q.ListFunnels(ctx, dbq.ListFunnelsParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
	if err != nil {
		return nil, err
	}
	out := api.ListFunnels200JSONResponse{}
	for _, f := range rows {
		out = append(out, toFunnel(f))
	}
	return out, nil
}

func (h *Handlers) CreateFunnel(ctx context.Context, req api.CreateFunnelRequestObject) (api.CreateFunnelResponseObject, error) {
	if err := access.Require(ctx, auth.ActEditData); err != nil {
		return nil, err
	}
	s := sc(ctx)
	b := req.Body
	name := strings.TrimSpace(b.Name)
	if name == "" || len(name) > 64 || len(b.Steps) < 2 || len(b.Steps) > 10 {
		return nil, httpx.Errf(http.StatusBadRequest, "invalid_funnel", "A funnel needs a name and 2–10 steps.")
	}
	for _, st := range b.Steps {
		if !nameRe.MatchString(st) {
			return nil, httpx.Errf(http.StatusBadRequest, "invalid_step", "Step %q isn't an event name.", st)
		}
	}
	window := 86400
	if b.WindowSeconds != nil {
		window = *b.WindowSeconds
	}
	if window < 60 || window > 604800 {
		return nil, httpx.Errf(http.StatusBadRequest, "invalid_window", "The window is 1 minute to 7 days.")
	}
	steps, _ := json.Marshal(b.Steps)
	var f dbq.LanternFunnel
	err := db.Tx(ctx, h.L.pool, func(q *dbq.Queries) error {
		var err error
		f, err = q.CreateFunnel(ctx, dbq.CreateFunnelParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: ids.New("fun"), Name: name,
			Steps: steps, WindowSeconds: int32(window), CreatedBy: pr(ctx).UserID})
		if err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "lantern.funnel_create", Target: f.ID, After: map[string]any{"name": name, "steps": b.Steps}})
	})
	if err != nil {
		return nil, err
	}
	return api.CreateFunnel201JSONResponse(toFunnel(f)), nil
}

func (h *Handlers) DeleteFunnel(ctx context.Context, req api.DeleteFunnelRequestObject) (api.DeleteFunnelResponseObject, error) {
	if err := access.Require(ctx, auth.ActEditData); err != nil {
		return nil, err
	}
	s := sc(ctx)
	err := db.Tx(ctx, h.L.pool, func(q *dbq.Queries) error {
		n, err := q.DeleteFunnel(ctx, dbq.DeleteFunnelParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: req.Funnel})
		if err != nil {
			return err
		}
		if n == 0 {
			return httpx.ErrNotFound
		}
		return audit.Record(ctx, q, audit.Entry{Action: "lantern.funnel_delete", Target: req.Funnel})
	})
	if err != nil {
		return nil, err
	}
	return api.DeleteFunnel204Response{}, nil
}

func (h *Handlers) GetFunnelResults(ctx context.Context, req api.GetFunnelResultsRequestObject) (api.GetFunnelResultsResponseObject, error) {
	s := sc(ctx)
	f, err := h.L.q.GetFunnel(ctx, dbq.GetFunnelParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: req.Funnel})
	if db.IsNoRows(err) {
		return nil, httpx.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	fn := toFunnel(f)
	counts := make([]uint64, len(fn.Steps))
	rows, err := h.L.ch.Query(ctx, "SELECT step, sum(players) FROM "+h.L.table("funnel_daily")+" FINAL WHERE "+scopeWhere+" AND funnel_id = ? AND day >= ? GROUP BY step",
		scopeArgs(s, f.ID, h.since(daysParam(req.Params.Days, 7)))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var step uint8
		var n uint64
		if err := rows.Scan(&step, &n); err != nil {
			return nil, err
		}
		if int(step) >= 1 && int(step) <= len(counts) {
			counts[step-1] = n
		}
	}
	out := api.GetFunnelResults200JSONResponse{Funnel: fn, Steps: []api.FunnelStep{}}
	for i, name := range fn.Steps {
		conv := float32(0)
		if counts[0] > 0 {
			conv = float32(float64(counts[i]) / float64(counts[0]))
		}
		out.Steps = append(out.Steps, api.FunnelStep{Name: name, Players: int64(counts[i]), Conversion: conv})
	}
	return out, rows.Err()
}

// --- schema registry ---

func (h *Handlers) ListEventSchema(ctx context.Context, _ api.ListEventSchemaRequestObject) (api.ListEventSchemaResponseObject, error) {
	s := sc(ctx)
	rows, err := h.L.q.ListEventSchemas(ctx, dbq.ListEventSchemasParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
	if err != nil {
		return nil, err
	}
	out := api.ListEventSchema200JSONResponse{Events: []api.SchemaEntry{}, CustomLimit: MaxCustomNames}
	for _, r := range rows {
		props := map[string]string{}
		_ = json.Unmarshal(r.Properties, &props)
		out.Events = append(out.Events, api.SchemaEntry{Name: r.Name, Properties: props, Core: r.Core, Status: api.SchemaEntryStatus(r.Status), FirstSeen: r.FirstSeen, LastSeen: r.LastSeen})
	}
	return out, nil
}

func (h *Handlers) SetEventStatus(ctx context.Context, req api.SetEventStatusRequestObject) (api.SetEventStatusResponseObject, error) {
	if err := access.Require(ctx, auth.ActEditData); err != nil {
		return nil, err
	}
	s := sc(ctx)
	status := string(req.Body.Status)
	if CoreEvents[req.Name] && status == "blocked" {
		return nil, httpx.Errf(http.StatusUnprocessableEntity, "core_event", "Core events can't be blocked.")
	}
	err := db.Tx(ctx, h.L.pool, func(q *dbq.Queries) error {
		n, err := q.SetEventSchemaStatus(ctx, dbq.SetEventSchemaStatusParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Name: req.Name, Status: status})
		if err != nil {
			return err
		}
		if n == 0 {
			return httpx.ErrNotFound
		}
		return audit.Record(ctx, q, audit.Entry{Action: "lantern.event_" + status, Target: req.Name})
	})
	if err != nil {
		return nil, err
	}
	h.L.forgetSchema(s.EnvID)
	return api.SetEventStatus204Response{}, nil
}

// --- drill-down: raw events, only inside the raw window ---

func (h *Handlers) GetPlayerEvents(ctx context.Context, req api.GetPlayerEventsRequestObject) (api.GetPlayerEventsResponseObject, error) {
	s := sc(ctx)
	tier, _, err := h.L.tierFor(ctx, s)
	if err != nil {
		return nil, err
	}
	limit := daysParam(req.Params.Limit, 100)
	rows, err := h.L.ch.Query(ctx, "SELECT event_id, name, ts, session_id, app_version, platform, properties FROM "+h.L.table("events")+
		" FINAL WHERE "+scopeWhere+" AND player_id = ? AND day >= ? ORDER BY ts DESC LIMIT ?", scopeArgs(s, req.Player, h.since(tier.Raw), limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := api.GetPlayerEvents200JSONResponse{}
	for rows.Next() {
		var e api.RawEvent
		var id uuid.UUID
		var av, pl string
		if err := rows.Scan(&id, &e.Name, &e.Ts, &e.SessionId, &av, &pl, &e.Properties); err != nil {
			return nil, err
		}
		e.EventId = id.String()
		e.AppVersion, e.Platform = &av, &pl
		out = append(out, e)
	}
	return out, rows.Err()
}

// --- export ---

func toDestination(d dbq.LanternExportDestination) api.ExportDestination {
	return api.ExportDestination{Endpoint: d.Endpoint, Bucket: d.Bucket, Prefix: d.Prefix, Region: d.Region, AccessKey: d.AccessKey, Enabled: d.Enabled, UpdatedAt: d.UpdatedAt}
}

func (h *Handlers) GetExportDestination(ctx context.Context, _ api.GetExportDestinationRequestObject) (api.GetExportDestinationResponseObject, error) {
	s := sc(ctx)
	d, err := h.L.q.GetExportDestination(ctx, dbq.GetExportDestinationParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
	if db.IsNoRows(err) {
		return nil, httpx.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return api.GetExportDestination200JSONResponse(toDestination(d)), nil
}

func (h *Handlers) SetExportDestination(ctx context.Context, req api.SetExportDestinationRequestObject) (api.SetExportDestinationResponseObject, error) {
	if err := access.Require(ctx, auth.ActManageGame); err != nil {
		return nil, err
	}
	s := sc(ctx)
	b := req.Body
	if u, err := url.Parse(b.Endpoint); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || b.Bucket == "" || b.AccessKey == "" || b.SecretKey == "" {
		return nil, httpx.Errf(http.StatusBadRequest, "invalid_destination", "Give an http(s) endpoint, a bucket, an access key and a secret key.")
	}
	sealed, err := h.L.box.Seal([]byte(b.SecretKey), []byte(s.EnvID))
	if err != nil {
		return nil, err
	}
	p := dbq.UpsertExportDestinationParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Endpoint: b.Endpoint, Bucket: b.Bucket, Prefix: strings.Trim(deref(b.Prefix), "/"),
		Region: deref(b.Region), AccessKey: b.AccessKey, SecretKeyEnc: sealed, Enabled: b.Enabled == nil || *b.Enabled, UpdatedBy: pr(ctx).UserID}
	if p.Region == "" {
		p.Region = "us-east-1"
	}
	var d dbq.LanternExportDestination
	err = db.Tx(ctx, h.L.pool, func(q *dbq.Queries) error {
		var err error
		if d, err = q.UpsertExportDestination(ctx, p); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "lantern.export_destination", Target: b.Bucket, After: toDestination(d)})
	})
	if err != nil {
		return nil, err
	}
	return api.SetExportDestination200JSONResponse(toDestination(d)), nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (h *Handlers) DeleteExportDestination(ctx context.Context, _ api.DeleteExportDestinationRequestObject) (api.DeleteExportDestinationResponseObject, error) {
	if err := access.Require(ctx, auth.ActManageGame); err != nil {
		return nil, err
	}
	s := sc(ctx)
	err := db.Tx(ctx, h.L.pool, func(q *dbq.Queries) error {
		n, err := q.DeleteExportDestination(ctx, dbq.DeleteExportDestinationParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
		if err != nil {
			return err
		}
		if n == 0 {
			return httpx.ErrNotFound
		}
		return audit.Record(ctx, q, audit.Entry{Action: "lantern.export_destination_delete"})
	})
	if err != nil {
		return nil, err
	}
	return api.DeleteExportDestination204Response{}, nil
}

func toRun(r dbq.LanternExportRun) api.ExportRun {
	out := api.ExportRun{Day: date(r.Day), Status: api.ExportRunStatus(r.Status), Manual: r.Manual, Events: r.Events, Bytes: r.Bytes, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt}
	if r.ObjectKey != "" {
		out.ObjectKey = &r.ObjectKey
	}
	if r.Error != "" {
		out.Error = &r.Error
	}
	return out
}

func (h *Handlers) ListExportRuns(ctx context.Context, _ api.ListExportRunsRequestObject) (api.ListExportRunsResponseObject, error) {
	s := sc(ctx)
	rows, err := h.L.q.ListExportRuns(ctx, dbq.ListExportRunsParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
	if err != nil {
		return nil, err
	}
	out := api.ListExportRuns200JSONResponse{}
	for _, r := range rows {
		out = append(out, toRun(r))
	}
	return out, nil
}

func (h *Handlers) RunExport(ctx context.Context, req api.RunExportRequestObject) (api.RunExportResponseObject, error) {
	if err := access.Require(ctx, auth.ActManageGame); err != nil {
		return nil, err
	}
	s := sc(ctx)
	from, to := req.Body.From.Time, req.Body.To.Time
	if to.Before(from) || to.Sub(from) > 30*24*time.Hour {
		return nil, httpx.Errf(http.StatusBadRequest, "invalid_range", "Export up to 31 days at a time, from ≤ to.")
	}
	d, err := h.L.q.GetExportDestination(ctx, dbq.GetExportDestinationParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
	if db.IsNoRows(err) {
		return nil, httpx.Errf(http.StatusConflict, "no_destination", "Set an export bucket first.")
	}
	if err != nil {
		return nil, err
	}
	out := api.RunExport200JSONResponse{}
	for day := from; !day.After(to); day = day.AddDate(0, 0, 1) {
		run, err := h.L.ExportDay(ctx, d, day, true)
		if err != nil && run.ID == 0 {
			return nil, err
		}
		out = append(out, toRun(run))
	}
	_ = audit.Record(ctx, h.L.q, audit.Entry{Action: "lantern.export_run", After: map[string]string{"from": from.Format(time.DateOnly), "to": to.Format(time.DateOnly)}})
	return out, nil
}

// --- settings ---

func (h *Handlers) GetLanternSettings(ctx context.Context, _ api.GetLanternSettingsRequestObject) (api.GetLanternSettingsResponseObject, error) {
	s := sc(ctx)
	tier, name, err := h.L.tierFor(ctx, s)
	if err != nil {
		return nil, err
	}
	used, limit, err := h.L.meter.Usage(ctx, s.OrgID, quotas.EventsIngested)
	if err != nil {
		return nil, err
	}
	rate := samplingRate(used, limit)
	return api.GetLanternSettings200JSONResponse{Tier: api.LanternSettingsTier(name), RawRetentionDays: tier.Raw, SummaryRetentionDays: tier.Summaries,
		CrashRetentionDays: tier.Crashes, EventsThisMonth: used, EventLimit: limit, SamplingActive: rate < 1, SamplingRate: float32(rate)}, nil
}
