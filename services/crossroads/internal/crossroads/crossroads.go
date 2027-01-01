// Package crossroads implements experiments and progressive rollouts on
// Remote Config keys (TECH_SPEC §7).
package crossroads

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/factoriato/guild-server/internal/access"
	"github.com/factoriato/guild-server/internal/apitypes"
	"github.com/factoriato/guild-server/internal/assign"
	"github.com/factoriato/guild-server/internal/audit"
	"github.com/factoriato/guild-server/internal/auth"
	"github.com/factoriato/guild-server/internal/db"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/health"
	"github.com/factoriato/guild-server/internal/httpx"
	"github.com/factoriato/guild-server/internal/ids"
	rc "github.com/factoriato/guild-server/internal/remoteconfig"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/factoriato/guild-server/services/crossroads/internal/api"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DefaultRolloutSteps (TECH_SPEC §7.5).
var DefaultRolloutSteps = []float64{1, 5, 25, 50, 100}

var (
	keyRe     = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	variantRe = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
	goalRe    = regexp.MustCompile(`^((event_count|conversion):[a-z][a-z0-9_]{0,63}|retention_d1|retention_d7|session_length|crash_free_sessions)$`)
)

// Crossroads holds dependencies and implements api.StrictServerInterface.
type Crossroads struct {
	pool   *pgxpool.Pool
	q      *dbq.Queries
	ch     driver.Conn // nil when ClickHouse isn't configured (results unavailable)
	db     string
	log    *slog.Logger
	now    func() time.Time
	Checks []health.Check
}

var _ api.StrictServerInterface = (*Crossroads)(nil)

// New returns Crossroads.
func New(pool *pgxpool.Pool, ch driver.Conn, database string, log *slog.Logger) *Crossroads {
	if database == "" {
		database = "lantern"
	}
	return &Crossroads{pool: pool, q: dbq.New(pool), ch: ch, db: database, log: log, now: time.Now}
}

// PublicOps need no session.
var PublicOps = map[string]bool{"GetHealth": true, "GetReady": true, "GetVersion": true}

// Variant is the stored form.
type Variant struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Value   json.RawMessage `json:"value,omitempty"`
	Weight  int             `json:"weight"`
	Control bool            `json:"control,omitempty"`
}

// Guardrail is the stored form.
type Guardrail struct {
	Metric  string  `json:"metric"`
	MaxDrop float64 `json:"max_drop"`
}

func sc(ctx context.Context) scope.Scope { s, _ := scope.From(ctx); return s }

func pr(ctx context.Context) scope.Principal { p, _ := scope.PrincipalFrom(ctx); return p }

func bad(code, msg string) error { return httpx.Errf(http.StatusBadRequest, code, "%s", msg) }

func unprocessable(code, msg string) error {
	return httpx.Errf(http.StatusUnprocessableEntity, code, "%s", msg)
}

// --- health ---

func (c *Crossroads) GetHealth(ctx context.Context, _ api.GetHealthRequestObject) (api.GetHealthResponseObject, error) {
	return api.GetHealth200JSONResponse{HealthJSONResponse: apitypes.HealthJSONResponse{Status: apitypes.Ok}}, nil
}

func (c *Crossroads) GetReady(ctx context.Context, _ api.GetReadyRequestObject) (api.GetReadyResponseObject, error) {
	r, ok := health.Ready(ctx, c.Checks)
	if !ok {
		return api.GetReady503JSONResponse{NotReadyJSONResponse: apitypes.NotReadyJSONResponse(r)}, nil
	}
	return api.GetReady200JSONResponse{ReadyJSONResponse: apitypes.ReadyJSONResponse(r)}, nil
}

func (c *Crossroads) GetVersion(ctx context.Context, _ api.GetVersionRequestObject) (api.GetVersionResponseObject, error) {
	return api.GetVersion200JSONResponse{VersionJSONResponse: apitypes.VersionJSONResponse(health.VersionInfo("crossroads"))}, nil
}

// --- conversion ---

