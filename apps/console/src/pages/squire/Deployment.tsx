import { Fragment, useState } from "react";
import { useNavigate } from "@tanstack/react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Copy, KeyRound } from "lucide-react";
import { squire, unwrap } from "../../api/client";
import { deniedReason, envPath, usePermissions, useScope } from "../../lib/scope";
import { ago, utc } from "../../lib/format";
import { ConfirmDialog, Dialog, ErrorState, Loading, Q, StatusBadge, errText, toast, type Health } from "../../components/ui";

export function Deployment() {
  const s = useScope();
  const p = envPath(s);
  const qc = useQueryClient();
  const navigate = useNavigate();
  const perms = usePermissions(s.org);
  const keys = useQuery({ queryKey: ["keys", s.envId], enabled: s.ready,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/keys", { params: { path: p } })) });
  const health = useQuery({ queryKey: ["health", s.envId], enabled: s.ready, refetchInterval: 30_000,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/health", { params: { path: p } })) });
  const versions = useQuery({ queryKey: ["versions"], queryFn: async () => {
    const out: Record<string, string> = {};
    for (const svc of ["squire", "lantern", "crossroads", "relay"]) {
      const r = await fetch(`/${svc}/version`).catch(() => null);
      out[svc] = r?.ok ? ((await r.json()) as { version: string }).version : "unreachable";
    }
    return out;
  } });
  const [create, setCreate] = useState<"public" | "server" | null>(null);
  const [name, setName] = useState("");
  const [secret, setSecret] = useState<string>();
  const [revoke, setRevoke] = useState<{ id: string; name: string; kind: string }>();
  const [delGame, setDelGame] = useState(false);
  const [err, setErr] = useState<unknown>();
  const [purge, setPurge] = useState<string>("");
  if (!s.ready) return <Loading />;
  const envName = s.envKind === "production" ? "Production" : "Development";
  const scope = `${s.game?.name} · ${envName}`;
  const canKey = (kind: "public" | "server") => perms.can(kind === "server" ? "server_keys" : "public_keys", s.envKind);
  const tier = s.game?.environments.find((e) => e.id === s.envId)?.lantern_tier;
  const refresh = () => qc.invalidateQueries({ queryKey: ["keys", s.envId] });
  const copy = (t: string) => navigator.clipboard?.writeText(t).then(() => toast("Copied"));
  return (
    <>
      <div className="page-head"><div><h1>Deployment</h1><p>{scope} · self-hosted</p></div></div>
      <div className="grid g-main-side">
        <div className="card" id="keys">
          <div className="card-head"><h2>API keys</h2>
            <div className="row">
              <button className="btn btn-sm" disabled={!canKey("public")} title={canKey("public") ? undefined : deniedReason(perms.role)} onClick={() => { setErr(undefined); setName(""); setCreate("public"); }}>New public key</button>
              <button className="btn btn-sm" disabled={!canKey("server")} title={canKey("server") ? undefined : `${deniedReason(perms.role)} Server keys are created by Owners and Admins.`} onClick={() => { setErr(undefined); setName(""); setCreate("server"); }}>New server key</button>
            </div>
          </div>
          <div className="card-body"><p className="subtle">Public keys ship in game builds and only identify the game and environment. Server keys are secrets for your game servers: never put them in a build.</p></div>
          <Q q={keys}>{(ks) => (
            <div className="table-wrap"><table className="table">
              <thead><tr><th>Name</th><th>Kind</th><th>Key</th><th className="col-opt">Created</th><th className="col-opt">Last used</th><th /></tr></thead>
              <tbody>{ks.map((k) => (
                <tr key={k.id}>
                  <td>{k.name}</td>
                  <td><span className={`badge ${k.kind === "server" ? "b-warn" : "b-info"}`}>{k.kind}</span></td>
                  <td className="mono wrap-anywhere">{k.display}{k.kind === "public" && <button className="icon-btn" aria-label={`Copy ${k.name}`} onClick={() => copy(k.display)} style={{ background: "none", cursor: "pointer" }}><Copy size={13} /></button>}</td>
                  <td className="col-opt">{utc(k.created_at)}</td>
                  <td className="col-opt">{ago(k.last_used_at)}</td>
                  <td className="right"><button className="btn btn-sm btn-danger" disabled={!canKey(k.kind)} onClick={() => setRevoke({ id: k.id, name: k.name, kind: k.kind })}>Revoke</button></td>
                </tr>
              ))}</tbody>
            </table></div>
          )}</Q>
        </div>
        <div className="stack">
          <div className="card"><div className="card-head"><h2>Components</h2><span className="subtle">Observed</span></div><div className="card-body">
            <Q q={health}>{(cs) => <ul className="list">{cs.map((c) => (
              <li key={c.component} className="row between"><span className="mono" style={{ fontSize: 12.5 }}>{c.component}</span><span className="row"><StatusBadge status={c.status as Health} /><span className="subtle">{c.latency_ms !== undefined ? `${c.latency_ms} ms` : ""}</span></span></li>
            ))}</ul>}</Q>
          </div></div>
          <div className="card"><div className="card-head"><h2>Server</h2></div><div className="card-body">
            <dl className="kv">
              <dt>Endpoint</dt><dd className="mono wrap-anywhere">{window.location.origin}</dd>
              <dt>Project ID</dt><dd className="mono">{s.game?.project_id}</dd>
              {Object.entries(versions.data ?? {}).map(([k, v]) => <Fragment key={k}><dt style={{ textTransform: "capitalize" }}>{k}</dt><dd className="mono">{v}</dd></Fragment>)}
              <dt>Analytics retention</dt><dd>{tier === "free" ? "Free: 7 days raw, 30 days summaries" : tier === "pro" ? "Pro: 13 months raw, 25 months summaries" : "Starter: 90 days raw, 13 months summaries"}</dd>
            </dl>
          </div></div>
          <div className="card"><div className="card-head"><h2>Game settings</h2></div><div className="card-body stack">
            <label className="field"><span>Delete anonymous players inactive for (days, 0 = off)</span>
              <div className="row"><input className="input" type="number" min={0} max={3650} placeholder={String(s.game?.anon_purge_days ?? 0)} value={purge} onChange={(e) => setPurge(e.target.value)} style={{ maxWidth: 120 }} />
                <button className="btn btn-sm" disabled={!perms.can("manage_game", "") || purge === ""} onClick={async () => {
                  try {
                    await unwrap(squire.PATCH("/squire/api/orgs/{org}/games/{game}", { params: { path: { org: s.org, game: s.gameId } }, body: { anon_purge_days: Number(purge) } }));
                    toast("Saved"); setPurge(""); await qc.invalidateQueries({ queryKey: ["games", s.org] });
                  } catch (e) { toast(errText(e), true); }
                }}>Save</button></div>
              <span className="hint">Off by default. Anonymous = no device or custom ID link. Currently {s.game?.anon_purge_days ? `${s.game.anon_purge_days} days` : "off"}.</span></label>
            <button className="btn btn-danger" disabled={!perms.can("manage_game", "")} onClick={() => setDelGame(true)}>Delete game…</button>
          </div></div>
        </div>
      </div>

      <Dialog open={!!create} onClose={() => setCreate(null)} title={create === "server" ? "New server key" : "New public key"} scope={scope}
        footer={<><button className="btn" onClick={() => setCreate(null)}>Cancel</button><button className="btn btn-primary" disabled={!name.trim()} onClick={async () => {
          try {
            const k = await unwrap(squire.POST("/squire/api/orgs/{org}/games/{game}/envs/{env}/keys", { params: { path: p }, body: { kind: create!, name } }));
            setCreate(null);
            if (k.secret) setSecret(k.secret); else toast("Key created");
            await refresh();
          } catch (e) { setErr(e); }
        }}>Create key</button></>}>
        <div className="stack">
          <label className="field"><span>Name</span><input className="input" value={name} onChange={(e) => setName(e.target.value)} placeholder={create === "server" ? "Game server tools" : "QA build"} maxLength={64} /></label>
          {create === "server" && <p className="subtle">The full key is shown once. Store it in your server's secret manager.</p>}
          {err ? <ErrorState error={err} /> : null}
        </div>
      </Dialog>
      <Dialog open={!!secret} onClose={() => setSecret(undefined)} title="Copy your server key now" scope={scope}
        footer={<button className="btn btn-primary" onClick={() => setSecret(undefined)}>I've stored it</button>}>
        <div className="stack">
          <div className="callout warn"><KeyRound aria-hidden /><div>This is the only time the full key is shown. Guild stores only a hash.</div></div>
          <pre tabIndex={0} className="code-block mono wrap-anywhere" style={{ whiteSpace: "pre-wrap" }}>{secret}</pre>
          <button className="btn btn-sm" onClick={() => copy(secret!)}><Copy size={14} aria-hidden />Copy</button>
        </div>
      </Dialog>
      <ConfirmDialog open={!!revoke} onClose={() => setRevoke(undefined)} title={`Revoke “${revoke?.name}”?`} scope={`${revoke?.kind} key on ${scope}`} error={err}
        consequence={revoke?.kind === "public" ? "Game builds using this key stop working within 10 seconds. Ship a build with another key first." : "Servers using this key get “invalid key” within 10 seconds."}
        typeToConfirm={revoke?.name} confirmText={`Revoke on ${envName}`}
        onConfirm={async () => {
          try {
            await unwrap(squire.DELETE("/squire/api/orgs/{org}/games/{game}/envs/{env}/keys/{key}", { params: { path: { ...p, key: revoke!.id } } }));
            setRevoke(undefined); toast("Key revoked"); await refresh();
          } catch (e) { setErr(e); }
        }} />
      <ConfirmDialog open={delGame} onClose={() => setDelGame(false)} title={`Delete ${s.game?.name}?`} scope={`${s.game?.name} · both environments`} error={err}
        consequence="Players, storage, config, leaderboards, sessions, keys and experiments in both environments are deleted. Analytics are deleted within a day. This can't be undone."
        typeToConfirm={s.game?.name} confirmText={`Delete ${s.game?.name}`}
        onConfirm={async (c) => {
          try {
            await unwrap(squire.DELETE("/squire/api/orgs/{org}/games/{game}", { params: { path: { org: s.org, game: s.gameId } }, body: { confirm_name: c } }));
            await qc.invalidateQueries({ queryKey: ["games", s.org] });
            navigate({ to: "/o/$org", params: { org: s.org } });
          } catch (e) { setErr(e); }
        }} />
    </>
  );
}
