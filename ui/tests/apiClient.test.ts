import { describe, expect, it, vi } from 'vitest';
import { ApiError, buildApi, describeApiError, resolveApiMode } from '../src/api';
import { API_ERROR_CODES } from '../src/api/wire';
import { adrError, adrIssue, adrIssues, adrMetrics, adrNode, adrNodes, adrProjects, adrSources, fakeServer, json } from './adrFixtures';
import { createFixtureApi } from '../src/api/fixture';
import { endpoints } from '../src/api/endpoints';
import { createHttpClient } from '../src/api/http';
import type { Issue } from '../src/api/types';
import { toMs } from '../src/domain/format';
import { FIXTURE_NOW } from '../src/api/fixtures/clock';

const ISO = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?Z$/;

/** Schema check for the canonical Issue (docs/architecture.md §1). */
function issueProblems(i: Issue, projectId: string): string[] {
  const p: string[] = [];
  const keys = ['id', 'project_id', 'source_id', 'stable_key', 'severity', 'title', 'detail', 'url', 'route_tags', 'status', 'first_seen_at', 'last_seen_at', 'resolved_at'];
  for (const k of keys) if (!(k in i)) p.push(`missing ${k}`);
  if (i.project_id !== projectId) p.push('wrong project_id');
  if (!['info', 'warn', 'critical'].includes(i.severity)) p.push(`bad severity ${i.severity}`);
  if (!['open', 'resolved'].includes(i.status)) p.push(`bad status ${i.status}`);
  for (const k of ['id', 'source_id', 'stable_key', 'title'] as const) if (typeof i[k] !== 'string' || !i[k]) p.push(`empty ${k}`);
  if (typeof i.detail !== 'string') p.push('detail not string');
  if (typeof i.url !== 'string') p.push('url not string');
  if (!Array.isArray(i.route_tags) || !i.route_tags.every((t) => typeof t === 'string')) p.push('route_tags not string[]');
  if (!ISO.test(i.first_seen_at) || !ISO.test(i.last_seen_at)) p.push('timestamps not ISO');
  if (i.status === 'open' && i.resolved_at !== null) p.push('open issue has resolved_at');
  if (i.status === 'resolved' && !(i.resolved_at && ISO.test(i.resolved_at))) p.push('resolved issue lacks resolved_at');
  if ((toMs(i.first_seen_at) ?? 0) > (toMs(i.last_seen_at) ?? 0)) p.push('first_seen after last_seen');
  return p;
}