func toAPI(e dbq.CrossroadsExperiment) api.Experiment {
	out := api.Experiment{Id: e.ID, Key: e.Key, Name: e.Name, Kind: api.ExperimentKind(e.Kind), ConfigKey: e.ConfigKey, ConfigType: e.ConfigType,
		AllocationPct: float32(e.AllocationPct), PrimaryGoal: e.PrimaryGoal, MinDetectableEffect: float32(e.MinDetectableEffect),
		State: api.ExperimentState(e.State), CreatedAt: e.CreatedAt, StartedAt: e.StartedAt, EndedAt: e.EndedAt,
		Variants: []api.Variant{}, RolloutSteps: []float32{}, SecondaryGoals: []string{}, Guardrails: []api.Guardrail{}}
	var vs []Variant
	_ = json.Unmarshal(e.Variants, &vs)
	for _, v := range vs {
		av := api.Variant{Id: v.ID, Name: v.Name, Weight: v.Weight}
		if v.Control {
			t := true
			av.Control = &t
		}
		if len(v.Value) > 0 {
			var val any
			_ = json.Unmarshal(v.Value, &val)
			av.Value = val
		}
		out.Variants = append(out.Variants, av)
	}
	var steps []float64
	_ = json.Unmarshal(e.RolloutSteps, &steps)
	for _, s := range steps {
		out.RolloutSteps = append(out.RolloutSteps, float32(s))
	}
	_ = json.Unmarshal(e.Audience, &out.Audience)
	_ = json.Unmarshal(e.SecondaryGoals, &out.SecondaryGoals)
	var gs []Guardrail
	_ = json.Unmarshal(e.Guardrails, &gs)
	for _, g := range gs {
		out.Guardrails = append(out.Guardrails, api.Guardrail{Metric: g.Metric, MaxDrop: float32(g.MaxDrop)})
	}
	if e.PauseReason != "" {
		out.PauseReason = &e.PauseReason
	}
	if e.ShippedVariant != "" {
		out.ShippedVariant = &e.ShippedVariant
	}
	if e.ShippedVersion != nil {
		v := int(*e.ShippedVersion)
		out.ShippedVersion = &v
	}
	return out
}

// validateDesign checks and normalizes variants, goals and guardrails.
func validateDesign(kind, configKey, configType string, in []api.Variant, primary string, secondary []string, guards []api.Guardrail) ([]Variant, []Guardrail, error) {
	if !goalRe.MatchString(primary) {
		return nil, nil, bad("invalid_goal", "The primary goal must be event_count:<event>, conversion:<event>, retention_d1, retention_d7, session_length or crash_free_sessions.")
	}
	for _, g := range secondary {
		if !goalRe.MatchString(g) {
			return nil, nil, bad("invalid_goal", fmt.Sprintf("Secondary goal %q isn't a supported metric.", g))
		}
	}
	var gs []Guardrail
	for _, g := range guards {
		if !goalRe.MatchString(g.Metric) || g.MaxDrop < 0 {
			return nil, nil, bad("invalid_guardrail", "Guardrails need a supported metric and a non-negative max_drop.")
		}
		gs = append(gs, Guardrail{Metric: g.Metric, MaxDrop: float64(g.MaxDrop)})
	}
	var vs []Variant
	seen := map[string]bool{}
	total := 0
	for i, v := range in {
		if !variantRe.MatchString(v.Id) || seen[v.Id] {
			return nil, nil, bad("invalid_variant", "Variant IDs use a–z, 0–9 and _ and must be unique.")
		}
		seen[v.Id] = true
		isControl := (v.Control != nil && *v.Control) || (kind == "experiment" && i == 0)
		out := Variant{ID: v.Id, Name: strings.TrimSpace(v.Name), Weight: v.Weight, Control: isControl}
		if out.Name == "" {
			out.Name = v.Id
		}
		if !isControl {
			if v.Value == nil {
				return nil, nil, bad("missing_value", fmt.Sprintf("Variant %q needs a value for %s.", v.Id, configKey))
			}
			raw, _ := json.Marshal(v.Value)
			e, err := rc.ValidateEntry(configKey, rc.Entry{Type: configType, Value: raw})
			if err != nil {
				return nil, nil, bad("invalid_value", fmt.Sprintf("Variant %q: %s", v.Id, err.Error()))
			}
			out.Value = e.Value
		}
		total += v.Weight
		vs = append(vs, out)
	}
	switch kind {
	case "experiment":
		if len(vs) < 2 || len(vs) > 5 || !vs[0].Control {
			return nil, nil, bad("invalid_variants", "Experiments have a control first and 1–4 variants.")
		}
	case "rollout":
		if len(vs) != 1 || vs[0].Control {
			return nil, nil, bad("invalid_variants", "Rollouts have exactly one variant with the new value.")
		}
		vs[0].Weight, total = assign.Buckets, assign.Buckets
	}
	if total == 0 { // equal split
		for i := range vs {
			vs[i].Weight = assign.Buckets / len(vs)
		}
		vs[0].Weight += assign.Buckets - (assign.Buckets/len(vs))*len(vs)
		total = assign.Buckets
	}
	if total != assign.Buckets {
		return nil, nil, bad("invalid_weights", "Variant weights must add up to 10,000.")
	}
	return vs, gs, nil
}

