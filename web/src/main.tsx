import "./style.css";
import { StrictMode, useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import { api, type Files, type Session, type User } from "./api.ts";
import { Failure, Field, go, Link, Notice, setDirty, useAction, usePath } from "./ui.tsx";
import { OverviewPage } from "./pages/overview.tsx";
import { JobsPage } from "./pages/jobs.tsx";
import { RulesPage } from "./pages/rules.tsx";
import { FilesPage } from "./pages/files.tsx";
import { ReviewPage } from "./pages/review.tsx";
import { HistoryPage } from "./pages/history.tsx";
import { AuditPage, UsersPage } from "./pages/admin.tsx";

const Brand = () => <div className="brand"><img src="/icon.svg" alt="" width={28} height={28} />PromDraft</div>;

function App() {
  const [session, setSession] = useState<Session | null>(null);
  const [error, setError] = useState("");
  const load = () => api<Session>("GET", "session").then(setSession, (e) => setError(e.message));
  useEffect(() => {
    void load();
    const out = () => { setDirty(false); setSession((s) => s && { ...s, user: null }); };
    addEventListener("signed-out", out);
    return () => removeEventListener("signed-out", out);
  }, []);
  if (error) return <div className="gate"><Notice>{error}</Notice></div>;
  if (!session) return null;
  const signedIn = (user: User) => setSession({ ...session, user, setupRequired: false });
  if (session.setupRequired) return <Gate mode="setup" onDone={signedIn} />;
  if (!session.user) return <Gate mode="login" onDone={signedIn} />;
  if (session.user.mustChange) return <Gate mode="password" onDone={signedIn} />;
  return <Shell user={session.user} version={session.version} onUser={signedIn} />;
}

function Gate({ mode, onDone, onCancel }: { mode: "setup" | "login" | "password"; onDone: (u: User) => void; onCancel?: () => void }) {
  const [f, set] = useState({ token: "", username: "", current: "", password: "", again: "" });
  const { busy, error, run } = useAction();
  const text = (k: keyof typeof f) => ({ value: f[k], onChange: (e: { target: { value: string } }) => set({ ...f, [k]: e.target.value }), required: true });
  const submit = () => run(async () => {
    if (mode !== "login" && f.password !== f.again) throw new Error("The two passwords differ.");
    const body = mode === "setup" ? { token: f.token.trim(), username: f.username, password: f.password }
      : mode === "login" ? { username: f.username, password: f.password } : { current: f.current, password: f.password };
    onDone((await api<{ user: User }>("POST", mode, body)).user);
  });
  return (
    <div className="gate">
      <form onSubmit={(e) => { e.preventDefault(); void submit(); }}>
        <Brand />
        <h1>{{ setup: "Create the first admin", login: "Sign in", password: "Choose a new password" }[mode]}</h1>
        {mode === "setup" && <>
          <p className="muted">The server log shows a one-time setup token. It proves that you run this server.</p>
          <Field label="Setup token"><input {...text("token")} autoComplete="off" autoFocus /></Field>
        </>}
        {mode !== "password" && <Field label="User name"><input {...text("username")} autoComplete="username" autoFocus={mode === "login"} /></Field>}
        {mode === "password" && <Field label="Current password"><input type="password" {...text("current")} autoComplete="current-password" autoFocus /></Field>}
        <Field label={mode === "login" ? "Password" : "New password"} hint={mode === "login" ? undefined : "At least 12 characters. A few random words work well."}>
          <input type="password" {...text("password")} autoComplete={mode === "login" ? "current-password" : "new-password"} />
        </Field>
        {mode !== "login" && <Field label="New password again"><input type="password" {...text("again")} autoComplete="new-password" /></Field>}
        <Failure error={error} />
        <button className="primary" disabled={busy}>{busy ? "Working…" : mode === "login" ? "Sign in" : "Continue"}</button>
        {onCancel && <button type="button" onClick={onCancel}>Cancel</button>}
      </form>
    </div>
  );
}

function Shell({ user, version, onUser }: { user: User; version: string; onUser: (u: User) => void }) {
  const full = usePath();
  const path = full.split("?")[0]!;
  const [changed, setChanged] = useState(0);
  const [password, setPassword] = useState(false);
  const refresh = () => api<Files>("GET", "files").then((f) => setChanged(f.files.filter((x) => x.status !== "unchanged").length), () => {});
  useEffect(() => { void refresh(); }, [full]);
  if (password) return <Gate mode="password" onDone={(u) => { setPassword(false); onUser(u); }} onCancel={() => setPassword(false)} />;

  const props = { user, refresh };
  const links: [string, string, boolean][] = [
    ["/", "Overview", true], ["/jobs", "Scrape jobs", true], ["/rules", "Rules", true], ["/files", "YAML files", true],
    ["/review", "Review & publish", true], ["/history", "History", true], ["/users", "Users", user.role === "admin"], ["/audit", "Audit log", user.role === "admin"],
  ];
  const admin = user.role === "admin";
  return (
    <div className="shell">
      <aside>
        <Brand />
        <nav>{links.filter((l) => l[2]).map(([to, label]) => (
          <Link key={to} to={to} current={path === to}>{label}{to === "/review" && changed > 0 && <span className="count" aria-label={`${changed} changed files`}>{changed}</span>}</Link>
        ))}</nav>
        <div className="me">
          <b>{user.username}</b><span className="muted">{user.role}</span>
          <button className="small" onClick={() => setPassword(true)}>Change password</button>
          <button className="small" onClick={() => void api("POST", "logout").finally(() => dispatchEvent(new Event("signed-out")))}>Sign out</button>
          <small className="muted">{version}</small>
        </div>
      </aside>
      {path === "/" ? <OverviewPage />
        : path === "/jobs" ? <JobsPage {...props} />
        : path === "/rules" ? <RulesPage {...props} />
        : path === "/files" ? <FilesPage {...props} query={full} />
        : path === "/review" ? <ReviewPage {...props} />
        : path === "/history" ? <HistoryPage {...props} />
        : path === "/users" && admin ? <UsersPage me={user} />
        : path === "/audit" && admin ? <AuditPage />
        : <main><h1>Page not found</h1><p><button onClick={() => go("/")}>Go to Overview</button></p></main>}
    </div>
  );
}

createRoot(document.getElementById("root")!).render(<StrictMode><App /></StrictMode>);
