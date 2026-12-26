import { useEffect, useState } from "react";
import { api, type Current, type Metrics, type Scope, type Threshold } from "../api.ts";
import { Dialog, Failure, Field, fromPairs, message, Notice, Pairs, plural, toPairs, useAction } from "../ui.tsx";
import type { Place } from "./rules.tsx";

const operators = [">", ">=", "<", "<=", "==", "!="];
const compose = (t: Threshold) => t.before + t.number + t.after;

// The operator is the last one in the text before the number.
function withOperator(t: Threshold, op: string): Threshold {
  if (!t.op) return { ...t, op, before: `${t.before} ${op} `, number: t.number || "0" };
  const at = t.before.lastIndexOf(t.op);
  return { ...t, op, before: t.before.slice(0, at) + op + t.before.slice(at + t.op.length) };
}
const isNumber = (s: string) => s.trim() !== "" && !Number.isNaN(toNumber(s));

function toNumber(s: string) {
  const t = s.trim().replace(/^\+/, "");
  if (/^-?inf$/i.test(t)) return t.startsWith("-") ? -Infinity : Infinity;
  return Number(t);
}

function fires(value: string, op: string, limit: string) {
  const a = toNumber(value), b = toNumber(limit);
  switch (op) {
    case ">": return a > b;
    case ">=": return a >= b;
    case "<": return a < b;
    case "<=": return a <= b;
    case "==": return a === b;
    case "!=": return a !== b;
    default: return true; // Without a limit every result fires.
  }
}

const short = (v: string) => {
  const n = toNumber(v);
  return Number.isFinite(n) ? n.toLocaleString(undefined, { maximumSignificantDigits: 6 }) : v;
};

// Waits until the user stops typing.
function useLater(run: () => () => void, wait: number, on: unknown[]) {
  useEffect(() => {
    let stop: (() => void) | undefined;
    const t = setTimeout(() => { stop = run(); }, wait);
    return () => { clearTimeout(t); stop?.(); };
  }, on);
}

export function MetricSearch({ onPick }: { onPick: (name: string) => void }) {
  const [find, setFind] = useState("");
  const [found, setFound] = useState<Metrics | null>(null);
  const [error, setError] = useState("");
  useLater(() => {
    let live = true;
    if (find.trim() === "") setFound(null);
    else api<Metrics>("GET", `metrics?find=${encodeURIComponent(find)}`).then(
      (m) => { if (live) { setFound(m); setError(""); } },
      (e) => { if (live) { setFound(null); setError(message(e)); } });
    return () => { live = false; };
  }, 250, [find]);
  return (
    <div className="field">
      <span>Find a metric</span>
      <input type="search" aria-label="Find a metric" placeholder="Such as cpu, memory or http requests" value={find} onChange={(e) => setFind(e.target.value)}
        onKeyDown={(e) => { if (e.key === "Enter") e.preventDefault(); }} />
      {error && <small>{error}. You can still write the expression yourself.</small>}
      {found && <div className="metrics">
        {found.metrics.map((m) => (
          <button type="button" key={m.name} onClick={() => { onPick(m.name); setFind(""); }}>
            <code>{m.name}</code> {m.type && <span className="tag">{m.type}</span>}{m.help && <small className="muted">{m.help}</small>}
          </button>))}
        {found.metrics.length === 0 && <small className="pad">{found.all === 0 ? "Prometheus has no metrics yet." : "No metric matches."}</small>}
        {found.total > found.metrics.length && <small className="pad">{found.total - found.metrics.length} more. Type more words.</small>}
      </div>}
    </div>
  );
}

