/**
 * The Analytics view (issue #220): capability gating (Cloud shows it; the relay hides it and
 * never calls /analytics/), role gating, the sub-tabs and the Apps & Keys flows, the empty,
 * waiting and quota states, and stale answers after a filter change.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { buildApi } from '../src/api';
import { createFixtureApi } from '../src/api/fixture';
import { adrError, fakeServer, json, signedIn } from './adrFixtures';
import { AUTO_REFRESH_MS, FIRST_EVENT_POLL_MS } from '../src/composables/live';
import { MASKED_KEY } from '../src/domain/analytics';
import { INGEST_URL } from '../src/domain/analyticsSnippet';
import { $, $$, click, cloudServer, CLOUD, EMPTY_OVERVIEW, input, mountCloud, tid, track, unmountView, wireApp, wireOverview, wireSeries } from './analyticsHarness';
import { mountApp, mountRoot, resetSingletons, settle } from './helpers';
import { deferred, wireDetails } from './projectHarness';

const KEY = `za_pub_${'a1'.repeat(16)}`;
const KEY2 = `za_pub_${'b2'.repeat(16)}`;

afterEach(() => {
  unmountView();
  vi.useRealTimers();
});
beforeEach(() => {
  localStorage.clear();
  resetSingletons();
});

const navLabels = () => $$('.nav-i').map((n) => n.textContent?.trim() ?? '');

const analyticsCalls = (urls: string[]) => urls.filter((u) => u.includes('/analytics/'));

/* ───────── Capability gating ───────── */

describe('Analytics capability gating', () => {
  it('shows Apps between Devices and Sinks & Routing on Cloud', async () => {
    const server = cloudServer();
    await mountCloud(server.fetch);
    const labels = navLabels();
    const order = [/^Dashboard/, /^Devices/, /^Apps/, /^Sinks & Routing/, /^Team & Settings/];
    expect(labels).toHaveLength(order.length);
    order.forEach((re, i) => expect(labels[i]).toMatch(re));
    expect($$('nav.tabs .tab').some((t) => t.textContent?.includes('Apps'))).toBe(true);
    await vi.waitFor(() => expect(tid('kpi-sessions')).not.toBeNull());
  });

  it('hides the view on the relay, redirects a direct link and never calls /analytics/', async () => {
    const base = signedIn('relay');
    const server = fakeServer({
      ...base,
      '/api/v1/projects': { projects: [{ id: 'home', name: 'Home', role: 'owner' }] },
      '/api/v1/projects/home/issues': { issues: [] },
    });
    const ctx = await buildApi({ mode: 'http', fetch: server.fetch });
    expect(ctx.capabilities.analytics).toBe(false);
    const m = await mountRoot('/home/analytics', ctx);
    track(m);
    await settle();
    await vi.waitFor(() => expect(m.router.currentRoute.value.name).toBe('dashboard'));
    expect(navLabels().some((l) => l.startsWith('Apps'))).toBe(false);
    expect($('.an')).toBeNull();
    expect(tid('starter-card')).toBeNull();
    expect(analyticsCalls(server.urls())).toEqual([]);
  });

  it('treats a cloud whose server info lacks `analytics` like the relay', async () => {
    const server = cloudServer({ analytics: false });
    const m = await mountCloud(server.fetch);
    await vi.waitFor(() => expect(m.router.currentRoute.value.name).toBe('dashboard'));
    expect(analyticsCalls(server.urls())).toEqual([]);
  });

  it('shows the Cloud-only note in the demo’s LAN mode without querying', async () => {
    const ctx = createFixtureApi();
    const spy = vi.spyOn(ctx.analytics, 'listApps');
    ctx.demo!.setConnectionMode('relay');
    const m = await mountApp('/game/apps', ctx);
    track(m);
    await vi.waitFor(() => expect(tid('an-relay')).not.toBeNull());
    expect(tid('an-relay')!.textContent).toContain('Apps live in ZeroAggro Cloud.');
    expect(spy).not.toHaveBeenCalled();
  });
});

/* ───────── Role gating ───────── */

describe('Analytics role gating', () => {
  it('lets a viewer read everything and change nothing', async () => {
    const server = cloudServer({ role: 'viewer' });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('kpi-sessions')).not.toBeNull());
    expect(tid('read-only')).not.toBeNull();
    await click(tid('open-keys'));
    expect(tid('keys-read-only')).not.toBeNull();
    expect(tid('create-open')).toBeNull();
    expect(tid('starter-card')).toBeNull();
    expect(tid('rotate-app_s1')).toBeNull();
    expect(tid('delete-app_s1')).toBeNull();
    expect(tid('rename-app_s1')).toBeNull();
    expect(tid('toggle-app_s1')!.getAttribute('aria-disabled')).toBe('true');
    await click(tid('toggle-app_s1'));
    // The snippet is still there for a viewer.
    await click(tid('snippet-app_s1'));
    expect(tid('snippet')).not.toBeNull();
    expect(vi.mocked(server.fetch).mock.calls.every((c) => ((c[1] as RequestInit | undefined)?.method ?? 'GET') === 'GET')).toBe(true);
  });

  it('keeps a viewer of an empty project from creating an app', async () => {
    const server = cloudServer({ role: 'viewer', apps: [] });
    await mountCloud(server.fetch, '/home/apps');
    await vi.waitFor(() => expect(tid('empty-apps')).not.toBeNull());
    expect(tid('add-app')).toBeNull();
    expect(tid('empty-apps')!.textContent).toContain('You’re a viewer');
  });
});

/* ───────── Empty, waiting and quota states ───────── */

