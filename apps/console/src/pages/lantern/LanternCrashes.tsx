import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { lantern, unwrap } from "../../api/client";
import { envPath, useScope } from "../../lib/scope";
import { day, num, pct, utc } from "../../lib/format";
import { Drawer, Empty, Loading, Q } from "../../components/ui";

export function LanternCrashes() {
  const s = useScope();
  const p = envPath(s);
  const [days, setDays] = useState(7);
  const groups = useQuery({ queryKey: ["l-crashes", s.envId, days], enabled: s.ready,
    queryFn: () => unwrap(lantern.GET("/lantern/api/orgs/{org}/games/{game}/envs/{env}/crashes", { params: { path: p, query: { days } } })) });
  const releases = useQuery({ queryKey: ["l-releases", s.envId, days], enabled: s.ready,
    queryFn: () => unwrap(lantern.GET("/lantern/api/orgs/{org}/games/{game}/envs/{env}/release-health", { params: { path: p, query: { days } } })) });
  const [open, setOpen] = useState<string>();
  if (!s.ready) return <Loading />;
  return (
    <>
      <div className="page-head">
        <div><h1>Crashes &amp; errors</h1><p>Grouped by signature (exception type + top 5 frames). After 1,000 reports a day per group, 1 in 100 payloads is stored.</p></div>
        <div className="segmented" role="tablist" aria-label="Period">
          {[1, 7, 30].map((n) => <a key={n} href="#" role="tab" aria-selected={days === n} className={days === n ? "active" : ""} onClick={(e) => { e.preventDefault(); setDays(n); }}>{n === 1 ? "24 h" : `${n} days`}</a>)}
        </div>
      </div>
      <div className="card">
        <Q q={groups} empty={(g) => g.length === 0 && <Empty title="No crashes or errors reported">The SDKs capture unhandled exceptions and errors automatically.</Empty>}>{(g) => (
          <div className="table-wrap"><table className="table">
            <thead><tr><th>Issue</th><th className="right">Reports</th><th className="right">Players</th><th className="col-opt">Builds</th><th className="col-opt">Seen</th></tr></thead>
            <tbody>{g.map((c) => (
              <tr key={c.signature}>
                <td><button style={{ background: "none", border: 0, cursor: "pointer", padding: 0, textAlign: "left" }} onClick={() => setOpen(c.signature)}>
                  <b>{c.exception_type}</b> <span className="muted">{c.message}</span><div className="subtle mono">{c.top_frame}</div></button></td>
                <td className="right num">{num(c.reports)}</td><td className="right num">{num(c.players)}</td>
                <td className="col-opt">{c.builds.join(", ")}</td><td className="col-opt">{day(c.first_seen)} – {day(c.last_seen)}</td>
              </tr>
            ))}</tbody>
          </table></div>
        )}</Q>
      </div>
      <div className="card" id="releases" style={{ marginTop: 16 }}><div className="card-head"><h2>Release health</h2><span className="subtle">Crash-free sessions per build</span></div>
        <Q q={releases} empty={(r) => r.length === 0 && <div className="card-body"><Empty title="No sessions yet" /></div>}>{(r) => (
          <div className="table-wrap"><table className="table">
            <thead><tr><th>Version</th><th>Build</th><th className="right">Sessions</th><th className="right">Crash-free</th><th className="right">Crashes</th></tr></thead>
            <tbody>{r.map((b) => (
              <tr key={b.app_version + b.build}><td>{b.app_version || "—"}</td><td className="mono">{b.build || "—"}</td><td className="right num">{num(b.sessions)}</td>
                <td className="right">{b.sessions === 0 ? <span className="subtle">No sessions</span> : <span className={`badge ${b.crash_free_sessions >= 0.995 ? "b-ok" : b.crash_free_sessions >= 0.98 ? "b-warn" : "b-err"}`}>{pct(b.crash_free_sessions, 2)}</span>}</td>
                <td className="right num">{num(b.crashes)}</td></tr>
            ))}</tbody>
          </table></div>
        )}</Q>
      </div>
      {open && <CrashDrawer signature={open} onClose={() => setOpen(undefined)} />}
    </>
  );
}

function CrashDrawer({ signature, onClose }: { signature: string; onClose: () => void }) {
  const s = useScope();
  const p = { ...envPath(s), signature };
  const g = useQuery({ queryKey: ["l-crash", s.envId, signature], queryFn: () => unwrap(lantern.GET("/lantern/api/orgs/{org}/games/{game}/envs/{env}/crashes/{signature}", { params: { path: p } })) });
  const [report, setReport] = useState<string>();
  const payload = useQuery({ queryKey: ["l-crash-report", signature, report], enabled: !!report,
    queryFn: () => unwrap(lantern.GET("/lantern/api/orgs/{org}/games/{game}/envs/{env}/crashes/{signature}/reports/{report}", { params: { path: { ...p, report: report! } } })) });
  return (
    <Drawer open onClose={onClose} title="Crash group">
      <Q q={g}>{(d) => (
        <div className="stack">
          <div><b>{d.group.exception_type}</b><p className="muted">{d.group.message}</p><p className="mono subtle wrap-anywhere">{d.group.top_frame}</p></div>
          <dl className="kv"><dt>Reports</dt><dd>{num(d.group.reports)}</dd><dt>Players</dt><dd>{num(d.group.players)}</dd><dt>Signature</dt><dd className="mono wrap-anywhere">{signature}</dd></dl>
          <h3>Recent reports</h3>
          <ul className="list">{d.samples.map((r) => (
            <li key={r.report_id} className="row between">
              <span>{utc(r.ts)} · {r.app_version} ({r.build}) · {r.platform}</span>
              {r.payload_stored ? <button className="btn btn-sm" onClick={() => setReport(r.report_id)}>View</button> : <span className="subtle">sampled</span>}
            </li>
          ))}</ul>
          {report && <Q q={payload}>{(pl) => <pre tabIndex={0} className="code-block" style={{ maxHeight: 320, overflow: "auto", whiteSpace: "pre-wrap" }}>{JSON.stringify(pl.payload, null, 2)}</pre>}</Q>}
        </div>
      )}</Q>
    </Drawer>
  );
}
