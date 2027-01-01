package platform

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/factoriato/guild-server/internal/access"
	"github.com/factoriato/guild-server/internal/audit"
	"github.com/factoriato/guild-server/internal/auth"
	"github.com/factoriato/guild-server/internal/db"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/httpx"
	"github.com/factoriato/guild-server/internal/ids"
	"github.com/factoriato/guild-server/internal/quotas"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/factoriato/guild-server/internal/tokens"
	"github.com/factoriato/guild-server/services/squire/internal/api"
)

// JoinCodeAlphabet has no 0/O/1/I (BRIEF canonical values).
const JoinCodeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

const (
	maxLobbyMetadata = 4 * 1024
	relayTokenTTL    = 60 * time.Second
)

// NewJoinCode returns 6 random characters from JoinCodeAlphabet.
func NewJoinCode() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	for i := range b {
		b[i] = JoinCodeAlphabet[int(b[i])%len(JoinCodeAlphabet)]
	}
	return string(b)
}

func (h *Handlers) lobbyView(ctx context.Context, q *dbq.Queries, l dbq.SquireCoopLobby, forPlayer string) (api.Lobby, error) {
	s := currentScope(ctx)
	members, err := q.ActiveLobbyMembers(ctx, dbq.ActiveLobbyMembersParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, LobbyID: l.ID})
	if err != nil {
		return api.Lobby{}, err
	}
	out := api.Lobby{Id: l.ID, Code: l.Code, InviteLink: h.cfg.PublicURL + "/join/" + l.Code, State: api.LobbyState(l.State),
		HostPlayerId: l.HostPlayerID, MaxPlayers: int(l.MaxPlayers), Region: l.Region, Metadata: map[string]any{},
		Members: make([]api.LobbyMember, 0, len(members)), CreatedAt: l.CreatedAt, StartedAt: l.StartedAt, ClosedAt: l.ClosedAt}
	_ = json.Unmarshal(l.Metadata, &out.Metadata)
	if l.CloseReason != "" {
		out.CloseReason = &l.CloseReason
	}
	mySlot := -1
	for _, m := range members {
		out.Members = append(out.Members, api.LobbyMember{PlayerId: m.PlayerID, DisplayName: m.DisplayName, Slot: int(m.Slot),
			JoinedAt: m.JoinedAt, Connection: api.LobbyMemberConnection(m.Connection)})
		if m.PlayerID == forPlayer {
			mySlot = int(m.Slot)
		}
	}
	if l.State == "in_game" && mySlot >= 0 {
		alloc, err := h.allocate(s, l, forPlayer, mySlot)
		if err != nil {
			return out, err
		}
		out.Relay = &alloc
	}
	return out, nil
}

// allocate signs a relay bind token for one member (TECH_SPEC §5.5, §11).
func (h *Handlers) allocate(s scope.Scope, l dbq.SquireCoopLobby, playerID string, slot int) (api.RelayAllocation, error) {
	now := time.Now()
	exp := now.Add(relayTokenTTL)
	tok, err := h.tokens.Sign(tokens.Claims{Sub: playerID, Org: s.OrgID, Game: s.GameID, Env: s.EnvID, Aud: tokens.AudRelay,
		Iat: now.Unix(), Exp: exp.Unix(), Lobby: l.ID, Slot: &slot})
	if err != nil {
		return api.RelayAllocation{}, err
	}
	return api.RelayAllocation{Region: l.Region, Host: h.cfg.RelayPublicHost, Port: h.cfg.RelayPublicPort, Token: tok, Slot: slot, ExpiresAt: exp}, nil
}

func (h *Handlers) memberLobby(ctx context.Context, q *dbq.Queries, lobbyID, playerID string, forUpdate bool) (dbq.SquireCoopLobby, []dbq.ActiveLobbyMembersRow, error) {
	s := currentScope(ctx)
	var l dbq.SquireCoopLobby
	var err error
	if forUpdate {
		l, err = q.GetLobbyForUpdate(ctx, dbq.GetLobbyForUpdateParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: lobbyID})
	} else {
		l, err = q.GetLobby(ctx, dbq.GetLobbyParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: lobbyID})
	}
	if db.IsNoRows(err) {
		return l, nil, httpx.ErrNotFound
	}
	if err != nil {
		return l, nil, err
	}
	members, err := q.ActiveLobbyMembers(ctx, dbq.ActiveLobbyMembersParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, LobbyID: l.ID})
	if err != nil {
		return l, nil, err
	}
	if playerID != "" {
		found := false
		for _, m := range members {
			found = found || m.PlayerID == playerID
		}
		if !found {
			return l, nil, httpx.ErrNotFound // non-members can't see a lobby
		}
	}
	return l, members, nil
}