// --- CRUD ---

func (c *Crossroads) ListExperiments(ctx context.Context, _ api.ListExperimentsRequestObject) (api.ListExperimentsResponseObject, error) {
	s := sc(ctx)
	rows, err := c.q.ListExperiments(ctx, dbq.ListExperimentsParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
	if err != nil {
		return nil, err
	}
	out := api.ListExperiments200JSONResponse{}
	for _, e := range rows {
		out = append(out, toAPI(e))
	}
	return out, nil
}

func (c *Crossroads) CreateExperiment(ctx context.Context, req api.CreateExperimentRequestObject) (api.CreateExperimentResponseObject, error) {
	if err := access.Require(ctx, auth.ActEditData); err != nil {
		return nil, err
	}
	s, b := sc(ctx), req.Body
	name := strings.TrimSpace(b.Name)
	if !keyRe.MatchString(b.Key) || name == "" || len(name) > 80 {
		return nil, bad("invalid_input", "Keys use a–z, 0–9 and _ (up to 64); names are 1–80 characters.")
	}
	kind := string(b.Kind)
	_, live, err := rc.Live(ctx, c.q, s)
	if err != nil {
		return nil, err
	}
	entry, ok := live[b.ConfigKey]
	if !ok {
		return nil, unprocessable("config_key_missing", fmt.Sprintf("%q isn't in the live Remote Config of this environment. Publish the key first.", b.ConfigKey))
	}
	var variants []api.Variant
	if b.Variants != nil {
		variants = *b.Variants
	}
	var secondary []string
	if b.SecondaryGoals != nil {
		secondary = *b.SecondaryGoals
	}
	var guards []api.Guardrail
	if b.Guardrails != nil {
		guards = *b.Guardrails
	}
	vs, gs, err := validateDesign(kind, b.ConfigKey, entry.Type, variants, b.PrimaryGoal, secondary, guards)
	if err != nil {
		return nil, err
	}
	alloc := 100.0
	if b.AllocationPct != nil {
		alloc = float64(*b.AllocationPct)
	}
	steps := DefaultRolloutSteps
	if b.RolloutSteps != nil && len(*b.RolloutSteps) > 0 {
		steps = nil
		prev := 0.0
		for _, x := range *b.RolloutSteps {
			if float64(x) <= prev || x > 100 {
				return nil, bad("invalid_steps", "Rollout steps increase and end at 100 or less.")
			}
			prev = float64(x)
			steps = append(steps, float64(x))
		}
	}
	if kind == "rollout" {
		alloc = steps[0]
	}
	mde := 0.05
	if b.MinDetectableEffect != nil {
		mde = float64(*b.MinDetectableEffect)
	}
	var audience assign.Audience
	if b.Audience != nil {
		audience = assign.Audience{MinVersion: deref(b.Audience.MinVersion), MaxVersion: deref(b.Audience.MaxVersion)}
		if b.Audience.Platforms != nil {
			audience.Platforms = *b.Audience.Platforms
		}
		if b.Audience.NewPlayersDays != nil {
			audience.NewPlayersDays = *b.Audience.NewPlayersDays
		}
	}
	vj, _ := json.Marshal(vs)
	sj, _ := json.Marshal(steps)
	aj, _ := json.Marshal(audience)
	secj, _ := json.Marshal(append([]string{}, secondary...))
	gj, _ := json.Marshal(append([]Guardrail{}, gs...))
	var e dbq.CrossroadsExperiment
	err = db.Tx(ctx, c.pool, func(q *dbq.Queries) error {
		var err error
		e, err = q.CreateExperiment(ctx, dbq.CreateExperimentParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: ids.New("exp"), Key: b.Key, Name: name,
			Kind: kind, ConfigKey: b.ConfigKey, ConfigType: entry.Type, Variants: vj, AllocationPct: alloc, RolloutSteps: sj, Audience: aj,
			Salt: b.Key + "_" + ids.Random(8), PrimaryGoal: b.PrimaryGoal, SecondaryGoals: secj, Guardrails: gj, MinDetectableEffect: mde, CreatedBy: pr(ctx).UserID})
		if db.IsUniqueViolation(err) {
			return httpx.Errf(http.StatusConflict, "key_taken", "An experiment with this key already exists.")
		}
		if err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "crossroads.create", Target: e.ID, After: toAPI(e)})
	})
	if err != nil {
		return nil, err
	}
	return api.CreateExperiment201JSONResponse(toAPI(e)), nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (c *Crossroads) get(ctx context.Context, q *dbq.Queries, id string, lock bool) (dbq.CrossroadsExperiment, error) {
	s := sc(ctx)
	var e dbq.CrossroadsExperiment
	var err error
	if lock {
		e, err = q.GetExperimentForUpdate(ctx, dbq.GetExperimentForUpdateParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: id})
	} else {
		e, err = q.GetExperiment(ctx, dbq.GetExperimentParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: id})
	}
	if db.IsNoRows(err) {
		return e, httpx.ErrNotFound
	}
	return e, err
}

