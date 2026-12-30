/**
 * The Dashboard's project board (#278, approved mockup docs/mockups/zeroaggro-project-workspace.html):
 * every kind of card, who may change it, moving, removing with Undo, gone sources, and a relay's
 * dashboard, which has no board.
 */
import type { VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { buildApi } from '../src/api';
import { createFixtureApi } from '../src/api/fixture';
import { AUTO_REFRESH_MS } from '../src/composables/live';
import { CARD_REFRESH_MS } from '../src/queries/projectBoard';
import { adrError, adrNodes, adrProjects, fakeServer, json, signedIn } from './adrFixtures';
import { track, unmountAll } from './authHarness';
import { BOARD, boardCloud, cpu, disks, FLEET, out, ram, sessions, wireCard, wireData, wireDevice, wireFleet, type WireCard } from './boardHarness';
import { mountApp, mountRoot, resetSingletons, settle } from './helpers';
import { deferred, mountLifecycle } from './projectHarness';

const T = (id: string) => `[data-testid="${id}"]`;
const HOUR = 3_600_000;
const has = (w: VueWrapper, id: string) => w.find(T(id)).exists();
const text = (w: { find: VueWrapper['find'] }, id: string) => w.find(T(id)).text().replace(/\s+/g, ' ');
const card = (w: VueWrapper, id: string) => w.find(`[data-card="${id}"]`);
const order = (w: VueWrapper) => w.findAll(T('board-card')).map((c) => c.attributes('data-card'));
const move = (w: VueWrapper, id: string, dir: -1 | 1) => card(w, id).find(`.mv[data-dir="${dir}"]`);
async function click(w: { find: VueWrapper['find'] }, sel: string) {
  await w.find(sel).trigger('click');
  await settle();
}
const board = async (opts: Parameters<typeof boardCloud>[0] = {}) => {
  const server = boardCloud(opts);
  const { wrapper, router } = await mountLifecycle(server, '/home/dashboard');
  return { server, w: wrapper, router };
};
const kpi = (over: Partial<WireCard> = {}) => wireCard({ id: 'k', title: 'Sessions', kind: 'kpi', window: '30d', series: [out(sessions(), 'sessions')], ...over });

beforeEach(() => {
  localStorage.clear();
  resetSingletons();
});
afterEach(() => {
  unmountAll();
  vi.useRealTimers();
});

describe('cards', () => {
  it('shows the fleet in one line, with every device linked to its page', async () => {
    const { w, router } = await board({ cards: [FLEET], fleet: wireFleet([wireDevice(), wireDevice({ id: 'pve-01', name: 'PVE' })]) });
    expect(w.find(T('fleet-face')).attributes('data-tone')).toBe('ok');
    expect(text(w, 'fleet-face')).toContain('All good');
    expect(text(w, 'fleet-sub')).toContain('2 / 2 devices healthy');
    const chips = w.findAll(T('fleet-device'));
    expect(chips.map((c) => c.attributes('aria-label'))).toEqual(['NAS, healthy', 'PVE, healthy']);
    await chips[1]!.trigger('click');
    await settle();
    expect(router.currentRoute.value.path).toBe('/home/devices/pve-01');
  });

  it('turns critical for an unreachable device and degraded for a warning', async () => {
    const { w } = await board({ cards: [FLEET], fleet: wireFleet([wireDevice({ open_issues: 1, worst_severity: 'warn' }), wireDevice({ id: 'pve-01', name: 'PVE', status: 'missing' })]) });
    expect(w.find(T('fleet-face')).attributes('data-tone')).toBe('crit');
    expect(text(w, 'fleet-sub')).toBe('1 / 2 devices healthy · 1 unreachable · 1 with open issues');
  });

  it('loads a chart once, for the window it shows', async () => {
    const { w, server } = await board({ cards: [wireCard({ series: [out(cpu({ label: 'CPU' })), out(sessions({ label: 'Players' }), 'sessions')] })] });
    const data = server.boardCalls().filter((c) => c.includes('/data'));
    expect(data).toHaveLength(1);
    const q = new URL(`http://x${data[0]!.split(' ')[1]}`).searchParams;
    expect((Date.parse(q.get('to')!) - Date.parse(q.get('from')!)) / HOUR).toBeCloseTo(24, 1);
    expect(text(card(w, 'c1') as never, 'zoom-resolution')).toBe('1h rollup');
    expect(card(w, 'c1').text()).toContain('CPU');
    expect(card(w, 'c1').text()).toContain('Players');
  });

  it('switches layout and series for this viewer only: nothing is saved', async () => {
    const { w, server } = await board({ cards: [wireCard({ series: [out(cpu({ label: 'CPU' })), out(ram({ label: 'RAM' }))] })] });
    const before = server.boardCalls();
    expect(card(w, 'c1').findAll('.zs')).toHaveLength(1);
    await card(w, 'c1').findAll(`${T('zoom-layout')} button`).find((b) => b.text() === 'Stacked')!.trigger('click');
    await settle();
    expect(card(w, 'c1').findAll('.zs')).toHaveLength(2);
    await card(w, 'c1').findAll('button[aria-pressed]').find((b) => b.text().includes('RAM'))!.trigger('click');
    await settle();
    expect(card(w, 'c1').findAll('.zs')).toHaveLength(1);
    expect(server.boardCalls()).toEqual(before);
  });

  it('drops an answer that a later zoom overtook', async () => {
    const slow = deferred();
    const server = boardCloud({ cards: [wireCard()] });
    let n = 0;
    server.board.data = ({ url }) => {
      const q = new URL(url, 'http://x').searchParams;
      const answer = (label: string) => json(wireData(wireCard({ series: [out(cpu({ label }))] }), { from: q.get('from'), to: q.get('to') }));
      return ++n === 1 ? slow.promise.then(() => answer('Old')) : answer('New');
    };
    const { wrapper: w } = await mountLifecycle(server, '/home/dashboard');
    await card(w, 'c1').findAll(`${T('zoom-presets')} button`).find((b) => b.text() === '7d')!.trigger('click');
    await vi.waitFor(() => expect(card(w, 'c1').text()).toContain('New'));
    slow.resolve(json({}));
    await settle();
    expect(n).toBe(2);
    expect(card(w, 'c1').text()).not.toContain('Old');
  });

  it('draws a KPI, a breakdown and a distribution', async () => {
    const { w } = await board({ cards: [kpi(), wireCard({ id: 'b', title: 'Disks', kind: 'breakdown', series: [out(disks())] }), wireCard({ id: 'd', title: 'Load', kind: 'distribution', window: '7d' })] });
    expect(text(card(w, 'k') as never, 'kpi-value')).toContain('20');
    expect(card(w, 'k').text()).toContain('count · last 30 days');
    const rows = card(w, 'b').findAll(`${T('breakdown-rows')} li`).map((r) => r.text().replace(/\s+/g, ' '));
    expect(rows).toEqual([expect.stringMatching(/data.*92%/), expect.stringMatching(/root.*71%/)]);
    expect(card(w, 'd').findAll('[data-figure]').map((f) => f.attributes('data-figure'))).toEqual(['min', 'p50', 'avg', 'p90', 'p95', 'max', 'count']);
    expect(card(w, 'd').find('[data-figure="count"]').text()).toContain('1,440');
  });

  it.each(['breakdown', 'distribution'])('names the stat of a %s card, or the label an editor gave it', async (kind) => {
    const stat = (id: string, label?: string) => wireCard({ id, title: 'Shop', kind, window: '7d', series: [out(sessions({ metric: 'stat:st_coins', agg: kind === 'breakdown' ? 'total' : 'avg', ...(label ? { label } : {}) }), 'coins')] });
    const cards = [stat('own'), stat('named', 'Loot')];
    const server = boardCloud({ cards });
    // The server names a series "<app> · <stat>" unless it has a label of its own.
    server.board.data = ({ id }) => {
      const answer = wireData(cards.find((c) => c.id === id)!);
      return json({ ...answer, series: answer.series.map((s) => ({ ...s, label: id === 'named' ? 'Loot' : 'App 1 · Coins by Item' })) });
    };
    const { wrapper: w } = await mountLifecycle(server, '/home/dashboard');
    expect(card(w, 'own').find('.sc-lead').text()).toMatch(/^Coins by Item · last 7 days/);
    expect(card(w, 'named').find('.sc-lead').text()).toMatch(/^Loot · last 7 days/);
  });

  it('says calmly when the plan no longer covers a card, and offers what it does', async () => {
    const server = boardCloud({ cards: [kpi({ series: [out(cpu())] }), wireCard({ window: '90d' })], allowed: ['1h', '6h', '24h'] });
    server.board.data = ({ id }) => (id === 'k' ? json(adrError('plan_limit_exceeded', 'the plan keeps 24h'), 403) : undefined);
    const { wrapper: w } = await mountLifecycle(server, '/home/dashboard');
    expect(text(card(w, 'k') as never, 'card-error')).toContain('Your plan doesn’t keep data for this long');
    expect(text(card(w, 'c1') as never, 'card-plan-note')).toBe('Saved for 90d. Your plan keeps up to 24h.');
    const q = new URL(`http://x${server.boardCalls().find((c) => c.includes('/c1/data'))!.split(' ')[1]}`).searchParams;
    expect((Date.parse(q.get('to')!) - Date.parse(q.get('from')!)) / HOUR).toBeCloseTo(24, 1);
  });

  it('keeps one card’s failure to itself and tries again', async () => {
    const server = boardCloud({ cards: [kpi(), kpi({ id: 'k2' })] });
    let ok = false;
    server.board.data = ({ id }) => (id === 'k' && !ok ? json(adrError('unavailable', 'x'), 503) : undefined);
    const { wrapper: w } = await mountLifecycle(server, '/home/dashboard');
    expect(text(card(w, 'k') as never, 'card-error')).toContain('Couldn’t load the card (503)');
    expect(card(w, 'k2').find(T('kpi-value')).exists()).toBe(true);
    ok = true;
    await click(card(w, 'k') as never, T('card-retry'));
    expect(card(w, 'k').find(T('card-error')).exists()).toBe(false);
    expect(card(w, 'k').find(T('kpi-value')).exists()).toBe(true);
  });

  it('refreshes the values every minute and keeps the last ones when that fails', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'setTimeout', 'clearTimeout'] });
    const server = boardCloud({ cards: [kpi()] });
    let ok = true;
    server.board.data = () => (ok ? undefined : json(adrError('unavailable', 'x'), 503));
    const { wrapper: w } = await mountLifecycle(server, '/home/dashboard');
    const reads = () => server.boardCalls().filter((c) => c.includes('/data')).length;
    expect(reads()).toBe(1);
    ok = false;
    await vi.advanceTimersByTimeAsync(CARD_REFRESH_MS);
    await settle();
    expect(reads()).toBe(2);
    expect(text(card(w, 'k') as never, 'kpi-value')).toContain('20');
    expect(text(card(w, 'k') as never, 'card-error')).toContain('Showing the last values.');
  });
});

