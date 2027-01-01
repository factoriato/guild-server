package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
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

const maxScoreMetadata = 1024

var boardIDRe = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// Period returns the period key for a reset schedule at t (UTC). Resets are
// periods, not deletes (TECH_SPEC §5.4).
func Period(reset string, t time.Time) string {
	t = t.UTC()
	switch reset {
	case "daily":
		return t.Format("2006-01-02")
	case "weekly":
		y, w := t.ISOWeek()
		return fmt.Sprintf("%d-W%02d", y, w)
	case "monthly":
		return t.Format("2006-01")
	}
	return "all"
}

func toBoard(b dbq.SquireLeaderboard) api.Leaderboard {
	return api.Leaderboard{Id: b.ID, Name: b.Name, Sort: api.LeaderboardSort(b.Sort), Operator: api.LeaderboardOperator(b.ScoreOp),
		Reset: api.LeaderboardReset(b.ResetSchedule), Validation: api.LeaderboardValidation(b.Validation),
		MinScore: b.MinScore, MaxScore: b.MaxScore, CurrentPeriod: Period(b.ResetSchedule, time.Now()), CreatedAt: b.CreatedAt}
}

// moduleEnabled reports whether a built-in module is switched on for the game.
func (h *Handlers) moduleEnabled(ctx context.Context, s scope.Scope, module string) (bool, error) {
	rows, err := h.q.ListGameModules(ctx, dbq.ListGameModulesParams{OrgID: s.OrgID, GameID: s.GameID})
	if err != nil {
		return false, err
	}
	for _, r := range rows {
		if r.Module == module {
			return r.Enabled, nil
		}
	}
	return false, nil
}

func (h *Handlers) requireModule(ctx context.Context, module, name string) error {
	on, err := h.moduleEnabled(ctx, currentScope(ctx), module)
	if err != nil {
		return err
	}
	if !on {
		return httpx.Errf(http.StatusForbidden, "module_disabled", "%s is switched off for this game. Switch it on in the console under Modules.", name)
	}
	return nil
}

func (h *Handlers) board(ctx context.Context, q *dbq.Queries, id string) (dbq.SquireLeaderboard, error) {
	s := currentScope(ctx)
	b, err := q.GetLeaderboard(ctx, dbq.GetLeaderboardParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: id})
	if db.IsNoRows(err) {
		return b, httpx.ErrNotFound
	}
	return b, err
}

// submit applies the board's operator and returns the stored score and rank.
func (h *Handlers) submit(ctx context.Context, boardID, playerID string, score int64, meta *map[string]any, server bool) (api.SubmitResult, error) {
	if err := h.requireModule(ctx, "leaderboards", "Leaderboards"); err != nil {
		return api.SubmitResult{}, err
	}
	s := currentScope(ctx)
	metaRaw := []byte("{}")
	if meta != nil {
		metaRaw, _ = json.Marshal(*meta)
		if len(metaRaw) > maxScoreMetadata {
			return api.SubmitResult{}, httpx.Errf(http.StatusRequestEntityTooLarge, "metadata_too_large", "Score metadata is limited to 1 KB (this is %d bytes).", len(metaRaw))
		}
	}
	var out api.SubmitResult
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		b, err := h.board(ctx, q, boardID)
		if err != nil {
			return err
		}
		if b.Validation == "server_only" && !server {
			return httpx.Errf(http.StatusForbidden, "server_only_board", "Scores for this leaderboard are submitted by your game server with a server key.")
		}
		if (b.MinScore != nil && score < *b.MinScore) || (b.MaxScore != nil && score > *b.MaxScore) {
			return httpx.Errf(http.StatusUnprocessableEntity, "score_out_of_range", "The score is outside this leaderboard's allowed range.")
		}
		if server {
			if _, err := q.GetPlayer(ctx, dbq.GetPlayerParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: playerID}); err != nil {
				if db.IsNoRows(err) {
					return httpx.Errf(http.StatusNotFound, "player_not_found", "No player %s in this environment.", playerID)
				}
				return err
			}
		}
		period := Period(b.ResetSchedule, time.Now())
		key := dbq.GetScoreParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, BoardID: b.ID, Period: period, PlayerID: playerID}
		cur, err := q.GetScore(ctx, key)
		exists := err == nil
		if err != nil && !db.IsNoRows(err) {
			return err
		}
		next, improved := score, true
		if exists {
			switch b.ScoreOp {
			case "best":
				better := score > cur.Score
				if b.Sort == "asc" {
					better = score < cur.Score
				}
				if !better {
					next, improved = cur.Score, false
				}
			case "sum":
				next = cur.Score + score
			}
		}
		if improved {
			if _, err := q.UpsertScore(ctx, dbq.UpsertScoreParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, BoardID: b.ID, Period: period, PlayerID: playerID, Score: next, Metadata: metaRaw}); err != nil {
				return err
			}
		}
		rank, err := q.PlayerRank(ctx, dbq.PlayerRankParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, BoardID: b.ID, Period: period, Asc: b.Sort == "asc", Score: next})
		if err != nil {
			return err
		}
		out = api.SubmitResult{Score: next, Rank: rank, Improved: improved, Period: period}
		return nil
	})
	return out, err
}