func (h *Handlers) CreateLobby(ctx context.Context, req api.CreateLobbyRequestObject) (api.CreateLobbyResponseObject, error) {
	if err := h.requireModule(ctx, "coop_sessions", "Co-op Sessions"); err != nil {
		return nil, err
	}
	s, p := currentScope(ctx), principal(ctx)
	maxPlayers := 4
	meta := []byte("{}")
	if req.Body != nil {
		if req.Body.MaxPlayers != nil {
			maxPlayers = *req.Body.MaxPlayers
		}
		if req.Body.Metadata != nil {
			meta, _ = json.Marshal(*req.Body.Metadata)
		}
	}
	if maxPlayers < 2 || maxPlayers > 8 {
		return nil, badRequest("invalid_max_players", "Sessions have 2–8 players.")
	}
	if len(meta) > maxLobbyMetadata {
		return nil, httpx.Errf(http.StatusRequestEntityTooLarge, "metadata_too_large", "Lobby metadata is limited to 4 KB.")
	}
	var out api.Lobby
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		var l dbq.SquireCoopLobby
		var err error
		for range 8 {
			l, err = q.CreateLobby(ctx, dbq.CreateLobbyParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: ids.New("lob"), Code: NewJoinCode(),
				HostPlayerID: p.PlayerID, MaxPlayers: int32(maxPlayers), Region: h.cfg.RelayRegion, Metadata: meta})
			if !db.IsUniqueViolation(err, "coop_code_uq") {
				break
			}
		}
		if err != nil {
			return err
		}
		if _, err := q.AddLobbyMember(ctx, dbq.AddLobbyMemberParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, LobbyID: l.ID, PlayerID: p.PlayerID, Slot: 0}); err != nil {
			return err
		}
		out, err = h.lobbyView(ctx, q, l, p.PlayerID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return api.CreateLobby201JSONResponse(out), nil
}

func (h *Handlers) JoinLobby(ctx context.Context, req api.JoinLobbyRequestObject) (api.JoinLobbyResponseObject, error) {
	if err := h.requireModule(ctx, "coop_sessions", "Co-op Sessions"); err != nil {
		return nil, err
	}
	s, p := currentScope(ctx), principal(ctx)
	code := strings.ToUpper(strings.TrimSpace(req.Body.Code))
	notFound := httpx.Errf(http.StatusNotFound, "lobby_not_found", "No open session with code %s. Check the code with the host.", code)
	if len(code) != 6 || strings.Trim(code, JoinCodeAlphabet) != "" {
		return nil, notFound
	}
	var out api.Lobby
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		found, err := q.GetLobbyByCode(ctx, dbq.GetLobbyByCodeParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Code: code})
		if db.IsNoRows(err) {
			return notFound
		}
		if err != nil {
			return err
		}
		l, members, err := h.memberLobby(ctx, q, found.ID, "", true)
		if err != nil {
			return err
		}
		if l.State == "closed" {
			return notFound
		}
		used := map[int32]bool{}
		for _, m := range members {
			if m.PlayerID == p.PlayerID {
				out, err = h.lobbyView(ctx, q, l, p.PlayerID)
				return err
			}
			used[m.Slot] = true
		}
		if len(members) >= int(l.MaxPlayers) {
			return httpx.Errf(http.StatusConflict, "lobby_full", "This session is full (%d players).", l.MaxPlayers)
		}
		slot := int32(0)
		for used[slot] {
			slot++
		}
		if _, err := q.AddLobbyMember(ctx, dbq.AddLobbyMemberParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, LobbyID: l.ID, PlayerID: p.PlayerID, Slot: slot}); err != nil {
			return err
		}
		out, err = h.lobbyView(ctx, q, l, p.PlayerID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return api.JoinLobby200JSONResponse(out), nil
}

func (h *Handlers) GetLobby(ctx context.Context, req api.GetLobbyRequestObject) (api.GetLobbyResponseObject, error) {
	p := principal(ctx)
	l, _, err := h.memberLobby(ctx, h.q, req.Lobby, p.PlayerID, false)
	if err != nil {
		return nil, err
	}
	out, err := h.lobbyView(ctx, h.q, l, p.PlayerID)
	if err != nil {
		return nil, err
	}
	return api.GetLobby200JSONResponse(out), nil
}