describe('gone sources', () => {
  const half = wireCard({ series: [out(cpu({ label: 'CPU' })), out(ram({ device_id: 'x', label: 'Old RAM' }), 'percent', true)], source_missing: true });

  it('still draws the others and offers to replace the gone one', async () => {
    const { w } = await board({ cards: [half] });
    expect(text(w, 'card-source-missing')).toContain('Old RAM has no source any more');
    expect(card(w, 'c1').find('.zc-area').text()).toContain('CPU');
    expect(card(w, 'c1').find('.zc-area').text()).not.toContain('Old RAM');
    await click(w, T('card-replace'));
    const rows = w.findAll(T('series-row'));
    expect(rows).toHaveLength(2);
    expect(rows[1]!.find(T('series-missing')).text()).toBe('Missing source — replace or remove');
  });

  it('asks for a new source when nothing is left, and only editors can pick one', async () => {
    const lost = wireCard({ series: [out(cpu({ device_id: 'x' }), 'percent', true)], source_missing: true });
    const { w } = await board({ cards: [lost] });
    expect(text(w, 'card-lost')).toContain('The device or metric source behind this card was deleted. Pick a new source');
    await click(w, T('card-choose'));
    expect(has(w, 'card-drawer')).toBe(true);
    unmountAll();
    resetSingletons();
    const viewer = await board({ cards: [lost], role: 'viewer' });
    expect(text(viewer.w, 'card-lost')).toContain('An owner or editor can pick a new source.');
    expect(has(viewer.w, 'card-choose')).toBe(false);
  });
});

