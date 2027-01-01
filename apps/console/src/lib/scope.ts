import { useQuery } from "@tanstack/react-query";
import { useParams } from "@tanstack/react-router";
import { squire, unwrap } from "../api/client";
import type { components } from "../api/squire.gen";

export type Game = components["schemas"]["Game"];
export type EnvKind = "development" | "production";
export type Action =
  | "read" | "export_players" | "edit_data" | "edit_draft" | "publish" | "player_admin"
  | "public_keys" | "server_keys" | "toggle_modules" | "manage_game" | "manage_members" | "manage_org";

export function useMe() {
  return useQuery({ queryKey: ["me"], queryFn: () => unwrap(squire.GET("/squire/api/me")), retry: false, staleTime: 60_000 });
}

export function useGames(org: string) {
  return useQuery({
    queryKey: ["games", org],
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/games", { params: { path: { org } } })),
    enabled: !!org,
  });
}

/** The scope from the URL: /o/$org/g/$game/$env (env is "dev" or "prod"). */
export function useScope() {
  const params = useParams({ strict: false }) as { org?: string; game?: string; env?: string };
  const org = params.org ?? "";
  const gameId = params.game ?? "";
  const envKind: EnvKind = params.env === "dev" ? "development" : "production";
  const games = useGames(org);
  const game = games.data?.find((g) => g.id === gameId);
  const envId = game?.environments.find((e) => e.kind === envKind)?.id ?? "";
  return { org, gameId, game, envKind, envSlug: params.env === "dev" ? "dev" : "prod", envId, games, ready: !!envId };
}

/** Path params for environment-scoped API calls. */
export function envPath(s: { org: string; gameId: string; envId: string }) {
  return { org: s.org, game: s.gameId, env: s.envId };
}

export function usePermissions(org: string) {
  const q = useQuery({
    queryKey: ["permissions", org],
    queryFn: () => unwrap(squire.GET("/squire/api/orgs/{org}/permissions", { params: { path: { org } } })),
    enabled: !!org,
    staleTime: 60_000,
  });
  const can = (action: Action, env: EnvKind | "" = "production") => {
    const row = q.data?.actions.find((a) => a.action === action);
    if (!row) return false;
    return env === "development" ? row.development : row.production;
  };
  return { ...q, can, role: q.data?.role };
}

/** Why a control is disabled, for the tooltip next to it. */
export function deniedReason(role?: string) {
  return role ? `Your role (${role}) can't do this here.` : "Checking your permissions…";
}
