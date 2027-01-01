package crossroads

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/factoriato/guild-server/internal/audit"
	"github.com/factoriato/guild-server/internal/db"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/httpx"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/factoriato/guild-server/services/crossroads/internal/api"
	"github.com/factoriato/guild-server/services/crossroads/internal/stats"
)

// ExperimentDataRetention keeps experiment data for the experiment's life
// plus 90 days (PRD §1.3).
const ExperimentDataRetention = 90 * 24 * time.Hour

// isBinary reports whether a metric's per-player value is 0/1.
func isBinary(metric string) bool {
	return strings.HasPrefix(metric, "conversion:") || strings.HasPrefix(metric, "retention_")
}

func (c *Crossroads) tbl(n string) string { return c.db + "." + n }

// metricSQL returns a query yielding (variant, n, sum, sum_sq) for metric.
// Parameters: scope ×3, experiment ID, scope ×3, since day, [event name], [today].
func (c *Crossroads) metricSQL(metric string) (string, []string) {
	ev := c.tbl("events") + " FINAL"
	exposures := `(SELECT player_id, argMin(variant, ts) AS variant, min(ts) AS exposed FROM ` + ev + `
		WHERE org_id = ? AND game_id = ? AND env_id = ? AND name = 'experiment_exposure' AND experiment_id = ? GROUP BY player_id)`
	scoped := "org_id = ? AND game_id = ? AND env_id = ? AND day >= ?"
	wrap := func(inner string) string {
		return "SELECT variant, toUInt64(count()), sum(v), sum(v * v) FROM (" + inner + ") GROUP BY variant"
	}
	switch {
	case strings.HasPrefix(metric, "conversion:"), strings.HasPrefix(metric, "event_count:"):
		v := "toFloat64(countIf(x.ts >= e.exposed AND x.player_id != ''))"
		if strings.HasPrefix(metric, "conversion:") {
			v = "toFloat64(" + v + " > 0)"
		}
		return wrap(`SELECT e.player_id, any(e.variant) AS variant, ` + v + ` AS v FROM ` + exposures + ` AS e
			LEFT JOIN (SELECT player_id, ts FROM ` + ev + ` WHERE ` + scoped + ` AND name = ?) AS x ON x.player_id = e.player_id
			GROUP BY e.player_id`), []string{"event"}
	case metric == "retention_d1" || metric == "retention_d7":
		n := "1"
		if metric == "retention_d7" {
			n = "7"
		}
		return wrap(`SELECT e.player_id, any(e.variant) AS variant, toFloat64(countIf(x.day = toDate(e.exposed) + ` + n + `) > 0) AS v FROM ` + exposures + ` AS e
			LEFT JOIN (SELECT DISTINCT player_id, day FROM ` + ev + ` WHERE ` + scoped + `) AS x ON x.player_id = e.player_id
			GROUP BY e.player_id HAVING toDate(min(e.exposed)) + ` + n + ` < toDate(?)`), []string{"today"}
	case metric == "session_length":
		return wrap(`SELECT e.player_id, any(e.variant) AS variant,
			avgIf(toFloat64OrZero(x.properties['duration_seconds']), x.ts >= e.exposed) AS v FROM ` + exposures + ` AS e
			LEFT JOIN (SELECT player_id, ts, properties FROM ` + ev + ` WHERE ` + scoped + ` AND name = 'session_end') AS x ON x.player_id = e.player_id
			GROUP BY e.player_id HAVING countIf(x.ts >= e.exposed AND x.player_id != '') > 0`), nil
	case metric == "crash_free_sessions":
		return wrap(`SELECT e.player_id, any(e.variant) AS variant,
			1 - uniqExactIf(x.session_id, x.name = 'crash' AND x.ts >= e.exposed) / uniqExactIf(x.session_id, x.name = 'session_start' AND x.ts >= e.exposed) AS v
			FROM ` + exposures + ` AS e
			LEFT JOIN (SELECT player_id, ts, name, session_id FROM ` + ev + ` WHERE ` + scoped + ` AND name IN ('session_start', 'crash')) AS x ON x.player_id = e.player_id
			GROUP BY e.player_id HAVING uniqExactIf(x.session_id, x.name = 'session_start' AND x.ts >= e.exposed) > 0`), nil
	}
	return "", nil
}

