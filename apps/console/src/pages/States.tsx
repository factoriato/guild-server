import { useEffect } from "react";
import { ConfirmDialog, Empty, ErrorState, Loading, StatusBadge } from "../components/ui";
import { ApiError } from "../api/client";
import { useState } from "react";

/** The state patterns used throughout the console (console-states.html). */
export function States() {
  useEffect(() => { document.body.className = "product-squire"; }, []);
  const [confirm, setConfirm] = useState(false);
  return (
    <main className="content" style={{ maxWidth: 960, margin: "0 auto" }}>
      <div className="page-head"><div><h1>State patterns</h1><p>Every screen uses these for loading, empty, error and observed health.</p></div></div>
      <div className="grid g-2">
        <div className="card"><div className="card-head"><h2>Observed status</h2></div><div className="card-body row" style={{ flexWrap: "wrap" }}>
          <StatusBadge status="unknown" /><StatusBadge status="healthy" /><StatusBadge status="degraded" /><StatusBadge status="down" />
          <p className="subtle">Unknown means never probed. Only observed state is shown.</p>
        </div></div>
        <div className="card"><div className="card-head"><h2>Loading</h2></div><div className="card-body"><Loading /></div></div>
        <div className="card"><div className="card-head"><h2>Empty</h2></div><div className="card-body"><Empty title="No players yet">Players appear when a game build signs in with the SDK.</Empty></div></div>
        <div className="card"><div className="card-head"><h2>Error</h2></div><div className="card-body"><ErrorState error={new ApiError(503, "unavailable", "Lantern isn't answering.")} retry={() => {}} /></div></div>
        <div className="card"><div className="card-head"><h2>Destructive action</h2></div><div className="card-body">
          <button className="btn btn-danger" onClick={() => setConfirm(true)}>Delete player…</button>
        </div></div>
      </div>
      <ConfirmDialog open={confirm} onClose={() => setConfirm(false)} title="Delete this player?" scope="p_8f3a21c4 on Skyward Crew · Production"
        consequence="Profile, storage and scores are deleted now; analytics within 30 days." typeToConfirm="p_8f3a21c4" confirmText="Delete p_8f3a21c4" onConfirm={() => setConfirm(false)} />
    </main>
  );
}
