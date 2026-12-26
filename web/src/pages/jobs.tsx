import { useState } from "react";
import { api, type Job, type Jobs, type StaticGroup, type User } from "../api.ts";
import { Dialog, Empty, Field, fromPairs, Link, Loading, Notice, Page, Pairs, plural, toPairs, useAction, useData } from "../ui.tsx";

const blank = (file: string): Job => ({ file, name: "", interval: "", timeout: "", metricsPath: "", scheme: "", static: [], other: [] });
const has = (words: string, list: string[]) => list.some((x) => x.toLowerCase().includes(words));
const textOf = (g: StaticGroup) => [...g.targets, ...Object.values(g.labels)];

/** Saves a job. The server changes only the lines that differ. */
const saveJob = (data: Jobs, original: string, { other: _, health: __, ...job }: Job) => api("PUT", "job", { version: data.version, original, job });

type Open = { kind: "settings" | "remove"; job: Job } | { kind: "target" | "removeTarget"; job: Job; index: number };

export function JobsPage({ user, refresh }: { user: User; refresh: () => void }) {
  const { data: d, error, reload } = useData<Jobs>("jobs");
  const [open, setOpen] = useState<Open | null>(null);
  const [find, setFind] = useState("");
  const { busy, error: failed, run } = useAction();
  const can = user.role !== "viewer";
  if (!d) return <Page title="Scrape jobs"><Loading error={error} /></Page>;
  const close = () => setOpen(null);
  const done = async () => { close(); await reload(); refresh(); };
  const words = find.trim().toLowerCase();
  const list = d.jobs.filter((j) => has(words, [j.name, j.file]) || j.static.some((g) => has(words, textOf(g))));
  const group = open && "index" in open ? open.job.static[open.index] : undefined;
  return (
    <Page title="Scrape jobs" about="What Prometheus collects, and from where. Changes go to the draft first."
      actions={can && d.files.length > 0 && <button className="primary" onClick={() => setOpen({ kind: "settings", job: blank(d.files[0]!) })}>Add job</button>}>
      {error && <Notice>{error}</Notice>}
      {d.skipped.length > 0 && <Notice kind="warning">Not shown, because a secret in it cannot be hidden: {d.skipped.join(", ")}</Notice>}
      <input className="search" type="search" placeholder="Find a job, target or label" aria-label="Find a job" value={find} onChange={(e) => setFind(e.target.value)} />
      {list.length === 0 && <Empty>{d.jobs.length ? "No job matches." : "There is no scrape job yet."}</Empty>}
      {/* A match on the job itself shows all of its targets. */}
      {list.map((j) => <JobCard key={`${j.file}\n${j.name}`} job={j} data={d} can={can} words={has(words, [j.name, j.file]) ? "" : words} onOpen={setOpen} />)}
      {open?.kind === "settings" && <JobForm job={open.job} data={d} onClose={close} onDone={done} />}
      {open?.kind === "target" && <TargetForm job={open.job} index={open.index} data={d} onClose={close} onDone={done} />}
      {open?.kind === "remove" && <Dialog title={`Remove ${open.job.name}?`} submit="Remove from the draft" danger busy={busy} error={failed} onClose={close}
        onSubmit={() => void run(async () => { await api("DELETE", "job", { version: d.version, file: open.job.file, name: open.job.name }); await done(); })}>
        <p>Prometheus stops collecting this job after the draft is published. Its {plural(open.job.static.flatMap((s) => s.targets).length, "static target")} and all other settings of the job go away.</p>
      </Dialog>}
      {open?.kind === "removeTarget" && group && <Dialog title={`Remove ${group.targets.join(", ") || "this group"}?`} submit="Remove from the draft" danger busy={busy} error={failed} onClose={close}
        onSubmit={() => void run(async () => { await saveJob(d, open.job.name, { ...open.job, static: open.job.static.filter((g) => g !== group) }); await done(); })}>
        <p>Prometheus stops collecting it after the draft is published.</p>
        <p>{Object.entries(group.labels).map(([k, v]) => <span key={k}><span className="tag">{k}: {v}</span> </span>)}</p>
      </Dialog>}
    </Page>
  );
}

const maxRows = 100, maxColumns = 6;

