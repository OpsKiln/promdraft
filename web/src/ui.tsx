import { useCallback, useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { api, ApiError, type Issue } from "./api.ts";

// One page can hold unsaved text. Leaving it asks first.
let dirty = false;
export const setDirty = (v: boolean) => { dirty = v; };
window.addEventListener("beforeunload", (e) => { if (dirty) e.preventDefault(); });

export function go(path: string) {
  if (dirty && !confirm("Leave this page? Your unsaved text will be lost.")) return;
  dirty = false;
  history.pushState(null, "", path);
  window.dispatchEvent(new Event("popstate"));
}

export function usePath() {
  const [path, set] = useState(location.pathname + location.search);
  useEffect(() => {
    const on = () => set(location.pathname + location.search);
    addEventListener("popstate", on);
    return () => removeEventListener("popstate", on);
  }, []);
  return path;
}

export function Link({ to, className, children, current }: { to: string; className?: string; children: ReactNode; current?: boolean }) {
  return (
    <a href={to} className={className} aria-current={current ? "page" : undefined}
      onClick={(e) => { if (!e.metaKey && !e.ctrlKey && !e.shiftKey) { e.preventDefault(); go(to); } }}>{children}</a>
  );
}

export function useData<T>(path: string) {
  const [data, setData] = useState<T | null>(null);
  const [error, setError] = useState("");
  const latest = useRef(0);
  const reload = useCallback(async () => {
    const n = ++latest.current;
    try {
      const d = await api<T>("GET", path);
      if (n === latest.current) { setData(d); setError(""); }
    } catch (e) {
      if (n === latest.current) setError(message(e));
    }
  }, [path]);
  useEffect(() => { setData(null); void reload(); }, [reload]);
  return { data, error, reload };
}

export const message = (e: unknown) => (e instanceof Error ? e.message : String(e));

// Runs an action, shows its error, and blocks a second click.
export function useAction() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ApiError | null>(null);
  const run = async (fn: () => Promise<unknown>) => {
    setBusy(true);
    setError(null);
    try {
      await fn();
      return true;
    } catch (e) {
      setError(e instanceof ApiError ? e : new ApiError(message(e), 0, []));
      return false;
    } finally {
      setBusy(false);
    }
  };
  return { busy, error, run };
}

export function Page({ title, about, actions, children }: { title: string; about?: string; actions?: ReactNode; children: ReactNode }) {
  useEffect(() => { document.title = `${title} · PromDraft`; }, [title]);
  return (
    <main>
      <header className="page"><div><h1>{title}</h1>{about && <p>{about}</p>}</div><div className="actions">{actions}</div></header>
      {children}
    </main>
  );
}

export function Notice({ kind = "error", children }: { kind?: "error" | "warning" | "ok" | "info"; children: ReactNode }) {
  return <div className={`notice ${kind}`} role={kind === "error" ? "alert" : "status"}>{children}</div>;
}

export function Failure({ error }: { error: ApiError | null }) {
  if (!error) return null;
  return <Notice><b>{error.message}</b>{error.issues.length > 0 && <Issues list={error.issues.filter((i) => i.message !== error.message)} />}</Notice>;
}

export function Issues({ list }: { list: Issue[] }) {
  if (list.length === 0) return null;
  return (
    <ul className="issues">
      {list.map((i, n) => (
        <li key={n} className={i.severity}>
          <span className={`tag ${i.severity}`}>{i.severity}</span>
          <span><Link to={`/files?path=${encodeURIComponent(i.file)}${i.line ? `&line=${i.line}` : ""}`}><code>{i.file}{i.line ? `:${i.line}` : ""}</code></Link> {i.message}</span>
        </li>
      ))}
    </ul>
  );
}

export function Loading({ error }: { error: string }) {
  return error ? <Notice>{error}</Notice> : <p className="muted loading" role="status">Loading…</p>;
}

export function Empty({ children }: { children: ReactNode }) {
  return <div className="empty">{children}</div>;
}

export function Field({ label, hint, children }: { label: string; hint?: ReactNode; children: ReactNode }) {
  return <label className="field"><span>{label}</span>{children}{hint && <small>{hint}</small>}</label>;
}

export function Dialog({ title, onClose, onSubmit, submit, busy, error, children, danger, wide }: {
  title: string; onClose: () => void; onSubmit: () => void; submit: string; busy: boolean; error: ApiError | null; children: ReactNode; danger?: boolean; wide?: boolean;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  useEffect(() => { ref.current?.showModal(); }, []);
  return (
    <dialog ref={ref} className={wide ? "wide" : ""} aria-label={title} onCancel={(e) => { e.preventDefault(); if (!busy) onClose(); }}>
      <form onSubmit={(e: FormEvent) => { e.preventDefault(); onSubmit(); }}>
        <h2>{title}</h2>
        <div className="body">{children}<Failure error={error} /></div>
        <footer>
          <button type="button" onClick={onClose} disabled={busy}>Cancel</button>
          <button className={danger ? "danger" : "primary"} disabled={busy}>{busy ? "Working…" : submit}</button>
        </footer>
      </form>
    </dialog>
  );
}

export type Pair = [string, string];
export const toPairs = (o: Record<string, string>): Pair[] => Object.entries(o);
export function fromPairs(list: Pair[], what: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const [k, v] of list) {
    const key = k.trim();
    if (!key && !v) continue;
    if (!key) throw new Error(`A ${what} has no name.`);
    if (Object.hasOwn(out, key)) throw new Error(`The ${what} "${key}" appears twice.`);
    out[key] = v;
  }
  return out;
}

export function Pairs({ label, value, onChange, suggest = [], long }: { label: string; value: Pair[]; onChange: (v: Pair[]) => void; suggest?: string[]; long?: boolean }) {
  const set = (i: number, p: Pair) => onChange(value.map((x, n) => (n === i ? p : x)));
  const free = suggest.filter((s) => !value.some(([k]) => k === s));
  return (
    <fieldset className="pairs">
      <legend>{label}</legend>
      {value.map(([k, v], i) => (
        <div key={i} className="pair">
          <input aria-label={`${label} name`} placeholder="name" value={k} onChange={(e) => set(i, [e.target.value, v])} />
          {long
            ? <textarea aria-label={`${label} value`} rows={v.length > 70 ? 3 : 1} value={v} onChange={(e) => set(i, [k, e.target.value])} />
            : <input aria-label={`${label} value`} placeholder="value" value={v} onChange={(e) => set(i, [k, e.target.value])} />}
          <button type="button" className="icon" aria-label={`Remove ${k || "row"}`} onClick={() => onChange(value.filter((_, n) => n !== i))}>×</button>
        </div>
      ))}
      <div className="row">
        {free.map((s) => <button type="button" key={s} className="small" onClick={() => onChange([...value, [s, ""]])}>+ {s}</button>)}
        <button type="button" className="small" onClick={() => onChange([...value, ["", ""]])}>+ Add</button>
      </div>
    </fieldset>
  );
}

export function DiffView({ text }: { text: string }) {
  if (!text) return <p className="muted pad">No text changes.</p>;
  const lines = text.replace(/\n$/, "").split("\n").filter((l) => !l.startsWith("--- ") && !l.startsWith("+++ "));
  return (
    <pre className="diff">{lines.map((l, i) => (
      <span key={i} className={l.startsWith("@@") ? "at" : l[0] === "+" ? "add" : l[0] === "-" ? "del" : ""}>{l || " "}{"\n"}</span>
    ))}</pre>
  );
}

export const when = (unix: number) => new Date(unix * 1000).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
export const plural = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;
