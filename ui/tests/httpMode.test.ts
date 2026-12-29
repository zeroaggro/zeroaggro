import type { VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { buildApi } from '../src/api';
import type { FetchLike } from '../src/api/http';
import { adrIssue, adrMetricsAt, adrNeverSeenNode, adrNode, adrProjects, adrServerInfo, adrSources, fakeServer, json, signedIn } from './adrFixtures';
import { mountRoot, resetSingletons } from './helpers';

const CLOUD = 'https://cloud.zeroaggro.example';

/** A signed-in relay (or cloud) with the full ADR read API for project "home", with per-path overrides. */
function adrServer(overrides: Record<string, unknown> = {}, kind: 'relay' | 'cloud' = 'relay') {
  return fakeServer({
    ...signedIn(kind),
    '/api/v1/projects': adrProjects(),
    '/api/v1/projects/home/issues': (url: string) => json({ issues: url.includes('status=resolved') ? [] : [adrIssue()] }),
    '/api/v1/projects/home/nodes': { nodes: [adrNode(), adrNeverSeenNode()] },
    '/api/v1/projects/home/nodes/nas-01/metrics': (url: string) => json(adrMetricsAt(url)),
    '/api/v1/projects/home/sources': adrSources(),
    '/api/v1/projects/home/sinks': [],
    ...overrides,
  });
}

let mounted: VueWrapper | null = null;

async function mountHttp(fetch: FetchLike, path = '/') {
  const ctx = await buildApi({ mode: 'http', fetch, cloudUrl: CLOUD });
  const m = await mountRoot(path, ctx);
  mounted = m.wrapper;
  return m;
}

describe('http mode against the ADR 0003 read API', () => {
  beforeEach(resetSingletons);
  afterEach(() => {
    // Unmount so this app's queries and timers stop before the next test.
    mounted?.unmount();
    mounted = null;
    document.body.innerHTML = '';
  });

  it('renders every view from ADR bodies and never requests a connection', async () => {
    const server = adrServer();
    const { wrapper, router } = await mountHttp(server.fetch, '/home/dashboard');
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1));
    expect(wrapper.text()).toContain('HomeWarden #4: bump vite');

    await router.push('/home/devices');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="device-new-01"]').exists()).toBe(true));
    // The never-seen device renders without inventing a platform or numbers.
    expect(wrapper.find('[data-testid="device-new-01"]').text()).toContain('Waiting for first heartbeat…');
    expect(wrapper.text()).not.toContain('undefined');
    expect(wrapper.text()).not.toContain('null');
    await router.push('/home/devices/nas-01');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="zoom-chart"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="device-sources"]').text()).toContain('zeroaggro/dms/nas-01');
    await router.push('/home/sinks');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="sinks-empty"]').exists()).toBe(true));
    await router.push('/home/team');
    await vi.waitFor(() => expect(wrapper.text()).toContain('Agent ingest tokens'));
    // The relay sends no member list: hide the card instead of showing an empty one.
    expect(wrapper.find('[data-testid="members"]').exists()).toBe(false);

    const paths = server.urls().map((u) => u.split('?')[0]!);
    expect(paths.some((p) => /\/connection/.test(p))).toBe(false);
    expect(new Set(paths)).toEqual(new Set([
      '/api/v1/server',
      '/api/v1/me',
      '/api/v1/projects',
      '/api/v1/projects/home/issues',
      '/api/v1/projects/home/nodes',
      '/api/v1/projects/home/nodes/nas-01/metrics',
      '/api/v1/projects/home/sources',
      '/api/v1/projects/home/sinks',
    ]));
  });

  it('renders two occurrences of the same issue ID as two rows', async () => {
    const warn = vi.spyOn(console, 'warn');
    const first = { ...adrIssue(), status: 'resolved', first_seen_at: '2026-12-10T08:00:00Z', last_seen_at: '2026-12-10T09:00:00Z', resolved_at: '2026-12-10T09:00:00Z' };
    const second = { ...first, first_seen_at: '2026-12-11T08:00:00Z', last_seen_at: '2026-12-11T09:00:00Z', resolved_at: '2026-12-11T09:00:00Z' };
    const server = adrServer({
      '/api/v1/projects/home/issues': (url: string) => json({ issues: url.includes('status=resolved') ? [first, second] : [] }),
    });
    const { wrapper } = await mountHttp(server.fetch, '/home/dashboard');
    // All clear → the history opens by itself.
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="resolved-history"] li').length).toBe(2));
    expect(warn.mock.calls.flat().join(' ')).not.toMatch(/Duplicate keys/);
  });

  it('renders the metrics chart with null buckets as gaps', async () => {
    const { wrapper } = await mountHttp(adrServer().fetch, '/home/devices/nas-01');
    await vi.waitFor(() => expect(wrapper.find('.plot .ln').exists()).toBe(true));
    const path = wrapper.find('.plot .ln').attributes('d') ?? '';
    expect(path).not.toMatch(/NaN/);
    // The first of the 120 buckets is null: the line starts in the second one, at 12.5 of 1000.
    expect(Number(/^M([\d.]+) /.exec(path)![1])).toBeGreaterThanOrEqual(12.5);
    expect(wrapper.find('[data-testid="val-nas-01/host:cpu_usage_percent"]').text()).toMatch(/^13% ?avg in view$/);
    // A relay keeps 48 hours of raw samples.
    expect(wrapper.findAll('[data-testid="zoom-presets"] button').map((b) => b.text())).toEqual(['1h', '6h', '24h', '48h']);
    expect(wrapper.text()).not.toContain('undefined');
    expect(wrapper.text()).not.toContain('null');
  });

  it('shows the LAN banner when a relay serves the SPA and "Back to Cloud" navigates to the Cloud URL', async () => {
    const assign = vi.spyOn(window.location, 'assign').mockImplementation(() => {});
    const { wrapper } = await mountHttp(adrServer().fetch, '/home/dashboard');
    await vi.waitFor(() => expect(wrapper.find('.banner.relay').exists()).toBe(true));
    expect(wrapper.find('.banner.relay').text()).toContain(window.location.origin);
    const back = wrapper.findAll('.banner.relay button').find((b) => b.text().includes('Back to Cloud'));
    await back!.trigger('click');
    expect(assign).toHaveBeenCalledWith(CLOUD);
  });

  it('shows Cloud offline when the cloud API fails at the network level after sign-in', async () => {
    const session = signedIn('cloud');
    const down = vi.fn(async (url: string) => {
      const hit = session[url as keyof typeof session];
      if (hit) return json(hit);
      throw new TypeError('Failed to fetch');
    });
    const { wrapper } = await mountHttp(down, '/');
    await vi.waitFor(() => expect(wrapper.find('.banner.offline').exists()).toBe(true));
    expect(wrapper.find('.banner.relay').exists()).toBe(false);
  });

  it('shows no banner on the cloud, whatever the page origin', async () => {
    const { wrapper } = await mountHttp(adrServer({}, 'cloud').fetch, '/home/dashboard');
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1));
    expect(wrapper.find('.banner').exists()).toBe(false);
  });
});

