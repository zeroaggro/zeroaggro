/**
 * Wire bodies copied from the JSON examples in docs/adr/0003-read-api.md, so the tests exercise
 * exactly the frozen shapes. Each builder returns a fresh object the test may modify.
 */
import { vi } from 'vitest';
import type { FetchLike } from '../src/api/http';

export const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

export const adrProjects = () => ({ projects: [{ id: 'home', name: 'Home', role: 'owner' }] });

export const adrIssue = () => ({
  id: 'home:src_github:github:HomeWarden#pr-4', project_id: 'home', source_id: 'src_github',
  stable_key: 'github:HomeWarden#pr-4', severity: 'warn', title: 'HomeWarden #4: bump vite',
  detail: '', url: 'https://github.com/example/HomeWarden/pull/4', route_tags: ['ops'],
  status: 'open', first_seen_at: '2026-12-11T10:00:00.123456Z', last_seen_at: '2026-12-11T14:00:00Z',
  resolved_at: null as string | null,
});

export const adrIssues = () => ({ issues: [adrIssue()] });

export const adrNode = () => ({
  id: 'nas-01', project_id: 'home', name: 'NAS', hostname: 'nas', agent_version: '0.1.0',
  os: 'linux', arch: 'amd64', interval_sec: 60 as number | null, status: 'ok',
  first_seen_at: '2026-12-10T08:00:00Z' as string | null, last_seen_at: '2026-12-11T13:59:30Z' as string | null,
  next_due_at: '2026-12-11T14:00:30Z' as string | null, open_issues: 2, worst_severity: 'critical' as string | null,
  sources: ['nas-01/disk', 'zeroaggro/dms/nas-01'],
  latest: [{ source_id: 'nas-01/disk', metric_name: 'disk_used_percent', time: '2026-12-11T13:59:30Z', value: 71.5 }],
});

/** A node that never sent a heartbeat (ADR: nulls and empty strings). */
export const adrNeverSeenNode = () => ({
  ...adrNode(), id: 'new-01', name: 'new-01', hostname: '', agent_version: '', os: '', arch: '',
  interval_sec: null, status: 'never_seen', first_seen_at: null, last_seen_at: null, next_due_at: null,
  open_issues: 0, worst_severity: null, sources: [], latest: [],
});

export const adrNodes = () => ({ nodes: [adrNode()] });

/** 120 buckets; the first is empty like the ADR example (`[null, 12.5, 13.0, …]`). */
export const adrMetrics = () => ({
  node_id: 'nas-01', range: '1h', start_at: '2026-12-11T13:00:30Z', step_sec: 30,
  series: [{
    source_id: 'nas-01/host', metric_name: 'cpu_usage_percent', unit: 'percent',
    values: Array.from({ length: 120 }, (_, i) => (i === 0 ? null : i === 1 ? 12.5 : 13)) as (number | null)[],
  }],
});

/** The same metrics over the window `url` asks for, so a chart of the last hours has them in view. */
export const adrMetricsAt = (url: string) => {
  const q = new URL(url, 'http://relay').searchParams;
  const [from, to] = [Date.parse(q.get('from')!), Date.parse(q.get('to')!)];
  return { ...adrMetrics(), range: '', start_at: new Date(from).toISOString(), step_sec: (to - from) / 120_000 };
};

export const adrSources = () => ({
  sources: [
    { id: 'nas-01/disk', agent_id: 'nas-01', enabled: true, receiver_owned: false, created_at: '2026-12-10T08:00:00Z' },
    { id: 'zeroaggro/dms/nas-01', agent_id: 'nas-01', enabled: true, receiver_owned: true, created_at: '2026-12-10T08:00:00Z' },
  ],
});

export const adrError = (code: string, message: string, field?: string) => ({ error: { code, message, ...(field ? { field } : {}) } });

/** GET /api/v1/server bodies (ADR "Browser sessions"). */
export const adrServerInfo = (kind: 'relay' | 'cloud' = 'relay') =>
  kind === 'relay' ? { kind: 'relay', login: 'admin_token', api_version: 1 } : { kind: 'cloud', login: 'password', api_version: 1 };

/** The cloud's GET /api/v1/me body (ADR "Browser sessions"): the user and their memberships. */
export const adrCloudMe = () => ({
  user: { id: 'u1', email: 'a@example.com', created_at: '2026-03-03T09:00:00Z', email_verified: true },
  projects: [
    { project: { id: 'home', name: 'Home', plan_tier: 'free', created_at: '2026-03-03T09:00:00Z' }, role: 'owner' },
  ],
});

/**
 * GET /api/v1/me/deletion (cloud ADR 0007, api.AccountDeletionPreview): one project of each kind.
 * `new_owner_email` / `owner_email` are omitempty, so the second transferred project and the
 * second membership omit them.
 */
export const adrDeletionPreview = () => ({
  deleted_projects: [{ id: 'home', name: 'Home' }],
  transferred_projects: [
    { id: 'lab', name: 'Lab', new_owner_email: 'kim@example.com' },
    { id: 'old', name: 'Old Lab' },
  ],
  shared_projects: [] as { id: string; name: string; other_members: string[] }[],
  left_memberships: [
    { project_id: 'game', project_name: 'Game Server', role: 'editor', owner_email: 'alex@example.com' },
    { project_id: 'club', project_name: 'Club', role: 'viewer' },
  ],
});

/** api.SharedProject of a project the user owns with two other members and no other owner. */
export const adrSharedProject = (id = 'game', name = 'Game Server', others = ['alex@example.com', 'jo@example.com']) => ({
  id, name, other_members: others,
});

/** The 409 body of DELETE /api/v1/me (api.DeleteAccountConflict). */
export const adrDeleteConflict = (shared = [adrSharedProject()]) => ({
  error: { code: 'conflict', message: 'account owns projects shared with other members' },
  shared_projects: shared,
});

/** Session routes of a signed-in browser: server info and a 200 /me. */
export const signedIn = (kind: 'relay' | 'cloud' = 'relay') => ({
  '/api/v1/server': adrServerInfo(kind),
  '/api/v1/me': kind === 'relay' ? { auth: 'session' } : adrCloudMe(),
});

export interface FakeServer {
  fetch: FetchLike & ReturnType<typeof vi.fn>;
  /** Request URLs in order. */
  urls: () => string[];
}

/** An ADR read-API server: `routes` maps a path (without query) to a body or a Response factory. */
export function fakeServer(routes: Record<string, unknown | ((url: string, init?: RequestInit) => Response | Promise<Response>)>): FakeServer {
  const fetch = vi.fn(async (url: string, init?: RequestInit) => {
    const path = url.replace(/^https?:\/\/[^/]+/, '').split('?')[0]!;
    const hit = routes[path];
    if (hit === undefined) return json(adrError('not_found', `no route ${path}`), 404);
    return typeof hit === 'function' ? (hit as (u: string, i?: RequestInit) => Response | Promise<Response>)(url, init) : json(hit);
  });
  return { fetch, urls: () => fetch.mock.calls.map((c) => String(c[0])) };
}
