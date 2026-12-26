import { useEffect, useMemo, useState } from "react";
import { api, type FileBody, type FileInfo, type Files, type Issue, type User } from "../api.ts";
import { Editor } from "../editor.tsx";
import { Dialog, Failure, Field, go, Issues, Link, Loading, Notice, Page, setDirty, useAction, useData } from "../ui.tsx";

const kinds: Record<FileInfo["kind"], string> = { main: "Main", scrape: "Scrape files", rules: "Rule files", targets: "Target files" };

export function FilesPage({ user, refresh, query }: { user: User; refresh: () => void; query: string }) {
  const { data: d, error, reload } = useData<Files>("files");
  const [create, setCreate] = useState(false);
  const params = new URLSearchParams(query.split("?")[1] ?? "");
  const path = params.get("path") ?? d?.files[0]?.path;
  const can = user.role !== "viewer";
  if (!d || !path) return <Page title="YAML files"><Loading error={error} /></Page>;
  const info = d.files.find((f) => f.path === path);
  const changed = async () => { await reload(); refresh(); };
  const patterns = [...d.rulePatterns, ...d.targetPatterns];
  return (
    <Page title="YAML files" about="The original files, with comments and order kept." actions={can && patterns.length > 0 && <button onClick={() => setCreate(true)}>New file</button>}>
      <div className="files">
        <div className="card list" role="navigation" aria-label="Files">
          {(Object.keys(kinds) as FileInfo["kind"][]).map((k) => {
            const list = d.files.filter((f) => f.kind === k);
            return list.length > 0 && <div key={k}><h3>{kinds[k]}</h3>{list.map((f) => (
              <Link key={f.path} to={`/files?path=${encodeURIComponent(f.path)}`} current={f.path === path}>{f.path}{f.status !== "unchanged" && <span className={`tag ${f.status}`}>{f.status}</span>}</Link>
            ))}</div>;
          })}
        </div>
        {!info ? <Notice kind="warning">This file does not exist in the draft.</Notice>
          : info.status === "deleted" ? <Notice kind="warning">The draft deletes this file. To keep it, discard the change in <Link to="/review">Review & publish</Link>.</Notice>
          : <FileEditor key={path} info={info} line={Number(params.get("line")) || undefined} can={can} onChanged={changed} />}
      </div>
      {create && <NewFile version={d.version} rules={d.rulePatterns} targets={d.targetPatterns} onClose={() => setCreate(false)} onDone={async (p) => { setCreate(false); await changed(); go(`/files?path=${encodeURIComponent(p)}`); }} />}
    </Page>
  );
}

function FileEditor({ info, line, can, onChanged }: { info: FileInfo; line?: number; can: boolean; onChanged: () => Promise<void> }) {
  const { data, error, reload } = useData<FileBody>(`file?path=${encodeURIComponent(info.path)}`);
  const [text, setText] = useState<string | null>(null);
  const [version, setVersion] = useState(0);
  const [saved, setSaved] = useState("");
  const [issues, setIssues] = useState<Issue[]>([]);
  const [ok, setOk] = useState(false);
  const [remove, setRemove] = useState(false);
  const { busy, error: failed, run } = useAction();
  useEffect(() => { if (data) { setText(data.content); setSaved(data.content); setVersion(data.version); setDirty(false); } }, [data]);
  const mine = useMemo(() => issues.filter((i) => i.file === info.path), [issues, info.path]);
  if (!data || text === null) return <Loading error={error} />;
  const changed = text !== saved;
  const save = () => {
    if (!can || !changed || busy) return;
    const sent = text;
    void run(async () => {
      const r = await api<{ version: number; issues: Issue[] }>("PUT", "file", { version, path: info.path, content: sent });
      setVersion(r.version); setSaved(sent); setIssues(r.issues); setOk(true); setDirty(false);
      await onChanged();
    });
  };
  return (
    <section className="card pane">
      <div className="row between bar">
        <code>{info.path}</code>
        <span className="row">
          {changed ? <span className="tag warning">not saved</span> : ok && <span className="tag ok">saved to the draft</span>}
          {can && info.kind !== "main" && <button className="small" onClick={() => setRemove(true)}>Delete file</button>}
          {can && <button className="primary small" disabled={!changed || busy} onClick={save} title="Ctrl+S">{busy ? "Checking…" : "Save to the draft"}</button>}
        </span>
      </div>
      {data.hidden > 0 && <p className="muted pad">Secrets show as <code>&lt;redacted:…&gt;</code>. Leave a marker as it is to keep the secret, or type a new value over it.</p>}
      <Failure error={failed} />
      {failed?.status === 409 && <p className="pad"><button className="small" onClick={() => { if (confirm("Load the newest text? Your unsaved text will be lost.")) void reload(); }}>Load the newest text</button></p>}
      <Editor value={data.content} onChange={(v) => { setText(v); setOk(false); setDirty(v !== saved); }} onSave={save} issues={mine} line={line} readOnly={!can} label={info.path} key={data.version + data.content.length} />
      {ok && !changed && (issues.length ? <Issues list={issues} /> : <Notice kind="ok">No problems found. <Link to="/review">Review & publish</Link></Notice>)}
      {remove && <Dialog title={`Delete ${info.path}?`} submit="Delete in the draft" danger busy={busy} error={failed} onClose={() => setRemove(false)}
        onSubmit={() => void run(async () => { await api("DELETE", "file", { version, path: info.path }); setDirty(false); await onChanged(); setRemove(false); go("/files"); })}>
        <p>The file stays on disk until the draft is published. You can restore it later from History.</p></Dialog>}
    </section>
  );
}

function NewFile({ version, rules, targets, onClose, onDone }: { version: number; rules: string[]; targets: string[]; onClose: () => void; onDone: (path: string) => Promise<void> }) {
  const [path, setPath] = useState((rules[0] ?? targets[0] ?? "").replace("*", "new"));
  const { busy, error, run } = useAction();
  return (
    <Dialog title="New file" submit="Create in the draft" busy={busy} error={error} onClose={onClose} onSubmit={() => void run(async () => {
      const p = path.trim();
      const isTarget = targets.some((t) => new RegExp(`^${t.replace(/[.+^${}()|[\]\\]/g, "\\$&").replaceAll("*", "[^/]*").replaceAll("?", "[^/]")}$`).test(p));
      await api("PUT", "file", { version, path: p, content: isTarget ? "[]\n" : "groups: []\n" });
      await onDone(p);
    })}>
      <Field label="Path" hint={`It must match ${[...rules, ...targets].join(" or ")}`}><input className="mono" value={path} onChange={(e) => setPath(e.target.value)} required autoFocus /></Field>
    </Dialog>
  );
}
