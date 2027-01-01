package platform

import (
	"context"
	"crypto/subtle"
	"net/http"
	"time"

	"github.com/factoriato/guild-server/internal/access"
	"github.com/factoriato/guild-server/internal/audit"
	"github.com/factoriato/guild-server/internal/auth"
	"github.com/factoriato/guild-server/internal/db"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/httpx"
	"github.com/factoriato/guild-server/internal/ids"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/factoriato/guild-server/services/squire/internal/api"
)

func (h *Handlers) GetSetup(ctx context.Context, _ api.GetSetupRequestObject) (api.GetSetupResponseObject, error) {
	needed, err := h.setupNeeded(ctx)
	if err != nil {
		return nil, err
	}
	return api.GetSetup200JSONResponse{Needed: needed, TokenRequired: needed && !h.cfg.DevMode}, nil
}

func (h *Handlers) RunSetup(ctx context.Context, req api.RunSetupRequestObject) (api.RunSetupResponseObject, error) {
	b := req.Body
	// One setup at a time in this process; the users count check inside the
	// transaction covers replicas.
	h.setupMu.Lock()
	defer h.setupMu.Unlock()
	if !h.cfg.DevMode {
		if b.SetupToken == nil || h.cfg.SetupToken == "" ||
			subtle.ConstantTimeCompare([]byte(*b.SetupToken), []byte(h.cfg.SetupToken)) != 1 {
			return nil, httpx.Errf(http.StatusForbidden, "setup_token_invalid", "Enter the setup token printed in the Squire server log.")
		}
	}
	name, ok := cleanName(b.Name, 64)
	orgName, ok2 := cleanName(b.OrgName, 64)
	email := normalizeEmail(string(b.Email))
	if !ok || !ok2 || !validEmail(email) {
		return nil, badRequest("invalid_input", "Name, organization name and a valid email are required.")
	}
	hash, err := auth.HashPassword(b.Password)
	if err != nil {
		return nil, badRequest("weak_password", err.Error())
	}
	userID := ids.New("usr")
	orgID := ids.New("org")
	err = db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		n, err := q.CountUsers(ctx)
		if err != nil {
			return err
		}
		if n > 0 {
			return conflict("setup_done", "Setup is already complete. Sign in instead.")
		}
		if _, err := q.CreateUser(ctx, dbq.CreateUserParams{ID: userID, Email: email, Name: name, PasswordHash: hash}); err != nil {
			return err
		}
		if _, err := q.CreateOrg(ctx, dbq.CreateOrgParams{ID: orgID, Name: orgName}); err != nil {
			return err
		}
		if err := q.AddMember(ctx, dbq.AddMemberParams{OrgID: orgID, UserID: userID, Role: string(auth.Owner)}); err != nil {
			return err
		}
		actx := scope.WithPrincipal(ctx, scope.Principal{Kind: scope.KindUser, UserID: userID, Name: name})
		return audit.Record(actx, q, audit.Entry{Action: "org.create", Target: orgID, After: map[string]string{"name": orgName}, Scope: &scope.Scope{OrgID: orgID}})
	})
	if err != nil {
		return nil, err
	}
	if err := h.access.StartSession(ctx, httpRequest(ctx), userID); err != nil {
		return nil, err
	}
	me, err := h.me(ctx, userID)
	if err != nil {
		return nil, err
	}
	h.log.Info("first-run setup complete", "org", orgID)
	return api.RunSetup201JSONResponse(me), nil
}