describe('arranging', () => {
  const three = [wireCard({ id: 'a', title: 'A', kind: 'fleet_health', series: [] }), wireCard({ id: 'b', title: 'B', kind: 'fleet_health', series: [] }), wireCard({ id: 'c', title: 'C', kind: 'fleet_health', series: [] })];

  it('moves a card at once, keeps the focus on the arrow and says where it is', async () => {
    const { w, server } = await board({ cards: three });
    expect(move(w, 'a', -1).attributes('disabled')).toBeDefined();
    expect(move(w, 'c', 1).attributes('disabled')).toBeDefined();
    (move(w, 'a', 1).element as HTMLElement).focus();
    await click(w, '[data-card="a"] .mv[data-dir="1"]');
    expect(order(w)).toEqual(['b', 'a', 'c']);
    expect(document.activeElement).toBe(move(w, 'a', 1).element);
    expect(w.find('.sr-only[role="status"]').text()).toBe('A is now 2 of 3');
    expect(server.sent('PUT', `${BOARD}/order`)).toEqual([{ card_ids: ['b', 'a', 'c'] }]);
  });

  it('sends quick moves one after the other, ending with the last order', async () => {
    const { w, server } = await board({ cards: three });
    const first = deferred();
    server.board.refuse = null;
    const bodies: string[][] = [];
    server.state.override[`PUT ${BOARD}/order`] = (_u, init) => {
      const ids = (JSON.parse(String(init.body)) as { card_ids: string[] }).card_ids;
      bodies.push(ids);
      const answer = json({ cards: ids.map((id, position) => ({ ...three.find((c) => c.id === id)!, position })) });
      return bodies.length === 1 ? first.promise.then(() => answer) : answer;
    };
    await click(w, '[data-card="a"] .mv[data-dir="1"]');
    await click(w, '[data-card="a"] .mv[data-dir="1"]');
    expect(order(w)).toEqual(['b', 'c', 'a']);
    expect(bodies).toEqual([['b', 'a', 'c']]);
    server.board.cards = [three[1]!, three[2]!, three[0]!];
    first.resolve(json({}));
    await settle();
    expect(bodies).toEqual([['b', 'a', 'c'], ['b', 'c', 'a']]);
    expect(order(w)).toEqual(['b', 'c', 'a']);
  });

  it('goes back to the saved order when the server refuses the new one', async () => {
    const { w, server } = await board({ cards: three });
    server.board.refuse = json(adrError('invalid_request', 'card_ids', 'card_ids'), 400);
    await click(w, '[data-card="a"] .mv[data-dir="1"]');
    expect(order(w)).toEqual(['a', 'b', 'c']);
    expect(text(w, 'board-problem')).toContain('The board changed meanwhile');
  });

  it('removes a card, and Undo brings it back to its place without what is gone', async () => {
    const mixed = wireCard({ id: 'b', title: 'B', series: [out(cpu()), out(ram({ device_id: 'x' }), 'percent', true)], source_missing: true });
    const { w, server } = await board({ cards: [three[0]!, mixed, three[2]!] });
    await click(w, `[data-card="b"] ${T('card-remove')}`);
    expect(order(w)).toEqual(['a', 'c']);
    expect(document.activeElement).toBe(card(w, 'c').find(T('card-remove')).element);
    expect(text(w, 'an-toast')).toContain('Removed “B”.');
    await click(w, T('an-toast-action'));
    expect(order(w)).toEqual(['a', 'new1', 'c']);
    expect(server.sent('POST', `${BOARD}/cards`)).toEqual([{ title: 'B', kind: 'chart', layout: 'overlay', window: '24h', series: [cpu()], position: 1 }]);
  });

  it('keeps a card the server didn’t remove and says why', async () => {
    const { w, server } = await board({ cards: three });
    server.board.refuse = json(adrError('email_unverified', 'confirm'), 403);
    await click(w, `[data-card="b"] ${T('card-remove')}`);
    expect(order(w)).toEqual(['a', 'b', 'c']);
    expect(text(w, 'board-problem')).toContain('Confirm your email address first');
  });

  it('is read-only for a viewer', async () => {
    const { w } = await board({ cards: three, role: 'viewer' });
    expect(has(w, 'board-read-only')).toBe(true);
    for (const id of ['add-card', 'card-edit', 'card-remove']) expect(has(w, id), id).toBe(false);
    expect(w.findAll('.mv')).toHaveLength(0);
  });

  it('stops at the cap and says so', async () => {
    const { w } = await board({ cards: three, max: 3 });
    const add = w.find(T('add-card'));
    expect(add.attributes('disabled')).toBeDefined();
    expect(add.attributes('title')).toContain('3 of 3 cards');
    expect(text(w, 'board-full')).toContain('Board is full');
    await click(w, `[data-card="a"] ${T('card-remove')}`);
    expect(w.find(T('add-card')).attributes('disabled')).toBeUndefined();
  });
});