func (c *Crossroads) GetExperiment(ctx context.Context, req api.GetExperimentRequestObject) (api.GetExperimentResponseObject, error) {
	e, err := c.get(ctx, c.q, req.Experiment, false)
	if err != nil {
		return nil, err
	}
	return api.GetExperiment200JSONResponse(toAPI(e)), nil
}

func (c *Crossroads) UpdateExperiment(ctx context.Context, req api.UpdateExperimentRequestObject) (api.UpdateExperimentResponseObject, error) {
	if err := access.Require(ctx, auth.ActEditData); err != nil {
		return nil, err
	}
	s, b := sc(ctx), req.Body
	var out dbq.CrossroadsExperiment
	err := db.Tx(ctx, c.pool, func(q *dbq.Queries) error {
		e, err := c.get(ctx, q, req.Experiment, true)
		if err != nil {
			return err
		}
		if e.State != "draft" {
			return httpx.Errf(http.StatusConflict, "not_draft", "Only drafts can be edited. Stop this experiment and create a new one.")
		}
		cur := toAPI(e)
		p := dbq.UpdateExperimentDraftParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: e.ID, Name: e.Name, Variants: e.Variants,
			AllocationPct: e.AllocationPct, RolloutSteps: e.RolloutSteps, Audience: e.Audience, PrimaryGoal: e.PrimaryGoal,
			SecondaryGoals: e.SecondaryGoals, Guardrails: e.Guardrails, MinDetectableEffect: e.MinDetectableEffect}
		if b.Name != nil {
			p.Name = strings.TrimSpace(*b.Name)
		}
		variants, primary, secondary, guards := cur.Variants, cur.PrimaryGoal, cur.SecondaryGoals, cur.Guardrails
		if b.Variants != nil {
			variants = *b.Variants
		}
		if b.PrimaryGoal != nil {
			primary = *b.PrimaryGoal
		}
		if b.SecondaryGoals != nil {
			secondary = *b.SecondaryGoals
		}
		if b.Guardrails != nil {
			guards = *b.Guardrails
		}
		vs, gs, err := validateDesign(e.Kind, e.ConfigKey, e.ConfigType, variants, primary, secondary, guards)
		if err != nil {
			return err
		}
		p.Variants, _ = json.Marshal(vs)
		p.Guardrails, _ = json.Marshal(append([]Guardrail{}, gs...))
		p.SecondaryGoals, _ = json.Marshal(append([]string{}, secondary...))
		p.PrimaryGoal = primary
		if b.AllocationPct != nil && e.Kind == "experiment" {
			p.AllocationPct = float64(*b.AllocationPct)
		}
		if b.MinDetectableEffect != nil {
			p.MinDetectableEffect = float64(*b.MinDetectableEffect)
		}
		if b.Audience != nil {
			a := assign.Audience{MinVersion: deref(b.Audience.MinVersion), MaxVersion: deref(b.Audience.MaxVersion)}
			if b.Audience.Platforms != nil {
				a.Platforms = *b.Audience.Platforms
			}
			if b.Audience.NewPlayersDays != nil {
				a.NewPlayersDays = *b.Audience.NewPlayersDays
			}
			p.Audience, _ = json.Marshal(a)
		}
		if out, err = q.UpdateExperimentDraft(ctx, p); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "crossroads.update", Target: e.ID, Before: cur, After: toAPI(out)})
	})
	if err != nil {
		return nil, err
	}
	return api.UpdateExperiment200JSONResponse(toAPI(out)), nil
}

