import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, Plus } from "lucide-react";
import { squire, unwrap } from "../../api/client";
import type { components } from "../../api/squire.gen";
import { deniedReason, envPath, usePermissions, useScope } from "../../lib/scope";
import { ago, utc } from "../../lib/format";
import { ConfirmDialog, Dialog, Empty, ErrorState, Loading, Q, errText, toast } from "../../components/ui";

type Entry = components["schemas"]["ConfigEntry"];
type ConfigType = Entry["type"];

const show = (e?: Entry) => (e === undefined ? "—" : JSON.stringify(e.value));

function parseValue(type: ConfigType, raw: string): unknown {
  switch (type) {
    case "string": return raw;
    case "bool": if (raw !== "true" && raw !== "false") throw new Error("Use true or false."); return raw === "true";
    case "int": if (!/^-?\d+$/.test(raw.trim())) throw new Error("Use a whole number."); return Number(raw);
    case "float": if (raw.trim() === "" || Number.isNaN(Number(raw))) throw new Error("Use a number."); return Number(raw);
    case "json": return JSON.parse(raw);
  }
}

export function RemoteConfig() {
  const s = useScope();
  const p = envPath(s);
  const qc = useQueryClient();
  const perms = usePermissions(s.org);
  const state = useQuery({ queryKey: ["config", s.envId], enabled: s.ready,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/config", { params: { path: p } })) });
  const diff = useQuery({ queryKey: ["config-diff", s.envId, state.data?.draft?.changes.length, state.data?.live_version], enabled: s.ready && !!state.data?.draft,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/config/diff", { params: { path: p, query: { from: "live", to: "draft" } } })) });
  const versions = useQuery({ queryKey: ["config-versions", s.envId, state.data?.live_version], enabled: s.ready,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/config/versions", { params: { path: p } })) });
  const [edit, setEdit] = useState<{ key: string; type: ConfigType; raw: string; isNew: boolean } | null>(null);
  const [publishing, setPublishing] = useState(false);
  const [message, setMessage] = useState("");
  const [rollback, setRollback] = useState<number>();
  const [discard, setDiscard] = useState(false);
  const [err, setErr] = useState<unknown>();
  const [busy, setBusy] = useState(false);
  if (!s.ready) return <Loading />;
  const canDraft = perms.can("edit_draft", s.envKind);
  const canPublish = perms.can("publish", s.envKind);
  const envName = s.envKind === "production" ? "Production" : "Development";
  const scopeLine = `${s.game?.name} · ${envName}`;
  const refresh = () => qc.invalidateQueries({ queryKey: ["config", s.envId] });
  const act = async (fn: () => Promise<unknown>, done?: string) => {
    setBusy(true);
    setErr(undefined);
    try {
      await fn();
      if (done) toast(done);
      await refresh();
      return true;
    } catch (e) {
      setErr(e);
      return false;
    } finally {
      setBusy(false);
    }
  };
  const saveKey = async () => {
    if (!edit) return;
    let value: unknown;
    try {
      value = parseValue(edit.type, edit.raw);
    } catch (e) {
      setErr(e);
      return;
    }
    if (await act(() => unwrap(squire.PUT("/squire/api/orgs/{org}/games/{game}/envs/{env}/config/draft/keys/{key}", { params: { path: { ...p, key: edit.key } }, body: { type: edit.type, value } })))) setEdit(null);
  };
  const live = state.data?.live;
  const draft = state.data?.draft;
  const items = draft ? draft.items : live?.items ?? {};
  const keys = Object.keys({ ...(live?.items ?? {}), ...items }).sort();
  return (
    <>
      <div className="page-head">
        <div><h1>Remote Config</h1><p>{envName} · live version {state.data?.live_version ? `v${state.data.live_version}` : "none yet"}{live ? ` · published ${ago(live.published_at)} by ${live.published_by_name}` : ""}</p></div>
        <button className="btn btn-primary" disabled={!canDraft} title={canDraft ? undefined : deniedReason(perms.role)} onClick={() => { setErr(undefined); setEdit({ key: "", type: "int", raw: "", isNew: true }); }}>
          <Plus size={16} aria-hidden />Add key
        </button>
      </div>
      {draft?.stale && (
        <div className="callout warn" style={{ marginBottom: 16 }} role="alert">
          <AlertTriangle aria-hidden />
          <div><b>Version {state.data?.live_version} was published after this draft started (v{draft.base_version}).</b> Rebase to keep your changes on top of the live version, review the diff, then publish.
            <div className="mt-8"><button className="btn btn-sm" disabled={!canDraft || busy} onClick={() => act(() => unwrap(squire.POST("/squire/api/orgs/{org}/games/{game}/envs/{env}/config/draft/rebase", { params: { path: p } })), "Draft rebased")}>Rebase draft</button></div>
          </div>
        </div>
      )}
      <div className="grid g-main-side">
        <div className="card">
          <div className="card-head"><h2>{draft ? `Draft v${(state.data?.live_version ?? 0) + 1}` : "Live values"}</h2>{draft && <span className="badge b-info">{draft.changes.length} change{draft.changes.length === 1 ? "" : "s"}</span>}</div>
          <Q q={state} empty={() => keys.length === 0 && <Empty title="No keys yet">Add a key, then publish it. Game builds read values with <span className="mono">RemoteConfig.Get(key, default)</span>.</Empty>}>{() => (
            <div className="table-wrap"><table className="table">
              <thead><tr><th>Key</th><th>Type</th><th>Live</th>{draft && <th>Draft</th>}<th /></tr></thead>
              <tbody>{keys.map((k) => {
                const lv = live?.items[k];
                const dv = draft?.items[k];
                const changed = draft && JSON.stringify(lv) !== JSON.stringify(dv);
                return (
                  <tr key={k}>
                    <td className="mono">{k}</td>
                    <td>{(dv ?? lv)?.type}</td>
                    <td className="mono">{show(lv)}</td>
                    {draft && <td className={`mono ${!dv ? "diff-del" : changed ? "diff-add" : ""}`}>{dv ? show(dv) : "removed"}</td>}
                    <td className="right">
                      {(dv ?? (!draft && lv)) && canDraft && <>
                        <button className="btn btn-sm" onClick={() => { const e = (dv ?? lv)!; setErr(undefined); setEdit({ key: k, type: e.type, raw: e.type === "string" ? String(e.value) : JSON.stringify(e.value), isNew: false }); }}>Edit</button>
                        <button className="btn btn-sm btn-ghost" style={{ marginLeft: 4 }} onClick={() => act(() => unwrap(squire.DELETE("/squire/api/orgs/{org}/games/{game}/envs/{env}/config/draft/keys/{key}", { params: { path: { ...p, key: k } } })))}>Remove</button>
                      </>}
                    </td>
                  </tr>
                );
              })}</tbody>
            </table></div>
          )}</Q>
        </div>
        <div className="stack">
          <div className="card">
            <div className="card-head"><h2>Review and publish</h2></div>
            <div className="card-body stack">
              {!draft ? <p className="subtle">No pending changes. Edits go into a draft first; nothing reaches players until you publish.</p> : (
                <>
                  <Q q={diff}>{(d) => (
                    <ul className="list">{d.entries.map((e) => (
                      <li key={e.key}><span className="mono">{e.key}</span>{" "}
                        {e.change === "added" && <span className="diff-add">+ {show(e.after)}</span>}
                        {e.change === "removed" && <span className="diff-del">{show(e.before)}</span>}
                        {e.change === "changed" && <><span className="diff-del">{show(e.before)}</span> → <span className="diff-add">{show(e.after)}</span></>}
                      </li>
                    ))}</ul>
                  )}</Q>
                  <ul className="list subtle">{draft.changes.slice(-5).map((c, i) => <li key={i}>{c.op === "set" ? "Set" : "Removed"} <span className="mono">{c.key}</span> · {c.author_name} · {utc(c.at)}</li>)}</ul>
                  <div className="row">
                    <button className="btn btn-primary" disabled={!canPublish || draft.stale} title={!canPublish ? `${deniedReason(perms.role)} Ask an Owner or Admin to publish to ${envName}.` : draft.stale ? "Rebase the draft first." : undefined}
                      onClick={() => { setErr(undefined); setMessage(""); setPublishing(true); }}>Publish to {envName}</button>
                    <button className="btn" disabled={!canDraft} onClick={() => setDiscard(true)}>Discard draft</button>
                  </div>
                  {!canPublish && <p className="subtle">Your role can edit drafts here but not publish. An Owner or Admin publishes.</p>}
                </>
              )}
            </div>
          </div>
          <div className="card">
            <div className="card-head"><h2>History</h2></div>
            <div className="card-body">
              <Q q={versions} empty={(v) => v.length === 0 && <p className="subtle">Nothing published yet.</p>}>{(v) => (
                <ul className="list">{v.map((x) => (
                  <li key={x.version} className="row between">
                    <span><b>v{x.version}</b> {x.message || <span className="subtle">no message</span>}<div className="subtle">{x.published_by_name} · {x.source} · {utc(x.published_at)}</div></span>
                    {x.version !== state.data?.live_version && canPublish && <button className="btn btn-sm" onClick={() => setRollback(x.version)}>Roll back</button>}
                  </li>
                ))}</ul>
              )}</Q>
            </div>
          </div>
        </div>
      </div>

      <Dialog open={!!edit} onClose={() => setEdit(null)} title={edit?.isNew ? "Add a key" : `Edit ${edit?.key}`} scope={`Draft · ${scopeLine}`}
        footer={<><button className="btn" onClick={() => setEdit(null)}>Cancel</button><button className="btn btn-primary" disabled={busy} onClick={saveKey}>Save to draft</button></>}>
        {edit && (
          <div className="stack">
            <label className="field"><span>Key</span><input className="input mono" value={edit.key} readOnly={!edit.isNew} onChange={(e) => setEdit({ ...edit, key: e.target.value })} placeholder="enemy_spawn_rate" /></label>
            <label className="field"><span>Type</span>
              <select className="input" value={edit.type} disabled={!edit.isNew} onChange={(e) => setEdit({ ...edit, type: e.target.value as ConfigType })}>
                {(["string", "int", "float", "bool", "json"] as ConfigType[]).map((t) => <option key={t}>{t}</option>)}
              </select></label>
            <label className="field"><span>Value</span>
              {edit.type === "json"
                ? <textarea className="input mono" rows={6} value={edit.raw} onChange={(e) => setEdit({ ...edit, raw: e.target.value })} />
                : <input className="input mono" value={edit.raw} onChange={(e) => setEdit({ ...edit, raw: e.target.value })} />}
              <span className="hint">64 KB per value, 500 keys and 1 MB per config.</span></label>
            {err ? <ErrorState error={err} /> : null}
          </div>
        )}
      </Dialog>

      <Dialog open={publishing} onClose={() => setPublishing(false)} title={`Publish v${(state.data?.live_version ?? 0) + 1} to ${envName}?`} scope={scopeLine}
        footer={<><button className="btn" onClick={() => setPublishing(false)}>Cancel</button>
          <button className="btn btn-primary" disabled={busy} onClick={async () => {
            if (await act(() => unwrap(squire.POST("/squire/api/orgs/{org}/games/{game}/envs/{env}/config/publish", { params: { path: p }, body: { message, base_version: draft!.base_version } })), "Published")) setPublishing(false);
          }}>Publish to {envName}</button></>}>
        <div className="stack">
          <p>{diff.data?.entries.length ?? 0} change(s) go live. Game builds pick them up within about a minute (clients cache for 60 s).</p>
          <label className="field"><span>What changed (shown in history)</span><input className="input" value={message} onChange={(e) => setMessage(e.target.value)} maxLength={200} placeholder="Holiday tuning" /></label>
          {err ? <ErrorState error={err} /> : null}
        </div>
      </Dialog>

      <ConfirmDialog open={rollback !== undefined} onClose={() => setRollback(undefined)} title={`Roll back to v${rollback}?`} scope={scopeLine} busy={busy} error={err}
        consequence={<>This publishes v{rollback}'s values again as v{(state.data?.live_version ?? 0) + 1}. History is kept. A pending draft stays and must be rebased before publishing.</>}
        confirmText={`Publish v${rollback} again`}
        onConfirm={async () => { if (await act(() => unwrap(squire.POST("/squire/api/orgs/{org}/games/{game}/envs/{env}/config/rollback", { params: { path: p }, body: { version: rollback! } })), "Rolled back")) setRollback(undefined); }} />

      <ConfirmDialog open={discard} onClose={() => setDiscard(false)} title="Discard the draft?" scope={scopeLine} busy={busy} error={err}
        consequence={`${draft?.changes.length ?? 0} unpublished change(s) by ${[...new Set(draft?.changes.map((c) => c.author_name))].join(", ")} are lost.`}
        confirmText="Discard draft"
        onConfirm={async () => { if (await act(() => unwrap(squire.POST("/squire/api/orgs/{org}/games/{game}/envs/{env}/config/draft/discard", { params: { path: p } })), "Draft discarded")) setDiscard(false); }} />
      {err && !edit && !publishing && rollback === undefined && !discard ? <div style={{ marginTop: 12 }}><ErrorState error={err} /></div> : null}
      <span hidden>{errText(null)}</span>
    </>
  );
}