describe('around the board', () => {
  it('refreshes a cached dashboard when returning from creating an app', async () => {
    const ctx = createFixtureApi();
    const read = vi.spyOn(ctx.board, 'getBoard');
    const { wrapper: w, router } = track(await mountApp('/home/dashboard', ctx));
    expect(read).toHaveBeenCalledWith('home');
    await router.push('/home/apps');
    await settle();
    read.mockClear();
    await click(w, T('add-app'));
    await w.get(T('create-name')).setValue('Arcade');
    await w.get(T('create-form')).trigger('submit');
    await settle();
    await click(w, T('drawer-close'));
    await router.push('/home/dashboard');
    await settle();
    expect(read).toHaveBeenCalledWith('home');
    expect(text(w, 'project-board')).toContain('Arcade · Sessions');
  });

  it('picks up a host chart added after check-in on the normal dashboard refresh', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    const { server, w } = await board({ cards: [FLEET] });
    expect(order(w)).toEqual(['fleet']);
    server.board.cards.push(wireCard({ title: 'NAS · CPU & RAM', series: [out(cpu()), out(ram())] }));
    await vi.advanceTimersByTimeAsync(AUTO_REFRESH_MS);
    await settle();
    expect(order(w)).toEqual(['fleet', 'c1']);
    expect(card(w, 'c1').text()).toContain('NAS · CPU & RAM');
  });

  it('puts the standing issues first', async () => {
    const { w } = await board({ cards: [FLEET] });
    const clear = w.find(T('all-clear')).element;
    expect(clear.classList).toContain('slim');
    expect(clear.compareDocumentPosition(w.find(T('project-board')).element) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it('offers two ways to start an empty board; a viewer reads who can', async () => {
    const { w, server } = await board();
    expect(has(w, 'project-board-empty')).toBe(true);
    await click(w, T('empty-add-fleet'));
    expect(w.find(`${T('kind-fleet_health')}`).attributes('aria-checked')).toBe('true');
    await click(w, T('card-save'));
    expect(server.sent('POST', `${BOARD}/cards`)).toEqual([{ title: 'Fleet Health', kind: 'fleet_health', layout: 'overlay', window: '24h', series: [] }]);
    expect(order(w)).toEqual(['new1']);
    unmountAll();
    resetSingletons();
    const viewer = await board({ role: 'viewer' });
    expect(text(viewer.w, 'project-board-empty')).toContain('Owners and editors');
    expect(has(viewer.w, 'empty-add-card')).toBe(false);
  });

  it('keeps the onboarding for a project with no device, no app and no card', async () => {
    const { w } = await board({ nodes: [], apps: 0 });
    expect(has(w, 'project-board')).toBe(false);
    expect(has(w, 'add-card')).toBe(false);
    unmountAll();
    resetSingletons();
    const { w: withCard } = await board({ nodes: [], apps: 0, cards: [FLEET], fleet: wireFleet([]) });
    expect(has(withCard, 'project-board')).toBe(true);
    expect(has(withCard, 'add-card')).toBe(true);
  });

  it('shows the issues also while the board can’t be loaded', async () => {
    const server = boardCloud();
    server.state.override[`GET ${BOARD}`] = () => json(adrError('unavailable', 'x'), 503);
    const { wrapper: w } = await mountLifecycle(server, '/home/dashboard');
    expect(has(w, 'all-clear')).toBe(true);
    expect(text(w, 'project-board')).toContain('Couldn’t load the project board');
    expect(w.find(T('add-card')).attributes('disabled')).toBeDefined();
  });
});

describe('local relay', () => {
  it('never asks for a board: it sums up its own devices', async () => {
    const server = fakeServer({ ...signedIn('relay'), '/api/v1/projects': adrProjects(), '/api/v1/projects/home/issues': { issues: [] }, '/api/v1/projects/home/nodes': adrNodes(), '/api/v1/projects/home/sources': { sources: [] } });
    const { wrapper: w } = track(await mountRoot('/home/dashboard', await buildApi({ mode: 'http', fetch: server.fetch })));
    expect(has(w, 'all-clear')).toBe(true);
    expect(text(w, 'relay-fleet')).toContain('1 / 1 LAN devices healthy');
    for (const id of ['add-card', 'project-board', 'card-edit', 'board-read-only']) expect(has(w, id), id).toBe(false);
    expect(server.urls().some((u) => u.includes('/board'))).toBe(false);
  });

  it('does the same in the demo’s relay mode', async () => {
    const ctx = createFixtureApi();
    ctx.demo!.setConnectionMode('relay');
    const spies = (Object.keys(ctx.board) as (keyof typeof ctx.board)[]).map((k) => vi.spyOn(ctx.board, k));
    const { wrapper: w } = track(await mountApp('/home/dashboard', ctx));
    expect(has(w, 'relay-fleet')).toBe(true);
    expect(has(w, 'project-board')).toBe(false);
    expect(has(w, 'add-card')).toBe(false);
    for (const s of spies) expect(s).not.toHaveBeenCalled();
  });
});

describe('demo', () => {
  it('shows devices and an app on one board and lets the visitor change it', async () => {
    const { wrapper: w } = track(await mountApp('/game/dashboard'));
    expect(new Set(w.findAll(T('board-card')).map((c) => c.attributes('data-kind')))).toEqual(new Set(['fleet_health', 'chart', 'kpi', 'breakdown', 'distribution']));
    expect(has(w, 'card-error')).toBe(false);
    const n = order(w).length;
    await click(w, `${T('board-card')} ${T('card-remove')}`);
    expect(order(w)).toHaveLength(n - 1);
    await click(w, T('an-toast-action'));
    expect(order(w)).toHaveLength(n);
  });
});