describe('Analytics states', () => {
  it('walks an owner from an empty project to a created app waiting for its first event', async () => {
    let apps: unknown[] = [];
    const posts: unknown[] = [];
    const server = cloudServer({
      apps: [],
      routes: {
        '/api/v1/projects/home/analytics/apps': (_u: string, init?: RequestInit) => {
          if (init?.method === 'POST') {
            posts.push(JSON.parse(String(init.body)));
            apps = [wireApp({ name: 'Starfall Demo' })];
            return json({ app: apps[0], key: KEY }, 201);
          }
          return json(apps);
        },
        '/api/v1/projects/home/analytics/apps/app_s1/overview': EMPTY_OVERVIEW,
      },
    });
    await mountCloud(server.fetch, '/home/apps');
    await vi.waitFor(() => expect(tid('empty-apps')).not.toBeNull());
    await click(tid('add-app'));
    expect(tid('create-form')).not.toBeNull();
    expect((tid('starter-card') as HTMLInputElement).checked).toBe(true);
    expect(tid('starter-card-hint')!.textContent).toBe('Adds a Sessions chart to the Dashboard.');

    // An empty name is refused locally.
    await click(tid('create-submit'));
    expect(tid('create-error')!.textContent).toContain('Give the app a name.');
    expect(posts).toEqual([]);

    await input(tid('create-name'), '  Starfall Demo ');
    await click(tid('create-submit'));
    expect(posts).toEqual([{ name: 'Starfall Demo', add_starter_card: true }]);
    await vi.waitFor(() => expect(tid('fresh-key')).not.toBeNull());
    expect(tid('fresh-key')!.textContent).toContain(KEY);

    // The drawer stays open and its snippet opens by itself, with the key while it is readable.
    expect(tid('snippet-app_s1')!.getAttribute('aria-expanded')).toBe('true');
    const drawer = tid('keys-drawer')!;
    expect(drawer.querySelector('[data-testid="snippet-code"]')!.textContent).toContain(KEY);
    expect(drawer.querySelector('[data-testid="snippet"]')!.textContent).toContain('Opt-in by default: the SDK sends nothing until the player accepts.');
    await click(drawer.querySelector('[data-testid="snippet-c"]'));
    expect(drawer.querySelector('[data-testid="snippet-code"]')!.textContent).toContain('#include "zeroaggro_analytics.h"');
    expect(drawer.querySelector('[data-testid="snippet-code"]')!.textContent).toContain(KEY);
    expect(drawer.querySelector('[data-testid="snippet"]')!.textContent).toContain('Opt-in by default: the SDK sends nothing until the player accepts.');
    await click(drawer.querySelector('[data-testid="snippet-curl"]'));
    expect(drawer.querySelector('[data-testid="snippet-code"]')!.textContent).toContain('curl -i -X POST');
    expect(drawer.querySelector('[data-testid="snippet"]')!.textContent).not.toContain('Opt-in by default');

    // Shown once: after the drawer closes, the key is gone for good.
    await click(tid('drawer-close'));
    expect(document.body.textContent).not.toContain(KEY);
    await vi.waitFor(() => expect(tid('app-quiet')!.textContent).toBe('No events in the last 30 days'));
    const listed = server.urls().length;
    await click(tid('app-app_s1'));
    await vi.waitFor(() => expect(tid('waiting')).not.toBeNull());
    expect(tid('waiting-key')!.textContent).toBe(MASKED_KEY);
    expect(tid('snippet-code')!.textContent).not.toContain(KEY);
    expect(document.body.textContent).not.toContain(KEY);
    await click(tid('waiting-keys'));
    expect(tid('keys-drawer')).not.toBeNull();
    expect(tid('fresh-key')).toBeNull();
    expect(tid('app-card-app_s1')!.querySelector('[data-testid="masked-key"]')).not.toBeNull();
    expect(document.body.textContent).not.toContain(KEY);

    // The probe looked back a whole year, in raw events and rollups, before calling the app empty.
    const from = (path: string) => server.urls().slice(listed).filter((u) => u.includes(path)).map((u) => new URL(u, CLOUD).searchParams.get('from'));
    expect(from('/overview').length).toBe(2);
    expect(new Set(from('/overview')).size).toBe(2);
    expect(new Set(from('/trend'))).toEqual(new Set(from('/overview')));
  });

  it('shows the plan limit when creating one app too many', async () => {
    const posts: unknown[] = [];
    const server = cloudServer({
      routes: {
        '/api/v1/projects/home/analytics/apps': (_u: string, init?: RequestInit) => {
          if (init?.method !== 'POST') return json([wireApp()]);
          posts.push(JSON.parse(String(init.body)));
          return json(adrError('plan_limit_exceeded', 'Your plan allows 1 analytics app per project'), 403);
        },
      },
    });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('open-keys')).not.toBeNull());
    await click(tid('open-keys'));
    await click(tid('create-open'));
    await input(tid('create-name'), 'Second');
    await click(tid('starter-card'));
    await click(tid('create-submit'));
    expect(posts).toEqual([{ name: 'Second' }]);
    await vi.waitFor(() => expect(tid('create-error')).not.toBeNull());
    expect(tid('create-error')!.textContent).toContain('Your plan allows 1 analytics app per project.');
  });

  it('says "no sessions in this range" when the app has older data', async () => {
    let n = 0;
    const server = cloudServer({
      routes: {
        '/api/v1/projects/home/analytics/apps/app_s1/overview': () => json(n++ === 0 ? EMPTY_OVERVIEW : wireOverview()),
      },
    });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('no-range')).not.toBeNull());
    expect(tid('waiting')).toBeNull();
  });

  it('shows the quota banner when the app stored its daily quota', async () => {
    const server = cloudServer({ routes: { '/api/v1/projects/home/analytics/apps/app_s1/overview': wireOverview({ stored_today: 100_000 }) } });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('quota-bar')).not.toBeNull());
    expect(tid('quota-bar')!.textContent).toContain('429');
    expect(tid('quota-bar')!.textContent).toContain('100,000 of 100,000');
  });

  it('shows an API error instead of numbers', async () => {
    const server = cloudServer({
      routes: { '/api/v1/projects/home/analytics/apps/app_s1/overview': () => json(adrError('internal_error', 'boom'), 500) },
    });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect($('.an [role="alert"]')).not.toBeNull());
    expect($('.an [role="alert"]')!.textContent).toContain('Couldn’t load the analytics');
    expect(tid('kpi-sessions')).toBeNull();
  });

  it('shows the disabled bar with Enable for an editor', async () => {
    const patches: unknown[] = [];
    let disabled = true;
    const server = cloudServer({
      role: 'editor',
      routes: {
        '/api/v1/projects/home/analytics/apps': () => json([wireApp({ disabled })]),
        '/api/v1/projects/home/analytics/apps/app_s1': (_u: string, init?: RequestInit) => {
          patches.push({ method: init?.method, body: JSON.parse(String(init?.body)) });
          disabled = false;
          return json(wireApp());
        },
      },
    });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('disabled-bar')).not.toBeNull());
    await click(tid('enable-app'));
    expect(patches).toEqual([{ method: 'PATCH', body: { disabled: false } }]);
    await vi.waitFor(() => expect(tid('disabled-bar')).toBeNull());
  });
});

