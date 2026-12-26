import { useRef, useState } from "react";
import { CurrentValues, MetricSearch, SplitForm } from "./alert.tsx";
import { api, type Rule, type Rules, type User } from "../api.ts";
import { Dialog, Empty, Field, fromPairs, Link, Loading, Notice, Page, Pairs, toPairs, useAction, useData } from "../ui.tsx";

export type Place = { file: string; group: string; index: number; rule: Rule };
const blank: Rule = { type: "alert", name: "", expr: "", for: "5m", keepFiringFor: "", labels: { severity: "warning" }, annotations: { summary: "" }, other: [] };

export function RulesPage({ user, refresh }: { user: User; refresh: () => void }) {
  const { data: d, error, reload } = useData<Rules>("rules");
  const [edit, setEdit] = useState<Place | null>(null);
  const [split, setSplit] = useState<Place | null>(null);
  const [remove, setRemove] = useState<Place | null>(null);
  const [find, setFind] = useState("");
  const [type, setType] = useState<"" | Rule["type"]>("");
  const { busy, error: failed, run } = useAction();
  const can = user.role !== "viewer";
  if (!d) return <Page title="Rules"><Loading error={error} /></Page>;
  const done = async () => { setEdit(null); setSplit(null); setRemove(null); await reload(); refresh(); };
  const words = find.toLowerCase();
  const hit = (r: Rule) => (!type || r.type === type) && [r.name, r.expr, ...Object.values(r.labels)].some((x) => x.toLowerCase().includes(words));
  const groups = d.files.flatMap((f) => f.groups.map((g) => ({ file: f.path, ...g, rules: g.rules.map((rule, index) => ({ file: f.path, group: g.name, index, rule })).filter((p) => hit(p.rule)) }))).filter((g) => g.rules.length > 0);
  const first = d.files[0];
  const suggested = first?.path ?? (d.patterns[0] ?? "").replace("*", "alerts");
  return (
    <Page title="Rules" about="Alerts and recording rules. Changes go to the draft first."
      actions={can && d.patterns.length > 0 && <button className="primary" onClick={() => setEdit({ file: suggested, group: first?.groups[0]?.name ?? "alerts", index: -1, rule: blank })}>Add rule</button>}>
      {error && <Notice>{error}</Notice>}
      {d.patterns.length === 0 && <Notice kind="warning">prometheus.yml has no <code>rule_files</code> in its directory. Add a line such as <code>rules/*.yml</code> in <Link to="/files">YAML files</Link> first.</Notice>}
      {d.skipped.length > 0 && <Notice kind="warning">Not shown, because a secret in it cannot be hidden: {d.skipped.join(", ")}</Notice>}
      <div className="row">
        <input className="search" type="search" placeholder="Find a name, expression or label" aria-label="Find a rule" value={find} onChange={(e) => setFind(e.target.value)} />
        <select aria-label="Rule type" value={type} onChange={(e) => setType(e.target.value as "")}><option value="">All rules</option><option value="alert">Alerts</option><option value="record">Recording rules</option></select>
      </div>
      {groups.length === 0 && <Empty>No rule to show.</Empty>}
      {groups.map((g) => (
        <section className="card table" key={g.file + g.name}>
          <h2>{g.name} <small className="muted">{g.file}{g.interval && `, every ${g.interval}`}</small></h2>
          <table className="stack"><tbody>{g.rules.map((p) => (
            <tr key={p.index}>
              <td><b>{p.rule.name}</b><div className="row tight">{p.rule.type === "record" && <span className="tag">record</span>}
                {Object.entries(p.rule.labels).map(([k, v]) => <span key={k} className={`tag ${v === "critical" ? "error" : v === "warning" ? "warning" : ""}`}>{k === "severity" ? v : `${k}: ${v}`}</span>)}
                {p.rule.covers?.map((c) => <code key={c} className="chip">{c}</code>)}</div></td>
              <td><code className="expr">{p.rule.expr}</code></td>
              <td className="muted nowrap">{p.rule.for && `for ${p.rule.for}`}</td>
              <td className="right">{can && <>{p.rule.type === "alert" && <><button className="small" title="Use another limit for some services or machines" onClick={() => setSplit(p)}>Customize for…</button>{" "}</>}<button className="small" onClick={() => setEdit(p)}>Edit</button>{" "}<button className="small" onClick={() => setRemove(p)}>Remove</button></>}</td>
            </tr>))}</tbody></table>
        </section>
      ))}
      {edit && <RuleForm place={edit} data={d} onClose={() => setEdit(null)} onDone={done} />}
      {split && <SplitForm place={split} version={d.version} onClose={() => setSplit(null)} onDone={done} />}
      {remove && <Dialog title={`Remove ${remove.rule.name}?`} submit="Remove from the draft" danger busy={busy} error={failed} onClose={() => setRemove(null)}
        onSubmit={() => void run(async () => { await api("DELETE", "rule", { version: d.version, file: remove.file, group: remove.group, index: remove.index, name: remove.rule.name }); await done(); })}>
        <p>{remove.rule.type === "alert" ? "Nobody gets this alert after the draft is published." : "This series stops after the draft is published. Dashboards and alerts that use it will show no data."}</p>
        {remove.rule.covers && remove.rule.covers.length > 0 && <Notice kind="warning">Other rules with this name may leave out <code>{remove.rule.covers.join(", ")}</code>. Edit their expression too if they must cover it again.</Notice>}
      </Dialog>}
    </Page>
  );
}

function RuleForm({ place, data, onClose, onDone }: { place: Place; data: Rules; onClose: () => void; onDone: () => Promise<void> }) {
  const isNew = place.index < 0;
  const [f, set] = useState(place.rule);
  const [file, setFile] = useState(place.file);
  const [group, setGroup] = useState(place.group);
  const [labels, setLabels] = useState(toPairs(place.rule.labels));
  const [notes, setNotes] = useState(toPairs(place.rule.annotations));
  const { busy, error, run } = useAction();
  const area = useRef<HTMLTextAreaElement>(null);
  const cursor = useRef<[number, number] | null>(null); // Empty until the user puts the cursor in the text.
  const insert = (name: string) => {
    const [from, to] = cursor.current ?? [f.expr.length, f.expr.length];
    set({ ...f, expr: f.expr.slice(0, from) + name + f.expr.slice(to) });
    requestAnimationFrame(() => { area.current?.focus(); area.current?.setSelectionRange(from + name.length, from + name.length); });
  };
  const text = (k: "name" | "expr" | "for" | "keepFiringFor") => ({ value: f[k], onChange: (e: { target: { value: string } }) => set({ ...f, [k]: e.target.value }) });
  const save = () => run(async () => {
    const { other: _, covers: __, ...rule } = f;
    const alert = f.type === "alert";
    await api("PUT", "rule", {
      version: data.version, file: file.trim(), group: group.trim(), index: place.index,
      rule: { ...rule, name: f.name.trim(), expr: f.expr.trim(), for: alert ? f.for.trim() : "", keepFiringFor: alert ? f.keepFiringFor.trim() : "",
        labels: fromPairs(labels, "label"), annotations: alert ? fromPairs(notes.filter(([, v]) => v !== "" || !isNew), "annotation") : {} },
    });
    await onDone();
  });
  const alert = f.type === "alert";
  return (
    <Dialog wide title={isNew ? "Add rule" : `Edit ${place.rule.name}`} submit="Save to the draft" busy={busy} error={error} onClose={onClose} onSubmit={() => void save()}>
      <div className="grid">
        {isNew && <>
          <Field label="Type"><select value={f.type} onChange={(e) => set({ ...f, type: e.target.value as Rule["type"] })}><option value="alert">Alert</option><option value="record">Recording rule</option></select></Field>
          <Field label="File" hint={`A new file must match ${data.patterns.join(" or ")}`}><input list="files" value={file} onChange={(e) => setFile(e.target.value)} required /><datalist id="files">{data.files.map((x) => <option key={x.path} value={x.path} />)}</datalist></Field>
          <Field label="Group" hint="A new name creates a group"><input list="groups" value={group} onChange={(e) => setGroup(e.target.value)} required /><datalist id="groups">{data.files.find((x) => x.path === file)?.groups.map((g) => <option key={g.name} value={g.name} />)}</datalist></Field>
        </>}
        <Field label={alert ? "Alert name" : "Series name"}><input {...text("name")} required autoFocus /></Field>
      </div>
      <MetricSearch onPick={insert} />
      <Field label="Expression (PromQL)" hint="PromDraft checks it when you save."><textarea ref={area} className="mono" rows={Math.min(12, Math.max(3, f.expr.split("\n").length + 1))} {...text("expr")} onSelect={(e) => { cursor.current = [e.currentTarget.selectionStart, e.currentTarget.selectionEnd]; }} required spellCheck={false} /></Field>
      <CurrentValues expr={f.expr} alert={alert} onExpr={(expr) => set({ ...f, expr })} />
      {alert && <div className="grid">
        <Field label="For" hint="How long the problem must last"><input {...text("for")} placeholder="0s" /></Field>
        <Field label="Keep firing for" hint="Avoids an alert that stops and starts"><input {...text("keepFiringFor")} placeholder="0s" /></Field>
      </div>}
      <Pairs label="Labels" value={labels} onChange={setLabels} suggest={alert ? ["severity"] : []} />
      {alert && <Pairs label="Annotations" long value={notes} onChange={setNotes} suggest={["summary", "description", "runbook_url"]} />}
      {place.rule.other.length > 0 && <p className="muted">These settings stay as they are: {place.rule.other.join(", ")}.</p>}
    </Dialog>
  );
}