func metricsOf(e dbq.CrossroadsExperiment) []string {
	out := []string{e.PrimaryGoal}
	var sec []string
	_ = json.Unmarshal(e.SecondaryGoals, &sec)
	var gs []Guardrail
	_ = json.Unmarshal(e.Guardrails, &gs)
	seen := map[string]bool{e.PrimaryGoal: true}
	for _, m := range sec {
		if !seen[m] {
			out, seen[m] = append(out, m), true
		}
	}
	for _, g := range gs {
		if !seen[g.Metric] {
			out, seen[g.Metric] = append(out, g.Metric), true
		}
	}
	return out
}

// RollupResults recomputes cumulative results for every experiment that is
// live or ended within 90 days.
func (c *Crossroads) RollupResults(ctx context.Context) error {
	if c.ch == nil {
		return nil
	}
	exps, err := c.q.ExperimentsForRollup(ctx)
	if err != nil {
		return err
	}
	for _, e := range exps {
		if e.StartedAt == nil {
			continue
		}
		if err := c.rollupOne(ctx, e); err != nil {
			return fmt.Errorf("results %s: %w", e.ID, err)
		}
	}
	return nil
}

func (c *Crossroads) rollupOne(ctx context.Context, e dbq.CrossroadsExperiment) error {
	now := c.now().UTC()
	since := e.StartedAt.UTC().Truncate(24 * time.Hour)
	today := now.Truncate(24 * time.Hour)
	b, err := c.ch.PrepareBatch(ctx, "INSERT INTO "+c.tbl("experiment_results"))
	if err != nil {
		return err
	}
	for _, m := range metricsOf(e) {
		q, extra := c.metricSQL(m)
		if q == "" {
			continue
		}
		args := []any{e.OrgID, e.GameID, e.EnvID, e.ID, e.OrgID, e.GameID, e.EnvID, since}
		for _, x := range extra {
			switch x {
			case "event":
				args = append(args, strings.SplitN(m, ":", 2)[1])
			case "today":
				args = append(args, today)
			}
		}
		rows, err := c.ch.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var variant string
			var n uint64
			var sum, sumSq float64
			if err := rows.Scan(&variant, &n, &sum, &sumSq); err != nil {
				rows.Close()
				return err
			}
			if err := b.Append(e.OrgID, e.GameID, e.EnvID, e.ID, variant, m, n, sum, sumSq, isBinary(m), now); err != nil {
				rows.Close()
				return err
			}
		}
		rows.Close()
	}
	if err := b.Send(); err != nil {
		return err
	}
	return c.ch.Exec(ctx, `INSERT INTO `+c.tbl("experiment_enrollment_daily")+`
		SELECT org_id, game_id, env_id, ?, variant, toDate(exposed), count(), now64(3) FROM (
		  SELECT org_id, game_id, env_id, player_id, argMin(variant, ts) AS variant, min(ts) AS exposed FROM `+c.tbl("events")+` FINAL
		  WHERE org_id = ? AND game_id = ? AND env_id = ? AND name = 'experiment_exposure' AND experiment_id = ?
		  GROUP BY org_id, game_id, env_id, player_id)
		GROUP BY org_id, game_id, env_id, variant, toDate(exposed)`, e.ID, e.OrgID, e.GameID, e.EnvID, e.ID)
}

type armStats struct {
	sum      stats.Summary
	binary   bool
	computed time.Time
}

// loadResults reads the summaries for one experiment: metric → variant → stats.
func (c *Crossroads) loadResults(ctx context.Context, e dbq.CrossroadsExperiment) (map[string]map[string]armStats, time.Time, error) {
	out := map[string]map[string]armStats{}
	var newest time.Time
	if c.ch == nil {
		return out, newest, nil
	}
	rows, err := c.ch.Query(ctx, "SELECT metric, variant, players, sum, sum_sq, binary, computed_at FROM "+c.tbl("experiment_results")+
		" FINAL WHERE org_id = ? AND game_id = ? AND env_id = ? AND experiment_id = ?", e.OrgID, e.GameID, e.EnvID, e.ID)
	if err != nil {
		return nil, newest, err
	}
	defer rows.Close()
	for rows.Next() {
		var metric, variant string
		var n uint64
		var a armStats
		if err := rows.Scan(&metric, &variant, &n, &a.sum.Sum, &a.sum.SumSq, &a.binary, &a.computed); err != nil {
			return nil, newest, err
		}
		a.sum.N = float64(n)
		if out[metric] == nil {
			out[metric] = map[string]armStats{}
		}
		out[metric][variant] = a
		if a.computed.After(newest) {
			newest = a.computed
		}
	}
	return out, newest, rows.Err()
}

func f32(v float64) *float32 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	x := float32(v)
	return &x
}

