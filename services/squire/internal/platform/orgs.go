package platform

import (
	"context"
	"fmt"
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

const inviteTTL = 7 * 24 * time.Hour

func (h *Handlers) ListOrgs(ctx context.Context, _ api.ListOrgsRequestObject) (api.ListOrgsResponseObject, error) {
	rows, err := h.q.ListMyOrgs(ctx, principal(ctx).UserID)
	if err != nil {
		return nil, err
	}
	out := make(api.ListOrgs200JSONResponse, 0, len(rows))
	for _, o := range rows {
		out = append(out, api.OrgSummary{Id: o.ID, Name: o.Name, Role: api.Role(o.Role)})
	}
	return out, nil
}

func (h *Handlers) CreateOrg(ctx context.Context, req api.CreateOrgRequestObject) (api.CreateOrgResponseObject, error) {
	name, ok := cleanName(req.Body.Name, 64)
	if !ok {
		return nil, badRequest("invalid_name", "Organization name must be 1–64 characters.")
	}
	p := principal(ctx)
	orgID := ids.New("org")
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		if _, err := q.CreateOrg(ctx, dbq.CreateOrgParams{ID: orgID, Name: name}); err != nil {
			return err
		}
		if err := q.AddMember(ctx, dbq.AddMemberParams{OrgID: orgID, UserID: p.UserID, Role: string(auth.Owner)}); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "org.create", Target: orgID, After: map[string]string{"name": name}, Scope: &scope.Scope{OrgID: orgID}})
	})
	if err != nil {
		return nil, err
	}
	return api.CreateOrg201JSONResponse{Id: orgID, Name: name, Role: api.RoleOwner}, nil
}

func (h *Handlers) GetOrg(ctx context.Context, _ api.GetOrgRequestObject) (api.GetOrgResponseObject, error) {
	s := currentScope(ctx)
	o, err := h.q.GetOrg(ctx, s.OrgID)
	if err != nil {
		return nil, err
	}
	return api.GetOrg200JSONResponse{Id: o.ID, Name: o.Name, Role: api.Role(principal(ctx).Role), CreatedAt: o.CreatedAt, Plan: api.SelfHosted}, nil
}

func (h *Handlers) UpdateOrg(ctx context.Context, req api.UpdateOrgRequestObject) (api.UpdateOrgResponseObject, error) {
	if err := access.Require(ctx, auth.ActManageGame); err != nil {
		return nil, err
	}
	name, ok := cleanName(req.Body.Name, 64)
	if !ok {
		return nil, badRequest("invalid_name", "Organization name must be 1–64 characters.")
	}
	s := currentScope(ctx)
	var out dbq.CoreOrg
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		before, err := q.GetOrg(ctx, s.OrgID)
		if err != nil {
			return err
		}
		if err := q.UpdateOrgName(ctx, dbq.UpdateOrgNameParams{OrgID: s.OrgID, Name: name}); err != nil {
			return err
		}
		out = before
		out.Name = name
		return audit.Record(ctx, q, audit.Entry{Action: "org.rename", Target: s.OrgID, Before: map[string]string{"name": before.Name}, After: map[string]string{"name": name}})
	})
	if err != nil {
		return nil, err
	}
	return api.UpdateOrg200JSONResponse{Id: out.ID, Name: out.Name, Role: api.Role(principal(ctx).Role), CreatedAt: out.CreatedAt, Plan: api.SelfHosted}, nil
}

func (h *Handlers) GetPermissions(ctx context.Context, _ api.GetPermissionsRequestObject) (api.GetPermissionsResponseObject, error) {
	role := principal(ctx).Role
	out := api.GetPermissions200JSONResponse{Role: api.Role(role), Actions: make([]api.PermissionRow, 0, len(auth.AllActions))}
	for _, a := range auth.AllActions {
		out.Actions = append(out.Actions, api.PermissionRow{
			Action:      string(a),
			Development: auth.Can(role, a, auth.Development),
			Production:  auth.Can(role, a, auth.Production),
		})
	}
	return out, nil
}

func (h *Handlers) ListMembers(ctx context.Context, _ api.ListMembersRequestObject) (api.ListMembersResponseObject, error) {
	rows, err := h.q.ListMembers(ctx, currentScope(ctx).OrgID)
	if err != nil {
		return nil, err
	}
	out := make(api.ListMembers200JSONResponse, 0, len(rows))
	for _, m := range rows {
		out = append(out, api.Member{UserId: m.UserID, Email: m.Email, Name: m.Name, Role: api.Role(m.Role), JoinedAt: m.CreatedAt, LastActiveAt: m.LastActiveAt})
	}
	return out, nil
}

func (h *Handlers) UpdateMember(ctx context.Context, req api.UpdateMemberRequestObject) (api.UpdateMemberResponseObject, error) {
	s, p := currentScope(ctx), principal(ctx)
	target := auth.Role(req.Body.Role)
	var out api.Member
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		m, err := q.GetMembership(ctx, dbq.GetMembershipParams{OrgID: s.OrgID, UserID: req.User})
		if db.IsNoRows(err) {
			return httpx.ErrNotFound
		}
		if err != nil {
			return err
		}
		if !auth.CanAssign(p.Role, auth.Role(m.Role), target) {
			return httpx.ErrForbidden
		}
		if _, err := q.UpdateMemberRole(ctx, dbq.UpdateMemberRoleParams{OrgID: s.OrgID, UserID: req.User, Role: string(target)}); err != nil {
			return err
		}
		u, err := q.GetUser(ctx, req.User)
		if err != nil {
			return err
		}
		out = api.Member{UserId: u.ID, Email: u.Email, Name: u.Name, Role: api.Role(target), JoinedAt: m.CreatedAt, LastActiveAt: u.LastActiveAt}
		return audit.Record(ctx, q, audit.Entry{Action: "member.role_change", Target: req.User,
			Before: map[string]string{"role": m.Role}, After: map[string]string{"role": string(target)}})
	})
	if err != nil {
		return nil, err
	}
	return api.UpdateMember200JSONResponse(out), nil
}

