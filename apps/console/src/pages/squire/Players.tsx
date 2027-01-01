import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Download, Search } from "lucide-react";
import { lantern, squire, unwrap } from "../../api/client";
import { deniedReason, envPath, usePermissions, useScope } from "../../lib/scope";
import { ago, bytes, num, utc } from "../../lib/format";
import { ConfirmDialog, Dialog, Drawer, Empty, ErrorState, Loading, Q, errText, toast } from "../../components/ui";

export function Players() {
  const s = useScope();
  const p = envPath(s);
  const perms = usePermissions(s.org);
  const [query, setQuery] = useState("");
  const [submitted, setSubmitted] = useState("");
  const [pages, setPages] = useState<(string | undefined)[]>([undefined]);
  const before = pages[pages.length - 1];
  const list = useQuery({ queryKey: ["players", s.envId, submitted, before], enabled: s.ready,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/players", { params: { path: p, query: { q: submitted || undefined, before, limit: 50 } } })) });
  const [open, setOpen] = useState<string>();
  if (!s.ready) return <Loading />;
  return (
    <>
      <div className="page-head"><div><h1>Players</h1><p>{list.data ? `${num(list.data.total)} players` : "…"} in {s.envKind === "production" ? "Production" : "Development"}. Player IDs are pseudonymous.</p></div></div>
      <div className="card">
        <form className="toolbar" onSubmit={(e) => { e.preventDefault(); setSubmitted(query.trim()); setPages([undefined]); }}>
          <Search size={16} aria-hidden />
          <input className="input" aria-label="Search players by ID, custom ID or name" placeholder="p_8f3a21c4, steam:…, or a display name" value={query} onChange={(e) => setQuery(e.target.value)} style={{ maxWidth: 360 }} />
          <button className="btn btn-sm">Search</button>
        </form>
        <Q q={list} empty={(d) => d.players.length === 0 && (
          <Empty title={submitted ? "No player matches" : "No players yet"}>{submitted ? "Try the full player ID." : "Players appear when a game build signs in with the SDK."}</Empty>
        )}>{(d) => (
          <>
            <div className="table-wrap"><table className="table">
              <thead><tr><th>Player</th><th>Name</th><th className="col-opt">Platform</th><th className="col-opt">Version</th><th>Last seen</th><th className="right">Storage</th><th>Status</th></tr></thead>
              <tbody>{d.players.map((pl) => (
                <tr key={pl.id}>
                  <td><button className="btn-ghost mono" style={{ background: "none", border: 0, cursor: "pointer", padding: 0, textDecoration: "underline" }} onClick={() => setOpen(pl.id)}>{pl.id}</button></td>
                  <td>{pl.display_name || <span className="subtle">—</span>}{pl.anonymous && <span className="tag" style={{ marginLeft: 6 }}>anonymous</span>}</td>
                  <td className="col-opt">{pl.platform ?? "—"}</td>
                  <td className="col-opt">{pl.app_version ?? "—"}</td>
                  <td>{ago(pl.last_seen_at)}</td>
                  <td className="right num">{bytes(pl.storage_bytes)}</td>
                  <td>{pl.banned ? <span className="badge b-err">Banned</span> : <span className="badge b-ok">Active</span>}</td>
                </tr>
              ))}</tbody>
            </table></div>
            <div className="pagination row between" style={{ padding: "10px 16px" }}>
              <button className="btn btn-sm" disabled={pages.length === 1} onClick={() => setPages(pages.slice(0, -1))}>Newer</button>
              <button className="btn btn-sm" disabled={!d.next_before} onClick={() => setPages([...pages, d.next_before])}>Older</button>
            </div>
          </>
        )}</Q>
      </div>
      <GlobalStorage canEdit={perms.can("edit_data", s.envKind)} role={perms.role} />
      {open && <PlayerDrawer id={open} onClose={() => setOpen(undefined)} perms={perms} />}
    </>
  );
}

function PlayerDrawer({ id, onClose, perms }: { id: string; onClose: () => void; perms: ReturnType<typeof usePermissions> }) {
  const s = useScope();
  const p = { ...envPath(s), player: id };
  const qc = useQueryClient();
  const detail = useQuery({ queryKey: ["player", s.envId, id], queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/players/{player}", { params: { path: p } })) });
  const events = useQuery({ queryKey: ["player-events", s.envId, id], queryFn: () => unwrap(lantern.GET("/lantern/api/orgs/{org}/games/{game}/envs/{env}/players/{player}/events", { params: { path: p, query: { limit: 20 } } })) });
  const [viewKey, setViewKey] = useState<string>();
  const value = useQuery({ queryKey: ["player-key", s.envId, id, viewKey], enabled: !!viewKey,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/players/{player}/storage/{key}", { params: { path: { ...p, key: viewKey! } } })) });
  const [confirm, setConfirm] = useState<"delete" | "reset" | "ban">();
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<unknown>();
  const admin = perms.can("player_admin", s.envKind);
  const scope = `${id} on ${s.game?.name} · ${s.envKind === "production" ? "Production" : "Development"}`;
  const refresh = () => Promise.all([qc.invalidateQueries({ queryKey: ["player", s.envId, id] }), qc.invalidateQueries({ queryKey: ["players", s.envId] })]);
  const run = async (fn: () => Promise<unknown>, done: string) => {
    setBusy(true);
    setErr(undefined);
    try {
      await fn();
      toast(done);
      setConfirm(undefined);
      await refresh();
    } catch (e) {
      setErr(e);
    } finally {
      setBusy(false);
    }
  };
  const exportJSON = async () => {
    try {
      const data = await unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/players/{player}/export", { params: { path: p } }));
      const a = document.createElement("a");
      a.href = URL.createObjectURL(new Blob([JSON.stringify(data, null, 2)], { type: "application/json" }));
      a.download = `${id}.json`;
      a.click();
    } catch (e) {
      toast(errText(e), true);
    }
  };
  return (
    <Drawer open onClose={onClose} title={<span className="mono">{id}</span>}>
      <Q q={detail}>{(d) => (
        <div className="stack">
          <dl className="kv">
            <dt>Name</dt><dd>{d.player.display_name || "—"}</dd>
            <dt>Custom ID</dt><dd className="mono">{d.player.custom_id ?? "—"}</dd>
            <dt>Created</dt><dd>{utc(d.player.created_at)}</dd>
            <dt>Last seen</dt><dd>{ago(d.player.last_seen_at)}</dd>
            <dt>Platform</dt><dd>{d.player.platform ?? "—"} {d.player.app_version ?? ""}</dd>
            <dt>Storage</dt><dd>{bytes(d.player.storage_bytes)} of 1 MB</dd>
            <dt>Status</dt><dd>{d.player.banned ? <span className="badge b-err">Banned · {d.player.ban_reason}</span> : <span className="badge b-ok">Active</span>}</dd>
          </dl>
          <div className="row" style={{ flexWrap: "wrap" }}>
            {d.player.banned
              ? <button className="btn btn-sm" disabled={!admin} title={admin ? undefined : deniedReason(perms.role)} onClick={() => run(() => unwrap(squire.POST("/squire/api/orgs/{org}/games/{game}/envs/{env}/players/{player}/unban", { params: { path: p } })), "Ban lifted")}>Lift ban</button>
              : <button className="btn btn-sm" disabled={!admin} title={admin ? undefined : deniedReason(perms.role)} onClick={() => setConfirm("ban")}>Ban</button>}
            <button className="btn btn-sm" disabled={!admin} title={admin ? undefined : deniedReason(perms.role)} onClick={() => setConfirm("reset")}>Reset data</button>
            <button className="btn btn-sm btn-danger" disabled={!admin} title={admin ? undefined : deniedReason(perms.role)} onClick={() => setConfirm("delete")}>Delete player</button>
            <button className="btn btn-sm" disabled={!perms.can("export_players", s.envKind)} onClick={exportJSON}><Download size={14} aria-hidden />Export</button>
          </div>
          <h3>Storage keys</h3>
          {d.storage.length === 0 ? <p className="subtle">No saved data.</p> : (
            <ul className="list">{d.storage.map((k) => (
              <li key={k.key} className="row between">
                <button style={{ background: "none", border: 0, cursor: "pointer", padding: 0, textDecoration: "underline" }} className="mono" onClick={() => setViewKey(k.key)}>{k.key}</button>
                <span className="subtle">{bytes(k.size_bytes)} · v{k.version} · {ago(k.updated_at)}</span>
              </li>
            ))}</ul>
          )}
          {viewKey && <Q q={value}>{(v) => <pre tabIndex={0} className="code-block" style={{ maxHeight: 240, overflow: "auto", whiteSpace: "pre-wrap" }}>{JSON.stringify(v.value, null, 2)}</pre>}</Q>}
          <h3>Recent events (Lantern)</h3>
          <Q q={events} empty={(ev) => ev.length === 0 && <p className="subtle">No events inside the raw retention window.</p>}>{(ev) => (
            <ul className="list">{ev.map((e) => <li key={e.event_id} className="row between"><span className="mono">{e.name}</span><span className="subtle">{utc(e.ts)}</span></li>)}</ul>
          )}</Q>
        </div>
      )}</Q>
      <ConfirmDialog open={confirm === "delete"} onClose={() => setConfirm(undefined)} title="Delete this player?" scope={scope} busy={busy} error={err}
        consequence={<>Profile, storage, scores and sessions are deleted now. Analytics and crash data are deleted within 30 days. This can't be undone.</>}
        typeToConfirm={id} confirmText={`Delete ${id}`}
        onConfirm={(c) => run(async () => { await unwrap(squire.DELETE("/squire/api/orgs/{org}/games/{game}/envs/{env}/players/{player}", { params: { path: p }, body: { confirm: c } })); onClose(); }, "Player deleted")} />
      <ConfirmDialog open={confirm === "reset"} onClose={() => setConfirm(undefined)} title="Reset this player's data?" scope={scope} busy={busy} error={err}
        consequence="Profile and every storage key are deleted. The player ID stays, so the game can sign in again." typeToConfirm={id} confirmText={`Reset ${id}`}
        onConfirm={(c) => run(() => unwrap(squire.POST("/squire/api/orgs/{org}/games/{game}/envs/{env}/players/{player}/reset", { params: { path: p }, body: { confirm: c } })), "Player reset")} />
      <Dialog open={confirm === "ban"} onClose={() => setConfirm(undefined)} title="Ban this player?" scope={scope}
        footer={<><button className="btn" onClick={() => setConfirm(undefined)}>Cancel</button>
          <button className="btn btn-danger-solid" disabled={!reason.trim() || busy} onClick={() => run(() => unwrap(squire.POST("/squire/api/orgs/{org}/games/{game}/envs/{env}/players/{player}/ban", { params: { path: p }, body: { reason } })), "Player banned")}>Ban {id}</button></>}>
        <div className="stack">
          <p>Sessions are revoked and every call returns “player banned” until you lift the ban.</p>
          <label className="field"><span>Reason (kept in the audit log)</span><input className="input" value={reason} onChange={(e) => setReason(e.target.value)} maxLength={200} /></label>
          {err ? <ErrorState error={err} /> : null}
        </div>
      </Dialog>
    </Drawer>
  );
}

function GlobalStorage({ canEdit, role }: { canEdit: boolean; role?: string }) {
  const s = useScope();
  const p = envPath(s);
  const qc = useQueryClient();
  const list = useQuery({ queryKey: ["global", s.envId], enabled: s.ready,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/global", { params: { path: p } })) });
  const [edit, setEdit] = useState<{ key: string; value: string } | null>(null);
  const [err, setErr] = useState<unknown>();
  const [del, setDel] = useState<string>();
  const save = async () => {
    setErr(undefined);
    try {
      const value = JSON.parse(edit!.value);
      await unwrap(squire.PUT("/squire/api/orgs/{org}/games/{game}/envs/{env}/global/{key}", { params: { path: { ...p, key: edit!.key } }, body: { value } }));
      setEdit(null);
      toast("Saved");
      await qc.invalidateQueries({ queryKey: ["global", s.envId] });
    } catch (e) {
      setErr(e instanceof SyntaxError ? new Error("The value isn't valid JSON.") : e);
    }
  };
  const open = async (key: string) => {
    const it = await unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/global/{key}", { params: { path: { ...p, key } } }));
    setEdit({ key, value: JSON.stringify(it.value, null, 2) });
  };
  return (
    <div className="card" id="storage" style={{ marginTop: 16 }}>
      <div className="card-head"><h2>Global storage</h2>
        <button className="btn btn-sm" disabled={!canEdit} title={canEdit ? undefined : deniedReason(role)} onClick={() => setEdit({ key: "", value: "{}" })}>Add key</button>
      </div>
      <div className="card-body">
        <p className="subtle">Shared data the game reads but can't change (written from here or with a server key). 256 KB per key.</p>
        <Q q={list} empty={(d) => d.length === 0 && <Empty title="No global keys" />}>{(d) => (
          <div className="table-wrap"><table className="table">
            <thead><tr><th>Key</th><th className="right">Size</th><th>Version</th><th>Updated</th><th /></tr></thead>
            <tbody>{d.map((k) => (
              <tr key={k.key}><td className="mono">{k.key}</td><td className="right">{bytes(k.size_bytes)}</td><td>v{k.version}</td><td>{ago(k.updated_at)}</td>
                <td className="right"><button className="btn btn-sm" onClick={() => open(k.key)}>{canEdit ? "Edit" : "View"}</button>
                  {canEdit && <button className="btn btn-sm btn-danger" style={{ marginLeft: 6 }} onClick={() => setDel(k.key)}>Delete</button>}</td></tr>
            ))}</tbody>
          </table></div>
        )}</Q>
      </div>
      <Dialog open={!!edit} onClose={() => setEdit(null)} title={edit?.key ? `Global key ${edit.key}` : "New global key"} scope={`${s.game?.name} · ${s.envKind}`}
        footer={canEdit ? <><button className="btn" onClick={() => setEdit(null)}>Cancel</button><button className="btn btn-primary" onClick={save}>Save</button></> : undefined}>
        {edit && (
          <div className="stack">
            <label className="field"><span>Key</span><input className="input mono" value={edit.key} onChange={(e) => setEdit({ ...edit, key: e.target.value })} readOnly={!canEdit} /></label>
            <label className="field"><span>Value (JSON)</span><textarea className="input mono" rows={10} value={edit.value} onChange={(e) => setEdit({ ...edit, value: e.target.value })} readOnly={!canEdit} /></label>
            {err ? <ErrorState error={err} /> : null}
          </div>
        )}
      </Dialog>
      <ConfirmDialog open={!!del} onClose={() => setDel(undefined)} title={`Delete global key ${del}?`} scope={`${s.game?.name} · ${s.envKind}`}
        consequence="Game builds reading it get “not found” from now on." confirmText="Delete key" typeToConfirm={del}
        onConfirm={async () => {
          try {
            await unwrap(squire.DELETE("/squire/api/orgs/{org}/games/{game}/envs/{env}/global/{key}", { params: { path: { ...p, key: del! } } }));
            setDel(undefined);
            await qc.invalidateQueries({ queryKey: ["global", s.envId] });
          } catch (e) { toast(errText(e), true); }
        }} />
    </div>
  );
}
