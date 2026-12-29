/**
 * A fake cloud for the project lifecycle (#249): projects, members, invitations and quotas live in
 * `state`, and create, rename and delete change them the way cloud/internal/store does.
 */
import { buildApi } from '../src/api';
import type { ProjectRole } from '../src/api/types';
import { adrError, adrServerInfo, fakeServer, json } from './adrFixtures';
import { noContent, track } from './authHarness';
import { mountRoot } from './helpers';

export const ME = 'a@example.com';
const CREATED = '2026-03-03T09:00:00Z';

export const TRIAL_LIMITS = {
  max_agents: 10,
  max_members: 3,
  max_analytics_apps: 3,
  analytics_daily_events: 100_000,
  analytics_retention_days: 30,
  analytics_rollup_retention_days: 365,
};

/** GET /projects/{id} (store.ProjectDetails). */
export const wireDetails = (over: Record<string, unknown> = {}) => ({
  project: { id: 'game', name: 'Game Server', plan_tier: 'trial', created_at: CREATED },
  role: 'owner',
  billing_owner: true,
  limits: { ...TRIAL_LIMITS },
  ...over,
});

/** GET /projects/{id}/deletion (store.ProjectDeletionPreview). */
export const wirePreview = (over: Record<string, unknown> = {}) => ({
  project: { id: 'game', name: 'Game Server' },
  other_members: [] as string[],
  pending_invitations: 0,
  agents: 2,
  sources: 6,
  sinks: 1,
  analytics_apps: 1,
  ...over,
});

/** GET /projects/{id}/board (store.Board) without a card. */
export const wireBoard = (over: Record<string, unknown> = {}) => ({
  evaluated_at: '2026-12-13T12:00:00Z',
  max_cards: 24,
  allowed_metric_ranges: ['1h', '6h', '24h', '7d', '30d', '90d', '365d'],
  fleet_health: { total_devices: 0, healthy_devices: 0, agents: 0, relays: 0, open_issues: 0, worst_severity: null, devices: [] as unknown[] },
  cards: [] as unknown[],
  ...over,
});

export interface FakeProject {
  id: string;
  name: string;
  role: ProjectRole;
  /** The caller's account pays for it. */
  mine: boolean;
  /** Emails of the other members. */
  others: string[];
  pending: string[];
  agents: number;
  sources: number;
  sinks: number;
  apps: number;
}

export const fakeProject = (id: string, name: string, over: Partial<FakeProject> = {}): FakeProject => ({
  id, name, role: 'owner', mine: true, others: [], pending: [], agents: 1, sources: 2, sinks: 1, apps: 1, ...over,
});

const node = (projectId: string, i: number) => ({
  id: `n${i}`, project_id: projectId, name: `node-${i}`, hostname: '', agent_version: '', os: '', arch: '', interval_sec: null,
  status: 'never_seen', first_seen_at: null, last_seen_at: null, next_due_at: null, open_issues: 0, worst_severity: null, sources: [], latest: [],
});
const source = (i: number) => ({ id: `s${i}`, agent_id: null, enabled: true, receiver_owned: false, created_at: CREATED });
const app = (i: number) => ({ id: `app_${i}`, name: `App ${i}`, disabled: false, created_at: CREATED, rotated_at: null });
const list = <T>(n: number, make: (i: number) => T) => Array.from({ length: n }, (_, i) => make(i + 1));

type Handler = (url: string, init: RequestInit) => Response | Promise<Response>;