func (h *Handlers) SignUp(ctx context.Context, req api.SignUpRequestObject) (api.SignUpResponseObject, error) {
	b := req.Body
	email := normalizeEmail(string(b.Email))
	name, ok := cleanName(b.Name, 64)
	if !ok || !validEmail(email) {
		return nil, badRequest("invalid_input", "A name and a valid email are required.")
	}
	var invite *dbq.GetInviteByTokenRow
	if b.InviteToken != nil && *b.InviteToken != "" {
		inv, err := h.q.GetInviteByToken(ctx, auth.HashToken(*b.InviteToken))
		if err != nil || inviteStatus(inv.AcceptedAt, inv.RevokedAt, inv.ExpiresAt) != "pending" {
			return nil, httpx.Errf(http.StatusGone, "invite_invalid", "This invite expired or was revoked. Ask for a new one.")
		}
		if normalizeEmail(inv.Email) != email {
			return nil, badRequest("invite_email_mismatch", "Sign up with the email address the invite was sent to.")
		}
		invite = &inv
	} else if !h.cfg.OpenSignup {
		if needed, _ := h.setupNeeded(ctx); needed {
			return nil, conflict("setup_needed", "Finish first-run setup to create the owner account.")
		}
		return nil, httpx.Errf(http.StatusForbidden, "invite_required", "Accounts on this server are created by invite. Ask an organization Admin to invite you.")
	}
	hash, err := auth.HashPassword(b.Password)
	if err != nil {
		return nil, badRequest("weak_password", err.Error())
	}
	userID := ids.New("usr")
	err = db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		if _, err := q.CreateUser(ctx, dbq.CreateUserParams{ID: userID, Email: email, Name: name, PasswordHash: hash}); err != nil {
			if db.IsUniqueViolation(err) {
				return conflict("email_taken", "An account with this email already exists. Sign in instead.")
			}
			return err
		}
		if invite != nil {
			return h.joinWithInvite(ctx, q, *invite, userID, name)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := h.access.StartSession(ctx, httpRequest(ctx), userID); err != nil {
		return nil, err
	}
	me, err := h.me(ctx, userID)
	if err != nil {
		return nil, err
	}
	return api.SignUp201JSONResponse(me), nil
}

func (h *Handlers) joinWithInvite(ctx context.Context, q *dbq.Queries, inv dbq.GetInviteByTokenRow, userID, name string) error {
	n, err := q.AcceptInvite(ctx, dbq.AcceptInviteParams{OrgID: inv.OrgID, ID: inv.ID})
	if err != nil {
		return err
	}
	if n == 0 {
		return httpx.Errf(http.StatusGone, "invite_invalid", "This invite expired or was revoked. Ask for a new one.")
	}
	if err := q.AddMember(ctx, dbq.AddMemberParams{OrgID: inv.OrgID, UserID: userID, Role: inv.Role}); err != nil {
		if db.IsUniqueViolation(err) {
			return conflict("already_member", "You're already a member of this organization.")
		}
		return err
	}
	actx := scope.WithPrincipal(ctx, scope.Principal{Kind: scope.KindUser, UserID: userID, Name: name})
	return audit.Record(actx, q, audit.Entry{Action: "member.join", Target: userID,
		After: map[string]string{"role": inv.Role, "invite": inv.ID}, Scope: &scope.Scope{OrgID: inv.OrgID}})
}

func (h *Handlers) SignIn(ctx context.Context, req api.SignInRequestObject) (api.SignInResponseObject, error) {
	r := httpRequest(ctx)
	email := normalizeEmail(req.Body.Email)
	if !h.signinIP.Allow(access.ClientIP(r)) || !h.signinEmail.Allow(email) {
		return nil, httpx.Errf(http.StatusTooManyRequests, "too_many_attempts", "Too many sign-in attempts. Wait a minute and try again.")
	}
	u, err := h.q.GetUserByEmail(ctx, email)
	if db.IsNoRows(err) {
		auth.BurnPasswordTime(req.Body.Password)
		return nil, httpx.Errf(http.StatusUnauthorized, "invalid_credentials", "Wrong email or password.")
	}
	if err != nil {
		return nil, err
	}
	if ok, err := auth.VerifyPassword(u.PasswordHash, req.Body.Password); err != nil || !ok {
		return nil, httpx.Errf(http.StatusUnauthorized, "invalid_credentials", "Wrong email or password.")
	}
	if err := h.access.StartSession(ctx, r, u.ID); err != nil {
		return nil, err
	}
	me, err := h.me(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	return api.SignIn200JSONResponse(me), nil
}

func (h *Handlers) SignOut(ctx context.Context, _ api.SignOutRequestObject) (api.SignOutResponseObject, error) {
	if err := h.access.EndSession(ctx, httpRequest(ctx)); err != nil {
		return nil, err
	}
	return api.SignOut204Response{}, nil
}

func (h *Handlers) GetMe(ctx context.Context, _ api.GetMeRequestObject) (api.GetMeResponseObject, error) {
	me, err := h.me(ctx, principal(ctx).UserID)
	if err != nil {
		return nil, err
	}
	return api.GetMe200JSONResponse(me), nil
}

func (h *Handlers) PreviewInvite(ctx context.Context, req api.PreviewInviteRequestObject) (api.PreviewInviteResponseObject, error) {
	inv, err := h.q.GetInviteByToken(ctx, auth.HashToken(req.Token))
	if db.IsNoRows(err) {
		return nil, httpx.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return api.PreviewInvite200JSONResponse{
		OrgName: inv.OrgName, Email: inv.Email, Role: api.Role(inv.Role), ExpiresAt: inv.ExpiresAt,
		Status: api.InvitePreviewStatus(inviteStatus(inv.AcceptedAt, inv.RevokedAt, inv.ExpiresAt)),
	}, nil
}

func (h *Handlers) AcceptInvite(ctx context.Context, req api.AcceptInviteRequestObject) (api.AcceptInviteResponseObject, error) {
	p := principal(ctx)
	inv, err := h.q.GetInviteByToken(ctx, auth.HashToken(req.Token))
	if db.IsNoRows(err) {
		return nil, httpx.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if normalizeEmail(inv.Email) != normalizeEmail(p.Email) {
		return nil, httpx.Errf(http.StatusForbidden, "invite_email_mismatch", "This invite is for %s. Sign in with that account.", inv.Email)
	}
	if err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error { return h.joinWithInvite(ctx, q, inv, p.UserID, p.Name) }); err != nil {
		return nil, err
	}
	me, err := h.me(ctx, p.UserID)
	if err != nil {
		return nil, err
	}
	return api.AcceptInvite200JSONResponse(me), nil
}

func inviteStatus(accepted, revoked *time.Time, expires time.Time) string {
	switch {
	case accepted != nil:
		return "accepted"
	case revoked != nil:
		return "revoked"
	case time.Now().After(expires):
		return "expired"
	}
	return "pending"
}
