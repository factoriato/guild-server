import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { AlertTriangle, CircleHelp, Inbox, X } from "lucide-react";
import { ApiError } from "../api/client";

export type Health = "unknown" | "healthy" | "degraded" | "down";

/** Observed status only (PRD §3): Unknown means never probed. */
export function StatusBadge({ status, label }: { status: Health; label?: string }) {
  const cls = { unknown: "b-unknown", healthy: "b-ok", degraded: "b-warn", down: "b-err" }[status];
  const text = label ?? { unknown: "Unknown", healthy: "Healthy", degraded: "Degraded", down: "Down" }[status];
  return <span className={`badge ${cls}`}>{status === "unknown" && <CircleHelp size={12} aria-hidden />}{text}</span>;
}

export function Loading({ rows = 3, label = "Loading" }: { rows?: number; label?: string }) {
  return (
    <div className="stack" role="status" aria-label={label}>
      {Array.from({ length: rows }).map((_, i) => (
        <div key={i} className="skeleton" style={{ height: 18, width: `${90 - i * 12}%` }} />
      ))}
      <span className="sr-only">{label}…</span>
    </div>
  );
}

export function Empty({ title, children, action }: { title: string; children?: ReactNode; action?: ReactNode }) {
  return (
    <div className="empty">
      <Inbox aria-hidden />
      <h3>{title}</h3>
      {children && <p className="muted">{children}</p>}
      {action}
    </div>
  );
}

export function ErrorState({ error, retry }: { error: unknown; retry?: () => void }) {
  const msg = error instanceof ApiError ? error.message : error instanceof Error ? error.message : "Something went wrong.";
  const code = error instanceof ApiError ? error.code : undefined;
  return (
    <div className="callout err" role="alert">
      <AlertTriangle aria-hidden />
      <div>
        <b>Couldn't load this.</b> {msg} {code && <span className="subtle mono">({code})</span>}
        {retry && (
          <div className="mt-8">
            <button className="btn btn-sm" onClick={retry}>Try again</button>
          </div>
        )}
      </div>
    </div>
  );
}

/** Wraps a query: loading, error and empty states are always handled. */
export function Q<T>({ q, empty, children, rows }: {
  q: { isLoading: boolean; error: unknown; data?: T; refetch: () => unknown };
  empty?: (d: T) => ReactNode | false;
  children: (d: T) => ReactNode;
  rows?: number;
}) {
  if (q.isLoading) return <Loading rows={rows} />;
  if (q.error) return <ErrorState error={q.error} retry={() => q.refetch()} />;
  if (q.data === undefined) return <Loading rows={rows} />;
  const e = empty?.(q.data);
  if (e) return <>{e}</>;
  return <>{children(q.data)}</>;
}

export function Dialog({ open, onClose, title, scope, children, footer, wide }: {
  open: boolean; onClose: () => void; title: string; scope?: string; children: ReactNode; footer?: ReactNode; wide?: boolean;
}) {
  const id = useId();
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const prev = document.activeElement as HTMLElement | null;
    ref.current?.querySelector<HTMLElement>("input,select,textarea,button")?.focus();
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && onClose();
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("keydown", onKey);
      prev?.focus();
    };
  }, [open, onClose]);
  if (!open) return null;
  return (
    <div className="overlay open" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className="dialog" role="dialog" aria-modal="true" aria-labelledby={id} ref={ref} style={wide ? { width: "min(720px, calc(100vw - 32px))" } : undefined}>
        <div className="dialog-head">
          <h2 id={id} style={{ fontSize: 17 }}>{title}</h2>
          <button className="icon-btn" aria-label="Close" onClick={onClose} style={{ background: "none", cursor: "pointer" }}><X /></button>
        </div>
        <div className="dialog-body">
          {scope && <div className="scope-line">{scope}</div>}
          {children}
        </div>
        {footer && <div className="dialog-foot">{footer}</div>}
      </div>
    </div>
  );
}

/**
 * Destructive actions name the object and scope, state the consequence, and
 * for irreversible ones ask to type the name (BRIEF shared UI patterns).
 */