describe('fixture adapter', () => {
  it('returns schema-valid issues for every project, scoped to that project', async () => {
    const { client } = createFixtureApi();
    const projects = await client.listProjects();
    expect(projects.map((p) => p.id)).toEqual(['home', 'game']);
    for (const p of projects) {
      const all = await client.listIssues(p.id);
      expect(all.length).toBeGreaterThan(0);
      for (const i of all) expect(issueProblems(i, p.id), i.id).toEqual([]);
      const sources = await client.listSources(p.id);
      for (const i of all) expect(sources.some((s) => s.id === i.source_id), `${i.id} → ${i.source_id}`).toBe(true);
      const open = await client.listIssues(p.id, 'open');
      expect(open.every((i) => i.status === 'open')).toBe(true);
      expect(new Set(all.map((i) => i.id)).size).toBe(all.length);
    }
    expect((await client.listIssues('home', 'open')).length).toBe(4);
    expect((await client.listIssues('game', 'open')).length).toBe(2);
  });

  it('follows the public/pkg/protocol Issue invariants in every fixture issue', async () => {
    const { client } = createFixtureApi();
    const all = [...(await client.listIssues('home')), ...(await client.listIssues('game'))];
    expect(all.length).toBeGreaterThan(0);
    for (const i of all) {
      expect(i.id, i.id).toBe(`${i.project_id}:${i.source_id}:${i.stable_key}`);
      expect(i.route_tags, i.id).toEqual([...new Set(i.route_tags)].sort());
      expect(i.resolved_at === null, i.id).toBe(i.status === 'open');
      expect(typeof i.url, i.id).toBe('string');
      expect(typeof i.detail, i.id).toBe('string');
    }
    // Same invariants after the demo resolves everything.
    const allClear = createFixtureApi({ allClear: true }).client;
    for (const i of await allClear.listIssues('home')) expect(i.resolved_at === null, i.id).toBe(i.status === 'open');
  });

  it('serves metrics on a shared time axis and rejects unknown projects/nodes', async () => {
    const { client } = createFixtureApi();
    const m = await client.getNodeMetrics('game', 'eu-1', { range: '6h' });
    expect(m.series.map((s) => s.name)).toEqual([
      'Players Online', 'Tickrate', 'CPU', 'RAM', 'RAM (GB)', 'RAM total', ...Array.from({ length: 16 }, (_, i) => `CPU core ${i}`),
    ]);
    const last = (name: string) => m.series.find((s) => s.name === name)!.values.at(-1)!;
    expect(last('RAM (GB)') / last('RAM total') * 100).toBeCloseTo(last('RAM'));
    expect(m).toMatchObject({ range: '6h', resolution: 'raw', step_sec: 30 });
    expect(new Set(m.series.map((s) => s.values.length)).size).toBe(1);
    expect(Math.round(m.series[0]!.values.at(-1)!)).toBe(94);
    await expect(client.listIssues('nope')).rejects.toBeInstanceOf(ApiError);
    await expect(client.getNodeMetrics('home', 'eu-1', { range: '1h' })).rejects.toMatchObject({ status: 404 });
  });

  it('answers every window of the demo year in the resolution the cloud would use', async () => {
    const { client } = createFixtureApi();
    const DAY = 86_400_000;
    for (const [days, resolution, step] of [[1 / 24, 'raw', 30], [1, '5m', 300], [7, '1h', 3600], [30, '1h', 3600], [90, '1d', 86_400], [365, '1d', 86_400]] as const) {
      const w = { from: FIXTURE_NOW - days * DAY, to: FIXTURE_NOW };
      const m = await client.getNodeMetrics('game', 'eu-1', w);
      expect(m, `${days} days`).toMatchObject({ range: null, resolution, step_sec: step });
      const start = toMs(m.start_at)!;
      expect(start % (step * 1000), `${days} days`).toBe(0);
      // The buckets cover the window.
      expect(start).toBeLessThanOrEqual(w.from + step * 1000);
      for (const s of m.series) {
        expect(start + s.values.length * step * 1000, `${days} days ${s.name}`).toBeGreaterThanOrEqual(w.to - step * 1000);
        expect(s.values.every((v) => v !== null && v >= 0 && (s.format !== 'percent' || v <= 100)), `${days} days ${s.name}`).toBe(true);
      }
    }
    // A chart may ask for coarser buckets than the window needs.
    expect(await client.getNodeMetrics('game', 'eu-1', { from: FIXTURE_NOW - DAY, to: FIXTURE_NOW, minTier: '1h' })).toMatchObject({ resolution: '1h', step_sec: 3600 });
  });

  it('returns copies so callers cannot mutate the fixture', async () => {
    const { client } = createFixtureApi();
    const a = await client.listIssues('home', 'open');
    a[0]!.title = 'mutated';
    expect((await client.listIssues('home', 'open'))[0]!.title).not.toBe('mutated');
  });
});

const BASE = 'https://zeroaggro.example';

/** A client against an ADR server answering every read path of project "home". */
function adrClient(overrides: Record<string, unknown> = {}) {
  const server = fakeServer({
    '/api/v1/projects': adrProjects(),
    '/api/v1/projects/home/issues': adrIssues(),
    '/api/v1/projects/home/nodes': adrNodes(),
    '/api/v1/projects/home/nodes/nas-01/metrics': adrMetrics(),
    '/api/v1/projects/home/sources': adrSources(),
    ...overrides,
  });
  return { server, client: createHttpClient({ baseUrl: `${BASE}/`, fetch: server.fetch }) };
}

/** A client whose every request gets `body` with `status`. */
const respond = (body: unknown, status = 200) => createHttpClient({ fetch: vi.fn(async () => json(body, status)) });