function JobCard({ job: j, data, can, words, onOpen }: { job: Job; data: Jobs; can: boolean; words: string; onOpen: (o: Open) => void }) {
  const [pick, setPick] = useState<Record<string, string>>({});
  const [all, setAll] = useState(false);
  const count = new Map<string, number>();
  for (const g of j.static) for (const k of Object.keys(g.labels)) count.set(k, (count.get(k) ?? 0) + 1);
  const keys = [...count].sort((a, b) => b[1] - a[1]).map(([k]) => k);
  const columns = keys.slice(0, maxColumns), rest = keys.slice(maxColumns);
  const rows = j.static.map((g, index) => ({ g, index })).filter(({ g }) => has(words, textOf(g)) && Object.entries(pick).every(([k, v]) => !v || (g.labels[k] ?? "") === v));
  const discovery = j.other.filter((o) => o.endsWith("_sd_configs"));
  const more = j.other.filter((o) => !discovery.includes(o));
  const choice = (k: string) => {
    const values = [...new Set(j.static.map((g) => g.labels[k] ?? ""))].filter(Boolean).sort();
    if (j.static.length <= 10 || values.length < 2) return null;
    return <select aria-label={`Show only one ${k}`} value={pick[k] ?? ""} onChange={(e) => setPick({ ...pick, [k]: e.target.value })}><option value="">All ({values.length})</option>{values.map((v) => <option key={v}>{v}</option>)}</select>;
  };
  return (
    <section className="card table" aria-label={j.name}>
      <div className="row between bar">
        <h2>{j.name} <small className="muted">{j.file}</small></h2>
        <div className="row tight">
          {can && <button className="small" onClick={() => onOpen({ kind: "target", job: j, index: -1 })}>Add target</button>}
          {can && <button className="small" onClick={() => onOpen({ kind: "settings", job: j })}>Settings</button>}
          <Link className="button small" to={`/files?path=${encodeURIComponent(j.file)}`}>YAML</Link>
          {can && <button className="small" onClick={() => onOpen({ kind: "remove", job: j })}>Remove</button>}
        </div>
      </div>
      <dl className="facts">
        <div><dt>Collects</dt><dd><code>{j.scheme || "http"}://&lt;target&gt;{j.metricsPath || "/metrics"}</code></dd></div>
        <div><dt>Interval</dt><dd>{j.interval || <>{data.defaults.interval} <span className="muted">default</span></>}</dd></div>
        <div><dt>Timeout</dt><dd>{j.timeout || <>{data.defaults.timeout} <span className="muted">default</span></>}</dd></div>
        <div><dt>Live health</dt><dd>{j.health ? <span className={`tag ${j.health.up === j.health.total ? "ok" : "error"}`}>{j.health.up}/{j.health.total} up</span> : <span className="muted">no data</span>}</dd></div>
        {more.length > 0 && <div><dt>Also set</dt><dd>{more.map((o) => <span key={o}><span className="tag">{o}</span> </span>)}</dd></div>}
      </dl>
      {discovery.length > 0 && <p className="pad muted">Prometheus finds targets with {discovery.map((o) => o.replace("_sd_configs", "")).join(", ")} discovery.</p>}
      {j.static.length > 0 && <div className="scroll"><table className="targets">
        <thead><tr>
          <th>Target<small>{rows.length === j.static.length ? plural(rows.length, "row") : `${rows.length} of ${plural(j.static.length, "row")}`}</small></th>
          {columns.map((k) => <th key={k}>{k}{choice(k)}</th>)}
          {rest.length > 0 && <th>Other labels</th>}
          {can && <th><span className="sr">Actions</span></th>}
        </tr></thead>
        <tbody>
          {(all ? rows : rows.slice(0, maxRows)).map(({ g, index }) => (
            <tr key={index}>
              <td>{g.targets.map((t) => <code key={t}>{t}</code>)}</td>
              {columns.map((k) => <td key={k}>{g.labels[k] ?? <span className="muted">–</span>}</td>)}
              {rest.length > 0 && <td>{rest.filter((k) => k in g.labels).map((k) => <span key={k}><span className="tag">{k}: {g.labels[k]}</span> </span>)}</td>}
              {can && <td className="right">
                <button className="small" aria-label={`Edit ${g.targets.join(", ")}`} onClick={() => onOpen({ kind: "target", job: j, index })}>Edit</button>{" "}
                <button className="small" aria-label={`Remove ${g.targets.join(", ")}`} onClick={() => onOpen({ kind: "removeTarget", job: j, index })}>Remove</button></td>}
            </tr>))}
          {rows.length === 0 && <tr><td colSpan={columns.length + 3} className="muted">No target matches.</td></tr>}
        </tbody>
      </table></div>}
      {!all && rows.length > maxRows && <p className="pad"><button className="small" onClick={() => setAll(true)}>Show all {rows.length} rows</button></p>}
    </section>
  );
}

