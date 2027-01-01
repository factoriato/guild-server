import { useState } from "react";
import { Link } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { CheckCircle2, Circle, Copy } from "lucide-react";
import { lantern, squire, unwrap } from "../../api/client";
import { envPath, useScope } from "../../lib/scope";
import { Loading, toast } from "../../components/ui";

/** Observed onboarding: each step turns done only when Guild sees it happen. */
export function GetStarted() {
  const s = useScope();
  const p = envPath(s);
  const [engine, setEngine] = useState<"unity" | "godot">("unity");
  const poll = { refetchInterval: 5000 };
  const keys = useQuery({ queryKey: ["keys", s.envId], enabled: s.ready,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/keys", { params: { path: p } })) });
  const players = useQuery({ queryKey: ["players-first", s.envId], enabled: s.ready, ...poll,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/players", { params: { path: p, query: { limit: 20 } } })) });
  const config = useQuery({ queryKey: ["config", s.envId], enabled: s.ready, ...poll,
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games/{game}/envs/{env}/config", { params: { path: p } })) });
  const schema = useQuery({ queryKey: ["schema", s.envId], enabled: s.ready, ...poll,
    queryFn: () => unwrap(lantern.GET("/lantern/api/orgs/{org}/games/{game}/envs/{env}/schema", { params: { path: p } })) });
  if (!s.ready) return <Loading />;
  const pk = keys.data?.find((k) => k.kind === "public")?.display ?? "";
  const endpoint = window.location.origin;
  const base = `/o/${s.org}/g/${s.gameId}/${s.envSlug}`;
  const steps = [
    { done: true, title: "Create the game", body: `${s.game?.name} exists with Development and Production.` },
    { done: !!pk, title: "Copy the settings", body: "Project ID, public key and endpoint go into the SDK settings. The public key identifies the game; it isn't a secret." },
    { done: (players.data?.total ?? 0) > 0, title: "Sign in a test player from the SDK", body: "Run the sample scene. This step completes when the first player appears here." },
    { done: (players.data?.players ?? []).some((pl) => pl.storage_bytes > 0), title: "Save and reload player data", body: "Call Storage Save, restart, then Load." },
    { done: (config.data?.live_version ?? 0) > 0, title: "Publish a Remote Config value", body: "Guild observes publishes; reads from the game aren't tracked individually." },
    { done: (schema.data?.events.length ?? 0) > 0, title: "Send the first analytics event", body: "Lantern registers event names as they arrive." },
  ];
  const copy = (t: string) => navigator.clipboard?.writeText(t).then(() => toast("Copied"));
  const snippet = engine === "unity"
    ? `// Guild › Settings creates Assets/Guild/GuildSettings.asset\nawait Guild.Squire.Auth.SignInAnonymouslyAsync();\nawait Guild.Squire.Storage.SaveAsync("save.slot1", new { level = 3 });\nint chaos = Guild.Squire.RemoteConfig.Get("cabin_chaos_level", 3);\nGuild.Lantern.Track("level_complete", new { level = 3 });`
    : `# Project Settings › Guild creates res://guild_settings.tres\nawait Guild.squire.auth.sign_in_anonymously()\nawait Guild.squire.storage.save("save.slot1", {"level": 3})\nvar chaos = Guild.squire.remote_config.get_value("cabin_chaos_level", 3)\nGuild.lantern.track("level_complete", {"level": 3})`;
  return (
    <>
      <div className="page-head"><div><h1>Get started</h1><p>{steps.filter((x) => x.done).length} of {steps.length} steps observed in {s.envKind === "production" ? "Production" : "Development"}.</p></div></div>
      <div className="grid g-main-side">
        <div className="card"><div className="card-body">
          <ol className="checklist" style={{ listStyle: "none", padding: 0, margin: 0 }}>
            {steps.map((st, i) => (
              <li key={i} className="row" style={{ alignItems: "flex-start", padding: "10px 0", borderBottom: "1px solid var(--border)" }} data-step={i} data-done={st.done}>
                {st.done ? <CheckCircle2 color="var(--ok)" aria-label="Done" /> : <Circle color="var(--unknown)" aria-label="Not yet observed" />}
                <div><b>{st.title}</b><div className="muted">{st.body}</div></div>
              </li>
            ))}
          </ol>
          {(players.data?.total ?? 0) > 0 && <p className="mt-8"><Link className="btn btn-primary" to={`${base}/players`}>See your players</Link></p>}
        </div></div>
        <div className="stack">
          <div className="card"><div className="card-head"><h2>SDK settings</h2></div><div className="card-body">
            <dl className="kv">
              <dt>Project ID</dt><dd className="mono">{s.game?.project_id}</dd>
              <dt>Environment</dt><dd>{s.envKind}</dd>
              <dt>Endpoint</dt><dd className="mono wrap-anywhere">{endpoint}</dd>
              <dt>Public key</dt><dd className="mono wrap-anywhere">{pk || "—"} {pk && <button className="icon-btn" aria-label="Copy public key" onClick={() => copy(pk)} style={{ background: "none", cursor: "pointer" }}><Copy size={14} /></button>}</dd>
            </dl>
          </div></div>
          <div className="card"><div className="card-head"><h2>First calls</h2>
            <div className="segmented" role="tablist">
              <a href="#unity" role="tab" aria-selected={engine === "unity"} className={engine === "unity" ? "active" : ""} onClick={(e) => { e.preventDefault(); setEngine("unity"); }}>Unity</a>
              <a href="#godot" role="tab" aria-selected={engine === "godot"} className={engine === "godot" ? "active" : ""} onClick={(e) => { e.preventDefault(); setEngine("godot"); }}>Godot</a>
            </div></div>
            <div className="card-body"><pre tabIndex={0} className="code-block" style={{ whiteSpace: "pre-wrap" }}>{snippet}</pre></div>
          </div>
        </div>
      </div>
    </>
  );
}