// removeMember marks a member gone and migrates the host or closes the lobby.
func (h *Handlers) removeMember(ctx context.Context, q *dbq.Queries, l dbq.SquireCoopLobby, members []dbq.ActiveLobbyMembersRow, playerID, reason string) error {
	s := currentScope(ctx)
	if _, err := q.LeaveLobby(ctx, dbq.LeaveLobbyParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, LobbyID: l.ID, PlayerID: playerID}); err != nil {
		return err
	}
	var remaining []dbq.ActiveLobbyMembersRow
	for _, m := range members {
		if m.PlayerID != playerID {
			remaining = append(remaining, m)
		}
	}
	if len(remaining) == 0 {
		return q.SetLobbyState(ctx, dbq.SetLobbyStateParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: l.ID, State: "closed", CloseReason: reason})
	}
	if l.HostPlayerID == playerID {
		// Host migration: the lowest remaining slot (slots are handed out in
		// join order, so normally the longest-joined). The relay uses the
		// same rule, so both agree without a round trip.
		next := remaining[0]
		for _, m := range remaining {
			if m.Slot < next.Slot {
				next = m
			}
		}
		return q.SetLobbyHost(ctx, dbq.SetLobbyHostParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: l.ID, HostPlayerID: next.PlayerID})
	}
	return nil
}

func (h *Handlers) LeaveLobby(ctx context.Context, req api.LeaveLobbyRequestObject) (api.LeaveLobbyResponseObject, error) {
	p := principal(ctx)
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		l, members, err := h.memberLobby(ctx, q, req.Lobby, p.PlayerID, true)
		if err != nil {
			return err
		}
		return h.removeMember(ctx, q, l, members, p.PlayerID, "everyone_left")
	})
	if err != nil {
		return nil, err
	}
	return api.LeaveLobby204Response{}, nil
}

func (h *Handlers) StartLobby(ctx context.Context, req api.StartLobbyRequestObject) (api.StartLobbyResponseObject, error) {
	s, p := currentScope(ctx), principal(ctx)
	var out api.Lobby
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		l, _, err := h.memberLobby(ctx, q, req.Lobby, p.PlayerID, true)
		if err != nil {
			return err
		}
		if l.HostPlayerID != p.PlayerID {
			return httpx.Errf(http.StatusForbidden, "not_host", "Only the host can start the session.")
		}
		if l.State == "open" {
			if err := q.SetLobbyState(ctx, dbq.SetLobbyStateParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: l.ID, State: "in_game"}); err != nil {
				return err
			}
			l.State = "in_game"
		}
		out, err = h.lobbyView(ctx, q, l, p.PlayerID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return api.StartLobby200JSONResponse(out), nil
}

func (h *Handlers) KickFromLobby(ctx context.Context, req api.KickFromLobbyRequestObject) (api.KickFromLobbyResponseObject, error) {
	p := principal(ctx)
	slot := -1
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		l, members, err := h.memberLobby(ctx, q, req.Lobby, p.PlayerID, true)
		if err != nil {
			return err
		}
		if l.HostPlayerID != p.PlayerID {
			return httpx.Errf(http.StatusForbidden, "not_host", "Only the host can remove players.")
		}
		if req.Body.PlayerId == p.PlayerID {
			return badRequest("cannot_kick_self", "Leave the session instead.")
		}
		for _, m := range members {
			if m.PlayerID == req.Body.PlayerId {
				slot = int(m.Slot)
			}
		}
		if slot < 0 {
			return httpx.ErrNotFound
		}
		return h.removeMember(ctx, q, l, members, req.Body.PlayerId, "")
	})
	if err != nil {
		return nil, err
	}
	h.tellRelay(ctx, "kick", req.Lobby, map[string]any{"slot": slot})
	return api.KickFromLobby204Response{}, nil
}

// tellRelay asks the relay to kick a member or end a session. Best effort:
// the relay also drops members whose lobby membership is gone on rebind.
func (h *Handlers) tellRelay(ctx context.Context, action, lobbyID string, body map[string]any) {
	if h.cfg.RelayInternalURL == "" {
		return
	}
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.cfg.RelayInternalURL+"/relay/internal/sessions/"+lobbyID+"/"+action, bytes.NewReader(b))
	if err != nil {
		return
	}
	req.Header.Set("X-Guild-Internal", h.cfg.InternalToken)
	req.Header.Set("Content-Type", "application/json")
	c := &http.Client{Timeout: 2 * time.Second}
	res, err := c.Do(req)
	if err != nil {
		h.log.Warn("relay not told", "action", action, "lobby", lobbyID, "error", err.Error())
		return
	}
	res.Body.Close()
}