/* ───────── Raw retention, ingest drops, lost answers ───────── */

describe('Analytics after raw retention and at the ingest caps', () => {
  const trendDay = (day: string, sessions: number) => ({ day, sessions, ended: sessions - 1, events: sessions * 10, duration_p50_ms: 60_000, duration_p90_ms: 90_000 });

  it('never says "waiting for the first event" when only rollups are left', async () => {
    const server = cloudServer({
      routes: {
        '/api/v1/projects/home/analytics/apps/app_s1/overview': EMPTY_OVERVIEW,
        // Rolled-up days exist only far back: the 7-day range has none, the year has some.
        '/api/v1/projects/home/analytics/apps/app_s1/trend': (url: string) => {
          const from = Date.parse(new URL(url, CLOUD).searchParams.get('from')!);
          const to = Date.parse(new URL(url, CLOUD).searchParams.get('to')!);
          return json(to - from > 100 * 86_400_000 ? { days: [trendDay('2026-03-01', 70)] } : { days: [] });
        },
      },
    });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('no-range')).not.toBeNull());
    expect(tid('waiting')).toBeNull();
  });

  it('shows the chart when the range has rolled-up days but no raw events', async () => {
    const server = cloudServer({
      routes: {
        '/api/v1/projects/home/analytics/apps/app_s1/overview': () => {
          const d = new Date(Date.now() - 2 * 86_400_000).toISOString().slice(0, 10);
          return json({ ...EMPTY_OVERVIEW, daily: [{ day: d, count: 0 }] });
        },
        '/api/v1/projects/home/analytics/apps/app_s1/trend': () => json({ days: [trendDay(new Date(Date.now() - 2 * 86_400_000).toISOString().slice(0, 10), 70)] }),
      },
    });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('kpi-sessions')).not.toBeNull());
    // The headline counts raw events only; the chart says its older bars come from rollups.
    await vi.waitFor(() => expect(tid('rollup-hint')).not.toBeNull());
    expect(tid('sessions-chart')).not.toBeNull();
    expect(tid('waiting')).toBeNull();
    expect(tid('no-range')).toBeNull();
  });

  it('charts the sessions from …/series for the version and OS filters, and shows the exact totals', async () => {
    const server = cloudServer();
    await mountCloud(server.fetch);
    const asked = () => server.urls().filter((u) => u.includes('/series?')).map((u) => new URL(u, CLOUD).searchParams);
    await vi.waitFor(() => expect($$('[data-testid="sessions-chart"] .zs')).toHaveLength(3));
    expect(asked().map((q) => q.get('metric'))).toEqual(['session_count', 'session_length_avg', 'session_length_total']);
    expect(new Set(asked().map((q) => `${q.get('from')} ${q.get('to')}`)).size).toBe(1);
    expect(tid('zoom-resolution')!.textContent).toContain('1h rollup');
    const tile = (m: string) => tid(`total-${m}`)!.textContent!.replace(/\s+/g, ' ');
    expect(tile('session_count')).toMatch(/All time ?9,000/);
    expect(tile('session_length_avg')).toMatch(/Avg session length ?10m/);
    // The gap in the second bucket is no zero: it leaves the first one alone.
    expect($$('[data-testid="sessions-chart"] .lone')).toHaveLength(3);

    const before = asked().length;
    const os = tid('flt-os') as HTMLSelectElement;
    os.value = 'windows';
    os.dispatchEvent(new Event('change'));
    await settle();
    await vi.waitFor(() => expect(asked()).toHaveLength(before + 3));
    expect(asked().slice(before).every((q) => q.get('os_family') === 'windows')).toBe(true);
    // The server knows no all-time total for a filter.
    await vi.waitFor(() => expect(tile('session_count')).toMatch(/All time ?—/));
  });

  const SERIES = '/api/v1/projects/home/analytics/apps/app_s1/series';
  const osOf = (url: string) => new URL(url, CLOUD).searchParams.get('os_family');
  const inView = (m: string) => $(`[data-testid="total-${m}"] b`)!.textContent!;
  const chooseOs = async (family: string) => {
    const os = tid('flt-os') as HTMLSelectElement;
    os.value = family;
    if (!family) os.selectedIndex = 0; // "All"
    os.dispatchEvent(new Event('change'));
    await settle();
  };

  it('drops the previous filter’s numbers when the new one fails', async () => {
    const server = cloudServer({ routes: { [SERIES]: (url: string) => (osOf(url) === 'windows' ? json(adrError('unavailable', 'down'), 503) : json(wireSeries(url))) } });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(inView('session_count')).toMatch(/^\d/));
    await chooseOs('windows');
    await vi.waitFor(() => expect(tid('sessions-chart')!.textContent).toContain('Couldn’t load the sessions'));
    expect(inView('session_count')).toBe('—in view');
    expect($$('[data-testid="sessions-chart"] .plot')).toHaveLength(0);
    await chooseOs('');
    await vi.waitFor(() => expect(inView('session_count')).toMatch(/^\d/));
  });

  it('never mixes filters, and ignores a slower answer for an earlier one', async () => {
    const slow = deferred();
    const total = deferred();
    let held = 0;
    const sessions: Record<string, number> = { windows: 111, linux: 222 };
    const answer = (url: string) => {
      const v = sessions[osOf(url) ?? ''] ?? 333;
      return json(wireSeries(url, { summary: { in_view: v, today: v, yesterday: v, all_time: null } }));
    };
    const server = cloudServer({
      routes: {
        [SERIES]: (url: string) => {
          const gate = osOf(url) === 'windows' ? slow : osOf(url) === 'linux' && url.includes('session_length_total') ? total : null;
          held += gate ? 1 : 0;
          return gate ? gate.promise.then(() => answer(url)) : answer(url);
        },
      },
    });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(inView('session_count')).toBe('333in view'));
    await chooseOs('windows');
    await chooseOs('linux');
    await vi.waitFor(() => expect(held).toBe(4));
    await settle();
    // Two of linux's three metrics are there: the chart waits for the third.
    expect(inView('session_count')).toBe('333in view');
    total.resolve(json({}));
    await vi.waitFor(() => expect(inView('session_count')).toBe('222in view'));
    slow.resolve(json({}));
    await settle();
    await settle();
    expect(inView('session_count')).toBe('222in view');
  });

  it('averages per day over the days it knows only', async () => {
    let known = 2;
    const server = cloudServer({
      routes: {
        [SERIES]: (url: string) => {
          const body = wireSeries(url);
          const points = body.points.map((p, i) => ({ ...p, value: i < known * 24 ? 5 : null }));
          return json({ ...body, points, summary: { ...body.summary, in_view: known ? known * 24 * 5 : null } });
        },
      },
    });
    await mountCloud(server.fetch);
    const perDay = () => tid('total-session_count')!.textContent!.replace(/\s+/g, ' ');
    await vi.waitFor(() => expect(perDay()).toMatch(/240in view ?Daily avg ?120 ?Today/));
    known = 0;
    await chooseOs('windows');
    await vi.waitFor(() => expect(perDay()).toMatch(/—in view ?Daily avg ?— ?Today/));
  });

  it('keeps the page when the series fail', async () => {
    const server = cloudServer({ routes: { '/api/v1/projects/home/analytics/apps/app_s1/series': () => json(adrError('unavailable', 'down'), 503) } });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('sessions-chart')!.textContent).toContain('Couldn’t load the sessions'));
    expect(tid('kpi-sessions')).not.toBeNull();
  });

  it('shows an error, not a history claim, when the history check fails', async () => {
    const server = cloudServer({
      routes: {
        '/api/v1/projects/home/analytics/apps/app_s1/overview': EMPTY_OVERVIEW,
        '/api/v1/projects/home/analytics/apps/app_s1/trend': () => json(adrError('unavailable', 'down'), 503),
      },
    });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect($('.an [role="alert"]')).not.toBeNull());
    expect($('.an [role="alert"]')!.textContent).toContain('Couldn’t load the analytics');
    expect(tid('no-range')).toBeNull();
    expect(tid('waiting')).toBeNull();
  });

  it('explains drops even when the caps left nothing stored in the range', async () => {
    const drops = { deduped: 0, dropped_session_cap: 0, dropped_name_cap: 40, dropped_prop_keys: 0 };
    let n = 0;
    const server = cloudServer({
      routes: {
        // The range stored nothing (every event hit the name cap); the year has older sessions.
        '/api/v1/projects/home/analytics/apps/app_s1/overview': () => json(n++ === 0 ? { ...EMPTY_OVERVIEW, drops } : wireOverview()),
      },
    });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('no-range')).not.toBeNull());
    expect(tid('drops')!.textContent).toContain('40 events were dropped because the app already has 256 event names.');
    expect(tid('drops')!.textContent).toContain('whole app');
  });

  it('treats an unreadable 200 to a rotation as an unknown outcome', async () => {
    let lists = 0;
    const server = cloudServer({
      routes: {
        '/api/v1/projects/home/analytics/apps': () => {
          lists++;
          return json([wireApp()]);
        },
        '/api/v1/projects/home/analytics/apps/app_s1/rotate-key': () => new Response('{"app":', { status: 200, headers: { 'Content-Type': 'application/json' } }),
      },
    });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('open-keys')).not.toBeNull());
    const before = lists;
    await click(tid('open-keys'));
    await click(tid('rotate-app_s1'));
    await click(tid('confirm-ack'));
    await click(tid('confirm-ok'));
    await vi.waitFor(() => expect(tid('app-rotate-dialog')!.textContent).toContain('answer couldn’t be read'));
    expect(tid('app-rotate-dialog')!.textContent).not.toContain('(200)');
    await vi.waitFor(() => expect(lists).toBeGreaterThan(before));
  });

  it('shows a created app’s key even when reloading the list fails', async () => {
    let made = false;
    const server = cloudServer({
      apps: [],
      routes: {
        '/api/v1/projects/home/analytics/apps': (_u: string, init?: RequestInit) => {
          if (init?.method === 'POST') {
            made = true;
            return json({ app: wireApp({ name: 'Starfall' }), key: KEY }, 201);
          }
          return made ? json(adrError('unavailable', 'down'), 503) : json([]);
        },
      },
    });
    await mountCloud(server.fetch, '/home/apps');
    await vi.waitFor(() => expect(tid('add-app')).not.toBeNull());
    await click(tid('add-app'));
    await input(tid('create-name'), 'Starfall');
    await click(tid('create-submit'));
    await vi.waitFor(() => expect(tid('fresh-key')).not.toBeNull());
    expect(tid('fresh-key')!.textContent).toContain(KEY);
    expect(tid('app-card-app_s1')).not.toBeNull();
  });

  it('explains data dropped at the ingest caps', async () => {
    const drops = { deduped: 12, dropped_session_cap: 3, dropped_name_cap: 0, dropped_prop_keys: 1 };
    const server = cloudServer({ routes: { '/api/v1/projects/home/analytics/apps/app_s1/overview': wireOverview({ drops }) } });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('drops')).not.toBeNull());
    expect(tid('drops')!.textContent).toContain('3 events were dropped because a session already held 500 events.');
    expect(tid('drops')!.textContent).toContain('1 property was removed');
    expect(tid('drops')!.textContent).not.toContain('event names');
  });

  it('shows no drop note for duplicates alone', async () => {
    const drops = { deduped: 12, dropped_session_cap: 0, dropped_name_cap: 0, dropped_prop_keys: 0 };
    const server = cloudServer({ routes: { '/api/v1/projects/home/analytics/apps/app_s1/overview': wireOverview({ drops }) } });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('kpi-sessions')).not.toBeNull());
    expect(tid('drops')).toBeNull();
  });

  it('does not claim a rotation failed when its answer was lost, and reloads the apps', async () => {
    let lists = 0;
    const server = cloudServer({
      routes: {
        '/api/v1/projects/home/analytics/apps': () => {
          lists++;
          return json([wireApp()]);
        },
        '/api/v1/projects/home/analytics/apps/app_s1/rotate-key': () => Promise.reject(new TypeError('Failed to fetch')),
      },
    });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('open-keys')).not.toBeNull());
    const before = lists;
    await click(tid('open-keys'));
    await click(tid('rotate-app_s1'));
    await click(tid('confirm-ack'));
    await click(tid('confirm-ok'));
    await vi.waitFor(() => expect(tid('app-rotate-dialog')!.textContent).toContain('unclear whether'));
    expect(tid('app-rotate-dialog')!.textContent).not.toContain('Nothing changed');
    expect(tid('app-rotate-dialog')!.textContent).toContain('rotate again');
    await vi.waitFor(() => expect(lists).toBeGreaterThan(before));
  });
});

