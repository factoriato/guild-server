import { useEffect } from "react";
import { useNavigate, useParams } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { ApiError, squire, unwrap } from "../api/client";
import { useGames, useMe } from "../lib/scope";
import { ErrorState, Loading } from "../components/ui";

/** "/": first-run setup, sign-in, or the first organization. */
export function Home() {
  const navigate = useNavigate();
  const setup = useQuery({ queryKey: ["setup"], queryFn: () => unwrap(squire.GET("/squire/api/setup")) });
  const me = useMe();
  useEffect(() => {
    if (setup.data?.needed) navigate({ to: "/setup", replace: true });
    else if (me.error instanceof ApiError && me.error.status === 401) navigate({ to: "/signin", replace: true });
    else if (me.data) {
      const org = me.data.orgs[0];
      if (org) navigate({ to: "/o/$org", params: { org: org.id }, replace: true });
    }
  }, [setup.data, me.data, me.error, navigate]);
  if (me.data && me.data.orgs.length === 0) {
    return (
      <div className="auth-wrap">
        <div className="card auth-card"><div className="card-body">
          <h1>No organization yet</h1>
          <p className="muted">Ask an organization Admin to invite you, or sign in with another account.</p>
        </div></div>
      </div>
    );
  }
  if (setup.error) return <div className="auth-wrap"><ErrorState error={setup.error} retry={() => setup.refetch()} /></div>;
  return <div className="auth-wrap"><Loading label="Opening Guild" /></div>;
}

/** "/o/$org": the first game, or create one. */
export function OrgHome() {
  const { org } = useParams({ strict: false }) as { org: string };
  const games = useGames(org);
  const navigate = useNavigate();
  useEffect(() => {
    if (!games.data) return;
    const g = games.data[0];
    if (g) navigate({ to: `/o/${org}/g/${g.id}/dev/get-started`, replace: true });
    else navigate({ to: "/o/$org/new-game", params: { org }, replace: true });
  }, [games.data, org, navigate]);
  if (games.error) return <ErrorState error={games.error} retry={() => games.refetch()} />;
  return <Loading label="Loading games" />;
}
