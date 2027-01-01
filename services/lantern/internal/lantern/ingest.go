package lantern

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/factoriato/guild-server/internal/db"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/httpx"
	"github.com/factoriato/guild-server/internal/quotas"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/google/uuid"
)

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// Event is the ingestion form (contracts/events/event.schema.json).
type Event struct {
	EventID      string         `json:"event_id"`
	Name         string         `json:"name"`
	TS           time.Time      `json:"ts"`
	SessionID    string         `json:"session_id,omitempty"`
	AppVersion   string         `json:"app_version,omitempty"`
	Build        string         `json:"build,omitempty"`
	Platform     string         `json:"platform,omitempty"`
	SDK          string         `json:"sdk,omitempty"`
	Consent      *bool          `json:"consent,omitempty"`
	ExperimentID string         `json:"experiment_id,omitempty"`
	Variant      string         `json:"variant,omitempty"`
	Properties   map[string]any `json:"properties,omitempty"`
	PlayerID     string         `json:"player_id,omitempty"` // server events only
}

// Rejection says why one event was refused.
type Rejection struct {
	Index int    `json:"index"`
	Code  string `json:"code"`
}

// Result summarizes a batch.
type Result struct {
	Accepted       int
	Duplicates     int
	SampledOut     int
	ConsentDropped int
	Rejected       []Rejection
}

type row struct {
	ev     Event
	id     uuid.UUID
	player string
	props  map[string]string
	types  map[string]string
	core   bool
	weight float32
}

// validate checks one event against the limits (PRD §1.3). It never
// truncates: an oversized event is rejected with a code.
func validate(ev Event) (row, string) {
	raw, _ := json.Marshal(ev)
	if len(raw) > MaxEventBytes {
		return row{}, "event_too_large"
	}
	if !nameRe.MatchString(ev.Name) {
		return row{}, "invalid_name"
	}
	id, err := uuid.Parse(ev.EventID)
	if err != nil {
		return row{}, "invalid_event_id"
	}
	if len(ev.Properties) > MaxProperties {
		return row{}, "too_many_properties"
	}
	r := row{ev: ev, id: id, props: make(map[string]string, len(ev.Properties)), types: map[string]string{}, core: CoreEvents[ev.Name], weight: 1}
	for k, v := range ev.Properties {
		if !nameRe.MatchString(k) {
			return row{}, "invalid_property_name"
		}
		var s, typ string
		switch t := v.(type) {
		case string:
			s, typ = t, "string"
		case bool:
			s, typ = fmt.Sprint(t), "bool"
		case float64:
			s, typ = strings.TrimRight(strings.TrimRight(fmt.Sprintf("%f", t), "0"), "."), "number"
		case nil:
			s, typ = "", "null"
		default:
			b, _ := json.Marshal(t)
			s, typ = string(b), "json"
		}
		if len(s) > MaxPropertyBytes {
			return row{}, "property_too_large"
		}
		r.props[k], r.types[k] = s, typ
	}
	for _, f := range []string{ev.SessionID, ev.AppVersion, ev.Build, ev.Platform, ev.ExperimentID, ev.Variant} {
		if len(f) > 64 {
			return row{}, "field_too_long"
		}
	}
	return r, ""
}

// samplingRate is the share of custom events kept for an org over its event
// quota (TECH_SPEC §6.1): all while under, 50% for the first 10% over, then 10%.
func samplingRate(used, limit int64) float64 {
	if limit < 0 || used < limit {
		return 1
	}
	if used*10 < limit*11 {
		return 0.5
	}
	return 0.1
}

// keep decides deterministically from the event ID, so retries agree.
func keep(id uuid.UUID, rate float64) bool {
	if rate >= 1 {
		return true
	}
	h := fnv.New32a()
	h.Write(id[:])
	return float64(h.Sum32()%10000) < rate*10000
}

// Ingest validates and stores a batch for one scope. playerID is the token's
// player (empty for server batches, where each event names its player).
func (l *Lantern) Ingest(ctx context.Context, s scope.Scope, playerID, country string, events []Event) (Result, error) {
	res := Result{Rejected: []Rejection{}}
	if len(events) > MaxBatchEvents {
		return res, httpx.Errf(http.StatusRequestEntityTooLarge, "batch_too_large", "A batch holds up to %d events.", MaxBatchEvents)
	}
	tier, _, err := l.tierFor(ctx, s)
	if err != nil {
		return res, err
	}
	used, limit, err := l.meter.Usage(ctx, s.OrgID, quotas.EventsIngested)
	if err != nil {
		return res, err
	}
	rate := samplingRate(used, limit)
	now := l.now().UTC()
	var rows []row
	for i, ev := range events {
		if ev.Consent != nil && !*ev.Consent {
			res.ConsentDropped++
			continue
		}
		r, code := validate(ev)
		if code == "" {
			code, err = l.checkSchema(ctx, s, r)
			if err != nil {
				return res, err
			}
		}
		if code != "" {
			res.Rejected = append(res.Rejected, Rejection{Index: i, Code: code})
			continue
		}
		r.player = playerID
		if playerID == "" {
			r.player = ev.PlayerID
			if r.player == "" {
				res.Rejected = append(res.Rejected, Rejection{Index: i, Code: "missing_player_id"})
				continue
			}
		}
		if l.dedupe.seen(s.Key(r.id.String())) {
			res.Duplicates++
			continue
		}
		if !r.core && !keep(r.id, rate) {
			res.SampledOut++
			continue
		}
		if !r.core && rate < 1 {
			r.weight = float32(1 / rate)
		}
		// Clamp client clocks: far past or future events use receive time.
		if r.ev.TS.IsZero() || r.ev.TS.After(now.Add(24*time.Hour)) || r.ev.TS.Before(now.AddDate(0, 0, -7)) {
			r.ev.TS = now
		}
		rows = append(rows, r)
	}
	if len(rows) > 0 {
		if err := l.insertEvents(ctx, s, tier, country, now, rows); err != nil {
			return res, err
		}
	}
	res.Accepted = len(rows)
	l.meter.Add(s, quotas.EventsIngested, int64(len(rows)))
	l.meter.Add(s, quotas.EventsSampledOut, int64(res.SampledOut))
	return res, nil
}

