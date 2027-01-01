import { useState, type FormEvent } from "react";
import { useNavigate, useParams } from "@tanstack/react-router";
import { useQueryClient } from "@tanstack/react-query";
import { squire, unwrap } from "../../api/client";
import { usePermissions, deniedReason } from "../../lib/scope";
import { ErrorState } from "../../components/ui";

export function NewGame() {
  const { org } = useParams({ strict: false }) as { org: string };
  const perms = usePermissions(org);
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [name, setName] = useState("");
  const [error, setError] = useState<unknown>();
  const allowed = perms.can("manage_game", "");
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    try {
      const g = await unwrap(squire.POST("/squire/api/orgs/{org}/games", { params: { path: { org } }, body: { name } }));
      await qc.invalidateQueries({ queryKey: ["games", org] });
      navigate({ to: `/o/${org}/g/${g.id}/dev/get-started` });
    } catch (err) {
      setError(err);
    }
  };
  return (
    <>
      <div className="page-head"><div><h1>Create a game</h1><p>Each game gets a Development and a Production environment, each with its own public key.</p></div></div>
      <div className="card" style={{ maxWidth: 520 }}><div className="card-body">
        <form className="stack" onSubmit={submit}>
          <label className="field"><span>Game name</span>
            <input className="input" required maxLength={64} value={name} onChange={(e) => setName(e.target.value)} placeholder="Skyward Crew" />
          </label>
          {error ? <ErrorState error={error} /> : null}
          <button className="btn btn-primary" disabled={!allowed} title={allowed ? undefined : deniedReason(perms.role)}>Create game</button>
          {!allowed && perms.data && <p className="subtle">Only Owners and Admins create games.</p>}
        </form>
      </div></div>
    </>
  );
}
