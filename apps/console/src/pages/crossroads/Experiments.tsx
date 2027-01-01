import { useState } from "react";
import { Link, useNavigate } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { crossroads, squire, unwrap } from "../../api/client";
import { deniedReason, envPath, usePermissions, useScope } from "../../lib/scope";
import { ago } from "../../lib/format";
import { Dialog, Empty, ErrorState, Loading, Q } from "../../components/ui";

export const stateBadge = (st: string, reason?: string) => {
  const cls = { draft: "b-unknown", running: "b-ok", paused: "b-warn", stopped: "b-unknown", shipped: "b-info" }[st] ?? "b-unknown";
  return <span className={`badge ${cls}`} title={reason}>{st[0].toUpperCase() + st.slice(1)}{reason?.startsWith("guardrail") ? " · guardrail" : ""}</span>;
};

const goals = ["conversion:level_complete", "event_count:purchase", "retention_d1", "retention_d7", "session_length", "crash_free_sessions"];

export function Experiments() {
  const s = useScope();
  const p = envPath(s);
  const perms = usePermissions(s.org);
  const navigate = useNavigate();
  const list = useQuery({ queryKey: ["experiments", s.envId], enabled: s.ready,
    queryFn: () => unwrap(crossroads.GET("/crossroads/api/orgs/{org}/games/{game}/envs/{env}/experiments", { params: { path: p } })) });
  const config = useQuery({ queryKey: ["config", s.envId], enabled: s.ready,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/config", { params: { path: p } })) });
  const [open, setOpen] = useState<"experiment" | "rollout" | null>(null);
  const [f, setF] = useState({ key: "", name: "", config_key: "", value: "", goal: "conversion:level_complete", guardrail: true });
  const [err, setErr] = useState<unknown>();
  if (!s.ready) return <Loading />;
  const can = perms.can("edit_data", s.envKind);
  const base = `/o/${s.org}/g/${s.gameId}/${s.envSlug}`;
  const liveItems = config.data?.live?.items ?? {};
  const table = (kind: "experiment" | "rollout") => (
    <Q q={list} empty={(d) => d.filter((e) => e.kind === kind).length === 0 && <Empty title={kind === "experiment" ? "No experiments" : "No rollouts"}>
      {kind === "experiment" ? "Test variants of a Remote Config value and measure a goal." : "Roll a new value out in steps, with guardrails that pause it automatically."}</Empty>}>{(d) => (
      <div className="table-wrap"><table className="table">
        <thead><tr><th>Name</th><th>Config key</th><th>State</th><th className="right">Allocation</th><th className="col-opt">Goal</th><th className="col-opt">Started</th></tr></thead>
        <tbody>{d.filter((e) => e.kind === kind).map((e) => (
          <tr key={e.id}><td><Link to={`${base}/crossroads/${e.id}`} style={{ textDecoration: "underline" }}>{e.name}</Link><div className="subtle mono">{e.key}</div></td>
            <td className="mono">{e.config_key}</td><td>{stateBadge(e.state, e.pause_reason)}</td><td className="right">{e.allocation_pct}%</td>
            <td className="col-opt mono">{e.primary_goal}</td><td className="col-opt">{e.started_at ? ago(e.started_at) : "—"}</td></tr>
        ))}</tbody>
      </table></div>
    )}</Q>
  );
  const create = async () => {
    setErr(undefined);
    const entry = liveItems[f.config_key];
    let value: unknown = f.value;
    try {
      if (entry && entry.type !== "string") value = JSON.parse(f.value);
    } catch {
      setErr(new Error(`The value must be a valid ${entry?.type}.`));
      return;
    }
    try {
      const e = await unwrap(crossroads.POST("/crossroads/api/orgs/{org}/games/{game}/envs/{env}/experiments", { params: { path: p }, body: {
        key: f.key, name: f.name, kind: open!, config_key: f.config_key, primary_goal: f.goal, min_detectable_effect: 0.05,
        variants: open === "experiment" ? [{ id: "control", name: "Control", weight: 5000 }, { id: "b", name: "Variant B", value, weight: 5000 }] : [{ id: "rollout", name: "New value", value, weight: 10000 }],
        guardrails: f.guardrail ? [{ metric: "crash_free_sessions", max_drop: 0.01 }] : [],
      } }));
      navigate({ to: `${base}/crossroads/${e.id}` });
    } catch (e) { setErr(e); }
  };
  return (
    <>
      <div className="page-head">
        <div><h1>Experiments</h1><p>Experiments and rollouts are Remote Config values with an allocation and a goal. Assignment is deterministic per player.</p></div>
        <div className="row">
          <button className="btn" disabled={!can} title={can ? undefined : deniedReason(perms.role)} onClick={() => setOpen("rollout")}>New rollout</button>
          <button className="btn btn-primary" disabled={!can} title={can ? undefined : deniedReason(perms.role)} onClick={() => setOpen("experiment")}>New experiment</button>
        </div>
      </div>
      <div className="card"><div className="card-head"><h2>Experiments</h2></div>{table("experiment")}</div>
      <div className="card" id="rollouts" style={{ marginTop: 16 }}><div className="card-head"><h2>Rollouts</h2></div>{table("rollout")}</div>
      <Dialog open={!!open} onClose={() => setOpen(null)} title={open === "rollout" ? "New rollout" : "New experiment"} scope={`Draft · ${s.game?.name} · ${s.envKind}`} wide
        footer={<><button className="btn" onClick={() => setOpen(null)}>Cancel</button><button className="btn btn-primary" onClick={create}>Create draft</button></>}>
        <div className="grid g-2">
          <label className="field"><span>Name</span><input className="input" value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} placeholder="Cabin chaos level 5" /></label>
          <label className="field"><span>Key</span><input className="input mono" value={f.key} onChange={(e) => setF({ ...f, key: e.target.value })} placeholder="cabin_chaos_v2" /></label>
          <label className="field"><span>Remote Config key</span><select className="input" value={f.config_key} onChange={(e) => setF({ ...f, config_key: e.target.value })}>
            <option value="">Choose a live key…</option>{Object.entries(liveItems).map(([k, v]) => <option key={k} value={k}>{k} ({v.type} = {JSON.stringify(v.value)})</option>)}</select>
            {Object.keys(liveItems).length === 0 && <span className="hint">Publish a Remote Config key in this environment first.</span>}</label>
          <label className="field"><span>{open === "rollout" ? "New value" : "Variant B value"}</span><input className="input mono" value={f.value} onChange={(e) => setF({ ...f, value: e.target.value })} /></label>
          <label className="field"><span>{open === "rollout" ? "Measure" : "Primary goal"}</span><select className="input" value={f.goal} onChange={(e) => setF({ ...f, goal: e.target.value })}>{goals.map((g) => <option key={g}>{g}</option>)}</select></label>
          <label className="row" style={{ alignSelf: "end" }}><input type="checkbox" checked={f.guardrail} onChange={(e) => setF({ ...f, guardrail: e.target.checked })} /> Guardrail: crash-free sessions may not drop more than 1 point</label>
        </div>
        {err ? <div className="mt-8"><ErrorState error={err} /></div> : null}
      </Dialog>
    </>
  );
}
