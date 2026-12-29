/**
 * The Board sub-tab, the Add / Edit stat drawer and the Explorer's sum and Pin to Board (issue
 * #258): the five cards, roles, states, what each change sends, and the two refresh periods.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createFixtureApi } from '../src/api/fixture';
import { BOARD_REFRESH_MS, LIVE_REFRESH_MS } from '../src/queries/analyticsBoard';
import { adrError, json } from './adrFixtures';
import { $, $$, click, cloudServer, input, mountCloud, tid, track, unmountView, wireApp, wireBoard, wireCounter, wireLive, wireOverview, wireStat } from './analyticsHarness';
import { mountApp, resetSingletons, settle } from './helpers';
import { deferred } from './projectHarness';

const APP = '/api/v1/projects/home/analytics/apps/app_s1';
const NO_RESULT = { event_name: '', prop_key: '', unit: '', hero: '' };

const entries = {
  live: (over = {}) => ({ stat: wireStat({ id: 'st_live', title: 'Live Online', processor: 'live_sessions', format: 'number', ...NO_RESULT }), live: wireLive(over).live }),
  sum: (over = {}) => ({ stat: wireStat(over), counter: wireCounter() }),
  count: () => ({
    stat: wireStat({
      id: 'st_count', title: 'Wins', processor: 'count', event_name: 'match.end', prop_key: '', unit: 'wins', hero: 'today',
      filters: [{ key: 'outcome', kind: 'string', value: 'win' }],
    }),
    counter: wireCounter({ today: 17 }),
  }),
  dist: () => ({
    stat: wireStat({ id: 'st_dist', title: 'Match Length', processor: 'stats', event_name: 'match.end', prop_key: 'duration_ms', unit: '', format: 'duration_ms', hero: '' }),
    distribution: { count: 1200, sum: 1, min: 1000, max: 90_000, avg: 45_000, p50: 40_000, p90: 80_000 },
  }),
  breakdown: () => ({
    stat: wireStat({
      id: 'st_bd', title: 'Points by Mode', processor: 'breakdown', group_by: 'mode', hero: '',
      filters: [{ key: 'ranked', kind: 'bool', value: 'true' }],
    }),
    breakdown: {
      total: 100, mode: 'sum',
      rows: [{ value: 'solo', kind: 'string', value_total: 70, events: 7 }, { value: 'duo', kind: 'string', value_total: 20, events: 2 }],
      other_total: 10, other_events: 1,
    },
  }),
};
const five = () => [entries.live(), entries.sum(), entries.count(), entries.dist(), entries.breakdown()];

const PROP_KEYS = [
  { key: 'points_earned', events: 50, strings: 0, numbers: 50, bools: 0 },
  { key: 'mode', events: 50, strings: 50, numbers: 0, bools: 0 },
];
/** The Explorer's endpoints for one event, run.summary. */
const explorerRoutes = {
  [`${APP}/events`]: (url: string) => {
    const q = new URL(url, 'https://x').searchParams;
    return json({ sessions: 10, events: [{ name: 'run.summary', events: 50, sessions: 8, session_share: 0.8 }], prop_keys: q.get('name') ? PROP_KEYS : null });
  },
  [`${APP}/props/points_earned`]: {
    events: 50, missing: 0, values: null, other_events: 0,
    numeric: { count: 50, sum: 4200, min: 1, max: 200, avg: 84, p50: 80, p90: 150, p95: 180, histogram: [{ from: 1, to: 200, count: 50 }] },
  },
  [`${APP}/props/mode`]: { events: 50, missing: 0, values: [{ value: 'solo', kind: 'string', events: 50, sessions: 8 }], other_events: 0, numeric: null },
};