type ConfirmProps = {
  open: boolean; onClose: () => void; title: string; scope: string; consequence: ReactNode; confirmText: string;
  typeToConfirm?: string; busy?: boolean; error?: unknown; onConfirm: (typed: string) => void;
};

export function ConfirmDialog(props: ConfirmProps) {
  // Mounting the body only while open resets the typed confirmation.
  return props.open ? <ConfirmBody {...props} /> : null;
}

function ConfirmBody({ open, onClose, title, scope, consequence, confirmText, typeToConfirm, busy, error, onConfirm }: ConfirmProps) {
  const [typed, setTyped] = useState("");
  const ok = !typeToConfirm || typed === typeToConfirm;
  return (
    <Dialog open={open} onClose={onClose} title={title} scope={scope}
      footer={<>
        <button className="btn" onClick={onClose}>Cancel</button>
        <button className="btn btn-danger-solid" disabled={!ok || busy} onClick={() => onConfirm(typed)}>{busy ? "Working…" : confirmText}</button>
      </>}>
      <div className="stack">
        <div>{consequence}</div>
        {typeToConfirm && (
          <label className="field">
            <span>Type <b className="mono">{typeToConfirm}</b> to confirm</span>
            <input className="input" value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" spellCheck={false} />
          </label>
        )}
        {error ? <ErrorState error={error} /> : null}
      </div>
    </Dialog>
  );
}

export function Drawer({ open, onClose, title, children }: { open: boolean; onClose: () => void; title: ReactNode; children: ReactNode }) {
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && onClose();
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [open, onClose]);
  if (!open) return null;
  return (
    <div className="overlay side open" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <aside className="drawer" role="dialog" aria-modal="true" aria-label="Details">
        <div className="drawer-head">
          <div style={{ fontWeight: 600 }}>{title}</div>
          <button className="icon-btn" aria-label="Close" onClick={onClose} style={{ background: "none", cursor: "pointer" }}><X /></button>
        </div>
        <div className="drawer-body">{children}</div>
      </aside>
    </div>
  );
}

export function Toggle({ on, label, disabled, onChange, title }: { on: boolean; label: string; disabled?: boolean; onChange: (v: boolean) => void; title?: string }) {
  return (
    <button className={`toggle${on ? " on" : ""}`} role="switch" aria-checked={on} aria-label={label} disabled={disabled} title={title}
      onClick={() => onChange(!on)} />
  );
}

export function Stat({ label, value, sub }: { label: string; value: ReactNode; sub?: ReactNode }) {
  return (
    <div className="card stat">
      <div className="label">{label}</div>
      <div className="value">{value}</div>
      {sub && <div className="subtle">{sub}</div>}
    </div>
  );
}

/** A tiny bar chart (inline, no chart library: BRIEF). */
export function Bars({ values, label }: { values: number[]; label: string }) {
  const maxV = Math.max(1, ...values);
  return (
    <div className="spark" role="img" aria-label={label}>
      {values.map((v, i) => <span key={i} style={{ height: `${(v / maxV) * 100}%` }} />)}
    </div>
  );
}

// --- toasts ---
type ToastMsg = { id: number; text: string; err?: boolean };
let pushToast: (t: Omit<ToastMsg, "id">) => void = () => {};
export function toast(text: string, err = false) { pushToast({ text, err }); }
export function Toasts() {
  const [items, setItems] = useState<ToastMsg[]>([]);
  useEffect(() => {
    pushToast = (t) => {
      const id = Date.now() + Math.random();
      setItems((x) => [...x, { ...t, id }]);
      setTimeout(() => setItems((x) => x.filter((i) => i.id !== id)), 5000);
    };
  }, []);
  return (
    <div className="toast-area" aria-live="polite">
      {items.map((t) => <div key={t.id} className={`toast${t.err ? " err" : ""}`}>{t.text}</div>)}
    </div>
  );
}

export function errText(e: unknown) {
  return e instanceof ApiError ? e.message : e instanceof Error ? e.message : "Something went wrong.";
}
