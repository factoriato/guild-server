import { useEffect, useRef, useState, type CSSProperties, type ReactNode } from "react";
import { Link, Outlet, useNavigate, useRouterState } from "@tanstack/react-router";
import { useQueryClient } from "@tanstack/react-query";
import {
  Activity, Bug, ChevronDown, ChevronsUpDown, CircleHelp, Database, FlaskConical, Filter, Flag, KeyRound, LayoutDashboard,
  LogOut, Menu as MenuIcon, Puzzle, Radio, RadioTower, Repeat, Rocket, Server, SlidersHorizontal, Split, Tag, UserCog, Users,
} from "lucide-react";
import { squire, unwrap } from "../api/client";
import { useMe, useScope } from "../lib/scope";
import { Toasts } from "./ui";

type Product = "squire" | "lantern" | "crossroads";

type NavItem = { label?: string; to?: string; icon?: ReactNode; text?: string; match?: string };

function navFor(product: Product, base: string, org: string): NavItem[] {
  switch (product) {
    case "lantern":
      return [
        { label: "Analytics" },
        { to: `${base}/lantern`, icon: <LayoutDashboard />, text: "Overview", match: "/lantern$" },
        { to: `${base}/lantern#retention`, icon: <Repeat />, text: "Retention" },
        { to: `${base}/lantern#funnels`, icon: <Filter />, text: "Funnels" },
        { to: `${base}/lantern#events`, icon: <Activity />, text: "Events" },
        { label: "Stability" },
        { to: `${base}/lantern/crashes`, icon: <Bug />, text: "Crashes & errors", match: "/lantern/crashes$" },
        { to: `${base}/lantern/crashes#releases`, icon: <Tag />, text: "Release health" },
      ];
    case "crossroads":
      return [
        { label: "Experiments" },
        { to: `${base}/crossroads`, icon: <Split />, text: "Experiments", match: "/crossroads(/exp_[^/]+)?$" },
        { to: `${base}/crossroads#rollouts`, icon: <Flag />, text: "Rollouts" },
      ];
  }
  return [
    { label: "Game" },
    { to: `${base}/overview`, icon: <LayoutDashboard />, text: "Overview", match: "/overview$" },
    { to: `${base}/get-started`, icon: <Rocket />, text: "Get started", match: "/get-started$" },
    { to: `${base}/players`, icon: <Users />, text: "Players", match: "/players$" },
    { to: `${base}/players#storage`, icon: <Database />, text: "Storage" },
    { to: `${base}/config`, icon: <SlidersHorizontal />, text: "Remote Config", match: "/config$" },
    { to: `${base}/modules`, icon: <Puzzle />, text: "Modules", match: "/modules$" },
    { to: `${base}/coop`, icon: <RadioTower />, text: "Co-op Sessions", match: "/coop(/[^/]+)?$" },
    { label: "Operations" },
    { to: `${base}/deployment`, icon: <Server />, text: "Deployment", match: "/deployment$" },
    { to: `${base}/deployment#keys`, icon: <KeyRound />, text: "API keys" },
    { label: "Organization" },
    { to: `/o/${org}/members`, icon: <UserCog />, text: "Members", match: "/members$" },
  ];
}

/** A button with a popover menu; closes on outside click, Escape or a choice. */
function Menu({ button, children, style, wrapStyle }: {
  button: (p: { open: boolean; toggle: () => void }) => ReactNode; children: ReactNode; style?: CSSProperties; wrapStyle?: CSSProperties;
}) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const close = (e: MouseEvent) => !ref.current?.contains(e.target as Node) && setOpen(false);
    const esc = (e: KeyboardEvent) => e.key === "Escape" && setOpen(false);
    document.addEventListener("mousedown", close);
    document.addEventListener("keydown", esc);
    return () => {
      document.removeEventListener("mousedown", close);
      document.removeEventListener("keydown", esc);
    };
  }, [open]);
  return (
    <div style={{ position: "relative", ...wrapStyle }} ref={ref}>
      {button({ open, toggle: () => setOpen(!open) })}
      <div className={`popover${open ? " open" : ""}`} role="menu" style={style} onClick={() => setOpen(false)}>{children}</div>
    </div>
  );
}