func (c *Crossroads) GetExperimentResults(ctx context.Context, req api.GetExperimentResultsRequestObject) (api.GetExperimentResultsResponseObject, error) {
	e, err := c.get(ctx, c.q, req.Experiment, false)
	if err != nil {
		return nil, err
	}
	res, newest, err := c.loadResults(ctx, e)
	if err != nil {
		return nil, err
	}
	var vs []Variant
	_ = json.Unmarshal(e.Variants, &vs)
	control := "control"
	for _, v := range vs {
		if v.Control {
			control = v.ID
		}
	}
	arms := []string{control}
	for _, v := range vs {
		if v.ID != control {
			arms = append(arms, v.ID)
		}
	}
	out := api.GetExperimentResults200JSONResponse{ExperimentId: e.ID, Metrics: []api.MetricResult{}}
	if !newest.IsZero() {
		out.ComputedAt = &newest
	}
	// Enrolment per arm and per day (last 7 days).
	perDay := map[string]float64{}
	total := map[string]int64{}
	if c.ch != nil {
		rows, err := c.ch.Query(ctx, "SELECT variant, sum(players), sumIf(players, day >= ?) FROM "+c.tbl("experiment_enrollment_daily")+
			" FINAL WHERE org_id = ? AND game_id = ? AND env_id = ? AND experiment_id = ? GROUP BY variant",
			c.now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -7), e.OrgID, e.GameID, e.EnvID, e.ID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var v string
			var all, week uint64
			if err := rows.Scan(&v, &all, &week); err != nil {
				rows.Close()
				return nil, err
			}
			total[v], perDay[v] = int64(all), float64(week)/7
		}
		rows.Close()
	}
	for _, a := range arms {
		out.Enrolled = append(out.Enrolled, struct {
			PerDay  float32 `json:"per_day"`
			Players int64   `json:"players"`
			Variant string  `json:"variant"`
		}{PerDay: float32(perDay[a]), Players: total[a], Variant: a})
	}
	var guards []Guardrail
	_ = json.Unmarshal(e.Guardrails, &guards)
	maxDrop := map[string]float64{}
	for _, g := range guards {
		maxDrop[g.Metric] = g.MaxDrop
	}
	var secondary []string
	_ = json.Unmarshal(e.SecondaryGoals, &secondary)
	role := func(m string) api.MetricResultRole {
		if m == e.PrimaryGoal {
			return api.MetricResultRolePrimary
		}
		for _, s := range secondary {
			if s == m {
				return api.MetricResultRoleSecondary
			}
		}
		return api.MetricResultRoleGuardrail
	}
	for _, m := range metricsOf(e) {
		byArm := res[m]
		ctl := byArm[control]
		mr := api.MetricResult{Metric: m, Role: role(m), Binary: isBinary(m),
			Control: api.VariantResult{Variant: control, Players: int64(ctl.sum.N), Mean: float32(ctl.sum.Mean())}, Variants: []api.VariantResult{}}
		var needed float64 = math.Inf(1)
		if mr.Binary {
			needed = stats.SampleSizeProportion(ctl.sum.Mean(), e.MinDetectableEffect)
		} else {
			needed = stats.SampleSizeMean(ctl.sum.Mean(), ctl.sum.Variance(), e.MinDetectableEffect)
		}
		if !math.IsInf(needed, 0) {
			mr.SampleSizePerVariant = f32(needed)
			minArm, rate := ctl.sum.N, perDay[control]
			for _, a := range arms[1:] {
				if byArm[a].sum.N < minArm {
					minArm = byArm[a].sum.N
				}
				if rate == 0 || (perDay[a] > 0 && perDay[a] < rate) {
					rate = perDay[a]
				}
			}
			if left := needed - minArm; left <= 0 {
				mr.DaysLeft = f32(0)
			} else if rate > 0 {
				mr.DaysLeft = f32(math.Ceil(left / rate))
			}
		}
		if d, ok := maxDrop[m]; ok {
			mr.MaxDrop = f32(d)
			breached := false
			for _, a := range arms[1:] {
				breached = breached || stats.GuardrailBreached(ctl.sum, byArm[a].sum, mr.Binary, d)
			}
			mr.Breached = &breached
		}
		for _, a := range arms[1:] {
			v := byArm[a]
			var r stats.Result
			if mr.Binary {
				r = stats.TwoProportion(ctl.sum, v.sum)
			} else {
				r = stats.Welch(ctl.sum, v.sum)
			}
			vr := api.VariantResult{Variant: a, Players: int64(v.sum.N), Mean: float32(v.sum.Mean())}
			if ctl.sum.N > 0 && v.sum.N > 0 {
				vr.Lift, vr.LiftLow, vr.LiftHigh, vr.Confidence = f32(r.Lift), f32(r.LiftLow), f32(r.LiftHigh), f32(r.Confidence)
				conclusive := r.Confidence >= 0.95 && !math.IsInf(needed, 0) && ctl.sum.N >= needed && v.sum.N >= needed
				vr.Conclusive = &conclusive
			}
			mr.Variants = append(mr.Variants, vr)
		}
		out.Metrics = append(out.Metrics, mr)
	}
	return out, nil
}