func (h *Handlers) SubmitScore(ctx context.Context, req api.SubmitScoreRequestObject) (api.SubmitScoreResponseObject, error) {
	r, err := h.submit(ctx, req.Board, principal(ctx).PlayerID, req.Body.Score, req.Body.Metadata, false)
	if err != nil {
		return nil, err
	}
	return api.SubmitScore200JSONResponse(r), nil
}

func (h *Handlers) SubmitScoreServer(ctx context.Context, req api.SubmitScoreServerRequestObject) (api.SubmitScoreServerResponseObject, error) {
	r, err := h.submit(ctx, req.Board, req.Body.PlayerId, req.Body.Score, req.Body.Metadata, true)
	if err != nil {
		return nil, err
	}
	return api.SubmitScoreServer200JSONResponse(r), nil
}

// page reads entries of a period.
func (h *Handlers) page(ctx context.Context, b dbq.SquireLeaderboard, period string, offset, limit int) (api.ScorePage, error) {
	s := currentScope(ctx)
	rows, err := h.q.TopScores(ctx, dbq.TopScoresParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, BoardID: b.ID, Period: period,
		Asc: b.Sort == "asc", Lim: int32(limit), Off: int32(offset)})
	if err != nil {
		return api.ScorePage{}, err
	}
	total, err := h.q.CountScores(ctx, dbq.CountScoresParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, BoardID: b.ID, Period: period})
	if err != nil {
		return api.ScorePage{}, err
	}
	out := api.ScorePage{Board: b.ID, Period: period, Total: total, Entries: make([]api.ScoreEntry, 0, len(rows))}
	for _, r := range rows {
		e := api.ScoreEntry{Rank: r.Rank, PlayerId: r.PlayerID, DisplayName: r.DisplayName, Score: r.Score, UpdatedAt: r.UpdatedAt}
		m := map[string]any{}
		if json.Unmarshal(r.Metadata, &m) == nil && len(m) > 0 {
			e.Metadata = &m
		}
		out.Entries = append(out.Entries, e)
	}
	return out, nil
}

func (h *Handlers) GetTopScores(ctx context.Context, req api.GetTopScoresRequestObject) (api.GetTopScoresResponseObject, error) {
	if err := h.requireModule(ctx, "leaderboards", "Leaderboards"); err != nil {
		return nil, err
	}
	b, err := h.board(ctx, h.q, req.Board)
	if err != nil {
		return nil, err
	}
	limit := 10
	if req.Params.Limit != nil {
		limit = *req.Params.Limit
	}
	p, err := h.page(ctx, b, Period(b.ResetSchedule, time.Now()), 0, limit)
	if err != nil {
		return nil, err
	}
	return api.GetTopScores200JSONResponse(p), nil
}

func (h *Handlers) GetScoresAround(ctx context.Context, req api.GetScoresAroundRequestObject) (api.GetScoresAroundResponseObject, error) {
	if err := h.requireModule(ctx, "leaderboards", "Leaderboards"); err != nil {
		return nil, err
	}
	s, pr := currentScope(ctx), principal(ctx)
	b, err := h.board(ctx, h.q, req.Board)
	if err != nil {
		return nil, err
	}
	radius := 5
	if req.Params.Radius != nil {
		radius = *req.Params.Radius
	}
	period := Period(b.ResetSchedule, time.Now())
	cur, err := h.q.GetScore(ctx, dbq.GetScoreParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, BoardID: b.ID, Period: period, PlayerID: pr.PlayerID})
	if db.IsNoRows(err) {
		total, err := h.q.CountScores(ctx, dbq.CountScoresParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, BoardID: b.ID, Period: period})
		if err != nil {
			return nil, err
		}
		return api.GetScoresAround200JSONResponse{Board: b.ID, Period: period, Total: total, Entries: []api.ScoreEntry{}}, nil
	}
	if err != nil {
		return nil, err
	}
	rank, err := h.q.PlayerRank(ctx, dbq.PlayerRankParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, BoardID: b.ID, Period: period, Asc: b.Sort == "asc", Score: cur.Score})
	if err != nil {
		return nil, err
	}
	offset := max(0, int(rank)-1-radius)
	p, err := h.page(ctx, b, period, offset, 2*radius+1)
	if err != nil {
		return nil, err
	}
	return api.GetScoresAround200JSONResponse(p), nil
}