/* ───────── Stale answers ───────── */

describe('Analytics stale answers', () => {
  it('never shows a late answer for an earlier filter', async () => {
    const pending: { url: string; resolve: (r: Response) => void }[] = [];
    const server = cloudServer({
      routes: {
        '/api/v1/projects/home/analytics/apps/app_s1/overview': (url: string) => {
          const v = new URL(url, CLOUD).searchParams.getAll('game_version');
          if (v.length === 0) return json(wireOverview());
          return new Promise<Response>((resolve) => pending.push({ url, resolve }));
        },
      },
    });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('kpi-sessions')).not.toBeNull());
    expect(tid('kpi-sessions')!.textContent).toContain('120');

    const sel = tid('flt-version') as HTMLSelectElement;
    sel.value = '0.4.2';
    sel.dispatchEvent(new Event('change'));
    await settle();
    sel.value = '';
    sel.dispatchEvent(new Event('change'));
    await settle();
    await vi.waitFor(() => expect(pending.length).toBe(2));
    // The previous numbers stay while the filter loads, dimmed as a whole, not only the caption.
    expect($('.cap-line.stale')).not.toBeNull();
    expect(tid('an-body')!.classList.contains('stale')).toBe(true);
    expect(tid('an-body')!.getAttribute('aria-busy')).toBe('true');
    expect(tid('an-body')!.contains(tid('kpi-sessions'))).toBe(true);

    // The Overview tab reads the trend of the overview on screen, never the next selection's.
    expect(server.urls().filter((u) => u.includes('/trend') && u.includes('game_version='))).toEqual([]);

    // The current filter ("no version") answers first, then the earlier one, late.
    pending[1]!.resolve(json(wireOverview({ sessions: 40 })));
    await settle();
    pending[0]!.resolve(json(wireOverview({ sessions: 80 })));
    await settle();
    await vi.waitFor(() => expect(tid('kpi-sessions')!.textContent).toContain('40'));
    expect(tid('kpi-sessions')!.textContent).not.toContain('80');
    expect(tid('an-body')!.classList.contains('stale')).toBe(false);
    expect(tid('flt-version')!.closest('.flt')!.classList.contains('set')).toBe(true);
  });
});

