import { createRootRoute, createRoute, createRouter, Outlet, type AnyRoute } from "@tanstack/react-router";
import { Shell } from "./components/Shell";
import { Home, OrgHome } from "./pages/Home";
import { SignIn, Setup, AcceptInvite } from "./pages/auth/Auth";
import { NewGame } from "./pages/squire/NewGame";
import { Overview } from "./pages/squire/Overview";
import { GetStarted } from "./pages/squire/GetStarted";
import { Players } from "./pages/squire/Players";
import { RemoteConfig } from "./pages/squire/RemoteConfig";
import { Modules } from "./pages/squire/Modules";
import { Coop, CoopSession } from "./pages/squire/Coop";
import { Deployment } from "./pages/squire/Deployment";
import { Members } from "./pages/squire/Members";
import { LanternOverview } from "./pages/lantern/LanternOverview";
import { LanternCrashes } from "./pages/lantern/LanternCrashes";
import { Experiments } from "./pages/crossroads/Experiments";
import { ExperimentDetail } from "./pages/crossroads/ExperimentDetail";
import { States } from "./pages/States";

const root = createRootRoute({ component: () => <Outlet /> });

const r = (path: string, component: () => React.ReactNode, parent: AnyRoute = root) =>
  createRoute({ getParentRoute: () => parent, path, component });

const index = r("/", Home);
const signin = r("/signin", SignIn);
const setup = r("/setup", Setup);
const invite = r("/invite/$token", AcceptInvite);
const states = r("/states", States);

const orgLayout = createRoute({ getParentRoute: () => root, path: "/o/$org", component: Shell });
const orgHome = r("/", OrgHome, orgLayout);
const members = r("/members", Members, orgLayout);
const newGame = r("/new-game", NewGame, orgLayout);

const env = createRoute({ getParentRoute: () => orgLayout, path: "/g/$game/$env", component: () => <Outlet /> });
const pages = [
  r("/overview", Overview, env),
  r("/get-started", GetStarted, env),
  r("/players", Players, env),
  r("/config", RemoteConfig, env),
  r("/modules", Modules, env),
  r("/coop", Coop, env),
  r("/coop/$lobby", CoopSession, env),
  r("/deployment", Deployment, env),
  r("/lantern", LanternOverview, env),
  r("/lantern/crashes", LanternCrashes, env),
  r("/crossroads", Experiments, env),
  r("/crossroads/$experiment", ExperimentDetail, env),
];

export const routeTree = root.addChildren([
  index, signin, setup, invite, states,
  orgLayout.addChildren([orgHome, members, newGame, env.addChildren(pages)]),
]);

// Routes aren't registered for strict typing: console paths are built from
// the current scope at runtime.
export const router = createRouter({ routeTree, defaultPreload: false });
