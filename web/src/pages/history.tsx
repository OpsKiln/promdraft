import { useState } from "react";
import { api, type Diff, type Files, type Revision, type User } from "../api.ts";
import { Dialog, DiffView, Empty, go, Loading, Notice, Page, plural, useAction, useData, when } from "../ui.tsx";

export function StatusTag({ r }: { r: Revision }) {
  return <span className={`tag ${{ published: "ok", failed: "error", pending: "warning", baseline: "" }[r.status]}`}>{r.status}</span>;
}

export function HistoryPage({ user }: { user: User }) {
  const { data: d, error } = useData<{ revisions: Revision[] }>("revisions");
  const [open, setOpen] = useState(0);
  if (!d) return <Page title="History"><Loading error={error} /></Page>;
  return (
    <Page title="History" about="Every published state. You can bring any of them back.">
      {d.revisions.length === 0 && <Empty>Nothing is published yet.</Empty>}
      {d.revisions.map((r) => (
        <section className="card table" key={r.id}>
          <div className="row between bar">
            <span><StatusTag r={r} /> <b>#{r.id} {r.message}</b> <span className="muted">{r.author && `${r.author}, `}{when(r.createdAt)}</span></span>
            <button className="small" aria-expanded={open === r.id} onClick={() => setOpen(open === r.id ? 0 : r.id)}>{open === r.id ? "Close" : "Compare with live"}</button>
          </div>
          {r.note && <p className="pad muted">{r.note}</p>}
          {open === r.id && <Compare r={r} can={user.role !== "viewer"} />}
        </section>
      ))}
    </Page>
  );
}

function Compare({ r, can }: { r: Revision; can: boolean }) {
  const { data: d, error } = useData<{ files: Diff[] }>(`revision?id=${r.id}`);
  const [ask, setAsk] = useState(false);
  const { busy, error: failed, run } = useAction();
  if (!d) return <Loading error={error} />;
  if (d.files.length === 0) return <Notice kind="ok">The live files match this revision.</Notice>;
  return <>
    <p className="pad muted">Restoring this revision would change {plural(d.files.length, "file")}:</p>
    {d.files.map((f) => <div key={f.path}><p className="pad"><code>{f.path}</code> <span className={`tag ${f.status}`}>{f.status}</span></p><DiffView text={f.diff} /></div>)}
    {can && <p className="pad"><button className="primary" onClick={() => setAsk(true)}>Restore to the draft</button></p>}
    {ask && <Dialog title={`Restore revision ${r.id}?`} submit="Restore to the draft" busy={busy} error={failed} onClose={() => setAsk(false)}
      onSubmit={() => void run(async () => {
        const { version } = await api<Files>("GET", "files");
        await api("POST", "revision/restore", { id: r.id, version });
        go("/review");
      })}><p>The old files go to the draft. Nothing is live until an admin reviews and publishes it.</p></Dialog>}
  </>;
}