/* ───────── Flows in the demo (fixture) ───────── */

async function mountDemo(path = '/game/apps/app_starfall') {
  const m = track(await mountApp(path, createFixtureApi()));
  await settle();
  await vi.waitFor(() => expect(tid('kpi-sessions')).not.toBeNull());
  return m;
}

describe('Analytics overview (demo)', () => {
  it('shows KPIs, the chart or the table, facets and top events', async () => {
    await mountDemo();
    for (const k of ['sessions', 'duration', 'events', 'unfinished']) expect(tid(`kpi-${k}`)!.textContent).toMatch(/\d/);
    await vi.waitFor(() => expect($$('[data-testid="sessions-chart"] .plot')).toHaveLength(3));
    await click(tid('chart-table'));
    expect($$('[data-testid="zoom-table"] tbody tr').length).toBeGreaterThanOrEqual(168);

    // A facet row filters; the header select follows.
    const row = $$('[data-testid="facet-os"] .bd-row')[0]!;
    const os = row.querySelector('.bd-l')!.textContent!.trim();
    await click(row);
    expect((tid('flt-os') as HTMLSelectElement).value).toBe(os);
    expect(tid('clear-filters')).not.toBeNull();
    await click(tid('clear-filters'));
    expect((tid('flt-os') as HTMLSelectElement).value).not.toBe(os);

    // A top event opens the explorer on it.
    const top = $$('[data-testid^="top-"]')[0]!;
    const name = top.querySelector('.mono')!.textContent!.trim();
    await click(top);
    await vi.waitFor(() => expect(tid('ev-detail')).not.toBeNull());
    expect(tid('ev-detail')!.querySelector('h3')!.textContent).toBe(name);
    expect(tid('tab-events')!.getAttribute('aria-selected')).toBe('true');
  });

  it('switches range and app; the empty demo app waits for its first event', async () => {
    await mountDemo();
    await click(tid('range-30d'));
    await click(tid('chart-table'));
    await vi.waitFor(() => expect($$('[data-testid="zoom-table"] tbody tr').length).toBe(31));
    await click(tid('app-switch'));
    expect(tid('app-menu')).not.toBeNull();
    await click(tid('app-item-app_demo'));
    await vi.waitFor(() => expect(tid('waiting')).not.toBeNull());
    expect(tid('waiting-key')!.textContent).toContain('za_pub_•');
    expect(tid('app-menu')).toBeNull();
  });
});

describe('Sessions chart (demo)', () => {
  it('zooms from the year down to the hour, with the resolution of each step', async () => {
    await mountDemo();
    const pill = () => tid('zoom-resolution')!.textContent;
    const preset = (label: string) => click($$('[data-testid="zoom-presets"] button').find((b) => b.textContent!.trim() === label)!);
    for (const [label, resolution] of [['1y', '1d rollup'], ['90d', '1d rollup'], ['30d', '1d rollup'], ['7d', '1h rollup'], ['24h', '1h rollup'], ['1h', '5m rollup']] as const) {
      await preset(label);
      await vi.waitFor(() => expect(pill(), label).toBe(resolution));
      await vi.waitFor(() => expect(tid('total-session_count')!.textContent, label).toMatch(/\d/));
    }
    await preset('1y');
    await vi.waitFor(() => expect(pill()).toBe('1d rollup'));
    // The demo has a year of sessions, not half of one.
    await click(tid('chart-table'));
    const cells = $$('[data-testid="zoom-table"] tbody tr').map((r) => r.children[1]!.textContent);
    expect(cells.length).toBeGreaterThanOrEqual(365);
    expect(cells.filter((c) => /^[1-9]/.test(c!)).length).toBeGreaterThan(360);
  });
});

