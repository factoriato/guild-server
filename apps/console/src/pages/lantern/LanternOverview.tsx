import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { lantern, unwrap } from "../../api/client";
import { deniedReason, envPath, usePermissions, useScope } from "../../lib/scope";
import { ago, day, num, pct } from "../../lib/format";
import { Bars, ConfirmDialog, Dialog, Empty, ErrorState, Loading, Q, Stat, errText, toast } from "../../components/ui";

export function LanternOverview() {
  const s = useScope();
  const p = envPath(s);
  const perms = usePermissions(s.org);
  const qc = useQueryClient();
  const [days, setDays] = useState(30);
  const overview = useQuery({ queryKey: ["l-overview", s.envId, days], enabled: s.ready,
    queryFn: () => unwrap(lantern.GET("/lantern/api/orgs/{org}/games/{game}/envs/{env}/overview", { params: { path: p, query: { days } } })) });
  const retention = useQuery({ queryKey: ["l-retention", s.envId, days], enabled: s.ready,
    queryFn: () => unwrap(lantern.GET("/lantern/api/orgs/{org}/games/{game}/envs/{env}/retention", { params: { path: p, query: { days } } })) });
  const top = useQuery({ queryKey: ["l-top", s.envId, days], enabled: s.ready,
    queryFn: () => unwrap(lantern.GET("/lantern/api/orgs/{org}/games/{game}/envs/{env}/events/top", { params: { path: p, query: { days } } })) });
  const settings = useQuery({ queryKey: ["l-settings", s.envId], enabled: s.ready,
    queryFn: () => unwrap(lantern.GET("/lantern/api/orgs/{org}/games/{game}/envs/{env}/settings", { params: { path: p } })) });
  const funnels = useQuery({ queryKey: ["l-funnels", s.envId], enabled: s.ready,
    queryFn: () => unwrap(lantern.GET("/lantern/api/orgs/{org}/games/{game}/envs/{env}/funnels", { params: { path: p } })) });
  const [creating, setCreating] = useState(false);
  const [fname, setFname] = useState("");
  const [steps, setSteps] = useState("tutorial_start, tutorial_done");
  const [err, setErr] = useState<unknown>();
  const [del, setDel] = useState<{ id: string; name: string }>();
  if (!s.ready) return <Loading />;
  const canEdit = perms.can("edit_data", s.envKind);
  const d = overview.data?.days ?? [];
  const last = d[d.length - 1];
  const anySampled = d.some((x) => x.sampled) || top.data?.some((x) => x.sampled);
  return (
    <>
      <div className="page-head">
        <div><h1>Analytics</h1><p>From daily summaries{overview.data?.computed_at ? ` · computed ${ago(overview.data.computed_at)}` : " · not computed yet"} · raw events kept {settings.data?.raw_retention_days ?? "…"} days, summaries {settings.data?.summary_retention_days ?? "…"} days ({settings.data?.tier} tier)</p></div>
        <div className="segmented" role="tablist" aria-label="Period">
          {[7, 30, 90].map((n) => <a key={n} href="#" role="tab" aria-selected={days === n} className={days === n ? "active" : ""} onClick={(e) => { e.preventDefault(); setDays(n); }}>{n} days</a>)}
        </div>
      </div>
      {settings.data?.sampling_active && (
        <div className="callout warn" style={{ marginBottom: 16 }}><div><b>Sampling is on:</b> the organization is over its monthly event quota, so {pct(settings.data.sampling_rate, 0)} of custom events are kept. Core events (installs, sessions, purchases, crashes, exposures) are always kept; counts are estimated from sample weights.</div></div>
      )}
      <div className="grid g-4" style={{ marginBottom: 16 }}>
        <Stat label="Daily active players" value={last ? num(last.dau) : "—"} sub={last ? day(last.day) : "No summary yet"} />
        <Stat label="Monthly active" value={last ? num(last.mau) : "—"} sub="Trailing 30 days" />
        <Stat label="New players" value={d.length ? num(d.reduce((a, x) => a + x.new_players, 0)) : "—"} sub={`${days} days`} />
        <Stat label="Avg session" value={last?.sessions ? `${Math.round(last.avg_session_seconds / 60)} min` : "—"} sub={last ? `${num(last.sessions)} sessions` : ""} />
      </div>
      <div className="card"><div className="card-head"><h2>Daily active players</h2>{anySampled && <span className="badge b-warn">Sampled</span>}</div><div className="card-body">
        <Q q={overview} empty={(o) => o.days.length === 0 && <Empty title="No data yet">Summaries are computed every 15 minutes from events the SDK sends.</Empty>}>{(o) => (
          <><Bars values={o.days.map((x) => x.dau)} label={`Daily active players over ${days} days`} />
            <div className="row between subtle"><span>{day(o.days[0].day)}</span><span>{day(o.days[o.days.length - 1].day)}</span></div></>
        )}</Q>
      </div></div>
      <div className="grid g-2" style={{ marginTop: 16 }}>
        <div className="card" id="retention"><div className="card-head"><h2>Retention</h2>
          <span className="subtle">{retention.data?.avg_d1 !== undefined ? `D1 ${pct(retention.data.avg_d1)}` : ""}{retention.data?.avg_d7 !== undefined ? ` · D7 ${pct(retention.data.avg_d7)}` : ""}</span></div>
          <Q q={retention} empty={(r) => r.cohorts.length === 0 && <div className="card-body"><Empty title="No cohorts yet">Cohorts start from install events.</Empty></div>}>{(r) => (
            <div className="table-wrap"><table className="table">
              <thead><tr><th>Install day</th><th className="right">Players</th><th className="right">D1</th><th className="right">D7</th><th className="right">D30</th></tr></thead>
              <tbody>{[...r.cohorts].reverse().map((c) => (
                <tr key={c.cohort_day}><td>{day(c.cohort_day)}</td><td className="right">{num(c.size)}</td>
                  <td className="right">{c.d1 !== undefined ? pct(c.d1) : <span className="subtle">—</span>}</td>
                  <td className="right">{c.d7 !== undefined ? pct(c.d7) : <span className="subtle">—</span>}</td>
                  <td className="right">{c.d30 !== undefined ? pct(c.d30) : <span className="subtle">—</span>}</td></tr>
              ))}</tbody>
            </table></div>
          )}</Q>
        </div>
        <div className="card" id="funnels"><div className="card-head"><h2>Funnels</h2>
          <button className="btn btn-sm" disabled={!canEdit} title={canEdit ? undefined : deniedReason(perms.role)} onClick={() => { setErr(undefined); setCreating(true); }}>New funnel</button></div>
          <div className="card-body">
            <Q q={funnels} empty={(f) => f.length === 0 && <Empty title="No funnels">Define ordered steps (event names) to see how far players get.</Empty>}>{(fs) => (
              <div className="stack">{fs.map((f) => <FunnelCard key={f.id} id={f.id} name={f.name} days={days} canEdit={canEdit} onDelete={() => setDel({ id: f.id, name: f.name })} />)}</div>
            )}</Q>
          </div>
        </div>
      </div>
      <div className="card" id="events" style={{ marginTop: 16 }}><div className="card-head"><h2>Events</h2><span className="subtle">{days} days</span></div>
        <Q q={top} empty={(t) => t.length === 0 && <div className="card-body"><Empty title="No events yet" /></div>}>{(t) => (
          <div className="table-wrap"><table className="table">
            <thead><tr><th>Event</th><th className="right">Count</th><th className="right">Players</th><th>Kind</th></tr></thead>
            <tbody>{t.map((e) => (
              <tr key={e.name}><td className="mono">{e.name}</td><td className="right num">{num(e.events)}{e.sampled && <span className="badge b-warn" style={{ marginLeft: 6 }}>est.</span>}</td>
                <td className="right num">{num(e.players)}</td><td>{e.core ? <span className="badge b-info">core</span> : "custom"}</td></tr>
            ))}</tbody>
          </table></div>
        )}</Q>
      </div>
      <Dialog open={creating} onClose={() => setCreating(false)} title="New funnel" scope={`${s.game?.name} · ${s.envKind}`}
        footer={<><button className="btn" onClick={() => setCreating(false)}>Cancel</button><button className="btn btn-primary" onClick={async () => {
          try {
            await unwrap(lantern.POST("/lantern/api/orgs/{org}/games/{game}/envs/{env}/funnels", { params: { path: p }, body: { name: fname, steps: steps.split(",").map((x) => x.trim()).filter(Boolean) } }));
            setCreating(false); toast("Funnel created. Results appear after the next summary run."); await qc.invalidateQueries({ queryKey: ["l-funnels", s.envId] });
          } catch (e) { setErr(e); }
        }}>Create funnel</button></>}>
        <div className="stack">
          <label className="field"><span>Name</span><input className="input" value={fname} onChange={(e) => setFname(e.target.value)} /></label>
          <label className="field"><span>Steps (event names, in order, comma-separated)</span><input className="input mono" value={steps} onChange={(e) => setSteps(e.target.value)} /><span className="hint">2–10 steps, completed within 24 hours.</span></label>
          {err ? <ErrorState error={err} /> : null}
        </div>
      </Dialog>
      <ConfirmDialog open={!!del} onClose={() => setDel(undefined)} title={`Delete funnel “${del?.name}”?`} scope={`${s.game?.name} · ${s.envKind}`} consequence="Its summaries stop being computed. Events aren't affected." confirmText="Delete funnel"
        onConfirm={async () => { try { await unwrap(lantern.DELETE("/lantern/api/orgs/{org}/games/{game}/envs/{env}/funnels/{funnel}", { params: { path: { ...p, funnel: del!.id } } })); setDel(undefined); await qc.invalidateQueries({ queryKey: ["l-funnels", s.envId] }); } catch (e) { toast(errText(e), true); } }} />
    </>
  );
}

function FunnelCard({ id, name, days, canEdit, onDelete }: { id: string; name: string; days: number; canEdit: boolean; onDelete: () => void }) {
  const s = useScope();
  const r = useQuery({ queryKey: ["l-funnel", s.envId, id, days],
    queryFn: () => unwrap(lantern.GET("/lantern/api/orgs/{org}/games/{game}/envs/{env}/funnels/{funnel}/results", { params: { path: { ...envPath(s), funnel: id }, query: { days } } })) });
  return (
    <div>
      <div className="row between"><b>{name}</b>{canEdit && <button className="btn btn-sm btn-ghost" onClick={onDelete}>Delete</button>}</div>
      <Q q={r}>{(res) => res.steps[0]?.players === 0 ? <p className="subtle">No players reached step 1 yet.</p> : (
        <ul className="list">{res.steps.map((st) => (
          <li key={st.name}><div className="row between"><span className="mono">{st.name}</span><span>{num(st.players)} · {pct(st.conversion, 0)}</span></div>
            <div className="meter" role="img" aria-label={`${pct(st.conversion, 0)} of step 1`}><span style={{ width: `${st.conversion * 100}%` }} /></div></li>
        ))}</ul>
      )}</Q>
    </div>
  );
}