/** The console shell: sidebar, product switcher and scope always visible (UX review). */
export function Shell() {
  const path = useRouterState({ select: (s) => s.location.pathname });
  const hash = useRouterState({ select: (s) => s.location.hash });
  const me = useMe();
  const s = useScope();
  const qc = useQueryClient();
  const navigate = useNavigate();
  // The mobile drawer stays open only on the page where it was opened.
  const [navOpenAt, setNavOpenAt] = useState<string | null>(null);
  const navOpen = navOpenAt === path;

  const product: Product = path.includes("/lantern") ? "lantern" : path.includes("/crossroads") ? "crossroads" : "squire";
  useEffect(() => {
    document.body.className = `product-${product}`;
  }, [product]);

  const org = me.data?.orgs.find((o) => o.id === s.org);
  const base = s.gameId ? `/o/${s.org}/g/${s.gameId}/${s.envSlug}` : "";
  const isDev = s.envKind === "development";
  const items = base ? navFor(product, base, s.org) : [{ label: "Organization" }, { to: `/o/${s.org}/members`, icon: <UserCog />, text: "Members", match: "/members$" }];
  const swapEnv = (slug: string) => path.replace(`/${s.envSlug}/`, `/${slug}/`).replace(new RegExp(`/${s.envSlug}$`), `/${slug}`);
  const productHome = { squire: "/overview", lantern: "/lantern", crossroads: "/crossroads" };

  const signOut = async () => {
    await unwrap(squire.POST("/squire/api/auth/signout"));
    qc.clear();
    navigate({ to: "/signin" });
  };

  return (
    <div className={`app${navOpen ? " nav-open" : ""}`}>
      <aside className="sidebar" aria-label="Navigation">
        <div className="brand">
          <img className="brand-logo" src={`/logos/${product}-mark.svg`} width={28} height={28} alt="" />
          <div>{product[0].toUpperCase() + product.slice(1)}<small>{org?.name ?? "…"}</small></div>
        </div>
        {base && (
          <div className="product-switch" role="navigation" aria-label="Products">
            {(["squire", "lantern", "crossroads"] as Product[]).map((p) => (
              <Link key={p} to={base + productHome[p]} className={p === product ? "active" : ""} aria-current={p === product ? "page" : undefined}>
                <img src={`/logos/${p}-mark-small.svg`} width={18} height={18} alt="" />{p[0].toUpperCase() + p.slice(1)}
              </Link>
            ))}
          </div>
        )}
        <nav className="nav" aria-label="Sections">
          {items.map((it, i) => {
            if (it.label) return <div key={i} className="nav-label">{it.label}</div>;
            const [p, h] = it.to!.split("#");
            const active = h ? path === p && hash === h : !!it.match && new RegExp(it.match).test(path) && !hash;
            return (
              // The router's own active state ignores the hash by default, which lit up every anchor link on the page.
              <Link key={i} to={p} hash={h} activeOptions={{ exact: true, includeHash: true }} activeProps={{}} className={active ? "active" : ""} aria-current={active ? "page" : undefined}>
                {it.icon}{it.text}
              </Link>
            );
          })}
        </nav>
        <div className="sidebar-foot">
          <div className="avatar" aria-hidden>{(me.data?.user.name ?? "?").split(" ").map((w) => w[0]).join("").slice(0, 2)}</div>
          <div style={{ minWidth: 0 }}>
            <div style={{ fontWeight: 600 }}>{me.data?.user.name}</div>
            <div className="subtle" style={{ textTransform: "capitalize" }}>{org?.role}</div>
          </div>
          <Menu wrapStyle={{ marginLeft: "auto" }} style={{ top: "auto", bottom: 40, right: 0, left: "auto", width: 240 }}
            button={({ open, toggle }) => (
              <button className="icon-btn" aria-label="Account menu" aria-haspopup="menu" aria-expanded={open} onClick={toggle} style={{ background: "none", cursor: "pointer" }}>
                <ChevronsUpDown />
              </button>
            )}>
            {(me.data?.orgs ?? []).map((o) => (
              <Link key={o.id} className="item" role="menuitem" to="/o/$org" params={{ org: o.id }}>{o.name}<span className="subtle" style={{ marginLeft: "auto" }}>{o.role}</span></Link>
            ))}
            <button className="item" role="menuitem" onClick={signOut} style={{ width: "100%", background: "none", border: 0, cursor: "pointer", font: "inherit" }}>
              <LogOut />Sign out
            </button>
          </Menu>
        </div>
      </aside>
      <div className="main">
        <header className="topbar">
          <button className="icon-btn nav-toggle" aria-label="Open menu" onClick={() => setNavOpenAt(navOpen ? null : path)} style={{ background: "none", cursor: "pointer" }}><MenuIcon /></button>
          <div className="scope scope-org"><span className="label">Org</span> {org?.name ?? "…"}</div>
          {base && (
            <>
              <span className="scope-sep">/</span>
              <Menu style={{ left: 0 }} button={({ open, toggle }) => (
                <button className="scope" aria-haspopup="menu" aria-expanded={open} onClick={toggle} style={{ background: "none", border: 0, cursor: "pointer", font: "inherit" }}>
                  <span className="label">Game</span> {s.game?.name ?? "…"} <ChevronDown size={14} aria-hidden />
                </button>
              )}>
                <div className="pop-head">Games in {org?.name}</div>
                {(s.games.data ?? []).map((g) => (
                  <Link key={g.id} className={`item${g.id === s.gameId ? " active" : ""}`} role="menuitem" to={`/o/${s.org}/g/${g.id}/${s.envSlug}/overview`}>
                    {g.name}<span className="subtle mono" style={{ marginLeft: "auto" }}>{g.project_id}</span>
                  </Link>
                ))}
                <Link className="item" role="menuitem" to="/o/$org/new-game" params={{ org: s.org }}>+ New game</Link>
              </Menu>
              <span className="scope-sep">/</span>
              <Menu style={{ left: 0 }} button={({ open, toggle }) => (
                <button className={`env ${isDev ? "env-dev" : "env-prod"}`} aria-haspopup="menu" aria-expanded={open}
                  aria-label={`Environment: ${isDev ? "Development" : "Production"}. Change environment`} onClick={toggle}>
                  {isDev ? <FlaskConical size={13} aria-hidden /> : <Radio size={13} aria-hidden />}
                  {isDev ? "Development" : "Production · live"}<ChevronDown size={13} aria-hidden />
                </button>
              )}>
                <div className="pop-head">Environment for {s.game?.name}</div>
                <Link className={`item${!isDev ? " active" : ""}`} role="menuitem" to={swapEnv("prod")}><span className="env env-prod">Production</span><span className="subtle">Live players</span></Link>
                <Link className={`item${isDev ? " active" : ""}`} role="menuitem" to={swapEnv("dev")}><span className="env env-dev">Development</span><span className="subtle">Test data</span></Link>
              </Menu>
            </>
          )}
          <div className="spacer" />
          <a className="icon-btn" href="https://factoriato.com/guild/docs/" aria-label="Help and docs" target="_blank" rel="noreferrer"><CircleHelp /></a>
        </header>
        <main id="content" className="content">
          <Outlet />
        </main>
      </div>
      <Toasts />
    </div>
  );
}