describe('Analytics levels (demo)', () => {
  it('sorts, expands a level and explores its ends', async () => {
    await mountDemo();
    await click(tid('tab-levels'));
    await vi.waitFor(() => expect($$('[data-testid^="level-"]').filter((e) => e.tagName === 'LI').length).toBeGreaterThan(3));
    const order = () => $$('li[data-testid^="level-"]').map((e) => e.dataset.testid!.slice(6));
    expect(order().slice(0, 4)).toEqual(['1-1', '1-2', '1-3', '1-10']);
    await click(tid('lv-sort-pass'));
    expect(order()).not.toEqual(['1-1', '1-2', '1-3', '1-10', '2-1', '2-2', '2-3', 'boss-1']);

    await click($('li[data-testid="level-1-2"] .lv-row'));
    expect(tid('level-detail')).not.toBeNull();
    expect(tid('level-detail')!.textContent).toMatch(/first|attempt/i);
    await click(tid('explore-1-2'));
    await vi.waitFor(() => expect(tid('ev-detail')).not.toBeNull());
    expect(tid('ev-detail')!.querySelector('h3')!.textContent).toBe('level.end');
    expect($$('[data-testid="filter-chip"]').map((c) => c.textContent!.replace(/\s+/g, ' ').trim())).toEqual(['level = 1-2']);
    await vi.waitFor(() => expect(tid('filter-match')).not.toBeNull());
  });
});

describe('Analytics events & KV explorer (demo)', () => {
  it('filters by typed props and breaks down strings and numbers', async () => {
    await mountDemo();
    await click(tid('tab-events'));
    await vi.waitFor(() => expect(tid('ev-detail')).not.toBeNull());
    // The default pick is the most frequent event that isn't a heartbeat.
    expect(tid('ev-detail')!.querySelector('h3')!.textContent).not.toBe('session.heartbeat');
    expect($$('[data-testid^="ev-"].ev-i').length).toBeGreaterThan(3);
    // The footer counts the range's names and never claims the registry's use.
    expect(document.body.textContent).toMatch(/\d+ names in this range · an app keeps at most 256/);

    // Search narrows the list.
    await input(tid('ev-search'), 'shop');
    expect($$('.ev-i').map((e) => e.querySelector('.mono')!.textContent)).toEqual(['shop.buy']);
    await click(tid('ev-shop.buy'));
    await vi.waitFor(() => expect(tid('prop-item')).not.toBeNull());

    // A string key: top values with a filter button each.
    await click(tid('prop-item'));
    await vi.waitFor(() => expect(tid('breakdown-values')).not.toBeNull());
    const value = $('[data-testid="breakdown-values"] .bd-l')!.textContent!.trim();
    await click(tid(`filter-by-${value}`));
    expect($$('[data-testid="filter-chip"]').map((c) => c.textContent!.replace(/\s+/g, ' ').trim())).toEqual([`item = ${value}`]);
    await vi.waitFor(() => expect(tid('filter-match')).not.toBeNull());

    // A number key: stats and a histogram.
    await click(tid('prop-price'));
    await vi.waitFor(() => expect(tid('breakdown-numeric')).not.toBeNull());
    expect(tid('breakdown-numeric')!.textContent).toContain('p95');
    expect($('[data-testid="breakdown-numeric"] [data-testid="bar-chart"]')).not.toBeNull();

    // A typed number filter through the form; a bad number is refused locally.
    await click(tid('filter-open'));
    (tid('filter-key') as HTMLSelectElement).value = 'count';
    tid('filter-key')!.dispatchEvent(new Event('change'));
    await settle();
    await input(tid('filter-value'), 'lots');
    await click(tid('filter-add'));
    expect(tid('filter-error')!.textContent).toContain('Enter a number');
    await input(tid('filter-value'), '1');
    await click(tid('filter-add'));
    expect($$('[data-testid="filter-chip"]').map((c) => c.textContent!.replace(/\s+/g, ' ').trim())).toEqual([`item = ${value}`, 'count = 1 (number)']);

    // A bool filter.
    await click(tid('filter-open'));
    (tid('filter-key') as HTMLSelectElement).value = 'premium';
    tid('filter-key')!.dispatchEvent(new Event('change'));
    await settle();
    expect((tid('filter-value') as HTMLSelectElement).tagName).toBe('SELECT');
    await click(tid('filter-add'));
    expect($$('[data-testid="filter-chip"]').length).toBe(3);

    // Removing a chip.
    await click($('[data-testid="filter-chip"] button'));
    expect($$('[data-testid="filter-chip"]').length).toBe(2);
  });
});

describe('Analytics explorer against the cloud', () => {
  it('drops the old event’s filters when the range no longer lists it', async () => {
    const detail: string[] = [];
    const server = cloudServer({
      routes: {
        '/api/v1/projects/home/analytics/apps/app_s1/events': (url: string) => {
          const q = new URL(url, CLOUD).searchParams;
          const days = (Date.parse(q.get('to')!) - Date.parse(q.get('from')!)) / 86_400_000;
          const name = q.get('name');
          if (name) {
            detail.push(`${name} ${q.getAll('prop').join(',')}`);
            return json({ sessions: 10, events: [{ name, events: 5, sessions: 5, session_share: 0.5 }], prop_keys: [{ key: 'item', events: 5, strings: 5, numbers: 0, bools: 0 }] });
          }
          const events = [{ name: 'session.start', events: 10, sessions: 10, session_share: 1 }];
          if (days > 1) events.unshift({ name: 'shop.buy', events: 50, sessions: 8, session_share: 0.8 });
          return json({ sessions: 10, events, prop_keys: null });
        },
        '/api/v1/projects/home/analytics/apps/app_s1/props/item': { events: 5, missing: 0, values: [{ value: 'sword', kind: 'string', events: 5, sessions: 5 }], other_events: 0, numeric: null },
      },
    });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('tab-events')).not.toBeNull());
    await click(tid('tab-events'));
    await vi.waitFor(() => expect(tid('ev-detail')!.querySelector('h3')!.textContent).toBe('shop.buy'));
    await vi.waitFor(() => expect(tid('filter-by-sword')).not.toBeNull());
    await click(tid('filter-by-sword'));
    await vi.waitFor(() => expect(detail).toContain('shop.buy item:string:sword'));
    // An unfinished filter for shop.buy sits in the open form.
    await click(tid('filter-open'));
    await input(tid('filter-value'), 'axe');
    expect(tid('filter-add')).not.toBeNull();

    await click(tid('range-24h'));
    await vi.waitFor(() => expect(tid('ev-detail')!.querySelector('h3')!.textContent).toBe('session.start'));
    expect($$('[data-testid="filter-chip"]')).toEqual([]);
    expect(tid('filter-add')).toBeNull();
    expect(tid('filter-value')).toBeNull();
    await vi.waitFor(() => expect(detail.at(-1)).toBe('session.start '));
    expect(detail).not.toContain('session.start item:string:sword');
  });
});