describe('http mode error and empty states', () => {
  beforeEach(resetSingletons);
  afterEach(() => {
    mounted?.unmount();
    mounted = null;
    document.body.innerHTML = '';
  });

  it('renders the boot error with a retry when the server is unreachable', async () => {
    let up = false;
    const server = adrServer();
    const fetch = vi.fn(async (url: string, init?: RequestInit) => {
      if (!up) throw new TypeError('Failed to fetch');
      return server.fetch(url, init);
    });
    const { wrapper } = await mountHttp(fetch);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="boot-error"]').exists()).toBe(true));
    expect(wrapper.text()).toContain('Can’t reach the server');
    expect(wrapper.find('[data-testid="boot-error"]').text()).toContain('network');
    up = true;
    await wrapper.find('[data-testid="boot-retry"]').trigger('click');
    await vi.waitFor(() => expect(wrapper.find('.app').exists()).toBe(true));
    expect(wrapper.find('[data-testid="boot"]').exists()).toBe(false);
  });

  it('rejects an unknown server kind instead of guessing a login form', async () => {
    const server = adrServer({ '/api/v1/server': { ...adrServerInfo(), login: 'sso' } });
    const { wrapper } = await mountHttp(server.fetch);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="boot-error"]').text()).toContain('Unexpected server info'));
    expect(wrapper.find('[data-testid="login"]').exists()).toBe(false);
  });

  it('renders the load error instead of crashing on a malformed 2xx body', async () => {
    const { wrapper } = await mountHttp(adrServer({ '/api/v1/projects': [{ id: 'home', name: 'Home', role: 'owner' }] }).fetch);
    await vi.waitFor(() => expect(wrapper.text()).toContain('Couldn’t load projects'));
    expect(wrapper.text()).toContain('Unexpected response shape');
  });

  it('renders the server error message from the envelope', async () => {
    const server = adrServer({ '/api/v1/projects': () => json({ error: { code: 'forbidden', message: 'not for you' } }, 403) });
    const { wrapper } = await mountHttp(server.fetch);
    await vi.waitFor(() => expect(wrapper.text()).toContain('not for you (403)'));
  });

  it('renders the view error when a per-project list is malformed', async () => {
    const { wrapper } = await mountHttp(adrServer({ '/api/v1/projects/home/issues': { issues: {} } }).fetch, '/home/dashboard');
    await vi.waitFor(() => expect(wrapper.text()).toContain('Couldn’t load standing issues'));
    // Same formatting as the app-level error (describeApiError), not String(err).
    expect(wrapper.text()).toContain('Unexpected response shape (200)');
    expect(wrapper.text()).not.toContain('ApiError:');
  });

  it('survives unknown enum values and unsafe URLs', async () => {
    const odd = { ...adrIssue(), severity: 'catastrophic', url: 'javascript:alert(1)' };
    const server = adrServer({
      '/api/v1/projects': { projects: [{ id: 'home', name: 'Home', role: 'auditor' }] },
      '/api/v1/projects/home/issues': (url: string) => json({ issues: url.includes('status=resolved') ? [] : [odd] }),
    });
    const { wrapper } = await mountHttp(server.fetch, '/home/dashboard');
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1));
    expect(wrapper.find('[data-testid="issue"]').classes()).toContain('sev-info');
    await wrapper.find('.issue-row').trigger('click');
    expect(wrapper.find('.issue-x a').exists()).toBe(false);
  });

  it('shows an empty state when there are no projects', async () => {
    const { wrapper } = await mountHttp(adrServer({ '/api/v1/projects': { projects: [] } }).fetch);
    await vi.waitFor(() => expect(wrapper.text()).toContain('No projects yet'));
  });

  it('shows a loading line until the project list arrives', async () => {
    let release!: (r: Response) => void;
    const server = adrServer({ '/api/v1/projects': () => new Promise<Response>((r) => { release = r; }) });
    const { wrapper } = await mountHttp(server.fetch);
    expect(wrapper.find('[data-testid="loading"]').exists()).toBe(true);
    release(json({ projects: [] }));
    await vi.waitFor(() => expect(wrapper.find('[data-testid="no-projects"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="loading"]').exists()).toBe(false);
  });
});