// --- relay → squire ---

func (h *Handlers) RelayReport(ctx context.Context, req api.RelayReportRequestObject) (api.RelayReportResponseObject, error) {
	for _, r := range req.Body.Reports {
		s := scope.Scope{OrgID: r.OrgId, GameID: r.GameId, EnvID: r.EnvId}
		err := h.q.InsertSessionStat(ctx, dbq.InsertSessionStatParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, LobbyID: r.LobbyId, PlayerID: r.PlayerId,
			RttMs: int32(r.RttMs), LossPct: r.LossPct, BytesIn: r.BytesIn, BytesOut: r.BytesOut, Path: "relayed"})
		if err != nil {
			if db.IsForeignKeyViolation(err) {
				continue // the player was deleted since; drop the sample
			}
			return nil, err
		}
		_ = h.q.SetMemberConnection(ctx, dbq.SetMemberConnectionParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, LobbyID: r.LobbyId, PlayerID: r.PlayerId, Connection: "relayed"})
		h.meter.Add(s, quotas.RelayBytes, r.BytesIn+r.BytesOut)
	}
	return api.RelayReport204Response{}, nil
}

func (h *Handlers) RelayEvent(ctx context.Context, req api.RelayEventRequestObject) (api.RelayEventResponseObject, error) {
	b := req.Body
	s := scope.Scope{OrgID: b.OrgId, GameID: b.GameId, EnvID: b.EnvId}
	ctx = scope.With(ctx, s)
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		l, members, err := h.memberLobby(ctx, q, b.LobbyId, "", true)
		if err != nil {
			return err
		}
		switch b.Type {
		case api.HostChanged:
			return q.SetLobbyHost(ctx, dbq.SetLobbyHostParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: l.ID, HostPlayerID: b.PlayerId})
		case api.MemberLeft, api.MemberTimeout:
			for _, m := range members {
				if m.PlayerID == b.PlayerId {
					return h.removeMember(ctx, q, l, members, b.PlayerId, "everyone_left")
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return api.RelayEvent204Response{}, nil
}

// --- console ---

func (h *Handlers) GetCoopSummary(ctx context.Context, _ api.GetCoopSummaryRequestObject) (api.GetCoopSummaryResponseObject, error) {
	s := currentScope(ctx)
	const window = 10 * time.Minute
	sum, err := h.q.CoopSummary(ctx, dbq.CoopSummaryParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Since: time.Now().Add(-window)})
	if err != nil {
		return nil, err
	}
	count := func(state string) (int64, error) {
		rows, err := h.q.ListLobbies(ctx, dbq.ListLobbiesParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, State: state, Lim: 10000})
		return int64(len(rows)), err
	}
	open, err := count("open")
	if err != nil {
		return nil, err
	}
	inGame, err := count("in_game")
	if err != nil {
		return nil, err
	}
	share := 0.0
	if sum.Samples > 0 {
		share = float64(sum.RelayedSamples) / float64(sum.Samples)
	}
	return api.GetCoopSummary200JSONResponse{WindowMinutes: int(window.Minutes()), Region: h.cfg.RelayRegion, Players: sum.Players, Sessions: sum.Sessions,
		OpenLobbies: open, InGameLobbies: inGame, RttP50Ms: float32(sum.RttP50), RttP95Ms: float32(sum.RttP95), LossPct: float32(sum.LossAvg),
		RelayedShare: float32(share), RelayBytes: sum.RelayBytes, Samples: sum.Samples}, nil
}

func (h *Handlers) ListCoopLobbies(ctx context.Context, req api.ListCoopLobbiesRequestObject) (api.ListCoopLobbiesResponseObject, error) {
	s := currentScope(ctx)
	state := ""
	if req.Params.State != nil {
		state = string(*req.Params.State)
	}
	rows, err := h.q.ListLobbies(ctx, dbq.ListLobbiesParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, State: state, Lim: 200})
	if err != nil {
		return nil, err
	}
	out := make(api.ListCoopLobbies200JSONResponse, 0, len(rows))
	for _, r := range rows {
		row := api.LobbyRow{Id: r.ID, Code: r.Code, State: api.LobbyRowState(r.State), HostPlayerId: r.HostPlayerID, Members: r.Members,
			MaxPlayers: int(r.MaxPlayers), Region: r.Region, CreatedAt: r.CreatedAt, StartedAt: r.StartedAt, ClosedAt: r.ClosedAt}
		if r.CloseReason != "" {
			row.CloseReason = &r.CloseReason
		}
		out = append(out, row)
	}
	return out, nil
}

