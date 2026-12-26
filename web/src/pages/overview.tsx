import type { ReactNode } from "react";
import type { Overview } from "../api.ts";
import { Issues, Link, Loading, Notice, Page, plural, useData, when } from "../ui.tsx";
import { StatusTag } from "./history.tsx";

const Card = ({ title, value, to }: { title: string; value: ReactNode; to: string }) => <Link to={to} className="card stat"><b>{value}</b><span>{title}</span></Link>;

export function OverviewPage() {
  const { data: d, error } = useData<Overview>("overview");
  if (!d) return <Page title="Overview"><Loading error={error} /></Page>;
  const p = d.prometheus, c = d.config;
  const newer = p.version && d.library && p.version.split(".").slice(0, 2).join(".") !== d.library.split(".").slice(0, 2).join(".");
  return (
    <Page title="Overview" about="Draft, review and publish your Prometheus configuration.">
      {d.problem && <Notice>{d.problem}</Notice>}
      {c.mismatch && <Notice>
        <b>PromDraft and Prometheus may use different files.</b> Prometheus loads <code>{c.loaded}</code>, but PromDraft edits <code>{c.path}</code>.
        If this is the same file with another mount path, set <code>PROMDRAFT_PROMETHEUS_CONFIG_DIR</code> to the directory that Prometheus sees. Otherwise correct <code>PROMDRAFT_CONFIG_FILE</code>.
      </Notice>}
      {!c.writable && <Notice kind="warning">PromDraft cannot write <code>{c.path}</code>, so publishing will fail. Check the file owner and the mount options.</Notice>}
      {!p.reachable && <Notice kind="warning">Prometheus does not answer. You can edit the draft, but not publish it. If its name does not resolve, set <code>PROMDRAFT_HOSTS</code>.</Notice>}
      {p.reachable && !p.reloadOk && <Notice kind="warning">Prometheus reports that its last configuration reload failed.</Notice>}
      {d.counts && <div className="cards">
        <Card title="Scrape jobs" value={d.counts.jobs} to="/jobs" />
        <Card title="Alerts" value={d.counts.alerts} to="/rules" />
        <Card title="Recording rules" value={d.counts.records} to="/rules" />
        <Card title="Files" value={d.counts.files} to="/files" />
        <Card title="Files in the draft" value={d.counts.draft} to="/review" />
      </div>}
      {d.issues && d.issues.length > 0 && <section className="card"><h2>Problems</h2><Issues list={d.issues} /></section>}
      <section className="card">
        <h2>Connection</h2>
        <dl>
          <dt>Prometheus</dt><dd>{p.reachable ? <><span className="tag ok">online</span> {p.version}</> : <span className="tag warning">offline</span>}</dd>
          <dt>Validation</dt><dd>with the parser of Prometheus {d.library}{newer && <small className="muted"> (your server runs another version, so new or removed settings can differ)</small>}</dd>
          <dt>Edited file</dt><dd><code>{c.path}</code></dd>
          {c.loaded && <><dt>Loaded file</dt><dd><code>{c.loaded}</code></dd></>}
          {c.unmanaged && c.unmanaged.length > 0 && <><dt>Not managed</dt><dd>{c.unmanaged.map((u) => <div key={u}><code>{u}</code></div>)}</dd></>}
        </dl>
      </section>
      <section className="card">
        <h2>Latest revisions</h2>
        {d.revisions.length === 0 ? <p className="muted">Nothing is published yet.</p> :
          <ul className="plain">{d.revisions.map((r) => <li key={r.id}><StatusTag r={r} /> <Link to="/history">{r.message}</Link> <span className="muted">{r.author && `${r.author}, `}{when(r.createdAt)}</span></li>)}</ul>}
        {d.counts && d.counts.draft > 0 && <p><Link to="/review">{plural(d.counts.draft, "file")} waiting for review</Link></p>}
      </section>
    </Page>
  );
}
