import { useEffect, useState, type FormEvent } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { primeCsrf, squire, unwrap } from "../../api/client";
import { ErrorState, Loading } from "../../components/ui";

function AuthFrame({ title, children, sub }: { title: string; sub?: string; children: React.ReactNode }) {
  useEffect(() => { document.body.className = "product-guild"; void primeCsrf(); }, []);
  return (
    <div className="auth-wrap">
      <div className="auth-card stack">
        <img src="/logos/guild-lockup.svg" alt="Guild" height={32} style={{ alignSelf: "flex-start" }} />
        <div className="card"><div className="card-body stack">
          <div><h1>{title}</h1>{sub && <p className="muted">{sub}</p>}</div>
          {children}
        </div></div>
      </div>
    </div>
  );
}

function Field({ label, ...p }: React.InputHTMLAttributes<HTMLInputElement> & { label: string }) {
  return <label className="field"><span>{label}</span><input className="input" {...p} /></label>;
}

export function SignIn() {
  const navigate = useNavigate();
  const qc = useQueryClient();
  const [mode, setMode] = useState<"signin" | "signup">("signin");
  const [form, setForm] = useState({ email: "", password: "", name: "" });
  const [error, setError] = useState<unknown>();
  const [busy, setBusy] = useState(false);
  const setup = useQuery({ queryKey: ["setup"], queryFn: () => unwrap(squire.GET("/squire/api/setup")) });
  useEffect(() => { if (setup.data?.needed) navigate({ to: "/setup", replace: true }); }, [setup.data, navigate]);
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(undefined);
    try {
      await primeCsrf();
      if (mode === "signin") await unwrap(squire.POST("/squire/api/auth/signin", { body: { email: form.email, password: form.password } }));
      else await unwrap(squire.POST("/squire/api/auth/signup", { body: { email: form.email, password: form.password, name: form.name } }));
      await qc.invalidateQueries();
      navigate({ to: "/" });
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  };
  return (
    <AuthFrame title={mode === "signin" ? "Sign in to Guild" : "Create an account"}
      sub={mode === "signup" ? "On this server, accounts are usually created from an invite link." : undefined}>
      <div className="tabs" role="tablist">
        <button role="tab" aria-selected={mode === "signin"} className={mode === "signin" ? "active" : ""} onClick={() => setMode("signin")} style={{ background: "none", border: 0, font: "inherit", cursor: "pointer" }}>Sign in</button>
        <button role="tab" aria-selected={mode === "signup"} className={mode === "signup" ? "active" : ""} onClick={() => setMode("signup")} style={{ background: "none", border: 0, font: "inherit", cursor: "pointer" }}>Create account</button>
      </div>
      <form className="stack" onSubmit={submit}>
        {mode === "signup" && <Field label="Name" autoComplete="name" required value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} />}
        <Field label="Email" type="email" autoComplete="email" required value={form.email} onChange={(e) => setForm({ ...form, email: e.target.value })} />
        <Field label="Password" type="password" autoComplete={mode === "signin" ? "current-password" : "new-password"} required minLength={mode === "signup" ? 10 : undefined}
          value={form.password} onChange={(e) => setForm({ ...form, password: e.target.value })} />
        {error ? <ErrorState error={error} /> : null}
        <button className="btn btn-primary" disabled={busy}>{busy ? "Working…" : mode === "signin" ? "Sign in" : "Create account"}</button>
      </form>
    </AuthFrame>
  );
}

/** First-run setup: creates the owner account and organization. */
export function Setup() {
  const navigate = useNavigate();
  const qc = useQueryClient();
  const setup = useQuery({ queryKey: ["setup"], queryFn: () => unwrap(squire.GET("/squire/api/setup")) });
  const [f, setF] = useState({ name: "", email: "", password: "", org_name: "", setup_token: "" });
  const [error, setError] = useState<unknown>();
  const [busy, setBusy] = useState(false);
  useEffect(() => { if (setup.data && !setup.data.needed) navigate({ to: "/signin", replace: true }); }, [setup.data, navigate]);
  if (setup.isLoading) return <AuthFrame title="Set up Guild"><Loading /></AuthFrame>;
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(undefined);
    try {
      await primeCsrf();
      await unwrap(squire.POST("/squire/api/setup", { body: { ...f, setup_token: f.setup_token || undefined } }));
      await qc.invalidateQueries();
      navigate({ to: "/" });
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  };
  return (
    <AuthFrame title="Set up Guild" sub="Create the owner account and your organization. This runs once.">
      <form className="stack" onSubmit={submit}>
        {setup.data?.token_required && (
          <Field label="Setup token (printed in the Squire server log: ./guild logs squire)" required autoComplete="off" spellCheck={false}
            value={f.setup_token} onChange={(e) => setF({ ...f, setup_token: e.target.value })} />
        )}
        <Field label="Your name" autoComplete="name" required value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} />
        <Field label="Email" type="email" autoComplete="email" required value={f.email} onChange={(e) => setF({ ...f, email: e.target.value })} />
        <Field label="Password (10+ characters)" type="password" autoComplete="new-password" minLength={10} required value={f.password} onChange={(e) => setF({ ...f, password: e.target.value })} />
        <Field label="Organization name" required value={f.org_name} onChange={(e) => setF({ ...f, org_name: e.target.value })} />
        {error ? <ErrorState error={error} /> : null}
        <button className="btn btn-primary" disabled={busy}>{busy ? "Creating…" : "Create owner account"}</button>
      </form>
    </AuthFrame>
  );
}

export function AcceptInvite() {
  const { token } = useParams({ strict: false }) as { token: string };
  const navigate = useNavigate();
  const qc = useQueryClient();
  const inv = useQuery({ queryKey: ["invite", token], queryFn: () => unwrap(squire.GET("/squire/api/invites/{token}", { params: { path: { token } } })), retry: false });
  const [f, setF] = useState({ name: "", password: "" });
  const [error, setError] = useState<unknown>();
  if (inv.isLoading) return <AuthFrame title="Invite"><Loading /></AuthFrame>;
  if (inv.error || !inv.data) return <AuthFrame title="Invite"><ErrorState error={inv.error} /><Link to="/signin">Sign in</Link></AuthFrame>;
  const d = inv.data;
  if (d.status !== "pending") return <AuthFrame title="This invite can't be used" sub={`It was ${d.status}. Ask for a new one.`}><Link className="btn" to="/signin">Sign in</Link></AuthFrame>;
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setError(undefined);
    try {
      await primeCsrf();
      await unwrap(squire.POST("/squire/api/auth/signup", { body: { email: d.email, password: f.password, name: f.name, invite_token: token } }));
      await qc.invalidateQueries();
      navigate({ to: "/" });
    } catch (err) {
      setError(err);
    }
  };
  return (
    <AuthFrame title={`Join ${d.org_name}`} sub={`You're invited as ${d.role}. Create your account for ${d.email}.`}>
      <form className="stack" onSubmit={submit}>
        <Field label="Your name" required value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} />
        <Field label="Password (10+ characters)" type="password" autoComplete="new-password" minLength={10} required value={f.password} onChange={(e) => setF({ ...f, password: e.target.value })} />
        {error ? <ErrorState error={error} /> : null}
        <button className="btn btn-primary">Create account and join</button>
        <p className="subtle">Already have an account? <Link to="/signin">Sign in</Link>, then open this link again.</p>
      </form>
    </AuthFrame>
  );
}