func (c *Crossroads) DeleteExperiment(ctx context.Context, req api.DeleteExperimentRequestObject) (api.DeleteExperimentResponseObject, error) {
	if err := access.Require(ctx, auth.ActEditData); err != nil {
		return nil, err
	}
	s := sc(ctx)
	err := db.Tx(ctx, c.pool, func(q *dbq.Queries) error {
		e, err := c.get(ctx, q, req.Experiment, true)
		if err != nil {
			return err
		}
		if req.Body.Confirm != e.Key {
			return unprocessable("confirmation_mismatch", "Type the experiment key exactly to confirm.")
		}
		n, err := q.DeleteExperiment(ctx, dbq.DeleteExperimentParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: e.ID})
		if err != nil {
			return err
		}
		if n == 0 {
			return httpx.Errf(http.StatusConflict, "experiment_live", "Stop the experiment before deleting it.")
		}
		return audit.Record(ctx, q, audit.Entry{Action: "crossroads.delete", Target: e.ID})
	})
	if err != nil {
		return nil, err
	}
	return api.DeleteExperiment204Response{}, nil
}

// --- state changes ---

// transition runs fn on a locked experiment, then refreshes the live snapshot.
func (c *Crossroads) transition(ctx context.Context, id, action string, fn func(q *dbq.Queries, e dbq.CrossroadsExperiment) (dbq.CrossroadsExperiment, error)) (dbq.CrossroadsExperiment, error) {
	if err := access.Require(ctx, auth.ActPublish); err != nil {
		return dbq.CrossroadsExperiment{}, err
	}
	s := sc(ctx)
	var out dbq.CrossroadsExperiment
	err := db.Tx(ctx, c.pool, func(q *dbq.Queries) error {
		e, err := c.get(ctx, q, id, true)
		if err != nil {
			return err
		}
		if out, err = fn(q, e); err != nil {
			return err
		}
		if err := PublishSnapshot(ctx, q, s); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "crossroads." + action, Target: e.ID, Before: map[string]any{"state": e.State, "allocation_pct": e.AllocationPct},
			After: map[string]any{"state": out.State, "allocation_pct": out.AllocationPct}})
	})
	return out, err
}

func wrongState(e dbq.CrossroadsExperiment, action string) error {
	return httpx.Errf(http.StatusConflict, "invalid_state", "Can't %s an experiment that is %s.", action, e.State)
}

func (c *Crossroads) setState(ctx context.Context, q *dbq.Queries, e dbq.CrossroadsExperiment, state, reason string) (dbq.CrossroadsExperiment, error) {
	s := sc(ctx)
	return q.SetExperimentState(ctx, dbq.SetExperimentStateParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: e.ID, State: state, PauseReason: reason})
}

func (c *Crossroads) StartExperiment(ctx context.Context, req api.StartExperimentRequestObject) (api.StartExperimentResponseObject, error) {
	out, err := c.transition(ctx, req.Experiment, "start", func(q *dbq.Queries, e dbq.CrossroadsExperiment) (dbq.CrossroadsExperiment, error) {
		if e.State != "draft" {
			return e, wrongState(e, "start")
		}
		if _, live, err := rc.Live(ctx, q, sc(ctx)); err != nil {
			return e, err
		} else if _, ok := live[e.ConfigKey]; !ok {
			return e, unprocessable("config_key_missing", fmt.Sprintf("%q is no longer in the live config.", e.ConfigKey))
		}
		out, err := c.setState(ctx, q, e, "running", "")
		if db.IsUniqueViolation(err) {
			return e, httpx.Errf(http.StatusConflict, "key_in_experiment", "%s is already in a running experiment or rollout.", e.ConfigKey)
		}
		return out, err
	})
	if err != nil {
		return nil, err
	}
	return api.StartExperiment200JSONResponse(toAPI(out)), nil
}