// --- console ---

func (h *Handlers) ListLeaderboards(ctx context.Context, _ api.ListLeaderboardsRequestObject) (api.ListLeaderboardsResponseObject, error) {
	s := currentScope(ctx)
	rows, err := h.q.ListLeaderboards(ctx, dbq.ListLeaderboardsParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
	if err != nil {
		return nil, err
	}
	out := make(api.ListLeaderboards200JSONResponse, 0, len(rows))
	for _, r := range rows {
		out = append(out, toBoard(r))
	}
	return out, nil
}

func oneOf(v string, allowed ...string) bool {
	for _, a := range allowed {
		if v == a {
			return true
		}
	}
	return false
}

func (h *Handlers) CreateLeaderboard(ctx context.Context, req api.CreateLeaderboardRequestObject) (api.CreateLeaderboardResponseObject, error) {
	if err := access.Require(ctx, auth.ActEditData); err != nil {
		return nil, err
	}
	b := req.Body
	s := currentScope(ctx)
	name, ok := cleanName(b.Name, 64)
	if !boardIDRe.MatchString(b.Id) || !ok {
		return nil, badRequest("invalid_input", "IDs use a–z, 0–9 and _ (up to 64); names are 1–64 characters.")
	}
	p := dbq.CreateLeaderboardParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: b.Id, Name: name,
		Sort: "desc", ScoreOp: "best", ResetSchedule: "none", Validation: "client", MinScore: b.MinScore, MaxScore: b.MaxScore}
	if b.Sort != nil {
		p.Sort = string(*b.Sort)
	}
	if b.Operator != nil {
		p.ScoreOp = string(*b.Operator)
	}
	if b.Reset != nil {
		p.ResetSchedule = string(*b.Reset)
	}
	if b.Validation != nil {
		p.Validation = string(*b.Validation)
	}
	if !oneOf(p.Sort, "asc", "desc") || !oneOf(p.ScoreOp, "best", "latest", "sum") || !oneOf(p.ResetSchedule, "none", "daily", "weekly", "monthly") || !oneOf(p.Validation, "client", "server_only") {
		return nil, badRequest("invalid_input", "Unknown sort, operator, reset or validation.")
	}
	if p.MinScore != nil && p.MaxScore != nil && *p.MinScore > *p.MaxScore {
		return nil, badRequest("invalid_range", "min_score must not be above max_score.")
	}
	var out dbq.SquireLeaderboard
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		var err error
		out, err = q.CreateLeaderboard(ctx, p)
		if db.IsUniqueViolation(err) {
			return conflict("leaderboard_exists", "A leaderboard with this ID already exists.")
		}
		if err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "leaderboard.create", Target: b.Id, After: toBoard(out)})
	})
	if err != nil {
		return nil, err
	}
	return api.CreateLeaderboard201JSONResponse(toBoard(out)), nil
}

func (h *Handlers) UpdateLeaderboard(ctx context.Context, req api.UpdateLeaderboardRequestObject) (api.UpdateLeaderboardResponseObject, error) {
	if err := access.Require(ctx, auth.ActEditData); err != nil {
		return nil, err
	}
	s := currentScope(ctx)
	var out dbq.SquireLeaderboard
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		b, err := h.board(ctx, q, req.Board)
		if err != nil {
			return err
		}
		p := dbq.UpdateLeaderboardParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: b.ID, Name: b.Name, Validation: b.Validation, MinScore: b.MinScore, MaxScore: b.MaxScore}
		if req.Body.Name != nil {
			n, ok := cleanName(*req.Body.Name, 64)
			if !ok {
				return badRequest("invalid_name", "Names are 1–64 characters.")
			}
			p.Name = n
		}
		if req.Body.Validation != nil {
			p.Validation = string(*req.Body.Validation)
		}
		if req.Body.ClearLimits != nil && *req.Body.ClearLimits {
			p.MinScore, p.MaxScore = nil, nil
		}
		if req.Body.MinScore != nil {
			p.MinScore = req.Body.MinScore
		}
		if req.Body.MaxScore != nil {
			p.MaxScore = req.Body.MaxScore
		}
		if out, err = q.UpdateLeaderboard(ctx, p); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "leaderboard.update", Target: b.ID, Before: toBoard(b), After: toBoard(out)})
	})
	if err != nil {
		return nil, err
	}
	return api.UpdateLeaderboard200JSONResponse(toBoard(out)), nil
}

