import { useEffect, useState } from "react";
import { api, type AuditEvent, type Role, type User } from "../api.ts";
import { Dialog, Failure, Field, Loading, Notice, Page, useAction, useData, when } from "../ui.tsx";

const roles: Record<Role, string> = {
  viewer: "Viewer: reads the configuration", editor: "Editor: also changes the draft", admin: "Admin: also publishes and manages users",
};
const RoleOptions = () => (Object.keys(roles) as Role[]).map((r) => <option key={r} value={r}>{roles[r]}</option>);

export function UsersPage({ me }: { me: User }) {
  const { data: d, error, reload } = useData<{ users: User[] }>("users");
  const [dialog, setDialog] = useState<{ kind: "new" } | { kind: "password" | "delete"; user: User } | null>(null);
  const [f, set] = useState({ username: "", password: "", role: "viewer" as Role });
  const { busy, error: failed, run } = useAction();
  if (!d) return <Page title="Users"><Loading error={error} /></Page>;
  const act = (method: "POST" | "PUT" | "DELETE", path: string, body: object) => run(async () => {
    await api(method, path, body);
    setDialog(null);
    set({ username: "", password: "", role: "viewer" });
    await reload();
  });
  const password = <Field label="Temporary password" hint="At least 12 characters. The user must change it at the next sign-in."><input type="password" autoComplete="new-password" value={f.password} onChange={(e) => set({ ...f, password: e.target.value })} required /></Field>;
  const close = () => { setDialog(null); set({ ...f, password: "" }); };
  return (
    <Page title="Users" actions={<button className="primary" onClick={() => setDialog({ kind: "new" })}>Add user</button>}>
      {!dialog && <Failure error={failed} />}
      <div className="card table"><table>
        <thead><tr><th>Name</th><th>Role</th><th>State</th><th><span className="sr">Actions</span></th></tr></thead>
        <tbody>{d.users.map((u) => (
          <tr key={u.id}>
            <td><b>{u.username}</b>{u.id === me.id && <span className="muted"> (you)</span>}</td>
            <td><select aria-label={`Role of ${u.username}`} value={u.role} disabled={busy || u.id === me.id} onChange={(e) => void act("PUT", "users", { id: u.id, role: e.target.value, disabled: u.disabled })}><RoleOptions /></select></td>
            <td>{u.disabled ? <span className="tag error">disabled</span> : u.mustChange ? <span className="tag warning">new password needed</span> : <span className="tag ok">active</span>}</td>
            <td className="right">{u.id !== me.id && <>
              <button className="small" disabled={busy} onClick={() => void act("PUT", "users", { id: u.id, role: u.role, disabled: !u.disabled })}>{u.disabled ? "Enable" : "Disable"}</button>{" "}
              <button className="small" onClick={() => setDialog({ kind: "password", user: u })}>Reset password</button>{" "}
              <button className="small" onClick={() => setDialog({ kind: "delete", user: u })}>Delete</button></>}</td>
          </tr>))}</tbody>
      </table></div>
      {dialog?.kind === "new" && <Dialog title="Add user" submit="Add user" busy={busy} error={failed} onClose={close} onSubmit={() => void act("POST", "users", f)}>
        <Field label="User name"><input value={f.username} onChange={(e) => set({ ...f, username: e.target.value })} required autoFocus autoComplete="off" /></Field>
        <Field label="Role"><select value={f.role} onChange={(e) => set({ ...f, role: e.target.value as Role })}><RoleOptions /></select></Field>{password}
      </Dialog>}
      {dialog?.kind === "password" && <Dialog title={`Reset the password of ${dialog.user.username}`} submit="Reset password" busy={busy} error={failed} onClose={close}
        onSubmit={() => void act("POST", "users/password", { id: dialog.user.id, password: f.password })}>{password}</Dialog>}
      {dialog?.kind === "delete" && <Dialog title={`Delete ${dialog.user.username}?`} submit="Delete user" danger busy={busy} error={failed} onClose={close}
        onSubmit={() => void act("DELETE", "users", { id: dialog.user.id })}><p>The account goes away. History and the audit log keep the name.</p></Dialog>}
    </Page>
  );
}

export function AuditPage() {
  const [events, setEvents] = useState<AuditEvent[]>([]);
  const [more, setMore] = useState(true);
  const { busy, error, run } = useAction();
  const load = (before?: number) => run(async () => {
    const r = await api<{ events: AuditEvent[] }>("GET", `audit${before ? `?before=${before}` : ""}`);
    setEvents((old) => (before ? [...old, ...r.events] : r.events));
    setMore(r.events.length === 100);
  });
  useEffect(() => { void load(); }, []);
  return (
    <Page title="Audit log" about="Who did what, and when.">
      {error && <Notice>{error.message}</Notice>}
      <div className="card table"><table>
        <thead><tr><th>Time</th><th>User</th><th>Action</th><th>Detail</th><th>Address</th></tr></thead>
        <tbody>{events.map((e) => <tr key={e.id}><td className="nowrap">{when(e.at)}</td><td>{e.username}</td><td>{e.action}</td><td>{e.detail}</td><td className="muted">{e.ip}</td></tr>)}</tbody>
      </table></div>
      {more && events.length > 0 && <button disabled={busy} onClick={() => void load(events.at(-1)!.id)}>Show older</button>}
    </Page>
  );
}