func (c *Crossroads) PauseExperiment(ctx context.Context, req api.PauseExperimentRequestObject) (api.PauseExperimentResponseObject, error) {
	out, err := c.transition(ctx, req.Experiment, "pause", func(q *dbq.Queries, e dbq.CrossroadsExperiment) (dbq.CrossroadsExperiment, error) {
		if e.State != "running" {
			return e, wrongState(e, "pause")
		}
		return c.setState(ctx, q, e, "paused", "manual")
	})
	if err != nil {
		return nil, err
	}
	return api.PauseExperiment200JSONResponse(toAPI(out)), nil
}

func (c *Crossroads) ResumeExperiment(ctx context.Context, req api.ResumeExperimentRequestObject) (api.ResumeExperimentResponseObject, error) {
	out, err := c.transition(ctx, req.Experiment, "resume", func(q *dbq.Queries, e dbq.CrossroadsExperiment) (dbq.CrossroadsExperiment, error) {
		if e.State != "paused" {
			return e, wrongState(e, "resume")
		}
		return c.setState(ctx, q, e, "running", "")
	})
	if err != nil {
		return nil, err
	}
	return api.ResumeExperiment200JSONResponse(toAPI(out)), nil
}

func (c *Crossroads) StopExperiment(ctx context.Context, req api.StopExperimentRequestObject) (api.StopExperimentResponseObject, error) {
	out, err := c.transition(ctx, req.Experiment, "stop", func(q *dbq.Queries, e dbq.CrossroadsExperiment) (dbq.CrossroadsExperiment, error) {
		if e.State != "running" && e.State != "paused" {
			return e, wrongState(e, "stop")
		}
		if req.Body.Confirm != e.Key {
			return e, unprocessable("confirmation_mismatch", "Type the experiment key exactly to confirm.")
		}
		return c.setState(ctx, q, e, "stopped", "")
	})
	if err != nil {
		return nil, err
	}
	return api.StopExperiment200JSONResponse(toAPI(out)), nil
}

func (c *Crossroads) RollbackExperiment(ctx context.Context, req api.RollbackExperimentRequestObject) (api.RollbackExperimentResponseObject, error) {
	s := sc(ctx)
	out, err := c.transition(ctx, req.Experiment, "rollback", func(q *dbq.Queries, e dbq.CrossroadsExperiment) (dbq.CrossroadsExperiment, error) {
		if e.Kind != "rollout" || (e.State != "running" && e.State != "paused") {
			return e, wrongState(e, "roll back")
		}
		if _, err := q.SetExperimentAllocation(ctx, dbq.SetExperimentAllocationParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: e.ID, AllocationPct: 0}); err != nil {
			return e, err
		}
		return c.setState(ctx, q, e, "stopped", "rolled_back")
	})
	if err != nil {
		return nil, err
	}
	return api.RollbackExperiment200JSONResponse(toAPI(out)), nil
}

func (c *Crossroads) SetRolloutStep(ctx context.Context, req api.SetRolloutStepRequestObject) (api.SetRolloutStepResponseObject, error) {
	s := sc(ctx)
	pct := float64(req.Body.AllocationPct)
	if pct < 0 || pct > 100 {
		return nil, bad("invalid_allocation", "Allocation is 0–100%.")
	}
	out, err := c.transition(ctx, req.Experiment, "rollout_step", func(q *dbq.Queries, e dbq.CrossroadsExperiment) (dbq.CrossroadsExperiment, error) {
		if e.Kind != "rollout" || (e.State != "running" && e.State != "paused") {
			return e, wrongState(e, "change the rollout of")
		}
		return q.SetExperimentAllocation(ctx, dbq.SetExperimentAllocationParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: e.ID, AllocationPct: pct})
	})
	if err != nil {
		return nil, err
	}
	return api.SetRolloutStep200JSONResponse(toAPI(out)), nil
}