describe('HTTP adapter (ADR 0003 read API)', () => {
  it('calls exactly the ADR paths and parses every envelope into view models', async () => {
    const { server, client } = adrClient();
    expect(await client.listProjects()).toEqual([
      { id: 'home', name: 'Home', role: 'owner', members: null, node_count: null, source_count: null, relay_url: null, metric_ranges: ['1h', '6h', '24h'] },
    ]);
    const [issue] = await client.listIssues('home', 'open');
    // Times pass through as the exact server string (ADR: never re-format).
    expect(issue).toMatchObject({ id: adrIssue().id, first_seen_at: '2026-12-11T10:00:00.123456Z', status: 'open', route_tags: ['ops'] });
    await client.listIssues('home');
    expect((await client.listNodes('home'))[0]).toMatchObject({ id: 'nas-01', status: 'ok', sources: ['nas-01/disk', 'zeroaggro/dms/nas-01'] });
    expect((await client.getNodeMetrics('home', 'nas-01', { range: '1h' })).series[0]!.values.slice(0, 3)).toEqual([null, 12.5, 13]);
    expect((await client.listSources('home')).map((s) => s.id)).toEqual(['nas-01/disk', 'zeroaggro/dms/nas-01']);

    expect(server.urls()).toEqual([
      `${BASE}/api/v1/projects`,
      `${BASE}/api/v1/projects/home/issues?status=open`,
      `${BASE}/api/v1/projects/home/issues`,
      `${BASE}/api/v1/projects/home/nodes`,
      `${BASE}/api/v1/projects/home/nodes/nas-01/metrics?range=1h`,
      `${BASE}/api/v1/projects/home/sources`,
    ]);
  });

  it('never calls the missing connection endpoint', async () => {
    const { server, client } = adrClient();
    await expect(client.getConnectionStatus()).rejects.toBeInstanceOf(ApiError);
    expect(server.urls()).toEqual([]);
    expect(Object.keys(endpoints).sort()).toEqual([
      'acceptInvitation', 'accountPasskey', 'accountPasskeys', 'addPasskeyBegin', 'addPasskeyFinish', 'agent', 'agentRotateToken', 'agents', 'analyticsApp', 'analyticsApps', 'analyticsBoard', 'analyticsBoardLive', 'analyticsEvents', 'analyticsLevels', 'analyticsOverview', 'analyticsProp',
      'analyticsRotateKey', 'analyticsSeries', 'analyticsStat', 'analyticsStats', 'analyticsStatsOrder', 'analyticsTrend',
      'board', 'boardCard', 'boardCardData', 'boardCards', 'boardOrder', 'boardPreview', 'changePassword', 'declineInvitation', 'forgotPassword', 'inviteInspect', 'invitePasskeyBegin',
      'invitePasskeyFinish', 'invitePassword', 'issues', 'login', 'logout', 'me',
      'meDeletion', 'meExport', 'member', 'members', 'myInvitations', 'nodeMetrics', 'nodes', 'passkeyLoginBegin', 'passkeyLoginFinish',
      'password', 'project', 'projectDeletion', 'projectInvitation', 'projectInvitations', 'projects', 'reauthPasskeyBegin', 'recoverPasskeyBegin', 'recoverPasskeyFinish',
      'register', 'resendVerification', 'resetPassword', 'server', 'setPassword', 'sink', 'sinkRotateSecret', 'sinkTest', 'sinks', 'source', 'sources',
      'verifyEmail', 'verifyPasskeyBegin', 'verifyPasskeyFinish',
    ]);
  });

  it('sends every project, node and source ID as one escaped path segment', async () => {
    const fetch = vi.fn(async (url: string) => json(url.includes('/metrics') ? { ...adrMetrics(), node_id: 'host/cpu' } : { nodes: [] }));
    const c = createHttpClient({ fetch });
    await c.getNodeMetrics('my/proj', 'host/cpu', { range: '6h' });
    await c.listNodes('a b');
    expect(fetch.mock.calls.map((x) => x[0])).toEqual([
      '/api/v1/projects/my%2Fproj/nodes/host%2Fcpu/metrics?range=6h',
      '/api/v1/projects/a%20b/nodes',
    ]);
    expect(endpoints.source('home', 'host/cpu')).toBe('/api/v1/projects/home/sources/host%2Fcpu');
    expect(endpoints.issues('home', 'resolved', 500)).toBe('/api/v1/projects/home/issues?status=resolved&limit=500');
  });

  it('ignores additive fields it does not know', async () => {
    const extra = { ...adrIssue(), occurrence: 7, links: { self: '/x' } };
    const issues = await respond({ issues: [extra], next_cursor: 'abc' }).listIssues('home');
    expect(issues).toHaveLength(1);
    expect(issues[0]).not.toHaveProperty('occurrence');
    const projects = await respond({ projects: [{ ...adrProjects().projects[0], plan: 'pro' }] }).listProjects();
    expect(projects[0]).not.toHaveProperty('plan');
  });

  it('rejects a bare array and a missing or null list (lists are always enveloped arrays)', async () => {
    for (const body of [[adrIssue()], {}, { issues: null }, { issues: {} }, null]) {
      const err = await respond(body).listIssues('home').catch((e: unknown) => e);
      expect(err, JSON.stringify(body)).toBeInstanceOf(ApiError);
      expect(err).toMatchObject({ status: 200, message: 'Unexpected response shape', code: 'internal_error' });
    }
    await expect(respond([{ id: 'home', name: 'Home', role: 'owner' }]).listProjects()).rejects.toMatchObject({ message: 'Unexpected response shape' });
    await expect(respond([]).getNodeMetrics('home', 'n', { range: '1h' })).rejects.toBeInstanceOf(ApiError);
    await expect(respond({ ...adrMetrics(), series: {} }).getNodeMetrics('home', 'n', { range: '1h' })).rejects.toBeInstanceOf(ApiError);
  });

  it('rejects the whole response when one Project item is malformed', async () => {
    const good = adrProjects().projects[0]!;
    for (const bad of [{ ...good, id: undefined }, { ...good, id: '' }, { ...good, name: 3 }, { ...good, role: null }, { ...good, allowed_metric_ranges: '7d' }, 'home']) {
      await expect(respond({ projects: [good, bad] }).listProjects(), JSON.stringify(bad)).rejects.toMatchObject({ message: 'Unexpected response shape' });
    }
  });

  it('rejects the whole response when one Issue item is malformed (never drops a possibly critical issue)', async () => {
    const good = adrIssue();
    const bads = {
      'missing id': { ...good, id: undefined },
      'non-array route_tags': { ...good, route_tags: 'ops' },
      'null route_tags': { ...good, route_tags: null },
      'bad status': { ...good, status: 'closed' },
      'bad first_seen_at': { ...good, first_seen_at: '2026-12-11 10:00:00Z' },
      'impossible first_seen_at': { ...good, first_seen_at: '2026-02-30T00:00:00Z' },
      'open with resolved_at': { ...good, resolved_at: '2026-12-11T14:00:00Z' },
      'resolved without resolved_at': { ...good, status: 'resolved' },
      'missing detail': { ...good, detail: undefined },
    };
    for (const [why, bad] of Object.entries(bads)) {
      const critical = { ...good, id: 'home:x:y', severity: 'critical' };
      await expect(respond({ issues: [critical, bad] }).listIssues('home'), why).rejects.toMatchObject({ message: 'Unexpected response shape' });
    }
  });

  it('rejects malformed Node, Source and metrics items', async () => {
    const node = adrNode();
    for (const bad of [{ ...node, status: 'gone' }, { ...node, sources: null }, { ...node, latest: [{ ...node.latest[0], value: 'x' }] }, { ...node, interval_sec: 1.5 }]) {
      await expect(respond({ nodes: [bad] }).listNodes('home')).rejects.toMatchObject({ message: 'Unexpected response shape' });
    }
    const src = adrSources().sources[0]!;
    for (const bad of [{ ...src, enabled: 'yes' }, { ...src, created_at: 'now' }, { ...src, type: 7 }]) {
      await expect(respond({ sources: [bad] }).listSources('home')).rejects.toMatchObject({ message: 'Unexpected response shape' });
    }
    const m = adrMetrics();
    const ragged = { ...m, series: [m.series[0], { ...m.series[0]!, metric_name: 'b', values: [1] }] };
    for (const bad of [{ ...m, range: '2h' }, { ...m, resolution: '2h' }, { ...m, bucket_sec: 60 }, { ...m, series: [{ ...m.series[0], values: ['1'] }] }, ragged]) {
      await expect(respond(bad).getNodeMetrics('home', 'nas-01', { range: '1h' })).rejects.toMatchObject({ message: 'Unexpected response shape' });
    }
  });

  it('reads a longer range with its own bucket count', async () => {
    const m = adrMetrics();
    const long = { ...m, range: '7d', step_sec: 3600, start_at: '2026-12-04T15:00:00Z', series: [{ ...m.series[0]!, values: Array.from({ length: 168 }, () => 1) }] };
    const { server, client } = adrClient({ '/api/v1/projects/home/nodes/nas-01/metrics': long });
    const got = await client.getNodeMetrics('home', 'nas-01', { range: '7d' });
    expect(got).toMatchObject({ range: '7d', step_sec: 3600 });
    expect(got.series[0]!.values).toHaveLength(168);
    expect(server.urls()).toEqual([`${BASE}/api/v1/projects/home/nodes/nas-01/metrics?range=7d`]);
  });

  it('asks for a from–to window and a coarsest tier, and reads the resolution of the answer', async () => {
    const rolled = { ...adrMetrics(), range: '', resolution: '5m', bucket_sec: 300, step_sec: 300 };
    const { server, client } = adrClient({ '/api/v1/projects/home/nodes/nas-01/metrics': rolled });
    const w = { from: Date.UTC(2026, 11, 10, 12), to: Date.UTC(2026, 11, 11, 12) };
    expect(await client.getNodeMetrics('home', 'nas-01', w)).toMatchObject({ range: null, resolution: '5m', step_sec: 300 });
    await client.getNodeMetrics('home', 'nas-01', { ...w, minTier: '1h' });
    await client.getNodeMetrics('home', 'nas-01', { range: '7d', minTier: '1d' });
    expect(server.urls().map((u) => new URL(u).search)).toEqual([
      '?from=2026-12-10T12%3A00%3A00Z&to=2026-12-11T12%3A00%3A00Z',
      '?from=2026-12-10T12%3A00%3A00Z&to=2026-12-11T12%3A00%3A00Z&min_tier=1h',
      '?range=7d&min_tier=1d',
    ]);
    // An older relay names no resolution.
    expect((await adrClient().client.getNodeMetrics('home', 'nas-01', { range: '1h' })).resolution).toBeNull();
  });

  it('accepts an unknown severity and role (the UI falls back), but keeps them visible as data', async () => {
    const [issue] = await respond({ issues: [{ ...adrIssue(), severity: 'catastrophic' }] }).listIssues('home');
    expect(issue!.severity).toBe('catastrophic');
    const [p] = await respond({ projects: [{ id: 'home', name: 'Home', role: 'auditor' }] }).listProjects();
    expect(p!.role).toBe('viewer');
  });

  it('reads code, message and field from the error envelope', async () => {
    const err = await respond(adrError('invalid_query', 'api: query parameter range: bad', 'range'), 400)
      .getNodeMetrics('home', 'nas-01', { range: '1h' })
      .catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 400, code: 'invalid_query', field: 'range', message: 'api: query parameter range: bad' });
    expect(describeApiError(err)).toBe('api: query parameter range: bad (400)');

    const nf = await respond(adrError('not_found', 'no such project'), 404).listIssues('home').catch((e: unknown) => e);
    expect(nf).toMatchObject({ status: 404, code: 'not_found', path: '/api/v1/projects/home/issues' });
    expect((nf as ApiError).field).toBeUndefined();
  });

  it('maps an unknown code, a non-envelope body and a non-JSON 502 to internal_error', async () => {
    await expect(respond(adrError('teapot', 'short and stout'), 418).listProjects()).rejects.toMatchObject({ status: 418, code: 'internal_error' });
    await expect(respond({ error: 'forbidden' }, 403).listProjects()).rejects.toMatchObject({ status: 403, code: 'internal_error', message: 'HTTP 403 for /api/v1/projects' });
    const html = createHttpClient({ fetch: vi.fn(async () => new Response('<html>Bad Gateway</html>', { status: 502 })) });
    const err = await html.listProjects().catch((e: unknown) => e);
    expect(err).toMatchObject({ name: 'ApiError', status: 502, code: 'internal_error' });
    expect(describeApiError(err)).toBe('HTTP 502 for /api/v1/projects (502)');
  });

  it('knows all 20 ADR error codes', async () => {
    expect(API_ERROR_CODES).toHaveLength(20);
    for (const code of API_ERROR_CODES) {
      await expect(respond(adrError(code, 'm'), 400).listProjects()).rejects.toMatchObject({ code });
    }
  });

  it('maps network failures to status 0 and bad 2xx JSON to ApiError', async () => {
    const down = createHttpClient({ fetch: vi.fn(async () => { throw new TypeError('Failed to fetch'); }) });
    const err = await down.listProjects().catch((e: unknown) => e);
    expect(err).toMatchObject({ name: 'ApiError', status: 0, path: '/api/v1/projects', isNetwork: true });
    expect(describeApiError(err)).toBe('Network error: Failed to fetch (network)');
    const bad = createHttpClient({ fetch: vi.fn(async () => new Response('<html>', { status: 200 })) });
    await expect(bad.listProjects()).rejects.toMatchObject({ status: 200, message: expect.stringContaining('Invalid JSON') });
  });

  it('uses same-origin paths when no base URL is set', async () => {
    const fetch = vi.fn(async (_url: string) => json({ sources: [] }));
    await createHttpClient({ fetch }).listSources('game');
    expect(fetch.mock.calls[0]![0]).toBe('/api/v1/projects/game/sources');
  });

  it('describes non-API errors for display', () => {
    expect(describeApiError(new Error('boom'))).toBe('boom');
    expect(describeApiError('weird')).toBe('weird');
  });
});