describe('Analytics explorer detail errors', () => {
  it('shows an error instead of zero matches when the filtered count fails', async () => {
    const server = cloudServer({
      routes: {
        '/api/v1/projects/home/analytics/apps/app_s1/events': (url: string) => {
          const q = new URL(url, CLOUD).searchParams;
          if (q.getAll('prop').length) return json(adrError('unavailable', 'down'), 503);
          const name = q.get('name');
          return json({
            sessions: 10,
            events: [{ name: name ?? 'shop.buy', events: 50, sessions: 8, session_share: 0.8 }],
            prop_keys: name ? [{ key: 'item', events: 5, strings: 5, numbers: 0, bools: 0 }] : null,
          });
        },
        '/api/v1/projects/home/analytics/apps/app_s1/props/item': {
          events: 5,
          missing: 0,
          values: [{ value: 'sword', kind: 'string', events: 5, sessions: 5 }],
          other_events: 0,
          numeric: null,
        },
      },
    });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('tab-events')).not.toBeNull());
    await click(tid('tab-events'));
    await vi.waitFor(() => expect(tid('filter-by-sword')).not.toBeNull());
    await click(tid('filter-by-sword'));
    await vi.waitFor(() => expect(tid('ev-detail')!.textContent).toContain('Couldn’t load this event’s details'));
    expect(tid('filter-match')).toBeNull();
  });
});

/* ───────── Apps & Keys (demo) ───────── */

describe('Apps & Keys (demo)', () => {
  it('renames, disables, rotates behind the tick and deletes behind the tick', async () => {
    await mountDemo();
    await click(tid('open-keys'));
    expect(tid('keys-drawer')).not.toBeNull();
    expect(tid('app-card-app_starfall')!.querySelector('[data-testid="masked-key"]')).not.toBeNull();

    // Rename.
    await click(tid('rename-app_starfall'));
    await input(tid('rename-input'), '');
    await click(tid('rename-save'));
    expect(tid('rename-error')!.textContent).toContain('Give the app a name.');
    await input(tid('rename-input'), 'Starfall');
    await click(tid('rename-save'));
    await vi.waitFor(() => expect(tid('app-card-app_starfall')!.querySelector('.appc-t b')!.textContent).toBe('Starfall'));

    // Disable and enable again.
    await click(tid('toggle-app_starfall'));
    await vi.waitFor(() => expect(tid('toggle-app_starfall')!.getAttribute('aria-checked')).toBe('false'));
    await click(tid('toggle-app_starfall'));
    await vi.waitFor(() => expect(tid('toggle-app_starfall')!.getAttribute('aria-checked')).toBe('true'));

    // Rotate: the confirm button stays locked until the tick.
    await click(tid('rotate-app_starfall'));
    expect(tid('app-rotate-dialog')).not.toBeNull();
    expect(tid('app-rotate-dialog')!.textContent).toContain('401');
    expect((tid('confirm-ok') as HTMLButtonElement).disabled).toBe(true);
    await click(tid('confirm-ok'));
    expect(tid('app-rotate-dialog')).not.toBeNull();
    await click(tid('confirm-ack'));
    expect((tid('confirm-ok') as HTMLButtonElement).disabled).toBe(false);
    await click(tid('confirm-ok'));
    await vi.waitFor(() => expect(tid('app-rotate-dialog')).toBeNull());
    expect(tid('app-card-app_starfall')!.querySelector('[data-testid="fresh-key"] code')!.textContent).toMatch(/^za_pub_[0-9a-f]{32}$/);

    // Delete the demo app.
    await click(tid('delete-app_demo'));
    expect((tid('confirm-ok') as HTMLButtonElement).disabled).toBe(true);
    await click(tid('confirm-ack'));
    await click(tid('confirm-ok'));
    await vi.waitFor(() => expect(tid('app-card-app_demo')).toBeNull());
    expect(tid('an-toast')!.textContent).toContain('Demo App deleted');
  });

  it('cancels a rotation with Esc and keeps the old key', async () => {
    await mountDemo();
    await click(tid('open-keys'));
    await click(tid('rotate-app_starfall'));
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    await settle();
    expect(tid('app-rotate-dialog')).toBeNull();
    expect(tid('keys-drawer')).not.toBeNull();
    expect(tid('app-card-app_starfall')!.querySelector('[data-testid="masked-key"]')).not.toBeNull();
  });
});

describe('rotate key against the cloud', () => {
  it('posts rotate-key once and shows the new key once', async () => {
    const posts: string[] = [];
    const server = cloudServer({
      routes: {
        '/api/v1/projects/home/analytics/apps/app_s1/rotate-key': (url: string, init?: RequestInit) => {
          posts.push(`${init?.method} ${url}`);
          return json({ app: wireApp({ rotated_at: '2026-12-13T12:00:00Z' }), key: KEY2 });
        },
      },
    });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('open-keys')).not.toBeNull());
    await click(tid('open-keys'));
    await click(tid('rotate-app_s1'));
    await click(tid('confirm-ack'));
    await click(tid('confirm-ok'));
    expect(posts).toEqual(['POST /api/v1/projects/home/analytics/apps/app_s1/rotate-key']);
    await vi.waitFor(() => expect(tid('fresh-key')!.textContent).toContain(KEY2));
    // The snippet opens by itself with the new key; the drawer stays open.
    expect(tid('app-card-app_s1')!.querySelector('[data-testid="snippet-code"]')!.textContent).toContain(KEY2);
    await click(tid('drawer-close'));
    expect(document.body.textContent).not.toContain(KEY2);
  });
});

/* ───────── The plan's limits in Apps & Keys (#249) ───────── */

