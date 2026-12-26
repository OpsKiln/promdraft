export type Role = "viewer" | "editor" | "admin";
export type User = { id: number; username: string; role: Role; disabled: boolean; mustChange: boolean; createdAt: number };
export type Session = { user: User | null; setupRequired: boolean; version: string };
export type Issue = { file: string; line?: number; severity: "error" | "warning"; message: string };
export type FileInfo = { path: string; kind: "main" | "rules" | "targets" | "scrape"; status: "unchanged" | "changed" | "added" | "deleted"; author?: string; size: number };
export type Files = { version: number; files: FileInfo[]; rulePatterns: string[]; targetPatterns: string[] };
export type FileBody = { version: number; path: string; content: string; hidden: number };
export type StaticGroup = { targets: string[]; labels: Record<string, string> };
export type Job = {
  file: string; name: string; interval: string; timeout: string; metricsPath: string; scheme: string;
  static: StaticGroup[]; other: string[]; health?: { up: number; total: number };
};
export type Jobs = { version: number; jobs: Job[]; files: string[]; skipped: string[]; defaults: { interval: string; timeout: string } };
export type Rule = {
  type: "alert" | "record"; name: string; expr: string; for: string; keepFiringFor: string;
  labels: Record<string, string>; annotations: Record<string, string>; other: string[]; covers?: string[];
};
// Before + op + number + after is the whole expression. expr is the part that is compared.
export type Threshold = { expr: string; op: string; number: string; before: string; after: string };
export type Current = { value: Threshold; series: { labels: Record<string, string>; value: string }[]; total: number };
export type Metrics = { metrics: { name: string; type?: string; help?: string }[]; total: number; all: number };
export type Scope = { live: boolean; labels: string[]; values: string[] | null; within: string[] | null; value?: Threshold; rest?: string; kept?: string; series?: number; shared?: number };
export type Group = { name: string; interval: string; rules: Rule[] };
export type Rules = { version: number; files: { path: string; groups: Group[] }[]; skipped: string[]; patterns: string[] };
export type Diff = { path: string; status: "changed" | "added" | "deleted"; author?: string; conflict: boolean; diff: string };
export type Change = { action: "added" | "changed" | "removed"; type: string; name: string; file: string };
export type Review = { version: number; files: Diff[]; changes: Change[]; removals: number; issues: Issue[] };
export type Revision = { id: number; createdAt: number; author: string; message: string; status: "pending" | "published" | "baseline" | "failed"; note: string };
export type AuditEvent = { id: number; at: number; username: string; ip: string; action: string; detail: string };
export type Overview = {
  prometheus: { reachable: boolean; version: string; reloadOk: boolean };
  config: { path: string; loaded: string; writable: boolean; mismatch: boolean; unmanaged?: string[] | null };
  library: string; revisions: Revision[]; problem?: string; issues?: Issue[]; version?: number;
  counts?: { jobs: number; alerts: number; records: number; files: number; draft: number };
};

export class ApiError extends Error {
  constructor(message: string, readonly status: number, readonly issues: Issue[]) {
    super(message);
  }
}

export async function api<T>(method: "GET" | "POST" | "PUT" | "DELETE", path: string, body?: unknown): Promise<T> {
  let res: Response;
  try {
    res = await fetch(`/api/${path}`, {
      method,
      headers: method === "GET" ? {} : { "Content-Type": "application/json" },
      body: method === "GET" ? undefined : JSON.stringify(body ?? {}),
    });
  } catch {
    throw new ApiError("PromDraft does not answer. Check your connection and try again.", 0, []);
  }
  const data = await res.json().catch(() => ({ error: `unexpected answer (${res.status})` }));
  if (!res.ok) {
    if (res.status === 401 && path !== "login") window.dispatchEvent(new Event("signed-out"));
    throw new ApiError(data.error ?? "something went wrong", res.status, data.issues ?? []);
  }
  return data as T;
}