describe('API factory', () => {
  it('parses VITE_API_MODE with http as the default', () => {
    expect(resolveApiMode(undefined)).toBe('http');
    expect(resolveApiMode('')).toBe('http');
    expect(resolveApiMode('http')).toBe('http');
    expect(resolveApiMode('fixture')).toBe('fixture');
    expect(() => resolveApiMode('graphql')).toThrow(/Unknown VITE_API_MODE/);
    // Other spellings would miss the static fixture-exclusion guard in createApi().
    expect(() => resolveApiMode('HTTP')).toThrow(/lowercase/);
    expect(() => resolveApiMode('Fixture')).toThrow(/lowercase/);
    expect(() => resolveApiMode(' http ')).toThrow(/Unknown VITE_API_MODE/);
  });

  it('builds the HTTP adapter in http mode without loading fixtures', async () => {
    const fetch = vi.fn(async (_url: string) => json({ projects: [] }));
    const loadFixture = vi.fn(() => import('../src/api/fixture'));
    const ctx = await buildApi({ mode: 'http', baseUrl: 'https://api.example', fetch, loadFixture });
    expect(ctx.mode).toBe('http');
    expect(ctx.demo).toBeNull();
    expect({ ...ctx.capabilities }).toEqual({ sinks: false, relaySinks: false, sinkTypes: [], connectionEndpoint: false, account: false, analytics: false, passkeys: false, passwordlessSignup: false });
    expect(ctx.cloudUrl).toBe('https://app.zeroaggro.com');
    await ctx.client.listProjects();
    expect(fetch).toHaveBeenCalledWith('https://api.example/api/v1/projects', expect.anything());
    expect(loadFixture).not.toHaveBeenCalled();
  });

  it('validates the Cloud URL', async () => {
    expect((await buildApi({ mode: 'http', cloudUrl: 'https://cloud.example/' })).cloudUrl).toBe('https://cloud.example/');
    await expect(buildApi({ mode: 'http', cloudUrl: 'javascript:alert(1)' })).rejects.toThrow(/VITE_CLOUD_URL/);
  });

  it('builds the fixture adapter in fixture mode via the lazy loader', async () => {
    const loadFixture = vi.fn(() => import('../src/api/fixture'));
    const ctx = await buildApi({ mode: 'fixture', loadFixture });
    expect(loadFixture).toHaveBeenCalledTimes(1);
    expect(ctx.mode).toBe('fixture');
    expect(ctx.demo).not.toBeNull();
    expect(ctx.capabilities).toEqual({ sinks: true, relaySinks: false, sinkTypes: ['email', 'telegram', 'webhook'], connectionEndpoint: true, account: false, analytics: true, passkeys: false, passwordlessSignup: false });
    expect((await ctx.client.listProjects()).length).toBe(2);
    await expect(buildApi({ mode: 'fixture' })).rejects.toThrow(/not bundled/);
  });
});

describe('http adapter request timeout', () => {
  it('sends every request with an abort signal, and an aborted request is a network error', async () => {
    const fetch = vi.fn((_: string, init?: RequestInit) => {
      expect(init?.signal).toBeInstanceOf(AbortSignal);
      return Promise.reject(new DOMException('The operation timed out.', 'TimeoutError'));
    });
    const err = await createHttpClient({ fetch }).listProjects().catch((e: unknown) => e);
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).isNetwork).toBe(true);
  });
});