// ShipExperiment publishes the chosen variant's value as a new Remote
// Config version and rebases any pending draft (TECH_SPEC §5.3, §7.5).
func (c *Crossroads) ShipExperiment(ctx context.Context, req api.ShipExperimentRequestObject) (api.ShipExperimentResponseObject, error) {
	s, p := sc(ctx), pr(ctx)
	var version int32
	rebased := false
	out, err := c.transition(ctx, req.Experiment, "ship", func(q *dbq.Queries, e dbq.CrossroadsExperiment) (dbq.CrossroadsExperiment, error) {
		if e.State != "running" && e.State != "paused" {
			return e, wrongState(e, "ship")
		}
		var vs []Variant
		_ = json.Unmarshal(e.Variants, &vs)
		var chosen *Variant
		for i := range vs {
			if vs[i].ID == req.Body.Variant {
				chosen = &vs[i]
			}
		}
		if chosen == nil {
			return e, bad("unknown_variant", "That variant isn't part of this experiment.")
		}
		liveV, live, err := rc.Live(ctx, q, s)
		if err != nil {
			return e, err
		}
		version = liveV
		if !chosen.Control {
			items := live.Clone()
			items[e.ConfigKey] = rc.Entry{Type: e.ConfigType, Value: chosen.Value}
			msg := strings.TrimSpace(deref(req.Body.Message))
			if msg == "" {
				msg = fmt.Sprintf("Ship %s = %s (Crossroads %s)", e.ConfigKey, chosen.ID, e.Key)
			}
			_, hadDraft := c.draftBase(ctx, q, s)
			v, err := rc.Publish(ctx, q, s, items, "crossroads", msg, rc.Actor{ID: p.UserID, Name: "Crossroads · " + p.Name}, true)
			if err != nil {
				return e, httpx.Errf(http.StatusUnprocessableEntity, "publish_failed", "%s", err.Error())
			}
			version = v.Version
			if base, ok := c.draftBase(ctx, q, s); ok && hadDraft && base == v.Version {
				rebased = true
			}
		}
		return q.MarkShipped(ctx, dbq.MarkShippedParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: e.ID, ShippedVariant: chosen.ID, ShippedVersion: &version})
	})
	if err != nil {
		return nil, err
	}
	return api.ShipExperiment200JSONResponse{Experiment: toAPI(out), ConfigVersion: int(version), DraftRebased: rebased}, nil
}

func (c *Crossroads) draftBase(ctx context.Context, q *dbq.Queries, s scope.Scope) (int32, bool) {
	d, err := q.GetConfigDraft(ctx, dbq.GetConfigDraftParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
	if err != nil {
		return 0, false
	}
	return d.BaseVersion, true
}

// --- snapshot ---

// SnapshotExperiment is what the SDKs receive in GET /squire/v1/config.
type SnapshotExperiment struct {
	ID            string          `json:"id"`
	Key           string          `json:"key"`
	Kind          string          `json:"kind"`
	ConfigKey     string          `json:"config_key"`
	Salt          string          `json:"salt"`
	AllocationPct float64         `json:"allocation_pct"`
	Audience      assign.Audience `json:"audience"`
	Variants      []SnapshotVar   `json:"variants"`
}

// SnapshotVar is one arm; control carries the live value.
type SnapshotVar struct {
	ID      string          `json:"id"`
	Weight  int             `json:"weight"`
	Value   json.RawMessage `json:"value"`
	Control bool            `json:"control,omitempty"`
}

// PublishSnapshot rewrites an environment's running experiments for Squire.
func PublishSnapshot(ctx context.Context, q *dbq.Queries, s scope.Scope) error {
	rows, err := q.LiveExperiments(ctx, dbq.LiveExperimentsParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
	if err != nil {
		return err
	}
	_, live, err := rc.Live(ctx, q, s)
	if err != nil {
		return err
	}
	out := []SnapshotExperiment{}
	for _, e := range rows {
		var vs []Variant
		_ = json.Unmarshal(e.Variants, &vs)
		var aud assign.Audience
		_ = json.Unmarshal(e.Audience, &aud)
		se := SnapshotExperiment{ID: e.ID, Key: e.Key, Kind: e.Kind, ConfigKey: e.ConfigKey, Salt: e.Salt, AllocationPct: e.AllocationPct, Audience: aud}
		for _, v := range vs {
			val := v.Value
			if v.Control {
				val = live[e.ConfigKey].Value
			}
			se.Variants = append(se.Variants, SnapshotVar{ID: v.ID, Weight: v.Weight, Value: val, Control: v.Control})
		}
		out = append(out, se)
	}
	b, _ := json.Marshal(out)
	h := sha256.Sum256(b)
	return q.UpsertLiveSnapshot(ctx, dbq.UpsertLiveSnapshotParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Hash: hex.EncodeToString(h[:6]), Experiments: b})
}