export function lifecycleCloud(projects: FakeProject[], opts: { tier?: string; max?: number; quotas?: boolean; analytics?: boolean } = {}) {
  const tier = opts.tier ?? 'trial';
  const state = {
    projects,
    max: opts.max ?? 3,
    limits: { ...TRIAL_LIMITS } as Record<string, number>,
    /** "METHOD /path" → an answer instead of the regular one. */
    override: {} as Record<string, Handler>,
    /** Answers before the regular routes, for paths with an ID in them; null passes. */
    handle: null as ((method: string, path: string, init: RequestInit, url: string) => Response | Promise<Response> | null) | null,
  };
  const owned = () => state.projects.filter((p) => p.mine).length;
  const wire = (p: FakeProject) => ({ id: p.id, name: p.name, plan_tier: tier, created_at: CREATED });
  const details = (p: FakeProject) => wireDetails({ project: wire(p), role: p.role, billing_owner: p.mine, limits: state.limits });

  const routes: Record<string, Handler> = {
    'GET /api/v1/server': () => json({ ...adrServerInfo('cloud'), ...(opts.analytics === false ? {} : { analytics: true }) }),
    'GET /api/v1/me': () =>
      json({
        user: { id: 'u1', email: ME, created_at: CREATED, email_verified: true },
        projects: state.projects.map((p) => ({ project: wire(p), role: p.role })),
        ...(opts.quotas === false ? {} : { account_tier: tier, owned_projects: owned(), max_owned_projects: state.max }),
      }),
    'GET /api/v1/projects': () => json({ projects: state.projects.map(({ id, name, role }) => ({ id, name, role })) }),
    'POST /api/v1/projects': (_u, init) => {
      const { name } = JSON.parse(String(init.body)) as { name: string };
      if (owned() >= state.max) return json(adrError('plan_limit_exceeded', 'limit'), 403);
      const p = fakeProject(`p${state.projects.length + 1}`, name, { agents: 0, sources: 0, sinks: 0, apps: 0 });
      state.projects = [...state.projects, p];
      return json({ project: wire(p), role: 'owner' }, 201);
    },
    'GET /api/v1/invitations': () => json({ invitations: [] }),
  };

  function projectRoute(p: FakeProject, rest: string, method: string, init: RequestInit): Response | null {
    switch (`${method} ${rest}`) {
      case 'GET ':
        return json(details(p));
      case 'PATCH ': {
        const { name } = JSON.parse(String(init.body)) as { name: string };
        const next = { ...p, name };
        state.projects = state.projects.map((x) => (x.id === p.id ? next : x));
        return json(details(next));
      }
      case 'DELETE ': {
        const { confirm_name, delete_shared } = JSON.parse(String(init.body)) as { confirm_name: string; delete_shared: boolean };
        if (confirm_name !== p.name) return json(adrError('invalid_request', 'not this name', 'confirm_name'), 400);
        if (p.others.length && !delete_shared) return json({ ...adrError('conflict', 'shared'), other_members: p.others }, 409);
        state.projects = state.projects.filter((x) => x.id !== p.id);
        return noContent();
      }
      case 'GET /deletion':
        return json({
          project: { id: p.id, name: p.name }, other_members: p.others, pending_invitations: p.pending.length,
          agents: p.agents, sources: p.sources, sinks: p.sinks, analytics_apps: p.apps,
        });
      case 'GET /issues':
        return json({ issues: [] });
      case 'GET /nodes':
        return json({ nodes: list(p.agents, (i) => node(p.id, i)) });
      case 'GET /sources':
        return json({ sources: list(p.sources, source) });
      case 'GET /sinks':
        return json([]);
      case 'GET /members':
        return json([
          { user_id: 'u1', email: ME, role: p.role, created_at: CREATED },
          ...p.others.map((email, i) => ({ user_id: `o${i}`, email, role: p.role === 'owner' ? 'editor' : 'owner', created_at: CREATED })),
        ]);
      case 'GET /invitations':
        if (p.role !== 'owner') return json(adrError('forbidden', 'owner only'), 403);
        return json({
          invitations: p.pending.map((email, i) => ({
            id: `inv${i}`, email, role: 'viewer', invited_by: 'u1', created_at: new Date().toISOString(), expires_at: new Date(Date.now() + 5 * 86_400_000).toISOString(),
          })),
        });
      case 'GET /board':
        return json(wireBoard());
      case 'GET /analytics/apps':
        return json(list(p.apps, app));
    }
    return null;
  }

  const base = fakeServer({});
  base.fetch.mockImplementation(async (url: string, init: RequestInit = {}) => {
    const path = url.split('?')[0]!;
    const method = init.method ?? 'GET';
    const custom = state.override[`${method} ${path}`] ?? routes[`${method} ${path}`];
    if (custom) return custom(url, init);
    const handled = state.handle?.(method, path, init, url);
    if (handled) return handled;
    const m = /^\/api\/v1\/projects\/([^/]+)(\/.*)?$/.exec(path);
    const p = m && state.projects.find((x) => x.id === m[1]);
    return (p && projectRoute(p, m[2] ?? '', method, init)) || json(adrError('not_found', `no route ${method} ${path}`), 404);
  });

  /** The parsed bodies of every `method` request to `path`. */
  const sent = (method: string, path: string): unknown[] =>
    base.fetch.mock.calls
      .filter((c) => String(c[0]) === path && ((c[1] as RequestInit | undefined)?.method ?? 'GET') === method)
      .map((c) => ((c[1] as RequestInit | undefined)?.body ? JSON.parse(String((c[1] as RequestInit).body)) : undefined));
  return { fetch: base.fetch, urls: base.urls, state, sent };
}

export async function mountLifecycle(server: ReturnType<typeof lifecycleCloud>, path: string) {
  return track(await mountRoot(path, await buildApi({ mode: 'http', fetch: server.fetch })));
}

/** A response the test releases when it wants to. */
export function deferred() {
  let resolve!: (r: Response) => void;
  const promise = new Promise<Response>((r) => (resolve = r));
  return { promise, resolve };
}
