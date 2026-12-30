/** "Pin to Dashboard" (#278) on a device's chart, an app's sessions chart, its stats and its events: the prefilled drawer, and who may do it. */
import type { VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { ApiContext } from '../src/api';
import type { BoardCardInput } from '../src/api/board';
import { ApiError } from '../src/api/errors';
import { createFixtureApi } from '../src/api/fixture';
import { adrMetricsAt, json } from './adrFixtures';
import { track, unmountAll } from './authHarness';
import { boardCloud, HOME, until } from './boardHarness';
import { mountApp, resetSingletons, settle } from './helpers';
import { mountLifecycle } from './projectHarness';

const T = (id: string) => `[data-testid="${id}"]`;
const has = (w: VueWrapper, id: string) => w.find(T(id)).exists();
async function click(w: VueWrapper, sel: string) {
  await w.find(sel).trigger('click');
  await settle();
}
const demo = async (path: string) => {
  const ctx = createFixtureApi();
  const created = vi.spyOn(ctx.board, 'createCard');
  const m = track(await mountApp(path, ctx));
  return { w: m.wrapper, router: m.router, ctx, card: () => created.mock.calls.at(-1)![1] as BoardCardInput };
};
const chip = (w: VueWrapper, name: string) => w.findAll('.zc button[aria-pressed]').find((b) => b.text().includes(name))!;
const stats = async (ctx: ApiContext) => (await ctx.analytics.board('game', 'app_starfall', { window: { from: ctx.now() - 3_600_000, to: ctx.now() }, versions: [], osFamilies: [] })).stats.map((s) => s.stat.id);

beforeEach(resetSingletons);
afterEach(unmountAll);

describe('a device', () => {
  it('pins the visible cores and RAM in GB, with a grouped numeric core list in the drawer', async () => {
    const { w, card } = await demo('/game/devices/eu-1');
    await until(() => has(w, 'core-picker'));
    await w.get(T('more-metrics')).setValue('memory_used_bytes');
    await click(w, T('core-picker'));
    for (const n of [10, 2, 0]) await click(w, `button[aria-label="CPU core ${n}"]`);
    await click(w, T('core-picker'));
    await chip(w, 'CPU core 2').trigger('click');
    await click(w, T('pin-device'));
    const select = w.get(T('series-metric'));
    expect(select.findAll('option').slice(0, 3).map((o) => o.text())).toEqual(['CPU', 'RAM', 'RAM (GB)']);
    expect(select.get('optgroup[label="CPU cores"]').findAll('option').map((o) => o.text())).toEqual(
      Array.from({ length: 16 }, (_, i) => `CPU core ${i}`),
    );
    await click(w, T('card-save'));
    expect(card().series.map((s) => s.metric)).toEqual(['memory_used_bytes', 'cpu_core_10_usage_percent', 'cpu_core_0_usage_percent']);
    expect(card().series.every((s) => s.source_id === 'src_eu1_sys')).toBe(true);
  });

  it('pins what its chart shows: series, layout and window', async () => {
    const { w, router, card } = await demo('/game/devices/eu-1');
    await until(() => w.find(T('pin-device')).attributes('disabled') === undefined);
    await w.findAll(`${T('zoom-presets')} button`).find((b) => b.text() === '7d')!.trigger('click');
    await w.findAll(`${T('zoom-layout')} button`).find((b) => b.text() === 'Overlay')!.trigger('click');
    await settle();
    // The chart takes a new window once it settled.
    await until(() => !w.find('.zc.loading').exists());
    const all = w.findAll('.zc button[aria-pressed]').length;
    await chip(w, 'RAM').trigger('click');
    await click(w, T('pin-device'));
    expect(has(w, 'card-drawer')).toBe(true);
    expect(w.findAll(T('series-row')).length).toBeLessThan(all);
    expect(w.find(T('window-7d')).attributes('aria-checked')).toBe('true');
    await click(w, T('card-save'));
    expect(card()).toMatchObject({ kind: 'chart', window: '7d' });
    expect(card().series[0]).toEqual({ source: 'device', device_id: 'eu-1', source_id: 'src_eu1_sys', metric: 'cpu_usage_percent', agg: 'avg' });
    expect(card().series.some((s) => s.metric === 'memory_usage_percent')).toBe(false);
    expect(w.find(T('an-toast')).text()).toContain('Pinned to the dashboard.');
    await click(w, T('an-toast-action'));
    expect(router.currentRoute.value.path).toBe('/game/dashboard');
    expect(w.findAll(T('board-card'))).toHaveLength(8);
  });

  it('has no button for a viewer or on a relay', async () => {
    const page = async (role: 'viewer' | 'editor') => {
      const server = boardCloud({ role });
      server.state.override[`GET ${HOME}/nodes/nas-01/metrics`] = (url) => json(adrMetricsAt(url));
      return (await mountLifecycle(server, '/home/devices/nas-01')).wrapper;
    };
    expect(has(await page('editor'), 'pin-device')).toBe(true);
    unmountAll();
    resetSingletons();
    expect(has(await page('viewer'), 'pin-device')).toBe(false);
    unmountAll();
    resetSingletons();
    const ctx = createFixtureApi();
    ctx.demo!.setConnectionMode('relay');
    const { wrapper } = track(await mountApp('/home/devices/nas-01', ctx));
    expect(wrapper.text()).toContain('nas-01');
    expect(has(wrapper, 'pin-device')).toBe(false);
  });
});

describe('an app', () => {
  it('pins its sessions chart', async () => {
    const { w, card } = await demo('/game/apps/app_starfall');
    await until(() => has(w, 'pin-sessions'));
    await click(w, T('pin-sessions'));
    await click(w, T('card-save'));
    expect(card()).toMatchObject({ kind: 'chart', layout: 'stacked' });
    expect(card().series).toEqual([
      { source: 'app', app_id: 'app_starfall', metric: 'session_count', agg: 'count' },
      { source: 'app', app_id: 'app_starfall', metric: 'session_length_avg', agg: 'avg' },
      { source: 'app', app_id: 'app_starfall', metric: 'session_length_total', agg: 'total' },
    ]);
  });

  it('pins a stat of its board', async () => {
    const { w, ctx, card } = await demo('/game/apps/app_starfall');
    await click(w, T('tab-board'));
    await until(() => has(w, 'stat-pin'));
    const button = w.find(T('stat-pin'));
    const title = button.attributes('aria-label')!.replace(/^Pin (.*) to the dashboard$/, '$1');
    await click(w, T('stat-pin'));
    await click(w, T('card-save'));
    expect(card().title).toBe(title);
    expect(card().series).toHaveLength(1);
    expect(await stats(ctx)).toContain(card().series[0]!.metric.replace('stat:', ''));
  });

  /** The first event of the explorer with a numeric property. */
  async function numeric(w: VueWrapper) {
    await click(w, T('tab-events'));
    await until(() => has(w, 'pin-numeric-dashboard') || has(w, 'pin-values-dashboard'));
    return w.find(T('pin-numeric-dashboard')).exists() ? T('pin-numeric-dashboard') : T('pin-values-dashboard');
  }

  it('pins events through a new stat, and takes it back when the user cancels', async () => {
    const { w, ctx, card } = await demo('/game/apps/app_starfall');
    const button = await numeric(w);
    const before = await stats(ctx);
    const create = vi.spyOn(ctx.analytics, 'createStat');
    await click(w, button);
    await until(() => has(w, 'card-drawer'));
    const made = create.mock.calls.length;
    await click(w, T('card-cancel'));
    expect(await stats(ctx)).toEqual(before);
    await click(w, button);
    await until(() => has(w, 'card-drawer'));
    await click(w, T('card-save'));
    const after = await stats(ctx);
    expect(after).toHaveLength(before.length + made);
    expect(after).toContain(card().series[0]!.metric.replace('stat:', ''));
    // A second card uses the same stat.
    await click(w, button);
    await until(() => has(w, 'card-drawer'));
    await click(w, T('card-cancel'));
    expect(await stats(ctx)).toEqual(after);
    // Opens the drawer three times: 2 s on an idle runner, close to the default 5 s on a busy one.
  }, 20_000);

  /** The events explorer of Starfall, ready to pin events that no stat reads yet. */
  async function events() {
    const m = await demo('/game/apps/app_starfall');
    const button = await numeric(m.w);
    return {
      ...m,
      before: await stats(m.ctx),
      made: vi.spyOn(m.ctx.analytics, 'createStat'),
      deleted: vi.spyOn(m.ctx.analytics, 'deleteStat'),
      pin: async () => {
        await click(m.w, button);
        await until(() => has(m.w, 'card-drawer'));
      },
      start: () => click(m.w, button),
      go: async (path: string) => {
        await m.router.push(path);
        await settle();
      },
    };
  }
  const ELSEWHERE = [
    ['another app', '/game/apps/app_demo'],
    ['the dashboard', '/game/dashboard'],
    ['another project', '/home/dashboard'],
  ] as const;

  it.each(ELSEWHERE)('closes the drawer on the way to %s and takes the stat back from its own app', async (_, path) => {
    const { w, ctx, before, made, deleted, pin, go } = await events();
    await pin();
    const stat = await made.mock.results[0]!.value;
    await go(path);
    expect(has(w, 'card-drawer')).toBe(false);
    expect(deleted.mock.calls).toEqual([['game', 'app_starfall', stat.id]]);
    expect(await stats(ctx)).toEqual(before);
    expect(w.text()).not.toContain('stays on');
  });

  /** Holds the answer of a call back until `answer`. */
  function held<A extends unknown[], R>(call: (...args: A) => Promise<R>) {
    let answer!: () => void;
    const gate = new Promise<void>((r) => (answer = r));
    return { answer, call: (...args: A) => gate.then(() => call(...args)) };
  }

  it.each(ELSEWHERE)('takes back a stat that was still being made on the way to %s', async (_, path) => {
    const { w, ctx, before, made, deleted, start, go } = await events();
    made.mockRestore();
    const slow = held(ctx.analytics.createStat);
    const create = vi.spyOn(ctx.analytics, 'createStat').mockImplementation(slow.call);
    await start();
    await go(path);
    slow.answer();
    const stat = await create.mock.results[0]!.value;
    await settle();
    expect(has(w, 'card-drawer')).toBe(false);
    expect(deleted.mock.calls).toEqual([['game', 'app_starfall', stat.id]]);
    expect(await stats(ctx)).toEqual(before);
  });

  it('keeps the stat when a save went unanswered, as a card may use it', async () => {
    const { w, ctx, before, deleted, pin } = await events();
    const save = vi.spyOn(ctx.board, 'createCard').mockRejectedValueOnce(new ApiError(0, 'board', 'offline'));
    await pin();
    await click(w, T('card-save'));
    // A later refusal says nothing about the first try.
    save.mockRejectedValueOnce(new ApiError(409, 'board', 'a board holds at most 24 cards', 'conflict'));
    await click(w, T('card-save'));
    await click(w, T('card-cancel'));
    expect(deleted).not.toHaveBeenCalled();
    expect(await stats(ctx)).toHaveLength(before.length + 1);
    expect(w.text()).toContain('stays on its app’s board');
  });

  it('keeps the stat of a card that is being saved while the user leaves', async () => {
    const { ctx, w, before, deleted, pin, go } = await events();
    const slow = held(ctx.board.createCard);
    const save = vi.spyOn(ctx.board, 'createCard').mockImplementation(slow.call);
    await pin();
    await click(w, T('card-save'));
    await go('/game/dashboard');
    expect(has(w, 'card-drawer')).toBe(false);
    slow.answer();
    const saved = await save.mock.results[0]!.value;
    await settle();
    expect(deleted).not.toHaveBeenCalled();
    const after = await stats(ctx);
    expect(after).toHaveLength(before.length + 1);
    expect(after).toContain(saved.series[0]!.metric.replace('stat:', ''));
  });

  it('takes the stat back when the server refused the card', async () => {
    const { w, ctx, before, pin } = await events();
    vi.spyOn(ctx.board, 'createCard').mockRejectedValueOnce(new ApiError(409, 'board', 'a board holds at most 24 cards', 'conflict'));
    await pin();
    await click(w, T('card-save'));
    await click(w, T('card-cancel'));
    expect(await stats(ctx)).toEqual(before);
  });
});
