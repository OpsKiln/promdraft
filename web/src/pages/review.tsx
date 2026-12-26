import { useState } from "react";
import { api, type Review, type User } from "../api.ts";
import { DiffView, Empty, Failure, Field, go, Issues, Loading, Notice, Page, plural, useAction, useData } from "../ui.tsx";

export function ReviewPage({ user, refresh }: { user: User; refresh: () => void }) {
  const { data: d, error, reload } = useData<Review>("review");
  const [text, setText] = useState("");
  const [sure, setSure] = useState(false);
  const [done, setDone] = useState(0);
  const { busy, error: failed, run } = useAction();
  if (!d) return <Page title="Review & publish"><Loading error={error} /></Page>;
  const can = user.role !== "viewer";
  const act = (path: string, body: object) => run(async () => { await api("POST", path, { version: d.version, ...body }); setSure(false); await reload(); refresh(); });
  const errors = d.issues.filter((i) => i.severity === "error").length;
  const conflicts = d.files.filter((f) => f.conflict).length;
  if (d.files.length === 0) return (
    <Page title="Review & publish">
      {error && <Notice>{error}</Notice>}
      {done > 0 && <Notice kind="ok"><b>Revision {done} is live.</b> Prometheus loaded the new configuration.</Notice>}
      <Empty>The draft has no changes. Edit a job, a rule or a file, then come back here.</Empty>
    </Page>);
  return (
    <Page title="Review & publish" about={`${plural(d.files.length, "changed file")} in the shared draft.`}
      actions={can && <button disabled={busy} onClick={() => { if (confirm("Discard every change in the draft? All editors share this draft.")) void act("draft/discard", {}); }}>Discard all</button>}>
      {error && <Notice>{error}</Notice>}
      <Failure error={failed} />
      {failed?.status === 409 && <p><button className="small" onClick={() => void reload()}>Load the newest draft</button></p>}
      {d.issues.length > 0 ? <section className="card"><h2>{errors ? "Fix these problems first" : "Hints"}</h2><Issues list={d.issues} /></section>
        : <Notice kind="ok">The Prometheus parser accepts this configuration.</Notice>}
      {d.changes.length > 0 && <section className="card"><h2>What changes</h2>
        <ul className="plain">{d.changes.map((c, i) => <li key={i}><span className={`tag ${c.action}`}>{c.action}</span> {c.type} <b>{c.name}</b> <span className="muted">{c.file}</span></li>)}</ul></section>}
      {d.files.map((f) => (
        <section className="card table" key={f.path}>
          <div className="row between bar"><span><code>{f.path}</code> <span className={`tag ${f.status}`}>{f.status}</span> {f.author && <span className="muted">by {f.author}</span>}</span>
            {can && <button className="small" disabled={busy} onClick={() => { if (confirm(`Discard the changes in ${f.path}?`)) void act("draft/discard", { path: f.path }); }}>Discard</button>}</div>
          {f.conflict && <Notice kind="warning"><b>Someone changed this file on disk after the draft started.</b> The diff below is against the new file, so publishing would undo that change.
            {can && <> <button className="small" disabled={busy} onClick={() => void act("draft/rebase", { path: f.path })}>I checked it, keep the draft</button></>}</Notice>}
          <DiffView text={f.diff} />
        </section>
      ))}
      <section className="card">
        <h2>Publish</h2>
        {user.role !== "admin" ? <p>An admin must review and publish this draft.</p> :
          <form onSubmit={(e) => { e.preventDefault(); void run(async () => {
            try {
              const r = await api<{ revision: number }>("POST", "publish", { version: d.version, message: text, confirmRemovals: d.removals });
              setDone(r.revision); setText("");
            } finally { setSure(false); await reload(); refresh(); }
            go("/review");
          }); }}>
            <Field label="Message" hint="It appears in History."><input value={text} onChange={(e) => setText(e.target.value)} maxLength={500} required placeholder="Why this change?" /></Field>
            {d.removals > 0 && <label className="check"><input type="checkbox" checked={sure} onChange={(e) => setSure(e.target.checked)} /> I confirm that this removes <b>{plural(d.removals, "job or rule", "jobs or rules")}</b>.</label>}
            <p className="muted">PromDraft writes the files and reloads Prometheus. If Prometheus refuses them, the old files come back.</p>
            <button className="primary" disabled={busy || errors > 0 || conflicts > 0 || (d.removals > 0 && !sure)}>{busy ? "Publishing…" : "Publish and reload"}</button>
          </form>}
      </section>
    </Page>
  );
}
