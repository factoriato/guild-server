import { useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { squire, unwrap } from "../../api/client";
import { deniedReason, envPath, usePermissions, useScope } from "../../lib/scope";
import { ago, bytes, num, pct, utc } from "../../lib/format";
import { ConfirmDialog, Empty, Loading, Q, Stat, errText, toast } from "../../components/ui";

const stateBadge = (st: string) => <span className={`badge ${st === "in_game" ? "b-ok" : st === "open" ? "b-info" : "b-unknown"}`}>{st === "in_game" ? "In game" : st === "open" ? "Open" : "Closed"}</span>;

export function Coop() {
  const s = useScope();
  const p = envPath(s);
  const [state, setState] = useState<"" | "open" | "in_game" | "closed">("");
  const summary = useQuery({ queryKey: ["coop-summary", s.envId], enabled: s.ready, refetchInterval: 15_000,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/coop/summary", { params: { path: p } })) });
  const lobbies = useQuery({ queryKey: ["coop-lobbies", s.envId, state], enabled: s.ready, refetchInterval: 15_000,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/coop/lobbies", { params: { path: p, query: state ? { state } : {} } })) });
  if (!s.ready) return <Loading />;
  const base = `/o/${s.org}/g/${s.gameId}/${s.envSlug}`;
  const sm = summary.data;
  const observed = (sm?.samples ?? 0) > 0;
  return (
    <>
      <div className="page-head"><div><h1>Co-op Sessions</h1><p>Region <span className="mono">{sm?.region ?? "…"}</span> · last {sm?.window_minutes ?? 10} minutes of relay telemetry</p></div></div>
      <div className="grid g-4" style={{ marginBottom: 16 }}>
        <Stat label="Players in sessions" value={sm ? num(sm.players) : "—"} sub={`${num(sm?.sessions)} sessions reporting`} />
        <Stat label="Lobbies" value={sm ? `${num(sm.in_game_lobbies)} in game` : "—"} sub={`${num(sm?.open_lobbies)} open`} />
        <Stat label="RTT p50 / p95" value={observed ? `${Math.round(sm!.rtt_p50_ms)} / ${Math.round(sm!.rtt_p95_ms)} ms` : "—"} sub={observed ? `Loss ${sm!.loss_pct.toFixed(1)}%` : "No telemetry observed yet"} />
        <Stat label="Relayed" value={observed ? pct(sm!.relayed_share, 0) : "—"} sub={`${bytes(sm?.relay_bytes)} relay traffic · direct P2P coming soon`} />
      </div>
      <div className="card">
        <div className="toolbar">
          <div className="segmented" role="tablist" aria-label="Filter by state">
            {([["", "All"], ["in_game", "In game"], ["open", "Open"], ["closed", "Closed"]] as const).map(([v, l]) => (
              <a key={v} href="#" role="tab" aria-selected={state === v} className={state === v ? "active" : ""} onClick={(e) => { e.preventDefault(); setState(v); }}>{l}</a>
            ))}
          </div>
        </div>
        <Q q={lobbies} empty={(d) => d.length === 0 && <Empty title="No sessions">Lobbies appear when a game build calls CoopSessions.CreateLobby. Switch the module on under Modules first.</Empty>}>{(d) => (
          <div className="table-wrap"><table className="table">
            <thead><tr><th>Code</th><th>State</th><th>Players</th><th className="col-opt">Host</th><th className="col-opt">Region</th><th>Created</th></tr></thead>
            <tbody>{d.map((l) => (
              <tr key={l.id}>
                <td><Link className="mono" to={`${base}/coop/${l.id}`} style={{ textDecoration: "underline" }}>{l.code}</Link></td>
                <td>{stateBadge(l.state)}{l.close_reason && <span className="subtle"> · {l.close_reason.replaceAll("_", " ")}</span>}</td>
                <td>{l.members}/{l.max_players}</td>
                <td className="col-opt mono">{l.host_player_id || "—"}</td>
                <td className="col-opt">{l.region}</td>
                <td>{ago(l.created_at)}</td>
              </tr>
            ))}</tbody>
          </table></div>
        )}</Q>
      </div>
    </>
  );
}

export function CoopSession() {
  const s = useScope();
  const { lobby } = useParams({ strict: false }) as { lobby: string };
  const p = { ...envPath(s), lobby };
  const qc = useQueryClient();
  const navigate = useNavigate();
  const perms = usePermissions(s.org);
  const detail = useQuery({ queryKey: ["coop-lobby", s.envId, lobby], enabled: s.ready, refetchInterval: 10_000,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/coop/lobbies/{lobby}", { params: { path: p } })) });
  const [kick, setKick] = useState<string>();
  const [end, setEnd] = useState(false);
  const [err, setErr] = useState<unknown>();
  if (!s.ready) return <Loading />;
  const admin = perms.can("player_admin", s.envKind);
  const scope = (d?: { code: string }) => `Session ${d?.code ?? ""} on ${s.game?.name} · ${s.envKind === "production" ? "Production" : "Development"}`;
  return (
    <Q q={detail}>{(d) => {
      const l = d.lobby;
      const byPlayer = new Map<string, typeof d.stats>();
      for (const st of d.stats) byPlayer.set(st.player_id, [...(byPlayer.get(st.player_id) ?? []), st]);
      return (
        <>
          <div className="page-head">
            <div><h1>Session <span className="mono">{l.code}</span></h1><p>{stateBadge(l.state)} · {l.members.length}/{l.max_players} players · region {l.region} · started {l.started_at ? utc(l.started_at) : "not yet"}</p></div>
            {l.state !== "closed" && <button className="btn btn-danger" disabled={!admin} title={admin ? undefined : deniedReason(perms.role)} onClick={() => setEnd(true)}>End session</button>}
          </div>
          <div className="grid g-main-side">
            <div className="card"><div className="card-head"><h2>Players</h2></div>
              <div className="table-wrap"><table className="table">
                <thead><tr><th>Slot</th><th>Player</th><th>Connection</th><th className="right">RTT</th><th className="right">Loss</th><th /></tr></thead>
                <tbody>{l.members.length === 0 ? <tr><td colSpan={6} className="subtle">Nobody is in this session.</td></tr> : l.members.map((m) => {
                  const last = byPlayer.get(m.player_id)?.[0];
                  return (
                    <tr key={m.player_id}>
                      <td>{m.slot}{m.player_id === l.host_player_id && <span className="tag" style={{ marginLeft: 6 }}>host</span>}</td>
                      <td className="mono">{m.player_id}{m.display_name && <span className="subtle"> · {m.display_name}</span>}</td>
                      <td>{m.connection === "unknown" ? <span className="badge b-unknown">Unknown</span> : <span className="badge b-info">{m.connection}</span>}</td>
                      <td className="right">{last ? `${last.rtt_ms} ms` : "—"}</td>
                      <td className="right">{last ? `${last.loss_pct.toFixed(1)}%` : "—"}</td>
                      <td className="right">{l.state !== "closed" && <button className="btn btn-sm" disabled={!admin} onClick={() => setKick(m.player_id)}>Kick</button>}</td>
                    </tr>
                  );
                })}</tbody>
              </table></div>
            </div>
            <div className="card"><div className="card-head"><h2>Troubleshooting</h2></div><div className="card-body stack">
              {d.stats.length === 0 ? <p className="subtle">The relay hasn't reported telemetry for this session yet (it reports every 10 s while players are connected).</p> : (
                <ul className="list">{[...byPlayer.entries()].map(([pid, st]) => {
                  const avg = st.reduce((a, x) => a + x.rtt_ms, 0) / st.length;
                  const loss = st.reduce((a, x) => a + x.loss_pct, 0) / st.length;
                  return <li key={pid}><span className="mono">{pid}</span><div className="subtle">avg RTT {Math.round(avg)} ms · loss {loss.toFixed(1)}% · {bytes(st.reduce((a, x) => a + x.bytes_in + x.bytes_out, 0))} relayed · {st.length} samples</div>
                    {(avg > 150 || loss > 3) && <div className="err-text">High {avg > 150 ? "latency" : "packet loss"}: check the player's network, or try another region when more are available.</div>}</li>;
                })}</ul>
              )}
              <p className="subtle">Invite link: <span className="mono wrap-anywhere">{l.invite_link}</span></p>
            </div></div>
          </div>
          <ConfirmDialog open={!!kick} onClose={() => setKick(undefined)} title={`Kick ${kick}?`} scope={scope(l)} error={err}
            consequence="The player is removed from the session and the relay disconnects them. They can rejoin with the code unless the session is full."
            confirmText="Kick player" onConfirm={async () => {
              try {
                await unwrap(squire.POST("/squire/api/orgs/{org}/games/{game}/envs/{env}/coop/lobbies/{lobby}/kick", { params: { path: p }, body: { player_id: kick! } }));
                setKick(undefined);
                toast("Player kicked");
                await qc.invalidateQueries({ queryKey: ["coop-lobby", s.envId, lobby] });
              } catch (e) { setErr(e); }
            }} />
          <ConfirmDialog open={end} onClose={() => setEnd(false)} title={`End session ${l.code}?`} scope={scope(l)} error={err} typeToConfirm={l.code}
            consequence="Everyone is disconnected and the session closes. This can't be undone." confirmText={`End ${l.code}`}
            onConfirm={async (c) => {
              try {
                await unwrap(squire.POST("/squire/api/orgs/{org}/games/{game}/envs/{env}/coop/lobbies/{lobby}/end", { params: { path: p }, body: { confirm: c } }));
                toast("Session ended");
                navigate({ to: `/o/${s.org}/g/${s.gameId}/${s.envSlug}/coop` });
              } catch (e) { setErr(e); toast(errText(e), true); }
            }} />
        </>
      );
    }}</Q>
  );
}