// CheckGuardrails pauses rollouts, and flags experiments, whose guardrail
// is breached with ≥ 95% confidence (TECH_SPEC §7.4).
func (c *Crossroads) CheckGuardrails(ctx context.Context) error {
	exps, err := c.q.ExperimentsForRollup(ctx)
	if err != nil {
		return err
	}
	for _, e := range exps {
		if e.State != "running" {
			continue
		}
		var guards []Guardrail
		_ = json.Unmarshal(e.Guardrails, &guards)
		if len(guards) == 0 {
			continue
		}
		res, _, err := c.loadResults(ctx, e)
		if err != nil {
			return err
		}
		var vs []Variant
		_ = json.Unmarshal(e.Variants, &vs)
		control := "control"
		for _, v := range vs {
			if v.Control {
				control = v.ID
			}
		}
		for _, g := range guards {
			byArm := res[g.Metric]
			breached := false
			for arm, a := range byArm {
				if arm != control && stats.GuardrailBreached(byArm[control].sum, a.sum, isBinary(g.Metric), g.MaxDrop) {
					breached = true
				}
			}
			if !breached {
				continue
			}
			s := scope.Scope{OrgID: e.OrgID, GameID: e.GameID, EnvID: e.EnvID}
			reason := "guardrail: " + g.Metric
			actx := scope.WithPrincipal(scope.With(ctx, s), scope.Principal{Kind: "system", Name: "Crossroads guardrail"})
			err := db.Tx(actx, c.pool, func(q *dbq.Queries) error {
				state := e.State
				if e.Kind == "rollout" {
					state = "paused"
				}
				if _, err := q.SetExperimentState(actx, dbq.SetExperimentStateParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: e.ID, State: state, PauseReason: reason}); err != nil {
					return err
				}
				if err := PublishSnapshot(actx, q, s); err != nil {
					return err
				}
				return audit.Record(actx, q, audit.Entry{Action: "crossroads.guardrail", Target: e.ID, After: map[string]string{"metric": g.Metric, "state": state}})
			})
			if err != nil {
				return err
			}
			c.log.Warn("guardrail breached", "experiment", e.ID, "metric", g.Metric, "kind", e.Kind)
			break
		}
	}
	return nil
}

// RestampRetention gives a finished experiment's events a retention of
// end + 90 days, whatever the raw retention, and drops result summaries no
// longer recomputed (TECH_SPEC §6.5).
func (c *Crossroads) RestampRetention(ctx context.Context) error {
	if c.ch == nil {
		return nil
	}
	exps, err := c.q.ExperimentsToRestamp(ctx)
	if err != nil {
		return err
	}
	for _, e := range exps {
		until := e.EndedAt.UTC().Add(ExperimentDataRetention).Truncate(24 * time.Hour)
		if err := c.ch.Exec(ctx, `ALTER TABLE `+c.tbl("events")+` UPDATE retention_days = toUInt16(greatest(1, dateDiff('day', day, toDate(?))))
			WHERE org_id = ? AND game_id = ? AND env_id = ? AND experiment_id = ? SETTINGS mutations_sync = 1`, until, e.OrgID, e.GameID, e.EnvID, e.ID); err != nil {
			return err
		}
		if err := c.q.MarkRestamped(ctx, dbq.MarkRestampedParams{OrgID: e.OrgID, GameID: e.GameID, EnvID: e.EnvID, ID: e.ID}); err != nil {
			return err
		}
	}
	for _, t := range []string{"experiment_results", "experiment_enrollment_daily"} {
		if err := c.ch.Exec(ctx, "DELETE FROM "+c.tbl(t)+" WHERE computed_at < now64(3) - INTERVAL 90 DAY"); err != nil {
			return err
		}
	}
	return nil
}

var _ = http.StatusOK
var _ = httpx.ErrNotFound