const split = (text: string) => text.split(/[\s,]+/).filter(Boolean);

function Addresses({ value, onChange, required, autoFocus }: { value: string; onChange: (v: string) => void; required?: boolean; autoFocus?: boolean }) {
  return <Field label="Addresses" hint="One host:port on each line, without http://">
    <textarea className="mono" rows={Math.min(10, Math.max(3, value.split("\n").length + 1))} value={value} onChange={(e) => onChange(e.target.value)} spellCheck={false} required={required} autoFocus={autoFocus} /></Field>;
}

type FormProps = { job: Job; data: Jobs; onClose: () => void; onDone: () => Promise<void> };

/** One row of the table: addresses that share the same labels. */
function TargetForm({ job, index, data, onClose, onDone }: FormProps & { index: number }) {
  const old = job.static[index];
  const [targets, setTargets] = useState(old?.targets.join("\n") ?? "");
  // A new target starts with the label names of the last one.
  const [labels, setLabels] = useState(old ? toPairs(old.labels) : Object.keys(job.static.at(-1)?.labels ?? {}).map((k): [string, string] => [k, ""]));
  const { busy, error, run } = useAction();
  const save = () => run(async () => {
    const next = { targets: split(targets), labels: fromPairs(old ? labels : labels.filter(([, v]) => v), "label") };
    await saveJob(data, job.name, { ...job, static: old ? job.static.map((g) => (g === old ? next : g)) : [...job.static, next] });
    await onDone();
  });
  return (
    <Dialog wide title={old ? `Edit target in ${job.name}` : `Add target to ${job.name}`} submit="Save to the draft" busy={busy} error={error} onClose={onClose} onSubmit={() => void save()}>
      <Addresses value={targets} onChange={setTargets} required autoFocus />
      <Pairs label="Labels" value={labels} onChange={setLabels} />
    </Dialog>
  );
}

function JobForm({ job, data, onClose, onDone }: FormProps) {
  const isNew = job.name === "";
  const [f, set] = useState(job);
  const [targets, setTargets] = useState("");
  const [labels, setLabels] = useState<[string, string][]>([]);
  const { busy, error, run } = useAction();
  const text = (k: "name" | "interval" | "timeout" | "metricsPath") => ({ value: f[k], onChange: (e: { target: { value: string } }) => set({ ...f, [k]: e.target.value }) });
  const save = () => run(async () => {
    const first = { targets: split(targets), labels: fromPairs(labels, "label") };
    await saveJob(data, job.name, { ...f, name: f.name.trim(), interval: f.interval.trim(), timeout: f.timeout.trim(), metricsPath: f.metricsPath.trim(), static: isNew && first.targets.length > 0 ? [first] : job.static });
    await onDone();
  });
  return (
    <Dialog wide title={isNew ? "Add scrape job" : `Settings of ${job.name}`} submit="Save to the draft" busy={busy} error={error} onClose={onClose} onSubmit={() => void save()}>
      <div className="grid">
        <Field label="Job name"><input {...text("name")} required autoFocus /></Field>
        {isNew && data.files.length > 1 && <Field label="File"><select value={f.file} onChange={(e) => set({ ...f, file: e.target.value })}>{data.files.map((x) => <option key={x}>{x}</option>)}</select></Field>}
        <Field label="Interval"><input {...text("interval")} placeholder={`${data.defaults.interval} (default)`} /></Field>
        <Field label="Timeout"><input {...text("timeout")} placeholder={`${data.defaults.timeout} (default)`} /></Field>
        <Field label="Metrics path"><input {...text("metricsPath")} placeholder="/metrics (default)" /></Field>
        <Field label="Scheme"><select value={f.scheme} onChange={(e) => set({ ...f, scheme: e.target.value })}><option value="">http (default)</option><option>http</option><option>https</option></select></Field>
      </div>
      {isNew && <><Addresses value={targets} onChange={setTargets} /><Pairs label="Labels" value={labels} onChange={setLabels} /></>}
      {job.other.length > 0 && <p className="muted">These settings stay as they are: {job.other.join(", ")}. Edit them in <Link to={`/files?path=${encodeURIComponent(job.file)}`}>{job.file}</Link>.</p>}
    </Dialog>
  );
}