func (h *Handlers) RemoveMember(ctx context.Context, req api.RemoveMemberRequestObject) (api.RemoveMemberResponseObject, error) {
	s, p := currentScope(ctx), principal(ctx)
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		m, err := q.GetMembership(ctx, dbq.GetMembershipParams{OrgID: s.OrgID, UserID: req.User})
		if db.IsNoRows(err) {
			return httpx.ErrNotFound
		}
		if err != nil {
			return err
		}
		leaving := req.User == p.UserID
		if auth.Role(m.Role) == auth.Owner {
			return httpx.Errf(http.StatusForbidden, "owner_cannot_leave", "Transfer ownership before removing the Owner.")
		}
		if !leaving && !auth.CanAssign(p.Role, auth.Role(m.Role), auth.Viewer) {
			return httpx.ErrForbidden
		}
		if _, err := q.RemoveMember(ctx, dbq.RemoveMemberParams{OrgID: s.OrgID, UserID: req.User}); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "member.remove", Target: req.User, Before: map[string]string{"role": m.Role}})
	})
	if err != nil {
		return nil, err
	}
	return api.RemoveMember204Response{}, nil
}

func (h *Handlers) ListInvites(ctx context.Context, _ api.ListInvitesRequestObject) (api.ListInvitesResponseObject, error) {
	rows, err := h.q.ListInvites(ctx, currentScope(ctx).OrgID)
	if err != nil {
		return nil, err
	}
	out := make(api.ListInvites200JSONResponse, 0, len(rows))
	for _, i := range rows {
		out = append(out, api.Invite{Id: i.ID, Email: i.Email, Role: api.Role(i.Role), InvitedBy: i.InvitedByName, CreatedAt: i.CreatedAt, ExpiresAt: i.ExpiresAt})
	}
	return out, nil
}

func (h *Handlers) CreateInvite(ctx context.Context, req api.CreateInviteRequestObject) (api.CreateInviteResponseObject, error) {
	if err := access.Require(ctx, auth.ActManageMembers); err != nil {
		return nil, err
	}
	s, p := currentScope(ctx), principal(ctx)
	email := normalizeEmail(string(req.Body.Email))
	role := auth.Role(req.Body.Role)
	if !validEmail(email) || !auth.CanAssign(p.Role, auth.Viewer, role) {
		return nil, badRequest("invalid_input", "A valid email and a role (Admin, Developer or Viewer) are required.")
	}
	token := ids.Token(32)
	var inv dbq.CoreInvite
	var orgName string
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		o, err := q.GetOrg(ctx, s.OrgID)
		if err != nil {
			return err
		}
		orgName = o.Name
		if existing, err := q.GetUserByEmail(ctx, email); err == nil {
			if _, err := q.GetMembership(ctx, dbq.GetMembershipParams{OrgID: s.OrgID, UserID: existing.ID}); err == nil {
				return conflict("already_member", "This person is already a member.")
			}
		}
		inv, err = q.CreateInvite(ctx, dbq.CreateInviteParams{
			ID: ids.New("inv"), OrgID: s.OrgID, Email: email, Role: string(role),
			TokenHash: auth.HashToken(token), InvitedBy: p.UserID, ExpiresAt: time.Now().Add(inviteTTL),
		})
		if err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{Action: "invite.create", Target: inv.ID, After: map[string]string{"email": email, "role": string(role)}})
	})
	if err != nil {
		return nil, err
	}
	link := h.cfg.PublicURL + "/invite/" + token
	body := fmt.Sprintf("%s invited you to %s on Guild as %s.\n\nAccept: %s\n\nThe invite expires in 7 days.", p.Name, orgName, role, link)
	if err := h.mailer.Send(email, "You're invited to "+orgName+" on Guild", body); err != nil {
		h.log.Warn("invite email not sent", "error", err.Error())
	}
	return api.CreateInvite201JSONResponse{Id: inv.ID, Email: inv.Email, Role: api.Role(inv.Role), InvitedBy: p.Name,
		CreatedAt: inv.CreatedAt, ExpiresAt: inv.ExpiresAt, Link: link}, nil
}

func (h *Handlers) RevokeInvite(ctx context.Context, req api.RevokeInviteRequestObject) (api.RevokeInviteResponseObject, error) {
	if err := access.Require(ctx, auth.ActManageMembers); err != nil {
		return nil, err
	}
	s := currentScope(ctx)
	err := db.Tx(ctx, h.pool, func(q *dbq.Queries) error {
		n, err := q.RevokeInvite(ctx, dbq.RevokeInviteParams{OrgID: s.OrgID, ID: req.Invite})
		if err != nil {
			return err
		}
		if n == 0 {
			return httpx.ErrNotFound
		}
		return audit.Record(ctx, q, audit.Entry{Action: "invite.revoke", Target: req.Invite})
	})
	if err != nil {
		return nil, err
	}
	return api.RevokeInvite204Response{}, nil
}
