import { useState } from "react";
import { useParams } from "@tanstack/react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { crossroads, unwrap } from "../../api/client";
import { deniedReason, envPath, usePermissions, useScope } from "../../lib/scope";
import { ago, num, pct, utc } from "../../lib/format";
import { ConfirmDialog, Dialog, ErrorState, Loading, Q, errText, toast } from "../../components/ui";
import { stateBadge } from "./Experiments";

export function ExperimentDetail() {
  const s = useScope();
  const { experiment } = useParams({ strict: false }) as { experiment: string };
  const p = { ...envPath(s), experiment };
  const qc = useQueryClient();
  const perms = usePermissions(s.org);
  const e = useQuery({ queryKey: ["experiment", s.envId, experiment], enabled: s.ready,
    queryFn: () => unwrap(crossroads.GET("/crossroads/api/orgs/{org}/games/{game}/envs/{env}/experiments/{experiment}", { params: { path: p } })) });
  const r = useQuery({ queryKey: ["experiment-results", s.envId, experiment], enabled: s.ready && !!e.data?.started_at, refetchInterval: 60_000,
    queryFn: () => unwrap(crossroads.GET("/crossroads/api/orgs/{org}/games/{game}/envs/{env}/experiments/{experiment}/results", { params: { path: p } })) });
  const [ship, setShip] = useState<string>();
  const [stop, setStop] = useState(false);
  const [rollback, setRollback] = useState(false);
  const [err, setErr] = useState<unknown>();
  const [busy, setBusy] = useState(false);
  if (!s.ready) return <Loading />;
  const canPublish = perms.can("publish", s.envKind);
  const envName = s.envKind === "production" ? "Production" : "Development";
  const refresh = () => Promise.all([qc.invalidateQueries({ queryKey: ["experiment", s.envId, experiment] }), qc.invalidateQueries({ queryKey: ["experiments", s.envId] })]);
  const act = async (fn: () => Promise<unknown>, done: string) => {
    setBusy(true); setErr(undefined);
    try { await fn(); toast(done); await refresh(); return true; } catch (x) { setErr(x); toast(errText(x), true); return false; } finally { setBusy(false); }
  };
  const post = (action: "start" | "pause" | "resume") =>
    act(() => unwrap(crossroads.POST(`/crossroads/api/orgs/{org}/games/{game}/envs/{env}/experiments/{experiment}/${action}` as "/crossroads/api/orgs/{org}/games/{game}/envs/{env}/experiments/{experiment}/start", { params: { path: p } })),
      { start: "Started", pause: "Paused", resume: "Resumed" }[action]);
  return (
    <Q q={e}>{(x) => {
      const scope = `${x.key} on ${s.game?.name} · ${envName}`;
      const live = x.state === "running" || x.state === "paused";
      const denied = canPublish ? undefined : `${deniedReason(perms.role)} Only Owners and Admins change experiments in ${envName}.`;
      const nextStep = x.rollout_steps.find((st) => st > x.allocation_pct);
      return (
        <>
          <div className="page-head">
            <div><h1>{x.name}</h1><p>{stateBadge(x.state, x.pause_reason)} {x.kind} on <span className="mono">{x.config_key}</span> ({x.config_type}) · {x.allocation_pct}% allocated{x.started_at ? ` · started ${ago(x.started_at)}` : ""}{x.pause_reason ? ` · ${x.pause_reason.replaceAll("_", " ")}` : ""}</p></div>
            <div className="row" style={{ flexWrap: "wrap" }}>
              {x.state === "draft" && <button className="btn btn-primary" disabled={!canPublish || busy} title={denied} onClick={() => post("start")}>Start</button>}
              {x.state === "running" && <button className="btn" disabled={!canPublish || busy} title={denied} onClick={() => post("pause")}>Pause</button>}
              {x.state === "paused" && <button className="btn" disabled={!canPublish || busy} title={denied} onClick={() => post("resume")}>Resume</button>}
              {live && x.kind === "rollout" && nextStep !== undefined && <button className="btn btn-primary" disabled={!canPublish || busy} title={denied}
                onClick={() => act(() => unwrap(crossroads.POST("/crossroads/api/orgs/{org}/games/{game}/envs/{env}/experiments/{experiment}/rollout", { params: { path: p }, body: { allocation_pct: nextStep } })), `Now at ${nextStep}%`)}>Go to {nextStep}%</button>}
              {live && x.kind === "rollout" && <button className="btn btn-danger" disabled={!canPublish} title={denied} onClick={() => setRollback(true)}>Roll back</button>}
              {live && <button className="btn" disabled={!canPublish} title={denied} onClick={() => setShip(x.kind === "rollout" ? "rollout" : x.variants[1]?.id)}>Ship…</button>}
              {live && x.kind === "experiment" && <button className="btn btn-danger" disabled={!canPublish} title={denied} onClick={() => setStop(true)}>Stop</button>}
            </div>
          </div>
          {x.shipped_variant && <div className="callout ok" style={{ marginBottom: 16 }}><div>Shipped <b>{x.shipped_variant}</b> as Remote Config v{x.shipped_version} · {utc(x.ended_at)}.</div></div>}
          <div className="grid g-main-side">
            <div className="card"><div className="card-head"><h2>Results</h2><span className="subtle">{r.data?.computed_at ? `Computed ${ago(r.data.computed_at)}` : "Recomputed every 15 minutes"}</span></div>
              <div className="card-body">
                {!x.started_at ? <p className="subtle">Results appear after the experiment starts and players are exposed.</p> : (
                  <Q q={r}>{(res) => (
                    <div className="stack">
                      <div className="row" style={{ flexWrap: "wrap", gap: 16 }}>{res.enrolled.map((en) => <span key={en.variant}><b>{en.variant}</b>: {num(en.players)} players · {num(en.per_day)}/day</span>)}</div>
                      {res.metrics.map((m) => (
                        <div key={m.metric} className="card"><div className="card-body">
                          <div className="row between"><div><span className="tag">{m.role}</span> <b className="mono">{m.metric}</b></div>
                            {m.breached !== undefined && (m.breached ? <span className="badge b-err">Guardrail breached</span> : <span className="badge b-ok">Within guardrail</span>)}</div>
                          <div className="table-wrap"><table className="table">
                            <thead><tr><th>Arm</th><th className="right">Players</th><th className="right">Value</th><th className="right">Lift (95% CI)</th><th className="right">Confidence</th><th /></tr></thead>
                            <tbody>
                              <tr><td>{m.control.variant} <span className="subtle">(control)</span></td><td className="right">{num(m.control.players)}</td><td className="right">{m.binary ? pct(m.control.mean) : num(m.control.mean)}</td><td /><td /><td /></tr>
                              {m.variants.map((v) => (
                                <tr key={v.variant}><td>{v.variant}</td><td className="right">{num(v.players)}</td><td className="right">{m.binary ? pct(v.mean) : num(v.mean)}</td>
                                  <td className="right">{v.lift !== undefined ? `${v.lift >= 0 ? "+" : ""}${pct(v.lift)} (${pct(v.lift_low)} to ${pct(v.lift_high)})` : "—"}</td>
                                  <td className="right">{v.confidence !== undefined ? pct(v.confidence, 0) : "—"}</td>
                                  <td>{v.conclusive ? <span className="badge b-ok">Conclusive</span> : <span className="badge b-unknown">Not conclusive</span>}</td></tr>
                              ))}
                            </tbody>
                          </table></div>
                          {m.role === "primary" && <p className="subtle">{m.sample_size_per_variant ? `Needs about ${num(m.sample_size_per_variant)} players per arm to detect a ${pct(x.min_detectable_effect, 0)} change` : "Sample size can't be estimated yet"}{m.days_left !== undefined ? ` · about ${num(m.days_left)} days left at the current rate` : ""}. Conclusive means ≥ 95% confidence and the sample size reached.</p>}
                        </div></div>
                      ))}
                    </div>
                  )}</Q>
                )}
              </div>
            </div>
            <div className="card"><div className="card-head"><h2>Design</h2></div><div className="card-body">
              <dl className="kv">
                <dt>Variants</dt><dd>{x.variants.map((v) => <div key={v.id}><b>{v.id}</b> {v.control ? "live value" : <span className="mono">{JSON.stringify(v.value)}</span>} · {v.weight / 100}%</div>)}</dd>
                <dt>Audience</dt><dd>{[x.audience.platforms?.join(", "), x.audience.min_version && `≥ ${x.audience.min_version}`, x.audience.new_players_days && `new within ${x.audience.new_players_days} days`].filter(Boolean).join(" · ") || "Everyone"}</dd>
                {x.kind === "rollout" && <><dt>Steps</dt><dd>{x.rollout_steps.map((st) => (st === x.allocation_pct ? `[${st}%]` : `${st}%`)).join(" → ")}</dd></>}
                <dt>Guardrails</dt><dd>{x.guardrails.length ? x.guardrails.map((g) => `${g.metric} ≤ −${g.max_drop}`).join(", ") : "None"}</dd>
                <dt>Minimum effect</dt><dd>{pct(x.min_detectable_effect, 0)} (relative)</dd>
              </dl>
            </div></div>
          </div>
          <Dialog open={!!ship} onClose={() => setShip(undefined)} title={`Ship ${x.name}?`} scope={scope}
            footer={<><button className="btn" onClick={() => setShip(undefined)}>Cancel</button>
              <button className="btn btn-primary" disabled={busy} onClick={async () => {
                setBusy(true); setErr(undefined);
                try {
                  const res = await unwrap(crossroads.POST("/crossroads/api/orgs/{org}/games/{game}/envs/{env}/experiments/{experiment}/ship", { params: { path: p }, body: { variant: ship! } }));
                  toast(`Shipped as Remote Config v${res.config_version}${res.draft_rebased ? "; the pending draft was kept and rebased" : ""}`);
                  setShip(undefined); await refresh();
                } catch (x2) { setErr(x2); } finally { setBusy(false); }
              }}>Publish to {envName}</button></>}>
            <div className="stack">
              {x.kind === "experiment" && <label className="field"><span>Variant to ship</span><select className="input" value={ship} onChange={(ev) => setShip(ev.target.value)}>{x.variants.map((v) => <option key={v.id} value={v.id}>{v.id}{v.control ? " (keep the live value)" : ` = ${JSON.stringify(v.value)}`}</option>)}</select></label>}
              <p>This publishes a new Remote Config version with <span className="mono">{x.config_key}</span> set to the variant's value for every player, and ends the {x.kind}. A pending config draft is kept and rebased.</p>
              {err ? <ErrorState error={err} /> : null}
            </div>
          </Dialog>
          <ConfirmDialog open={stop} onClose={() => setStop(false)} title={`Stop ${x.name} without shipping?`} scope={scope} error={err} typeToConfirm={x.key}
            consequence="Everyone gets the live value again. Results stay readable for 90 days. You can't restart it." confirmText={`Stop on ${envName}`}
            onConfirm={async (c) => { if (await act(() => unwrap(crossroads.POST("/crossroads/api/orgs/{org}/games/{game}/envs/{env}/experiments/{experiment}/stop", { params: { path: p }, body: { confirm: c } })), "Stopped")) setStop(false); }} />
          <ConfirmDialog open={rollback} onClose={() => setRollback(false)} title={`Roll back ${x.name}?`} scope={scope} error={err}
            consequence={<>Allocation goes to 0% and every player gets the live value of <span className="mono">{x.config_key}</span> again. The rollout ends.</>} confirmText={`Roll back on ${envName}`}
            onConfirm={async () => { if (await act(() => unwrap(crossroads.POST("/crossroads/api/orgs/{org}/games/{game}/envs/{env}/experiments/{experiment}/rollback", { params: { path: p } })), "Rolled back")) setRollback(false); }} />
        </>
      );
    }}</Q>
  );
}