func (l *Lantern) insertEvents(ctx context.Context, s scope.Scope, tier Tier, country string, now time.Time, rows []row) error {
	b, err := l.ch.PrepareBatch(ctx, "INSERT INTO "+l.table("events"))
	if err != nil {
		return err
	}
	for _, r := range rows {
		ret := tier.Raw
		if r.ev.ExperimentID != "" && ret < ExperimentMinRetention {
			ret = ExperimentMinRetention
		}
		ts := r.ev.TS.UTC()
		if err := b.Append(s.OrgID, s.GameID, s.EnvID, ts.Truncate(24*time.Hour), ts, now, r.id, r.ev.Name, r.player, r.ev.SessionID,
			r.ev.AppVersion, r.ev.Build, r.ev.Platform, country, r.core, r.weight, r.ev.ExperimentID, r.ev.Variant, r.props, uint16(ret)); err != nil {
			return err
		}
	}
	return b.Send()
}

// checkSchema registers new event names and refuses blocked ones or names
// beyond the per-environment limit.
func (l *Lantern) checkSchema(ctx context.Context, s scope.Scope, r row) (string, error) {
	l.schemaMu.Lock()
	known, ok := l.schemas[s.EnvID]
	l.schemaMu.Unlock()
	if !ok {
		rows, err := l.q.ListEventSchemas(ctx, dbq.ListEventSchemasParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
		if err != nil {
			return "", err
		}
		known = map[string]string{}
		for _, e := range rows {
			known[e.Name] = e.Status
			props := map[string]string{}
			_ = json.Unmarshal(e.Properties, &props)
			for p, typ := range props {
				known[e.Name+"\x00"+p] = typ
			}
		}
		l.schemaMu.Lock()
		l.schemas[s.EnvID] = known
		l.schemaMu.Unlock()
	}
	l.schemaMu.Lock()
	status, seen := known[r.ev.Name]
	custom := 0
	for n := range known {
		if !CoreEvents[n] && !strings.Contains(n, "\x00") {
			custom++
		}
	}
	// Property types already registered for this name ("name\x00prop").
	newProps := false
	for p, typ := range r.types {
		if known[r.ev.Name+"\x00"+p] != typ {
			newProps = true
		}
	}
	l.schemaMu.Unlock()
	if status == "blocked" {
		return "blocked", nil
	}
	if seen && !newProps {
		return "", nil
	}
	if !seen && !r.core && custom >= MaxCustomNames {
		return "event_name_limit", nil
	}
	props, _ := json.Marshal(r.types)
	if err := l.q.UpsertEventSchema(ctx, dbq.UpsertEventSchemaParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Name: r.ev.Name, Properties: props, Core: r.core}); err != nil {
		return "", err
	}
	l.schemaMu.Lock()
	if !seen {
		known[r.ev.Name] = "active"
	}
	for p, typ := range r.types {
		known[r.ev.Name+"\x00"+p] = typ
	}
	l.schemaMu.Unlock()
	return "", nil
}

// forgetSchema drops the cached registry for an environment (after a status change).
func (l *Lantern) forgetSchema(env string) {
	l.schemaMu.Lock()
	delete(l.schemas, env)
	l.schemaMu.Unlock()
}

// PlayerCheck refuses events from players that no longer exist (deleted
// players' offline queues must not recreate their data). Positive results
// are cached for 5 minutes.
func (l *Lantern) PlayerCheck(ctx context.Context, s scope.Scope, playerID string) error {
	k := s.EnvID + "/" + playerID
	l.playersMu.Lock()
	until, ok := l.players[k]
	l.playersMu.Unlock()
	if ok && l.now().Before(until) {
		return nil
	}
	_, err := l.q.GetPlayer(ctx, dbq.GetPlayerParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: playerID})
	if db.IsNoRows(err) {
		return httpx.Errf(http.StatusUnauthorized, "player_not_found", "This player no longer exists.")
	}
	if err != nil {
		return err
	}
	l.playersMu.Lock()
	if len(l.players) > 200_000 {
		l.players = map[string]time.Time{}
	}
	l.players[k] = l.now().Add(5 * time.Minute)
	l.playersMu.Unlock()
	return nil
}

// forgetPlayer drops a cached player (after a deletion request).
func (l *Lantern) forgetPlayer(env, player string) {
	l.playersMu.Lock()
	delete(l.players, env+"/"+player)
	l.playersMu.Unlock()
}

// CountryFrom reads a country code set by a trusted proxy. Lantern never
// stores IP addresses; without such a header, country is empty.
func CountryFrom(r *http.Request) string {
	for _, h := range []string{"CF-IPCountry", "X-Country-Code"} {
		if c := strings.ToUpper(strings.TrimSpace(r.Header.Get(h))); len(c) == 2 {
			return c
		}
	}
	return ""
}