// Shows what the expression returns now, and which results reach the limit.
export function CurrentValues({ expr, alert, auto, onExpr }: { expr: string; alert: boolean; auto?: boolean; onExpr: (expr: string) => void }) {
  const [now, setNow] = useState<Current | null>(null);
  const [typed, setLimit] = useState<Threshold | null>(null);
  const [all, setAll] = useState(false);
  const { busy, error, run } = useAction();
  const load = () => run(async () => {
    setAsked(expr);
    const d = await api<Current>("POST", "query", { expr });
    setNow(d);
    setLimit(d.value);
    setAll(false);
  });
  // The values belong to the left side. Another limit does not make them old.
  const [asked, setAsked] = useState("");
  useEffect(() => { if (auto) void load(); }, []);
  const limit = now && expr === asked ? now.value : typed;
  const current = now && limit && (expr === asked || expr === compose(limit));
  const change = (t: Threshold) => {
    setLimit(t);
    onExpr(compose(t));
  };
  const button = <button type="button" className="small" disabled={busy || expr.trim() === ""} onClick={() => void load()}>{busy ? "Asking Prometheus…" : now ? "Refresh values" : "Show current values"}</button>;
  if (!current) return <div className="values"><div className="row">{button}{now && <small className="muted">The expression changed.</small>}</div><Failure error={error} /></div>;
  const valid = limit.op === "" || isNumber(limit.number);
  const rows = now.series.map((s) => ({ ...s, fire: alert && valid && fires(s.value, limit.op, limit.number) }));
  const down = limit.op.startsWith("<");
  rows.sort((a, b) => Number(b.fire) - Number(a.fire) || (down ? toNumber(a.value) - toNumber(b.value) : toNumber(b.value) - toNumber(a.value)));
  const firing = rows.filter((r) => r.fire).length;
  const names = [...new Set(rows.flatMap((r) => Object.keys(r.labels)))];
  const same = rows.length > 1 ? names.filter((n) => rows.every((r) => r.labels[n] === rows[0]?.labels[n])) : [];
  const shown = rows.slice(0, all ? 200 : 8);
  return (
    <div className="values">
      <div className="row between">
        {alert ? <div className="row limit">
          <b>Fire when the value is</b>
          <select aria-label="Comparison" value={limit.op} onChange={(e) => change(withOperator(limit, e.target.value))}>
            {limit.op === "" && <option value="">any result</option>}{operators.map((o) => <option key={o}>{o}</option>)}</select>
          {limit.op !== "" && <input aria-label="Limit" className="mono" value={limit.number} onChange={(e) => change({ ...limit, number: e.target.value })} />}
        </div> : <b>{plural(now.total, "result")}</b>}
        {button}
      </div>
      <Failure error={error} />
      {alert && (rows.length === 0
        ? <Notice kind="warning">{limit.op ? <>Prometheus has no data for <code>{limit.expr}</code> now, so this alert cannot fire.</> : "The expression returns nothing now, so no alert would fire."}</Notice>
        : !valid ? <Notice kind="warning">The limit must be a number.</Notice>
          : <Notice kind={firing > 0 ? "warning" : "ok"}><b>{firing} of {now.total > rows.length ? `the first ${rows.length} (${now.total} in total)` : rows.length}</b> {firing === 1 ? "is" : "are"} past this limit now.</Notice>)}
      {rows.length > 0 && <div className="scroll"><table><tbody>
        {shown.map((r, i) => (
          <tr key={i} className={r.fire ? "fire" : ""}>
            <td>{names.filter((n) => !same.includes(n) && r.labels[n]).map((n) => <span key={n} className="chip"><small className="muted">{n}</small> {r.labels[n]}</span>)}{names.length === same.length && <span className="muted">one result</span>}</td>
            <td className="right mono">{short(r.value)}</td>
          </tr>))}</tbody></table></div>}
      {rows.length > shown.length && !all && <button type="button" className="small" onClick={() => setAll(true)}>Show {Math.min(rows.length, 200) - shown.length} more</button>}
    </div>
  );
}

const owners = ["service", "app", "team", "instance", "hostname", "job"];
const zones = ["environment", "env", "zone", "region", "datacenter", "site", "cluster"];

// A list of values to tick. A value that Prometheus does not know yet can be typed.
function Choices({ label, known, values, wait, onChange }: { label: string; known: string[]; values: string[]; wait: boolean; onChange: (v: string[]) => void }) {
  const [find, setFind] = useState("");
  const typed = find.trim();
  const list = [...values.filter((v) => !known.includes(v)), ...known];
  const shown = list.filter((v) => v.toLowerCase().includes(typed.toLowerCase()));
  const toggle = (v: string) => onChange(values.includes(v) ? values.filter((x) => x !== v) : [...values, v]);
  return <>
    <input type="search" aria-label={`Find or add a value of ${label}`} placeholder={`Find or type a value${label && ` of ${label}`}`} value={find} onChange={(e) => setFind(e.target.value)}
      onKeyDown={(e) => { if (e.key !== "Enter") return; e.preventDefault(); if (typed && !values.includes(typed) && (shown.length === 0 || list.includes(typed))) { toggle(typed); setFind(""); } }} />
    <div className="choices">
      {shown.slice(0, 200).map((v) => <label key={v} className="chip"><input type="checkbox" checked={values.includes(v)} onChange={() => toggle(v)} /> {v || "(empty)"}</label>)}
      {typed && !list.includes(typed) && <button type="button" className="small" onClick={() => { toggle(typed); setFind(""); }}>+ Use “{typed}”</button>}
      {shown.length === 0 && !typed && <small className="muted">{wait ? "Loading…" : "No values found. Type one."}</small>}
    </div>
  </>;
}