func (h *Handlers) GetCoopLobby(ctx context.Context, req api.GetCoopLobbyRequestObject) (api.GetCoopLobbyResponseObject, error) {
	s := currentScope(ctx)
	l, _, err := h.memberLobby(ctx, h.q, req.Lobby, "", false)
	if err != nil {
		return nil, err
	}
	view, err := h.lobbyView(ctx, h.q, l, "")
	if err != nil {
		return nil, err
	}
	stats, err := h.q.LobbyStats(ctx, dbq.LobbyStatsParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, LobbyID: l.ID})
	if err != nil {
		return nil, err
	}
	out := api.GetCoopLobby200JSONResponse{Lobby: view, Stats: make([]api.SessionStat, 0, len(stats))}
	for _, st := range stats {
		out.Stats = append(out.Stats, api.SessionStat{PlayerId: st.PlayerID, At: st.At, RttMs: int(st.RttMs), LossPct: st.LossPct,
			BytesIn: st.BytesIn, BytesOut: st.BytesOut, Path: api.SessionStatPath(st.Path)})
	}
	return out, nil
}

func (h *Handlers) KickCoopMember(ctx context.Context, req api.KickCoopMemberRequestObject) (api.KickCoopMemberResponseObject, error) {
	if err := access.Require(ctx, auth.ActPlayerAdmin); err != nil {
		return nil, err
	}
	slot := -1
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		l, members, err := h.memberLobby(ctx, q, req.Lobby, "", true)
		if err != nil {
			return err
		}
		for _, m := range members {
			if m.PlayerID == req.Body.PlayerId {
				slot = int(m.Slot)
			}
		}
		if slot < 0 {
			return httpx.ErrNotFound
		}
		if err := h.removeMember(ctx, q, l, members, req.Body.PlayerId, "everyone_left"); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "coop.kick", Target: l.ID + "/" + req.Body.PlayerId})
	})
	if err != nil {
		return nil, err
	}
	h.tellRelay(ctx, "kick", req.Lobby, map[string]any{"slot": slot})
	return api.KickCoopMember204Response{}, nil
}

func (h *Handlers) EndCoopSession(ctx context.Context, req api.EndCoopSessionRequestObject) (api.EndCoopSessionResponseObject, error) {
	if err := access.Require(ctx, auth.ActPlayerAdmin); err != nil {
		return nil, err
	}
	s := currentScope(ctx)
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		l, members, err := h.memberLobby(ctx, q, req.Lobby, "", true)
		if err != nil {
			return err
		}
		if !strings.EqualFold(strings.TrimSpace(req.Body.Confirm), l.Code) {
			return unprocessable("confirmation_mismatch", "Type the session's join code to confirm.")
		}
		for _, m := range members {
			if _, err := q.LeaveLobby(ctx, dbq.LeaveLobbyParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, LobbyID: l.ID, PlayerID: m.PlayerID}); err != nil {
				return err
			}
		}
		if err := q.SetLobbyState(ctx, dbq.SetLobbyStateParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, ID: l.ID, State: "closed", CloseReason: "ended_in_console"}); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "coop.end", Target: l.ID})
	})
	if err != nil {
		return nil, err
	}
	h.tellRelay(ctx, "end", req.Lobby, map[string]any{})
	return api.EndCoopSession204Response{}, nil
}

// GetJwks serves the public signing keys.
func (h *Handlers) GetJwks(ctx context.Context, _ api.GetJwksRequestObject) (api.GetJwksResponseObject, error) {
	keys, err := h.tokens.JWKS(ctx)
	if err != nil {
		return nil, err
	}
	out := api.GetJwks200JSONResponse{}
	for _, k := range keys {
		use, alg := k.Use, k.Alg
		out.Keys = append(out.Keys, struct {
			Alg *string `json:"alg,omitempty"`
			Crv string  `json:"crv"`
			Kid string  `json:"kid"`
			Kty string  `json:"kty"`
			Use *string `json:"use,omitempty"`
			X   string  `json:"x"`
		}{Alg: &alg, Crv: k.Crv, Kid: k.Kid, Kty: k.Kty, Use: &use, X: k.X})
	}
	return out, nil
}
