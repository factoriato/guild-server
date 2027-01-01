import { useQuery, useQueryClient } from "@tanstack/react-query";
import { RadioTower, SlidersHorizontal, Trophy } from "lucide-react";
import { squire, unwrap } from "../../api/client";
import { deniedReason, usePermissions, useScope } from "../../lib/scope";
import { ago } from "../../lib/format";
import { Loading, Q, Toggle, errText, toast } from "../../components/ui";

const meta: Record<string, { icon: React.ReactNode; tint: string; about: string }> = {
  remote_config: { icon: <SlidersHorizontal />, tint: "mi-teal", about: "Typed values with drafts, publish, history and rollback. Part of Squire core." },
  leaderboards: { icon: <Trophy />, tint: "mi-amber", about: "Boards with daily, weekly or monthly resets, ranks and neighbours, optional server-only scores." },
  coop_sessions: { icon: <RadioTower />, tint: "mi-blue", about: "Lobbies with 6-character join codes, 2–8 players, host-authoritative, relayed through Guild's relay." },
};

/** Built-in modules and their switches. There is no catalog in v1. */
export function Modules() {
  const s = useScope();
  const qc = useQueryClient();
  const perms = usePermissions(s.org);
  const list = useQuery({ queryKey: ["modules", s.gameId], enabled: !!s.gameId,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/modules", { params: { path: { org: s.org, game: s.gameId } } })) });
  if (!s.ready) return <Loading />;
  const can = perms.can("toggle_modules", "");
  const set = async (module: "leaderboards" | "coop_sessions", enabled: boolean) => {
    try {
      await unwrap(squire.PUT("/squire/api/orgs/{org}/games/{game}/modules/{module}", { params: { path: { org: s.org, game: s.gameId, module } }, body: { enabled } }));
      toast(`${enabled ? "Switched on" : "Switched off"} for ${s.game?.name}`);
      await qc.invalidateQueries({ queryKey: ["modules", s.gameId] });
    } catch (e) {
      toast(errText(e), true);
    }
  };
  return (
    <>
      <div className="page-head"><div><h1>Modules</h1><p>Built-in modules for {s.game?.name}. Switches apply to both environments. A switched-off module's calls return “module disabled”.</p></div></div>
      <Q q={list}>{(mods) => (
        <div className="grid g-3">
          {mods.map((m) => (
            <div key={m.module} className="card"><div className="card-body stack">
              <div className="row between">
                <div className="row"><span className={`mod-icon ${meta[m.module]?.tint}`} aria-hidden>{meta[m.module]?.icon}</span><h2 style={{ fontSize: 16 }}>{m.name}</h2></div>
                {m.always_on ? <span className="badge b-ok">Always on</span> : (
                  <Toggle on={m.enabled} label={`${m.name} for ${s.game?.name}`} disabled={!can} title={can ? undefined : deniedReason(perms.role)}
                    onChange={(v) => set(m.module as "leaderboards" | "coop_sessions", v)} />
                )}
              </div>
              <p className="muted">{meta[m.module]?.about}</p>
              <div className="subtle">{m.always_on ? "Included with Squire" : m.enabled ? `On since ${ago(m.changed_at)}` : "Off"}</div>
            </div></div>
          ))}
        </div>
      )}</Q>
      {!can && perms.data && <p className="subtle" style={{ marginTop: 12 }}>Only Owners and Admins switch modules.</p>}
    </>
  );
}