type Options = Parameters<typeof cloudServer>[0];
/** A cloud with one board; `requests` lists every change as "METHOD path body". */
function boardCloud(stats: unknown[], opts: Options = {}, over: Record<string, unknown> = {}) {
  const requests: string[] = [];
  const state = { stats, over };
  const note = (answer: (init: RequestInit) => Response | Promise<Response>) => (url: string, init?: RequestInit) => {
    requests.push(`${init?.method} ${url.slice(url.indexOf('/apps/app_s1') + 12)}${init?.body ? ` ${String(init.body)}` : ''}`);
    return answer(init!);
  };
  const body = (init: RequestInit) => JSON.parse(String(init.body)) as Record<string, unknown>;
  const server = cloudServer({
    ...opts,
    routes: {
      ...explorerRoutes,
      [`${APP}/board`]: () => json(wireBoard(state.stats, state.over)),
      [`${APP}/board/live`]: wireLive({ active_sessions: 99 }),
      [`${APP}/stats`]: note((init) => json(wireStat({ ...body(init), id: 'st_new', position: 9 }), 201)),
      [`${APP}/stats/st_sum`]: note((init) => (init.method === 'DELETE' ? new Response(null, { status: 204 }) : json(wireStat(body(init))))),
      [`${APP}/stats/order`]: note((init) => {
        const byId = new Map((state.stats as { stat: { id: string } }[]).map((e) => [e.stat.id, e]));
        state.stats = (body(init).stat_ids as string[]).map((id) => byId.get(id));
        return json({ stats: (state.stats as { stat: unknown }[]).map((e) => e.stat) });
      }),
      ...opts.routes,
    },
  });
  const count = (path: string) => server.urls().filter((u) => u.split('?')[0]!.endsWith(path)).length;
  return { ...server, state, requests, count };
}

/** Waits by flushing only: vi.waitFor would advance fake timers. */
async function until(check: () => unknown) {
  for (let i = 0; i < 40 && !check(); i++) await settle();
  expect(check()).toBeTruthy();
}
async function openTab(id: string) {
  await until(() => tid(`tab-${id}`));
  await click(tid(`tab-${id}`));
}
async function openBoard(server: ReturnType<typeof boardCloud>) {
  await mountCloud(server.fetch);
  await openTab('board');
}
const card = (id: string) => tid(`stat-${id}`)!;
const inCard = (id: string, part: string) => card(id).querySelector<HTMLElement>(`[data-testid="${part}"]`);
const order = () => $$('[data-stat]').map((n) => n.dataset.stat);
const saveEnabled = () => !(tid('stat-save') as HTMLButtonElement).disabled;

