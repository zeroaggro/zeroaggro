import type { VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { buildApi } from '../src/api';
import { AUTO_REFRESH_MS } from '../src/composables/live';
import { formatAge } from '../src/domain/format';
import { adrIssue, adrMetrics, adrNode, adrProjects, adrSources, fakeServer, json } from './adrFixtures';
import { mountApp, resetSingletons, settle } from './helpers';

/**
 * Only the interval timers and the clock are faked: promise flushing (setTimeout/setImmediate)
 * stays real, so `settle()` works and every refetch is driven by advancing the fake clock.
 */
const NOW = Date.parse('2026-12-11T14:00:00Z');

let visibility: DocumentVisibilityState = 'visible';
let mounted: VueWrapper | null = null;

function setVisibility(state: DocumentVisibilityState) {
  visibility = state;
  document.dispatchEvent(new Event('visibilitychange'));
}

function adrServer(issuesResponse?: () => Promise<Response>) {
  return fakeServer({
    '/api/v1/projects': adrProjects(),
    '/api/v1/projects/home/issues': (url: string) =>
      url.includes('status=resolved') || !issuesResponse ? json({ issues: url.includes('status=resolved') ? [] : [adrIssue()] }) : issuesResponse(),
    '/api/v1/projects/home/nodes': { nodes: [adrNode()] },
    '/api/v1/projects/home/nodes/nas-01/metrics': adrMetrics(),
    '/api/v1/projects/home/sources': adrSources(),
  });
}

const openIssueFetches = (urls: string[]) => urls.filter((u) => u.endsWith('/issues?status=open')).length;

async function mountHttp(server: ReturnType<typeof fakeServer>, mode: 'http' | 'fixture' = 'http') {
  const ctx = mode === 'http'
    ? await buildApi({ mode, fetch: server.fetch })
    : await buildApi({ mode, loadFixture: () => import('../src/api/fixture') });
  const m = await mountApp('/home/dashboard', ctx);
  mounted = m.wrapper;
  await settle();
  return m;
}

async function advance(ms: number) {
  vi.advanceTimersByTime(ms);
  await settle();
}

describe('live refresh (http mode)', () => {
  beforeEach(() => {
    resetSingletons();
    visibility = 'visible';
    vi.spyOn(document, 'visibilityState', 'get').mockImplementation(() => visibility);
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
    vi.setSystemTime(NOW);
  });
  afterEach(() => {
    mounted?.unmount();
    mounted = null;
    document.body.innerHTML = '';
    vi.useRealTimers();
  });

  it('refetches every mounted query every 20 seconds', async () => {
    const server = adrServer();
    const { wrapper } = await mountHttp(server);
    expect(wrapper.findAll('[data-testid="issue"]')).toHaveLength(1);
    expect(openIssueFetches(server.urls())).toBe(1);

    await advance(AUTO_REFRESH_MS - 1);
    expect(openIssueFetches(server.urls())).toBe(1);
    await advance(1);
    expect(openIssueFetches(server.urls())).toBe(2);
    await advance(AUTO_REFRESH_MS);
    expect(openIssueFetches(server.urls())).toBe(3);
    // The project list refreshes too.
    expect(server.urls().filter((u) => u.endsWith('/api/v1/projects')).length).toBe(3);
  });

  it('pauses while the tab is hidden and refetches at once when it becomes visible', async () => {
    const server = adrServer();
    await mountHttp(server);
    setVisibility('hidden');
    await advance(AUTO_REFRESH_MS * 5);
    expect(openIssueFetches(server.urls())).toBe(1);

    setVisibility('visible');
    await settle();
    expect(openIssueFetches(server.urls())).toBe(2);
    // The period restarts from the visibility change.
    await advance(AUTO_REFRESH_MS - 1);
    expect(openIssueFetches(server.urls())).toBe(2);
    await advance(1);
    expect(openIssueFetches(server.urls())).toBe(3);
  });

  it('refetches at once when the browser comes back online', async () => {
    const server = adrServer();
    await mountHttp(server);
    await advance(AUTO_REFRESH_MS / 2);
    window.dispatchEvent(new Event('online'));
    await settle();
    expect(openIssueFetches(server.urls())).toBe(2);
    await advance(AUTO_REFRESH_MS / 2);
    expect(openIssueFetches(server.urls())).toBe(2);
  });

  it('keeps the current rows on screen while a refetch is in flight (no Loading flash)', async () => {
    let pending: ((r: Response) => void) | null = null;
    let calls = 0;
    const server = adrServer(() => {
      calls += 1;
      if (calls === 1) return Promise.resolve(json({ issues: [adrIssue()] }));
      return new Promise<Response>((r) => { pending = r; });
    });
    const { wrapper } = await mountHttp(server);
    expect(wrapper.findAll('[data-testid="issue"]')).toHaveLength(1);

    await advance(AUTO_REFRESH_MS);
    expect(pending).not.toBeNull();
    expect(wrapper.findAll('[data-testid="issue"]')).toHaveLength(1);
    expect(wrapper.find('[data-testid="loading"]').exists()).toBe(false);
    expect(wrapper.text()).not.toContain('Loading');

    // The new data replaces the old in place once it arrives.
    pending!(json({ issues: [] }));
    await settle();
    expect(wrapper.findAll('[data-testid="issue"]')).toHaveLength(0);
  });

  it('keeps the last data on screen when a refresh fails, with a hint, until a refresh succeeds', async () => {
    const server = adrServer();
    let offline = false;
    const fetch = (input: string, init?: RequestInit) => (offline ? Promise.reject(new TypeError('Failed to fetch')) : server.fetch(input, init));
    const ctx = await buildApi({ mode: 'http', fetch });
    const { wrapper } = await mountApp('/home/dashboard', ctx);
    mounted = wrapper;
    await settle();
    expect(wrapper.findAll('[data-testid="issue"]')).toHaveLength(1);

    offline = true;
    await advance(AUTO_REFRESH_MS);
    expect(wrapper.findAll('[data-testid="issue"]')).toHaveLength(1);
    expect(wrapper.text()).not.toContain('Couldn’t load');
    expect(wrapper.find('[data-testid="refresh-error"]').exists()).toBe(true);

    offline = false;
    await advance(AUTO_REFRESH_MS);
    expect(wrapper.findAll('[data-testid="issue"]')).toHaveLength(1);
    expect(wrapper.find('[data-testid="refresh-error"]').exists()).toBe(false);
  });

  it('keeps the refresh hint while a retry is in flight, also for an error envelope', async () => {
    let calls = 0;
    const server = adrServer(() => {
      calls += 1;
      if (calls === 1) return Promise.resolve(json({ issues: [adrIssue()] }));
      if (calls === 2) return Promise.resolve(json({ error: { code: 'unavailable', message: 'database busy' } }, 503));
      return new Promise<Response>(() => {});
    });
    const { wrapper } = await mountHttp(server);
    await advance(AUTO_REFRESH_MS);
    expect(wrapper.find('[data-testid="refresh-error"]').text()).toContain('database busy');
    expect(wrapper.findAll('[data-testid="issue"]')).toHaveLength(1);

    window.dispatchEvent(new Event('online')); // retry; this one hangs
    await settle();
    expect(calls).toBe(3);
    expect(wrapper.find('[data-testid="refresh-error"]').exists()).toBe(true);
  });

  it('skips a periodic tick while the previous refetch is still in flight', async () => {
    let calls = 0;
    const server = adrServer(() => {
      calls += 1;
      return calls === 1 ? Promise.resolve(json({ issues: [adrIssue()] })) : new Promise<Response>(() => {});
    });
    await mountHttp(server);
    await advance(AUTO_REFRESH_MS);
    expect(openIssueFetches(server.urls())).toBe(2);
    await advance(AUTO_REFRESH_MS * 3);
    expect(openIssueFetches(server.urls())).toBe(2);
  });

  it('advances relative times without a remount', async () => {
    const server = adrServer();
    const { wrapper } = await mountHttp(server);
    const first = Date.parse(adrIssue().first_seen_at);
    const age = () => wrapper.find('[data-testid="issue"] .age').text();
    expect(age()).toBe(formatAge(first, NOW));

    await advance(3 * 60 * 60_000);
    expect(age()).toBe(formatAge(first, NOW + 3 * 60 * 60_000));
    expect(age()).not.toBe(formatAge(first, NOW));
  });

  it('stops every timer and listener on unmount', async () => {
    const server = adrServer();
    const { wrapper } = await mountHttp(server);
    wrapper.unmount();
    mounted = null;
    const before = server.urls().length;
    await advance(AUTO_REFRESH_MS * 3);
    setVisibility('hidden');
    setVisibility('visible');
    window.dispatchEvent(new Event('online'));
    await settle();
    expect(server.urls().length).toBe(before);
    expect(vi.getTimerCount()).toBe(0);
  });

  it('runs no timers in fixture mode', async () => {
    await mountHttp(adrServer(), 'fixture');
    expect(vi.getTimerCount()).toBe(0);
  });
});