describe('Apps & Keys footer', () => {
  it('states what the plan allows', async () => {
    const server = cloudServer({ routes: { '/api/v1/projects/home': wireDetails() } });
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('open-keys')).not.toBeNull());
    await click(tid('open-keys'));
    expect(tid('drawer-plan')!.textContent).toBe('1 of 3 apps · 100,000 events/day per app · 30d analytics retention');
  });

  it('falls back to the quota the overview reports on an older cloud', async () => {
    const server = cloudServer();
    await mountCloud(server.fetch);
    await vi.waitFor(() => expect(tid('kpi-sessions')).not.toBeNull());
    await click(tid('open-keys'));
    expect(tid('drawer-plan')!.textContent).toContain('Daily quota: 100,000 events per app');
  });
});

/* ───────── Waiting for the first event (#249) ───────── */

describe('Analytics waiting for the first event', () => {
  const OVERVIEW = '/api/v1/projects/home/analytics/apps/app_s1/overview';
  let visibility: DocumentVisibilityState;
  beforeEach(() => {
    visibility = 'visible';
    vi.spyOn(document, 'visibilityState', 'get').mockImplementation(() => visibility);
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
    vi.setSystemTime(Date.parse('2026-12-13T12:00:00Z'));
  });

  /** A cloud whose app has received nothing until `state.arrived`. */
  async function waiting() {
    const state = { arrived: false, answer: null as null | (() => Response | Promise<Response>) };
    const server = cloudServer({
      routes: { [OVERVIEW]: () => state.answer?.() ?? json(state.arrived ? wireOverview() : EMPTY_OVERVIEW) },
    });
    await mountCloud(server.fetch);
    // Not vi.waitFor: it advances the fake timers, and the poll with them.
    for (let i = 0; i < 20 && !tid('waiting'); i++) await settle();
    expect(tid('waiting')).not.toBeNull();
    return { state, checks: () => server.urls().filter((u) => u.includes('/overview')).length };
  }
  async function advance(ms: number) {
    vi.advanceTimersByTime(ms);
    await settle();
  }
  function show(state: DocumentVisibilityState) {
    visibility = state;
    document.dispatchEvent(new Event('visibilitychange'));
  }
  const poll = () => tid('waiting-poll')!.textContent!.replace(/\s+/g, ' ').trim();

  it('asks every 5 s with one small read and fills in once an event arrived', async () => {
    const { state, checks } = await waiting();
    expect(poll()).toContain('Checking every 5s · last check just now');
    const before = checks();
    await advance(FIRST_EVENT_POLL_MS - 1);
    expect(checks()).toBe(before);
    expect(poll()).toContain('last check 4s ago');
    await advance(1);
    expect(checks()).toBe(before + 1);
    expect(tid('waiting')).not.toBeNull();
    state.arrived = true;
    await advance(FIRST_EVENT_POLL_MS);
    await vi.waitFor(() => expect(tid('kpi-sessions')).not.toBeNull());
    expect(tid('waiting')).toBeNull();
    // The fast polling ended with the card: only the regular refresh is left.
    const after = checks();
    await advance(FIRST_EVENT_POLL_MS);
    expect(checks()).toBe(after);
  });

  it('pauses in a hidden tab and checks at once when it is visible again', async () => {
    const { checks } = await waiting();
    const before = checks();
    show('hidden');
    await advance(AUTO_REFRESH_MS * 3);
    expect(checks()).toBe(before);
    show('visible');
    await settle();
    expect(checks()).toBeGreaterThan(before);
  });

  it('never starts a check while one is still running', async () => {
    const { state, checks } = await waiting();
    const slow = deferred();
    state.answer = () => slow.promise;
    await advance(FIRST_EVENT_POLL_MS);
    const before = checks();
    await advance(FIRST_EVENT_POLL_MS * 2);
    expect(checks()).toBe(before);
    state.answer = null;
    slow.resolve(json(EMPTY_OVERVIEW));
    await settle();
    await advance(FIRST_EVENT_POLL_MS);
    expect(checks()).toBeGreaterThan(before);
  });

  it('Check now asks at once, shows it, and restarts the 5 s', async () => {
    const { state, checks } = await waiting();
    await advance(3000);
    const slow = deferred();
    state.answer = () => slow.promise;
    const before = checks();
    await click(tid('waiting-check'));
    expect(checks()).toBe(before + 1);
    expect(tid('waiting-checking')!.textContent).toBe('Checking now…');
    expect((tid('waiting-check') as HTMLButtonElement).disabled).toBe(true);
    state.answer = null;
    slow.resolve(json(EMPTY_OVERVIEW));
    await settle();
    expect(poll()).toContain('last check just now');
    await advance(FIRST_EVENT_POLL_MS - 1);
    expect(checks()).toBe(before + 1);
    await advance(1);
    expect(checks()).toBe(before + 2);
  });

  it('says when a check failed and recovers with the next one', async () => {
    const { state } = await waiting();
    state.answer = () => json(adrError('unavailable', 'x'), 503);
    await click(tid('waiting-check'));
    expect(poll()).toContain('the last check failed');
    expect(tid('waiting')).not.toBeNull();
    state.answer = null;
    await click(tid('waiting-check'));
    expect(poll()).toContain('last check just now');
  });

  it('copies the ingest endpoint', async () => {
    const writeText = vi.spyOn(navigator.clipboard, 'writeText').mockResolvedValue();
    await waiting();
    expect(INGEST_URL).toBe('https://in.zeroaggro.com/api/v1/analytics/ingest');
    expect(tid('waiting-endpoint')!.textContent).toContain(INGEST_URL);
    await click(tid('waiting-endpoint')!.querySelector('button'));
    expect(writeText).toHaveBeenCalledWith(INGEST_URL);
    expect(tid('waiting-endpoint')!.textContent).toContain('Copied');
  });

  it('the demo runs no timer; Check now still answers', async () => {
    const ctx = createFixtureApi();
    const m = await mountApp('/game/apps/app_starfall', ctx);
    track(m);
    await vi.waitFor(() => expect(tid('app-switch')).not.toBeNull());
    await click(tid('app-switch'));
    await click(tid(`app-item-app_demo`));
    await vi.waitFor(() => expect(tid('waiting')).not.toBeNull());
    expect(poll()).not.toContain('Checking every');
    const spy = vi.spyOn(ctx.analytics, 'overview');
    await advance(FIRST_EVENT_POLL_MS * 3);
    expect(spy).not.toHaveBeenCalled();
    await click(tid('waiting-check'));
    expect(spy).toHaveBeenCalledTimes(1);
  });
});