beforeEach(resetSingletons);
afterEach(() => {
  unmountView();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

/* ───────── Cards ───────── */

describe('Board cards', () => {
  it('is the second sub-tab and asks for the board only when it is opened', async () => {
    const server = boardCloud(five());
    await mountCloud(server.fetch);
    await until(() => tid('tab-board'));
    expect($$('[data-testid^="tab-"]').map((t) => t.textContent!.trim())).toEqual(['Overview', 'Board', 'Levels & Progression', 'Events & KV Explorer']);
    expect(server.count('/board')).toBe(0);
    await openTab('board');
    await until(() => tid('board-grid'));
    expect(server.count('/board')).toBe(1);
    expect(tid('board-summary')!.textContent).toContain('5 stats');
    expect(tid('board-summary')!.textContent).toContain('live + all-time totals');
  });

  it('shows all five post-processors', async () => {
    await openBoard(boardCloud(five()));
    await until(() => tid('board-grid'));

    expect(inCard('st_live', 'stat-hero')!.textContent).toBe('12');
    expect(card('st_live').textContent).toContain('active sessions (last 3 min)');
    expect(inCard('st_live', 'live-peak')!.textContent).toContain('31');
    expect(inCard('st_live', 'live-runs')!.textContent).toContain('3');
    expect(card('st_live').querySelector('svg.spk')).not.toBeNull();

    expect(inCard('st_sum', 'stat-hero')!.textContent).toBe('1,234,567');
    expect(inCard('st_sum', 'cell-today')!.textContent).toContain('4,321');
    expect(inCard('st_sum', 'cell-rate_min')!.textContent).toContain('4.2/min');
    expect(inCard('st_sum', 'cell-this_year')!.textContent).toContain('1.10M');
    expect(inCard('st_sum', 'cell-all_time')!.textContent).toContain('1.23M');
    expect(inCard('st_sum', 'cell-all_time')!.classList.contains('on')).toBe(true);
    expect(card('st_sum').querySelectorAll('.sc-bars i')).toHaveLength(7);
    expect(inCard('st_sum', 'stat-source')!.textContent).toBe('sum · run.summary.points_earned');

    expect(inCard('st_count', 'stat-hero')!.textContent).toBe('17');
    expect(inCard('st_count', 'stat-filter')!.textContent).toBe('outcome = win');

    expect(card('st_dist').textContent).toContain('last 7 days');
    expect(Array.from(inCard('st_dist', 'stat-dist')!.querySelectorAll('.stat span')).map((s) => s.textContent)).toEqual(['avg', 'p50', 'p90', 'min', 'max', 'n']);

    const bars = Array.from(inCard('st_bd', 'stat-bars')!.querySelectorAll('.bd-row')).map((r) => r.textContent!.replace(/\s+/g, ' ').trim());
    expect(bars).toHaveLength(3);
    expect(bars[0]).toContain('solo');
    expect(bars[0]).toContain('70%');
    expect(bars[2]).toContain('Other');
  });

  it('hides Active runs without level events and says when a distribution is empty', async () => {
    const dist = { stat: entries.dist().stat };
    await openBoard(boardCloud([entries.live({ active_runs: null }), dist]));
    await until(() => tid('board-grid'));
    expect(inCard('st_live', 'live-runs')).toBeNull();
    expect(inCard('st_dist', 'stat-no-values')!.textContent).toContain('No values');
  });

  it('says which totals ignore the version filter', async () => {
    const server = boardCloud(five());
    await openBoard(server);
    await until(() => tid('board-grid'));
    expect(tid('board-scope-hint')).toBeNull();
    await input(tid('flt-version'), '0.4.2');
    await until(() => tid('board-scope-hint'));
    await until(() => !tid('board-grid')!.classList.contains('stale'));
    expect(server.urls().some((u) => u.includes('/board?') && u.includes('game_version=0.4.2'))).toBe(true);
    expect(inCard('st_sum', 'cell-all_time')!.textContent).toContain('all versions');
    expect(inCard('st_sum', 'cell-this_year')!.textContent).toContain('all versions');
    expect(inCard('st_sum', 'cell-today')!.textContent).not.toContain('all versions');
  });

  it('opens a breakdown in the Explorer with its filters and property', async () => {
    const server = boardCloud(five());
    await openBoard(server);
    await until(() => tid('board-grid'));
    await click(inCard('st_bd', 'stat-explore'));
    await until(() => tid('ev-detail'));
    expect(tid('tab-events')!.getAttribute('aria-selected')).toBe('true');
    expect(tid('filter-chip')!.textContent).toContain('ranked = true');
    await until(() => tid('prop-mode')?.getAttribute('aria-pressed') === 'true');
  });
});

/* ───────── Roles and states ───────── */

describe('Board roles and states', () => {
  it('is read-only for a viewer', async () => {
    await openBoard(boardCloud(five(), { role: 'viewer' }));
    await until(() => tid('board-grid'));
    expect(tid('board-read-only')).not.toBeNull();
    for (const id of ['board-add', 'stat-edit', 'stat-delete']) expect(tid(id), id).toBeNull();
    expect($('.sc-acts')).toBeNull();
    expect(inCard('st_bd', 'stat-explore')).not.toBeNull();
  });

  it('onboards an editor with four templates and tells a viewer whom to ask', async () => {
    await openBoard(boardCloud([], { role: 'editor' }));
    await until(() => tid('board-empty'));
    expect($$('[data-testid^="tpl-"]')).toHaveLength(4);
    await click(tid('tpl-breakdown'));
    expect(tid('proc-breakdown')!.getAttribute('aria-checked')).toBe('true');
    unmountView();
    resetSingletons();

    await openBoard(boardCloud([], { role: 'viewer' }));
    await until(() => tid('board-empty'));
    expect($$('[data-testid^="tpl-"]')).toHaveLength(0);
    expect(tid('board-add')).toBeNull();
    expect(tid('board-empty')!.textContent).toContain('Ask an owner or editor');
  });

  it('disables Add stat at the cap', async () => {
    await openBoard(boardCloud([entries.sum()], {}, { cap: 1 }));
    await until(() => tid('board-grid'));
    expect((tid('board-add') as HTMLButtonElement).disabled).toBe(true);
    expect(tid('board-summary')!.textContent).toContain('Board is full');
  });

  it('shows a skeleton, then an error with a retry that works', async () => {
    const first = deferred();
    let n = 0;
    const server = boardCloud([], { routes: { [`${APP}/board`]: () => (n++ === 0 ? first.promise : json(wireBoard(five()))) } });
    await openBoard(server);
    expect(tid('board-loading')).not.toBeNull();
    first.resolve(json(adrError('unavailable', 'down'), 503));
    await until(() => tid('board-retry'));
    expect(tid('board-loading')).toBeNull();
    await click(tid('board-retry'));
    await until(() => tid('board-grid'));
    expect(order()).toHaveLength(5);
  });
});

/* ───────── Changes ───────── */

describe('Board changes', () => {
  it('adds a stat from the drawer and shows it at once', async () => {
    const server = boardCloud([entries.live()]);
    await openBoard(server);
    await until(() => tid('board-grid'));
    await click(tid('board-add'));
    expect(tid('stat-drawer')!.getAttribute('aria-modal')).toBe('true');
    // One Live Online card per app.
    expect((tid('proc-live_sessions') as HTMLButtonElement).disabled).toBe(true);
    await until(() => (tid('source-prop') as HTMLSelectElement | null)?.value === 'points_earned');
    expect((tid('source-event') as HTMLSelectElement).value).toBe('run.summary');
    expect((tid('stat-title') as HTMLInputElement).value).toBe('Points Earned');
    await input(tid('stat-unit'), 'pts');
    await click(tid('hero-today'));
    await vi.waitFor(() => expect(tid('stat-preview')!.querySelector('[data-testid="stat-hero"]')?.textContent).toBe('4,200'));
    expect(tid('stat-preview')!.querySelector('.sc-hero')!.textContent).toContain('pts');

    server.state.stats = [entries.live(), { stat: wireStat({ id: 'st_new', position: 9 }), counter: wireCounter() }];
    await click(tid('stat-save'));
    await until(() => !tid('stat-drawer'));
    expect(server.requests).toHaveLength(1);
    expect(JSON.parse(server.requests[0]!.replace('POST /stats ', ''))).toEqual({
      title: 'Points Earned', processor: 'sum', event_name: 'run.summary', prop_key: 'points_earned', group_by: '', filters: [], unit: 'pts', format: 'compact', hero: 'today',
    });
    await until(() => tid('stat-st_new')?.querySelector('[data-testid="stat-hero"]'));
    expect(tid('an-toast')!.textContent).toContain('Added “Points Earned”');
  });

  it('takes up to four typed filters', async () => {
    const server = boardCloud([entries.sum()]);
    await openBoard(server);
    await until(() => tid('board-grid'));
    await click(tid('board-add'));
    await until(() => tid('filter-open'));
    await click(tid('filter-open'));
    await input(tid('filter-key'), 'points_earned');
    await input(tid('filter-value'), 'many');
    await click(tid('filter-add'));
    expect(tid('filter-error')).not.toBeNull();
    await input(tid('filter-value'), '5');
    await click(tid('filter-add'));
    expect(tid('filter-chip')!.textContent).toContain('points_earned = 5');
    await click(tid('stat-save'));
    await until(() => server.requests.length);
    expect(server.requests[0]).toContain('"filters":[{"key":"points_earned","kind":"number","value":"5"}]');
  });

  it('hides the source step for Live Online', async () => {
    await openBoard(boardCloud([]));
    await until(() => tid('board-empty'));
    await click(tid('tpl-live_sessions'));
    expect(tid('source-live')).not.toBeNull();
    expect(tid('source-event')).toBeNull();
    expect(tid('hero-today')).toBeNull();
    expect((tid('stat-title') as HTMLInputElement).value).toBe('Live Online');
    expect(saveEnabled()).toBe(true);
  });

  it('refuses an empty title and keeps the drawer when the cloud refuses', async () => {
    const server = boardCloud([entries.sum()], { routes: { [`${APP}/stats`]: () => json(adrError('conflict', 'an app can have at most 24 stats'), 409) } });
    await openBoard(server);
    await until(() => tid('board-grid'));
    await click(tid('board-add'));
    await until(() => (tid('source-prop') as HTMLSelectElement | null)?.value);
    await input(tid('stat-unit'), 'a\u0007');
    await click(tid('stat-save'));
    expect(tid('stat-drawer')!.querySelector('.ferr')!.textContent).toContain('control characters');
    expect(server.count('/stats')).toBe(0);
    await input(tid('stat-unit'), '');
    await click(tid('stat-save'));
    await until(() => tid('stat-error'));
    expect(tid('stat-error')!.textContent).toContain('An app can have at most 24 stats.');
    expect(saveEnabled()).toBe(true);
  });

  it('edits only the display, with the source locked', async () => {
    const server = boardCloud([entries.sum()]);
    await openBoard(server);
    await until(() => tid('board-grid'));
    await click(inCard('st_sum', 'stat-edit'));
    expect(tid('stat-locked')!.textContent).toContain('sum · run.summary.points_earned');
    expect(tid('stat-source-step')).toBeNull();
    expect(tid('proc-sum')).toBeNull();
    await input(tid('stat-title'), 'Score');
    await click(tid('hero-this_year'));
    expect(tid('stat-preview')!.textContent).toContain('Score');
    expect(tid('stat-preview')!.querySelector('[data-testid="stat-hero"]')!.textContent).toBe('1,100,000');
    await click(tid('stat-save'));
    await until(() => !tid('stat-drawer'));
    expect(server.requests).toEqual(['PATCH /stats/st_sum {"title":"Score","hero":"this_year"}']);
    // The new title shows with the values that were there.
    expect(card('st_sum').querySelector('h3')!.textContent).toBe('Score');
    expect(inCard('st_sum', 'stat-hero')!.textContent).toBe('1,100,000');

    // Nothing changed: nothing is sent.
    await click(inCard('st_sum', 'stat-edit'));
    await click(tid('stat-save'));
    expect(tid('stat-drawer')).toBeNull();
    expect(server.requests).toHaveLength(1);
  });

  it('closes the drawer with Escape', async () => {
    await openBoard(boardCloud([entries.sum()]));
    await until(() => tid('board-grid'));
    await click(tid('board-add'));
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    await settle();
    expect(tid('stat-drawer')).toBeNull();
  });

  it('reorders with the arrows and puts the saved order back when that fails', async () => {
    const server = boardCloud([entries.live(), entries.sum(), entries.count()]);
    await openBoard(server);
    await until(() => tid('board-grid'));
    const arrow = (id: string, dir: number) => card(id).querySelector<HTMLButtonElement>(`.mv[data-dir="${dir}"]`)!;
    expect(arrow('st_live', -1).disabled).toBe(true);
    expect(arrow('st_count', 1).disabled).toBe(true);
    await click(arrow('st_sum', -1));
    expect(order()).toEqual(['st_sum', 'st_live', 'st_count']);
    await until(() => server.requests.length);
    expect(server.requests).toEqual(['PUT /stats/order {"stat_ids":["st_sum","st_live","st_count"]}']);
    unmountView();
    resetSingletons();

    const failing = boardCloud([entries.live(), entries.sum()], { routes: { [`${APP}/stats/order`]: () => json(adrError('invalid_request', 'stale'), 400) } });
    await openBoard(failing);
    await until(() => tid('board-grid'));
    await click(arrow('st_sum', -1));
    await until(() => tid('board-error'));
    await until(() => order()[0] === 'st_live');
  });

  it('deletes behind a warning that names what is lost', async () => {
    const server = boardCloud([entries.live(), entries.sum()]);
    await openBoard(server);
    await until(() => tid('board-grid'));
    await click(inCard('st_sum', 'stat-delete'));
    expect(tid('stat-delete-dialog')!.textContent).toMatch(/all-time/i);
    expect(tid('stat-delete-dialog')!.textContent).toMatch(/raw events/i);
    await click(tid('stat-delete-cancel'));
    expect(server.requests).toEqual([]);
    await click(inCard('st_sum', 'stat-delete'));
    await click(tid('stat-delete-ok'));
    await until(() => !tid('stat-delete-dialog'));
    expect(server.requests).toEqual(['DELETE /stats/st_sum {}']);
    expect(order()).toEqual(['st_live']);
  });
});

/* ───────── Refresh periods ───────── */

describe('Board refresh', () => {
  let visibility: DocumentVisibilityState = 'visible';
  beforeEach(() => {
    visibility = 'visible';
    vi.spyOn(document, 'visibilityState', 'get').mockImplementation(() => visibility);
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
    vi.setSystemTime(Date.parse('2026-12-13T12:00:00Z'));
  });
  async function advance(ms: number) {
    vi.advanceTimersByTime(ms);
    await settle();
  }
  async function show(state: DocumentVisibilityState) {
    visibility = state;
    document.dispatchEvent(new Event('visibilitychange'));
    await settle();
  }

  it('refreshes the live card every 15 s and the whole board every 60 s', async () => {
    expect([LIVE_REFRESH_MS, BOARD_REFRESH_MS]).toEqual([15_000, 60_000]);
    const server = boardCloud(five());
    await openBoard(server);
    await until(() => tid('board-grid'));
    const sumCard = card('st_sum');
    await advance(LIVE_REFRESH_MS);
    expect(server.count('/board/live')).toBe(1);
    expect(server.urls().find((u) => u.includes('/board/live'))).not.toMatch(/from=|to=/);
    expect(inCard('st_live', 'stat-hero')!.textContent).toBe('99');
    // Only the live card changed, in place.
    expect(card('st_sum')).toBe(sumCard);
    expect(server.count('/board')).toBe(1);
    for (let i = 0; i < 3; i++) await advance(LIVE_REFRESH_MS);
    expect(server.count('/board')).toBe(2);
  });

  it('never asks for the live card on a board without one', async () => {
    const server = boardCloud([entries.sum()]);
    await openBoard(server);
    await until(() => tid('board-grid'));
    for (let i = 0; i < 3; i++) await advance(LIVE_REFRESH_MS);
    expect(server.count('/board/live')).toBe(0);
  });

  it('pauses on another sub-tab and in a hidden tab, and catches up after', async () => {
    const server = boardCloud(five(), { role: 'viewer' });
    await openBoard(server);
    await until(() => tid('board-grid'));
    await openTab('overview');
    for (let i = 0; i < 5; i++) await advance(LIVE_REFRESH_MS);
    expect([server.count('/board'), server.count('/board/live')]).toEqual([1, 0]);
    await openTab('board');
    expect(server.count('/board')).toBe(2);
    await show('hidden');
    for (let i = 0; i < 5; i++) await advance(LIVE_REFRESH_MS);
    expect([server.count('/board'), server.count('/board/live')]).toEqual([2, 0]);
    await show('visible');
    expect(server.count('/board')).toBe(3);
  });

  it('keeps the cards while a refresh runs or fails', async () => {
    let answer: () => Response | Promise<Response> = () => json(wireBoard(five()));
    const server = boardCloud([], { routes: { [`${APP}/board`]: () => answer() } });
    await openBoard(server);
    await until(() => tid('board-grid'));
    const slow = deferred();
    answer = () => slow.promise;
    await advance(BOARD_REFRESH_MS);
    expect(server.count('/board')).toBe(2);
    expect(order()).toHaveLength(5);
    // A refresh still running is not stacked.
    await advance(BOARD_REFRESH_MS);
    expect(server.count('/board')).toBe(2);
    slow.resolve(json(adrError('unavailable', 'down'), 503));
    await until(() => tid('board-refresh-error'));
    expect(order()).toHaveLength(5);
    answer = () => json(wireBoard(five()));
    await advance(BOARD_REFRESH_MS);
    await until(() => !tid('board-refresh-error'));
  });
});

/* ───────── Explorer: sum and Pin to Board ───────── */

describe('Explorer sum and Pin to Board', () => {
  it('shows the sum, and does without one from an older cloud', async () => {
    await mountCloud(boardCloud([]).fetch);
    await openTab('events');
    await until(() => tid('num-sum'));
    expect($$('[data-testid^="num-"] > span').map((s) => s.textContent)).toEqual(['min', 'p50', 'p90', 'p95', 'max', 'avg', 'sum']);
    expect(tid('num-sum')!.textContent).toContain('4,200');
    unmountView();
    resetSingletons();

    const { sum: _, ...numeric } = explorerRoutes[`${APP}/props/points_earned`]!.numeric as Record<string, unknown>;
    const old = boardCloud([], { routes: { [`${APP}/props/points_earned`]: { events: 50, missing: 0, values: null, other_events: 0, numeric } } });
    await mountCloud(old.fetch);
    await openTab('events');
    await until(() => tid('num-avg'));
    expect(tid('num-sum')).toBeNull();
  });

  it('pins a number as a sum with the filters, and offers the board', async () => {
    const server = boardCloud([entries.live()]);
    await mountCloud(server.fetch);
    await openTab('events');
    await until(() => tid('prop-mode'));
    await click(tid('prop-mode'));
    await until(() => tid('filter-by-solo'));
    await click(tid('filter-by-solo'));
    await click(tid('prop-points_earned'));
    await until(() => tid('pin-numeric'));
    await click(tid('pin-numeric'));
    expect(tid('stat-drawer')!.textContent).toContain('Pin to Board');
    expect(tid('proc-sum')!.getAttribute('aria-checked')).toBe('true');
    await until(() => (tid('source-prop') as HTMLSelectElement | null)?.value === 'points_earned');
    await click(tid('stat-save'));
    await until(() => !tid('stat-drawer'));
    expect(JSON.parse(server.requests[0]!.replace('POST /stats ', ''))).toMatchObject({
      processor: 'sum', event_name: 'run.summary', prop_key: 'points_earned', filters: [{ key: 'mode', kind: 'string', value: 'solo' }],
    });
    await click(tid('an-toast-action'));
    expect(tid('tab-board')!.getAttribute('aria-selected')).toBe('true');
  });

  it('pins a text as a breakdown without the filter on its own key', async () => {
    const server = boardCloud([]);
    await mountCloud(server.fetch);
    await openTab('events');
    await until(() => tid('prop-mode'));
    await click(tid('prop-mode'));
    await until(() => tid('filter-by-solo'));
    await click(tid('filter-by-solo'));
    await until(() => tid('pin-values'));
    await click(tid('pin-values'));
    await until(() => (tid('source-group') as HTMLSelectElement | null)?.value === 'mode');
    await click(tid('stat-save'));
    await until(() => server.requests.length);
    expect(JSON.parse(server.requests[0]!.replace('POST /stats ', ''))).toMatchObject({ processor: 'breakdown', group_by: 'mode', prop_key: '', filters: [], hero: '' });
  });

  it('hides the pin from viewers and disables it on a full board', async () => {
    const viewer = boardCloud(five(), { role: 'viewer' });
    await mountCloud(viewer.fetch);
    await openTab('events');
    await until(() => tid('num-sum'));
    expect(tid('pin-numeric')).toBeNull();
    // A viewer can't pin, so the Explorer doesn't need the board.
    expect(viewer.count('/board')).toBe(0);
    unmountView();
    resetSingletons();

    await mountCloud(boardCloud([entries.sum()], {}, { cap: 1 }).fetch);
    await openTab('events');
    await until(() => (tid('pin-numeric') as HTMLButtonElement | null)?.disabled);
    expect(tid('pin-numeric')!.title).toContain('1 of 1 stats');
  });
});

/* ───────── The demo ───────── */

describe('Board in the demo', () => {
  it('works without a cloud: cards, add, delete', async () => {
    track(await mountApp('/game/apps/app_starfall', createFixtureApi()));
    await openTab('board');
    await until(() => tid('board-grid'));
    const before = order().length;
    expect(before).toBeGreaterThanOrEqual(5);
    await click(tid('board-add'));
    await click(tid('proc-count'));
    await until(() => (tid('source-event') as HTMLSelectElement | null)?.value);
    await input(tid('stat-title'), 'My counter');
    await click(tid('stat-save'));
    await until(() => order().length === before + 1);
    const added = $$('[data-stat]').at(-1)!;
    expect(added.querySelector('h3')!.textContent).toBe('My counter');
    await until(() => $$('[data-stat]').at(-1)!.querySelector('[data-testid="stat-hero"]'));
    await click($$('[data-stat]').at(-1)!.querySelector<HTMLElement>('[data-testid="stat-delete"]'));
    await click(tid('stat-delete-ok'));
    await until(() => order().length === before);
  });
});

/* ───────── Review regressions ───────── */

describe('Board review regressions', () => {
  it('labels 7-day daily bars as unfiltered when a version or OS filter is active', async () => {
    await openBoard(boardCloud([entries.sum()]));
    await until(() => tid('board-grid'));
    await input(tid('flt-version'), '0.4.2');
    await until(() => tid('board-scope-hint') && !tid('board-grid')!.classList.contains('stale'));
    expect(tid('stat-days')!.textContent).toContain('all versions');
    expect(tid('stat-days')!.querySelector('.sc-bars')!.getAttribute('aria-label')).toContain('all versions');
  });

  it('returns keyboard focus to the delete trigger when delete is cancelled', async () => {
    await openBoard(boardCloud([entries.sum()]));
    await until(() => tid('board-grid'));
    const del = tid('stat-delete')!;
    del.focus();
    await click(del);
    await click(tid('stat-delete-cancel'));
    expect(document.activeElement).toBe(del);
  });

  it('sends a reorder on app B even while app A reorder is still in flight', async () => {
    const slow = deferred();
    const puts: string[] = [];
    const base = '/api/v1/projects/home/analytics/apps';
    const app2 = `${base}/app_s2`;
    const server = cloudServer({
      apps: [wireApp(), wireApp({ id: 'app_s2', name: 'Second' })],
      routes: {
        [`${base}/app_s1/board`]: () => json(wireBoard([entries.sum({ id: 'a1' }), entries.sum({ id: 'a2' })])),
        [`${base}/app_s1/stats/order`]: () => {
          puts.push('A');
          return slow.promise;
        },
        [`${app2}/overview`]: wireOverview(),
        [`${app2}/trend`]: { days: [] },
        [`${app2}/board`]: () => json(wireBoard([entries.sum({ id: 'b1' }), entries.sum({ id: 'b2' })])),
        [`${app2}/stats/order`]: () => {
          puts.push('B');
          return json({ stats: [wireStat({ id: 'b2' }), wireStat({ id: 'b1' })] });
        },
      },
    });
    await mountCloud(server.fetch);
    await openTab('board');
    await until(() => tid('stat-a2'));
    await click(card('a2').querySelector<HTMLButtonElement>('.mv[data-dir="-1"]')!);
    await click($$('button[aria-haspopup]').find((b) => /Starfall/.test(b.textContent!))!);
    await click($$('.menu-i').find((b) => /Second/.test(b.textContent!))!);
    await until(() => tid('stat-b2'));
    await click(card('b2').querySelector<HTMLButtonElement>('.mv[data-dir="-1"]')!);
    slow.resolve(json({ stats: [wireStat({ id: 'a2' }), wireStat({ id: 'a1' })] }));
    for (let i = 0; i < 10; i++) await settle();
    expect(puts).toEqual(['A', 'B']);
  });

  it('keeps the full-board timestamp for refresh errors when non-live cards exist', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
    vi.setSystemTime(Date.parse('2026-12-13T12:00:00Z'));
    let ok = true;
    const base = '/api/v1/projects/home/analytics/apps/app_s1';
    const server = cloudServer({
      routes: {
        [`${base}/board`]: () => (ok ? json(wireBoard([entries.live(), entries.sum()])) : json(adrError('unavailable', 'x'), 503)),
        [`${base}/board/live`]: () => json({ ...wireLive(), evaluated_at: new Date().toISOString().replace('.000Z', 'Z') }),
      },
    });
    await mountCloud(server.fetch);
    await openTab('board');
    await until(() => tid('board-grid'));
    ok = false;
    for (let i = 0; i < 6; i++) {
      vi.advanceTimersByTime(LIVE_REFRESH_MS);
      await settle();
    }
    await until(() => tid('board-refresh-error'));
    expect(tid('board-refresh-error')!.textContent).toContain('12:00');
  });
});