// Makes a second rule for some services or machines. The first one stops covering them.
export function SplitForm({ place, version, onClose, onDone }: { place: Place; version: number; onClose: () => void; onDone: () => Promise<void> }) {
  const { rule } = place;
  const [label, setLabel] = useState("");
  const [values, setValues] = useState<string[]>([]);
  const [second, setSecond] = useState("");
  const [inside, setInside] = useState<string[]>([]);
  const [scope, setScope] = useState<Scope | null>(null);
  const [failed, setFailed] = useState("");
  const [expr, setExpr] = useState("");
  const [wait, setWait] = useState(true);
  const [time, setTime] = useState(rule.for);
  const [labels, setLabels] = useState(toPairs(rule.labels));
  const { busy, error, run } = useAction();
  const others = scope?.labels.filter((l) => l !== label) ?? [];
  // Services usually have several environments, so offer that label first.
  const where = !label ? "" : others.includes(second) ? second : (zones.includes(label) ? owners : zones).find((z) => others.includes(z)) ?? others[0] ?? "";
  const within = { label: where, values: inside };
  const key = JSON.stringify([label, values, within]);
  useEffect(() => { setWait(true); }, [key]);
  useLater(() => {
    let live = true;
    api<Scope>("POST", "rule/scope", { expr: rule.expr, label, values, within }).then((s) => {
      if (!live) return;
      setScope(s);
      setFailed("");
      setWait(false);
      if (s.value) setExpr(compose(s.value));
      if (!label) setLabel(owners.find((p) => s.labels.includes(p)) ?? s.labels[0] ?? "");
    }, (e) => { if (live) { setFailed(message(e)); setWait(false); } });
    return () => { live = false; };
  }, 200, [key]);
  const ready = values.length > 0 && scope?.value !== undefined && !wait && failed === "";
  const save = () => run(async () => {
    if (!ready) throw new Error("Choose at least one value first.");
    await api("POST", "rule/split", {
      version, file: place.file, group: place.group, index: place.index, name: rule.name, label, values, within,
      rule: { type: "alert", name: rule.name, expr: expr.trim(), for: time.trim(), keepFiringFor: rule.keepFiringFor, labels: fromPairs(labels, "label"), annotations: rule.annotations },
    });
    await onDone();
  });
  const zone = inside.join(", ");
  return (
    <Dialog wide title={`Customize ${rule.name}`} submit="Save to the draft" busy={busy} error={error} onClose={onClose} onSubmit={() => void save()}>
      <p className="muted">The services or machines that you choose get their own limit. All others keep the rule that you have now.</p>
      <Field label="Choose by" hint={scope && !scope.live ? "Prometheus did not answer, so this list comes from the scrape jobs." : undefined}>
        <select value={label} onChange={(e) => { setLabel(e.target.value); setValues([]); setInside([]); }}>
          {scope?.labels.map((l) => <option key={l}>{l}</option>)}</select></Field>
      <fieldset>
        <legend>Who gets the new limit {values.length > 0 && <span className="muted">({values.length} chosen)</span>}</legend>
        <Choices key={label} label={label} known={scope?.values ?? []} values={values} wait={wait} onChange={setValues} />
      </fieldset>
      {values.length > 0 && where && <fieldset>
        <legend>Only where <select className="inline" aria-label="Only where this label" value={where} onChange={(e) => { setSecond(e.target.value); setInside([]); }}>{others.map((l) => <option key={l}>{l}</option>)}</select> is <span className="muted">{inside.length > 0 ? `(${inside.length} chosen)` : "(optional, nothing chosen means all)"}</span></legend>
        <Choices key={where} label={where} known={scope?.within ?? []} values={inside} wait={wait} onChange={setInside} />
      </fieldset>}
      {failed && <Notice>{failed}</Notice>}
      {values.length > 0 && scope?.value && failed === "" && <>
        {scope.series === 0 && <Notice kind="warning">No series matches this choice now, so the new rule would never fire. Try another label, or check the values.</Notice>}
        {scope.shared !== undefined && scope.shared > 0 && <Notice kind="warning">{plural(scope.shared, "machine")} also {scope.shared === 1 ? "has" : "have"} other values of <code>{label}</code>{inside.length > 0 && <> or <code>{where}</code></>}, and the old limit still applies there. Choose by <code>instance</code> to separate whole machines.</Notice>}
        <Field label="Expression for them"><textarea className="mono" rows={Math.min(10, Math.max(2, expr.split("\n").length))} value={expr} onChange={(e) => setExpr(e.target.value)} spellCheck={false} required /></Field>
        <CurrentValues key={scope.value.before} expr={expr} alert auto onExpr={setExpr} />
        <div className="grid"><Field label="For" hint="How long the problem must last"><input value={time} onChange={(e) => setTime(e.target.value)} placeholder="0s" /></Field></div>
        <Pairs label="Labels" value={labels} onChange={setLabels} suggest={["severity"]} />
        {scope.kept && <details><summary>The same choice outside {zone} keeps the old limit, in a rule of its own</summary><pre className="expr mono">{scope.kept}</pre></details>}
        <details><summary>The rule for all others becomes</summary><pre className="expr mono">{scope.rest}</pre></details>
      </>}
    </Dialog>
  );
}
