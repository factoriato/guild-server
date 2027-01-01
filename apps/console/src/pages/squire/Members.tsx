import { Fragment, useState } from "react";
import { useParams } from "@tanstack/react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Copy } from "lucide-react";
import { squire, unwrap } from "../../api/client";
import { deniedReason, useMe, usePermissions } from "../../lib/scope";
import { ago, utc } from "../../lib/format";
import { ConfirmDialog, Dialog, ErrorState, Q, errText, toast } from "../../components/ui";

const roleHelp: Record<string, string> = {
  owner: "Everything, including deleting the org. One per org.",
  admin: "Members, modules, Production publishes and keys.",
  developer: "Full Development access. Production is read-only except config drafts. Can't publish to Production or create server keys.",
  viewer: "Read-only dashboards and players. No player data export.",
};

export function Members() {
  const { org } = useParams({ strict: false }) as { org: string };
  const qc = useQueryClient();
  const me = useMe();
  const perms = usePermissions(org);
  const orgQ = useQuery({ queryKey: ["org", org], queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}", { params: { path: { org } } })) });
  const members = useQuery({ queryKey: ["members", org], queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/members", { params: { path: { org } } })) });
  const invites = useQuery({ queryKey: ["invites", org], queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/invites", { params: { path: { org } } })) });
  const [inviting, setInviting] = useState(false);
  const [email, setEmail] = useState("");
  const [role, setRole] = useState<"admin" | "developer" | "viewer">("developer");
  const [link, setLink] = useState<string>();
  const [remove, setRemove] = useState<{ id: string; name: string }>();
  const [err, setErr] = useState<unknown>();
  const can = perms.can("manage_members", "");
  const refresh = () => Promise.all([qc.invalidateQueries({ queryKey: ["members", org] }), qc.invalidateQueries({ queryKey: ["invites", org] })]);
  return (
    <>
      <div className="page-head">
        <div><h1>Members</h1><p>People in {orgQ.data?.name}. Roles apply to every game in the organization. Plan: self-hosted (no billing in v1).</p></div>
        <button className="btn btn-primary" disabled={!can} title={can ? undefined : deniedReason(perms.role)} onClick={() => { setErr(undefined); setEmail(""); setInviting(true); }}>Invite member</button>
      </div>
      <div className="card">
        <Q q={members}>{(ms) => (
          <div className="table-wrap"><table className="table">
            <thead><tr><th>Member</th><th>Role</th><th className="col-opt">Last active</th><th /></tr></thead>
            <tbody>{ms.map((m) => {
              const self = m.user_id === me.data?.user.id;
              return (
                <tr key={m.user_id}>
                  <td><b>{m.name}</b>{self && " (you)"}<div className="subtle">{m.email}</div></td>
                  <td>{m.role === "owner" || !can ? <span style={{ textTransform: "capitalize" }}>{m.role}</span> : (
                    <select className="input" aria-label={`Role of ${m.name}`} value={m.role} onChange={async (e) => {
                      try {
                        await unwrap(squire.PATCH("/squire/api/orgs/{org}/members/{user}", { params: { path: { org, user: m.user_id } }, body: { role: e.target.value as "admin" | "developer" | "viewer" } }));
                        toast("Role changed"); await refresh();
                      } catch (er) { toast(errText(er), true); }
                    }}>
                      <option value="admin">Admin</option><option value="developer">Developer</option><option value="viewer">Viewer</option>
                    </select>
                  )}</td>
                  <td className="col-opt">{ago(m.last_active_at)}</td>
                  <td className="right">{m.role !== "owner" && (can || self) && <button className="btn btn-sm btn-danger" onClick={() => setRemove({ id: m.user_id, name: m.name })}>{self ? "Leave" : "Remove"}</button>}</td>
                </tr>
              );
            })}</tbody>
          </table></div>
        )}</Q>
      </div>
      <div className="card" style={{ marginTop: 16 }}>
        <div className="card-head"><h2>Pending invites</h2></div>
        <Q q={invites} empty={(d) => d.length === 0 && <div className="card-body subtle">No pending invites.</div>}>{(inv) => (
          <div className="table-wrap"><table className="table">
            <thead><tr><th>Email</th><th>Role</th><th>Invited by</th><th>Expires</th><th /></tr></thead>
            <tbody>{inv.map((i) => (
              <tr key={i.id}><td>{i.email}</td><td style={{ textTransform: "capitalize" }}>{i.role}</td><td>{i.invited_by}</td><td>{utc(i.expires_at)}</td>
                <td className="right">{can && <button className="btn btn-sm" onClick={async () => {
                  try { await unwrap(squire.DELETE("/squire/api/orgs/{org}/invites/{invite}", { params: { path: { org, invite: i.id } } })); await refresh(); } catch (e) { toast(errText(e), true); }
                }}>Revoke</button>}</td></tr>
            ))}</tbody>
          </table></div>
        )}</Q>
      </div>
      <div className="card" style={{ marginTop: 16 }}><div className="card-head"><h2>Roles</h2></div><div className="card-body">
        <dl className="kv">{Object.entries(roleHelp).map(([r, h]) => <Fragment key={r}><dt style={{ textTransform: "capitalize" }}>{r}</dt><dd>{h}</dd></Fragment>)}</dl>
      </div></div>

      <Dialog open={inviting} onClose={() => setInviting(false)} title={`Invite a member to ${orgQ.data?.name ?? ""}`}
        footer={<><button className="btn" onClick={() => setInviting(false)}>Cancel</button><button className="btn btn-primary" disabled={!email} onClick={async () => {
          try {
            const inv = await unwrap(squire.POST("/squire/api/orgs/{org}/invites", { params: { path: { org } }, body: { email, role } }));
            setInviting(false); setLink(inv.link); await refresh();
          } catch (e) { setErr(e); }
        }}>Send invite</button></>}>
        <div className="stack">
          <label className="field"><span>Email</span><input className="input" type="email" value={email} onChange={(e) => setEmail(e.target.value)} /></label>
          <label className="field"><span>Role</span><select className="input" value={role} onChange={(e) => setRole(e.target.value as typeof role)}>
            <option value="viewer">Viewer</option><option value="developer">Developer</option><option value="admin">Admin</option></select>
            <span className="hint">{roleHelp[role]} The invite expires in 7 days.</span></label>
          {err ? <ErrorState error={err} /> : null}
        </div>
      </Dialog>
      <Dialog open={!!link} onClose={() => setLink(undefined)} title="Invite created" footer={<button className="btn btn-primary" onClick={() => setLink(undefined)}>Done</button>}>
        <div className="stack">
          <p>The email went to the server's configured mailbox. You can also share this link (shown once):</p>
          <pre tabIndex={0} className="code-block mono wrap-anywhere" style={{ whiteSpace: "pre-wrap" }}>{link}</pre>
          <button className="btn btn-sm" onClick={() => navigator.clipboard?.writeText(link!).then(() => toast("Copied"))}><Copy size={14} aria-hidden />Copy link</button>
        </div>
      </Dialog>
      <ConfirmDialog open={!!remove} onClose={() => setRemove(undefined)} title={`Remove ${remove?.name}?`} scope={orgQ.data?.name ?? ""}
        consequence="They lose access to every game in this organization immediately. Their past actions stay in the audit log." confirmText="Remove member"
        onConfirm={async () => {
          try { await unwrap(squire.DELETE("/squire/api/orgs/{org}/members/{user}", { params: { path: { org, user: remove!.id } } })); setRemove(undefined); await refresh(); }
          catch (e) { toast(errText(e), true); }
        }} />
    </>
  );
}
