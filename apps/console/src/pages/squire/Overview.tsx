import { Link } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { AlertTriangle, CheckCircle2 } from "lucide-react";
import { crossroads, squire, unwrap } from "../../api/client";
import { envPath, useScope } from "../../lib/scope";
import { ago, bytes, num } from "../../lib/format";
import { Loading, Q, Stat, StatusBadge, type Health } from "../../components/ui";

const metricLabel: Record<string, string> = {
  requests: "Requests", events_ingested: "Events ingested", events_sampled_out: "Events sampled out",
  storage_bytes: "Storage", relay_bytes: "Relay traffic", crash_reports: "Crash reports",
};

export function Overview() {
  const s = useScope();
  const p = envPath(s);
  const health = useQuery({ queryKey: ["health", s.envId], enabled: s.ready, refetchInterval: 30_000,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/health", { params: { path: p } })) });
  const usage = useQuery({ queryKey: ["usage", s.envId], enabled: s.ready,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/usage", { params: { path: p, query: { days: 30 } } })) });
  const players = useQuery({ queryKey: ["players-count", s.envId], enabled: s.ready,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/players", { params: { path: p, query: { limit: 1 } } })) });
  const exps = useQuery({ queryKey: ["experiments", s.envId], enabled: s.ready,
    queryFn: () => unwrap(crossroads.GET("/crossroads/api/orgs/{org}/games/{game}/envs/{env}/experiments", { params: { path: p } })) });
  if (!s.ready) return <Loading />;
  const base = `/o/${s.org}/g/${s.gameId}/${s.envSlug}`;
  const attention: { text: string; to: string }[] = [];
  for (const c of health.data ?? []) {
    if (c.status === "degraded" || c.status === "down") attention.push({ text: `${c.component} is ${c.status}${c.error ? `: ${c.error}` : ""}`, to: `${base}/deployment` });
  }
  for (const e of exps.data ?? []) {
    if (e.pause_reason?.startsWith("guardrail")) attention.push({ text: `${e.kind === "rollout" ? "Rollout" : "Experiment"} ${e.key}: ${e.pause_reason}`, to: `${base}/crossroads/${e.id}` });
  }
  const totals = new Map<string, number>();
  for (const d of usage.data?.days ?? []) {
    totals.set(d.metric, d.metric === "storage_bytes" ? d.value : (totals.get(d.metric) ?? 0) + d.value);
  }
  return (
    <>
      <div className="page-head"><div><h1>Overview</h1><p>{s.game?.name} · {s.envKind === "production" ? "Production" : "Development"} · project <span className="mono">{s.game?.project_id}</span></p></div></div>
      <div className="grid g-3" style={{ marginBottom: 16 }}>
        <Stat label="Players" value={players.data ? num(players.data.total) : "—"} sub="In this environment" />
        <Stat label="Requests (30 days)" value={usage.data ? num(totals.get("requests") ?? 0) : "—"} sub="Game API calls, metered" />
        <Stat label="Player storage" value={usage.data ? bytes(totals.get("storage_bytes") ?? 0) : "—"} sub="Measured hourly" />
      </div>
      <div className="grid g-main-side">
        <div className="card">
          <div className="card-head"><h2>Needs attention</h2></div>
          <div className="card-body">
            {health.isLoading ? <Loading /> : attention.length === 0 ? (
              <p className="row"><CheckCircle2 color="var(--ok)" aria-hidden /> Nothing needs attention in what Guild observes.</p>
            ) : (
              <ul className="list">
                {attention.map((a, i) => (
                  <li key={i} className="row"><AlertTriangle color="var(--warn)" aria-hidden /><Link to={a.to}>{a.text}</Link></li>
                ))}
              </ul>
            )}
          </div>
        </div>
        <div className="card">
          <div className="card-head"><h2>Health</h2><span className="subtle">Probed every 30 s</span></div>
          <div className="card-body">
            <Q q={health}>{(cs) => (
              <ul className="list">
                {cs.map((c) => (
                  <li key={c.component} className="row between">
                    <span className="mono" style={{ fontSize: 12.5 }}>{c.component}</span>
                    <span className="row"><StatusBadge status={c.status as Health} /><span className="subtle">{c.checked_at ? ago(c.checked_at) : "never probed"}</span></span>
                  </li>
                ))}
              </ul>
            )}</Q>
          </div>
        </div>
      </div>
      <div className="card" style={{ marginTop: 16 }}>
        <div className="card-head"><h2>Usage this month</h2><span className="subtle">Self-hosted: metered, unlimited unless a limit is set</span></div>
        <div className="card-body">
          <Q q={usage}>{(u) => (
            <div className="table-wrap"><table className="table">
              <thead><tr><th>Metric</th><th className="right">Used this month</th><th className="right">Limit</th></tr></thead>
              <tbody>{u.limits.map((l) => (
                <tr key={l.metric}>
                  <td>{metricLabel[l.metric] ?? l.metric}</td>
                  <td className="right num">{l.metric.endsWith("bytes") ? bytes(l.used_this_month) : num(l.used_this_month)}</td>
                  <td className="right">{l.limit < 0 ? <span className="subtle">Unlimited</span> : num(l.limit)}</td>
                </tr>
              ))}</tbody>
            </table></div>
          )}</Q>
        </div>
      </div>
    </>
  );
}