func (h *Handlers) DeleteLeaderboard(ctx context.Context, req api.DeleteLeaderboardRequestObject) (api.DeleteLeaderboardResponseObject, error) {
	if err := access.Require(ctx, auth.ActEditData); err != nil {
		return nil, err
	}
	if req.Body.Confirm != req.Board {
		return nil, unprocessable("confirmation_mismatch", "Type the leaderboard ID exactly to confirm.")
	}
	s := currentScope(ctx)
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		n, err := q.DeleteLeaderboard(ctx, dbq.DeleteLeaderboardParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: req.Board})
		if err != nil {
			return err
		}
		if n == 0 {
			return httpx.ErrNotFound
		}
		return audit.Record(ctx, q, audit.Entry{Action: "leaderboard.delete", Target: req.Board})
	})
	if err != nil {
		return nil, err
	}
	return api.DeleteLeaderboard204Response{}, nil
}

func (h *Handlers) ListLeaderboardEntries(ctx context.Context, req api.ListLeaderboardEntriesRequestObject) (api.ListLeaderboardEntriesResponseObject, error) {
	b, err := h.board(ctx, h.q, req.Board)
	if err != nil {
		return nil, err
	}
	period := Period(b.ResetSchedule, time.Now())
	if req.Params.Period != nil && *req.Params.Period != "" {
		period = *req.Params.Period
	}
	offset, limit := 0, 50
	if req.Params.Offset != nil {
		offset = *req.Params.Offset
	}
	if req.Params.Limit != nil {
		limit = *req.Params.Limit
	}
	p, err := h.page(ctx, b, period, offset, limit)
	if err != nil {
		return nil, err
	}
	return api.ListLeaderboardEntries200JSONResponse(p), nil
}

func (h *Handlers) RemoveLeaderboardEntry(ctx context.Context, req api.RemoveLeaderboardEntryRequestObject) (api.RemoveLeaderboardEntryResponseObject, error) {
	if err := access.Require(ctx, auth.ActPlayerAdmin); err != nil {
		return nil, err
	}
	s := currentScope(ctx)
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		b, err := h.board(ctx, q, req.Board)
		if err != nil {
			return err
		}
		n, err := q.DeleteScore(ctx, dbq.DeleteScoreParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, BoardID: b.ID, Period: Period(b.ResetSchedule, time.Now()), PlayerID: req.Player})
		if err != nil {
			return err
		}
		if n == 0 {
			return httpx.ErrNotFound
		}
		return audit.Record(ctx, q, audit.Entry{Action: "leaderboard.remove_entry", Target: b.ID + "/" + req.Player})
	})
	if err != nil {
		return nil, err
	}
	return api.RemoveLeaderboardEntry204Response{}, nil
}

// --- modules ---

var moduleNames = map[string]string{"remote_config": "Remote Config", "leaderboards": "Leaderboards", "coop_sessions": "Co-op Sessions"}

func (h *Handlers) ListModules(ctx context.Context, _ api.ListModulesRequestObject) (api.ListModulesResponseObject, error) {
	s := currentScope(ctx)
	rows, err := h.q.ListGameModules(ctx, dbq.ListGameModulesParams{OrgID: s.OrgID, GameID: s.GameID})
	if err != nil {
		return nil, err
	}
	state := map[string]dbq.SquireGameModule{}
	for _, r := range rows {
		state[r.Module] = r
	}
	out := api.ListModules200JSONResponse{{Module: "remote_config", Name: moduleNames["remote_config"], Enabled: true, AlwaysOn: true}}
	for _, m := range []string{"leaderboards", "coop_sessions"} {
		mod := api.Module{Module: m, Name: moduleNames[m]}
		if r, ok := state[m]; ok {
			mod.Enabled = r.Enabled
			at := r.ChangedAt
			mod.ChangedAt = &at
		}
		out = append(out, mod)
	}
	return out, nil
}

func (h *Handlers) SetModule(ctx context.Context, req api.SetModuleRequestObject) (api.SetModuleResponseObject, error) {
	if err := access.Require(ctx, auth.ActToggleModules); err != nil {
		return nil, err
	}
	s, p := currentScope(ctx), principal(ctx)
	var out dbq.SquireGameModule
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		var err error
		out, err = q.SetGameModule(ctx, dbq.SetGameModuleParams{OrgID: s.OrgID, GameID: s.GameID, Module: string(req.Module), Enabled: req.Body.Enabled, ChangedBy: p.UserID})
		if err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "module.switch", Target: string(req.Module), After: map[string]bool{"enabled": req.Body.Enabled}})
	})
	if err != nil {
		return nil, err
	}
	at := out.ChangedAt
	return api.SetModule200JSONResponse{Module: out.Module, Name: moduleNames[out.Module], Enabled: out.Enabled, ChangedAt: &at}, nil
}
