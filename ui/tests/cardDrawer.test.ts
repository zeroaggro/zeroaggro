/** Add and Edit dashboard card (#278): the form, its live preview, what is sent and what the server refuses. */
import type { VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { adrError, json } from './adrFixtures';
import { unmountAll } from './authHarness';
import { BOARD, boardCloud, cpu, FLEET, out, ram, sessions, until, wireCard, wireData, wireNodes, type WireCard } from './boardHarness';
import { resetSingletons, settle } from './helpers';
import { deferred, mountLifecycle } from './projectHarness';

const T = (id: string) => `[data-testid="${id}"]`;
const PREVIEW = `${BOARD}/preview`;
const has = (w: VueWrapper, id: string) => w.find(T(id)).exists();
const text = (w: VueWrapper, id: string) => w.find(T(id)).text().replace(/\s+/g, ' ');
async function click(w: VueWrapper, sel: string) {
  await w.find(sel).trigger('click');
  await settle();
}
const rows = (w: VueWrapper) => w.findAll(T('series-row'));
async function pick(w: VueWrapper, row: number, field: string, value: string) {
  await rows(w)[row]!.find(T(`series-${field}`)).setValue(value);
  await settle();
}
const options = (w: VueWrapper, row: number, field: string) => rows(w)[row]!.findAll(`${T(`series-${field}`)} option`).map((o) => o.text());
const value = (w: VueWrapper, row: number, field: string) => (rows(w)[row]!.find(T(`series-${field}`)).element as HTMLSelectElement).value;

type Options = NonNullable<Parameters<typeof boardCloud>[0]>;
async function open(opts: Options = {}, edit?: WireCard) {
  const server = boardCloud({ ...opts, cards: opts.cards ?? [edit ?? FLEET] });
  const { wrapper: w } = await mountLifecycle(server, '/home/dashboard');
  await click(w, edit ? `[data-card="${edit.id}"] ${T('card-edit')}` : T('add-card'));
  const previews = () => server.sent('POST', PREVIEW) as { kind: string; series: Record<string, unknown>[]; range?: string; from?: string }[];
  return { server, w, previews };
}

beforeEach(resetSingletons);
afterEach(unmountAll);

describe('adding a card', () => {
  it('starts with the app’s sessions, previews them and adds the card', async () => {
    const { w, server, previews } = await open();
    expect(w.find(T('kind-chart')).attributes('aria-checked')).toBe('true');
    expect(rows(w)).toHaveLength(1);
    await until(() => previews().length === 1);
    expect(previews()[0]).toEqual({ kind: 'chart', series: [sessions()], range: '30d' });
    await click(w, T('add-series'));
    await pick(w, 1, 'source', 'device');
    await pick(w, 1, 'entity', 'nas-01');
    await pick(w, 1, 'metric', 'nas-01/host|memory_usage_percent');
    await pick(w, 1, 'agg', 'max');
    await pick(w, 1, 'label', 'Peak RAM');
    await click(w, T('layout-overlay'));
    await click(w, T('window-7d'));
    await w.find(T('card-title')).setValue('  Load vs. players ');
    await click(w, T('card-save'));
    expect(server.sent('POST', `${BOARD}/cards`)).toEqual([
      { title: 'Load vs. players', kind: 'chart', layout: 'overlay', window: '7d', series: [sessions(), ram({ agg: 'max', label: 'Peak RAM' })] },
    ]);
    expect(has(w, 'card-drawer')).toBe(false);
    expect(text(w, 'an-toast')).toContain('Card added to the dashboard.');
    expect(w.findAll(T('board-card'))).toHaveLength(2);
  });

  it('asks for a preview once the form settles, and only the latest answer counts', async () => {
    const { w, server, previews } = await open();
    await until(() => previews().length === 1);
    const slow = deferred();
    const labelled = (label: string) => json(wireData(wireCard({ series: [out(sessions({ label }), 'sessions')] }), { range: '7d' }));
    server.board.data = ({ body }) => (body.range === '7d' ? slow.promise.then(() => labelled('Old')) : labelled('New'));
    await click(w, T('window-7d'));
    await until(() => previews().length === 2);
    // Three quick changes are one request.
    await click(w, T('window-90d'));
    await click(w, T('window-1h'));
    await click(w, T('window-24h'));
    await until(() => previews().length === 3);
    expect(previews()[2]!.range).toBe('24h');
    await until(() => w.find(T('card-preview')).text().includes('New'));
    slow.resolve(json({}));
    await settle();
    expect(w.find(T('card-preview')).text()).not.toContain('Old');
  });

  it('offers each kind only what fits it', async () => {
    const { w, previews } = await open();
    await click(w, T('kind-distribution'));
    expect(options(w, 0, 'metric')).toEqual(['Session length', expect.stringContaining('Points Earned')]);
    expect(options(w, 0, 'agg')).not.toContain('Count');
    expect(options(w, 0, 'agg')).not.toContain('Per minute');
    expect(has(w, 'add-series')).toBe(false);
    expect(has(w, 'layout-overlay')).toBe(false);
    await click(w, T('kind-breakdown'));
    expect(options(w, 0, 'metric')).toEqual(['Sessions by version']);
    await pick(w, 0, 'source', 'device');
    // PVE reports no disk.
    expect(options(w, 0, 'entity')).toEqual(['NAS']);
    expect(value(w, 0, 'metric')).toBe('nas-01/host|disk_*_usage_percent');
    expect(value(w, 0, 'agg')).toBe('latest');
    await until(() => previews().some((p) => p.kind === 'breakdown' && p.series[0]!.metric === 'disk_*_usage_percent'));
    await until(() => has(w, 'breakdown-rows'));
    await click(w, T('kind-fleet_health'));
    const n = previews().length;
    expect(rows(w)).toHaveLength(0);
    expect(w.find(`${T('card-preview')} ${T('fleet-face')}`).exists()).toBe(true);
    await new Promise((r) => setTimeout(r, 300));
    expect(previews()).toHaveLength(n);
  });

  it('takes four series and stacks three units by itself', async () => {
    const { w } = await open();
    await pick(w, 0, 'metric', 'session_length_avg');
    await click(w, T('add-series'));
    await pick(w, 1, 'metric', 'live_sessions');
    await click(w, T('layout-overlay'));
    expect(w.find(T('layout-overlay')).attributes('aria-checked')).toBe('true');
    expect(rows(w).map((r) => r.find(T('series-axis')).text())).toEqual([expect.stringContaining('Left axis'), expect.stringContaining('Right axis')]);
    await click(w, T('add-series'));
    await pick(w, 2, 'source', 'device');
    expect(w.find(T('layout-stacked')).attributes('aria-checked')).toBe('true');
    expect(w.find(T('layout-overlay')).attributes('disabled')).toBeDefined();
    expect(text(w, 'layout-hint')).toContain('3 units');
    await click(w, T('add-series'));
    expect(rows(w)).toHaveLength(4);
    expect(w.find(T('add-series')).attributes('disabled')).toBeDefined();
    expect(text(w, 'series-count')).toContain('4 of 4');
    await rows(w)[3]!.find(T('series-remove')).trigger('click');
    expect(rows(w)).toHaveLength(3);
  });

  it('locks the windows the plan doesn’t keep for devices, and only for them', async () => {
    const { w } = await open({ allowed: ['1h', '6h', '24h', '7d'] });
    expect(w.find(T('window-30d')).attributes('disabled')).toBeUndefined();
    expect(w.find(T('window-30d')).attributes('aria-checked')).toBe('true');
    await pick(w, 0, 'source', 'device');
    expect(w.find(T('window-30d')).attributes('disabled')).toBeDefined();
    expect(w.find(T('window-7d')).attributes('aria-checked')).toBe('true');
    expect(text(w, 'window-hint')).toContain('Your plan keeps device history for 7d.');
  });

  it('leaves apps out where the cloud has no analytics', async () => {
    const { w } = await open({ analytics: false });
    expect(options(w, 0, 'source')).toEqual(['Device']);
    expect(value(w, 0, 'metric')).toBe('nas-01/host|cpu_usage_percent');
  });

  it('offers only Fleet Health while nothing reports', async () => {
    const { w } = await open({ nodes: wireNodes().map((n) => ({ ...n, latest: [] })), analytics: false });
    expect(w.find(T('kind-fleet_health')).attributes('aria-checked')).toBe('true');
    for (const k of ['chart', 'kpi', 'breakdown', 'distribution']) expect(w.find(T(`kind-${k}`)).attributes('disabled'), k).toBeDefined();
  });

  it('marks the field a preview or the save was refused for', async () => {
    const { w, server } = await open();
    server.board.data = () => json(adrError('invalid_request', 'metric is not one of this app', 'series[0].metric'), 400);
    await pick(w, 0, 'metric', 'live_sessions');
    await until(() => has(w, 'series-problem'));
    expect(text(w, 'series-problem')).toBe('Metric is not one of this app.');
    expect(rows(w)[0]!.find(T('series-metric')).classes()).toContain('err');
    server.board.data = null;
    await pick(w, 0, 'metric', 'session_count');
    expect(has(w, 'series-problem')).toBe(false);
    server.board.refuse = json(adrError('invalid_request', 'title must be unique', 'title'), 400);
    await click(w, T('card-save'));
    expect(text(w, 'title-problem')).toBe('Title must be unique.');
    server.board.refuse = json(adrError('plan_limit_exceeded', 'no'), 403);
    await click(w, T('card-save'));
    expect(text(w, 'window-problem')).toContain('Pick a shorter window');
  });

  it.each([
    ['email_unverified', 403, 'Confirm your email address first, then try again.'],
    ['conflict', 409, 'A board holds at most 24 cards.'],
  ])('keeps the form when the server answers %s', async (code, status, says) => {
    const { w, server } = await open();
    await w.find(T('card-title')).setValue('Mine');
    server.board.refuse = json(adrError(code, 'a board holds at most 24 cards'), status);
    await click(w, T('card-save'));
    expect(text(w, 'card-problem')).toBe(says);
    expect((w.find(T('card-title')).element as HTMLInputElement).value).toBe('Mine');
  });

  it('sends one request for two clicks', async () => {
    const { w, server } = await open();
    const slow = deferred();
    server.state.override[`POST ${BOARD}/cards`] = () => slow.promise;
    await click(w, T('card-save'));
    await click(w, T('card-save'));
    expect(server.sent('POST', `${BOARD}/cards`)).toHaveLength(1);
    slow.resolve(json({ ...wireCard({ id: 'n1', series: [out(sessions(), 'sessions')] }), position: 1 }, 201));
    await settle();
    expect(has(w, 'card-drawer')).toBe(false);
  });

  it('moves the focus in, closes on Escape and gives it back', async () => {
    const server = boardCloud({ cards: [FLEET] });
    const { wrapper: w } = await mountLifecycle(server, '/home/dashboard');
    const add = w.find(T('add-card')).element as HTMLElement;
    add.focus();
    await click(w, T('add-card'));
    const drawer = w.find(T('card-drawer')).element;
    expect(drawer.getAttribute('aria-modal')).toBe('true');
    expect(drawer.contains(document.activeElement)).toBe(true);
    document.activeElement!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    await settle();
    expect(has(w, 'card-drawer')).toBe(false);
    expect(document.activeElement).toBe(add);
  });
});

describe('editing a card', () => {
  it('sends only what changed, and nothing when nothing did', async () => {
    const saved = wireCard({ series: [out(cpu({ label: 'CPU' }))] });
    const { w, server } = await open({}, saved);
    expect(text(w, 'card-drawer')).toContain('Edit dashboard card');
    expect(value(w, 0, 'entity')).toBe('nas-01');
    await click(w, T('card-save'));
    expect(server.sent('PATCH', `${BOARD}/cards/c1`)).toEqual([]);
    await click(w, `[data-card="c1"] ${T('card-edit')}`);
    await w.find(T('card-title')).setValue('Load');
    await click(w, T('card-save'));
    expect(server.sent('PATCH', `${BOARD}/cards/c1`)).toEqual([{ title: 'Load' }]);
    expect(w.find('[data-card="c1"]').text()).toContain('Load');
  });

  const broken = () => wireCard({ series: [out(cpu({ label: 'CPU' })), out(ram({ device_id: 'x', source_id: 'x/host' }), 'percent', true)], source_missing: true });

  it('keeps a gone series, marked, until it is replaced', async () => {
    const { w, server, previews } = await open({}, broken());
    expect(rows(w)).toHaveLength(2);
    expect(rows(w)[0]!.find(T('series-missing')).exists()).toBe(false);
    expect(rows(w)[1]!.find(T('series-missing')).text()).toBe('Missing source — replace or remove');
    expect(rows(w)[1]!.text()).toContain('Deleted device');
    await until(() => previews().length > 0);
    expect(Object.keys(previews()[0]!.series[1]!)).not.toContain('missing');
    // A rename alone doesn't touch it.
    await w.find(T('card-title')).setValue('Renamed');
    await pick(w, 1, 'entity', 'nas-01');
    expect(rows(w)[1]!.find(T('series-missing')).exists()).toBe(false);
    await click(w, T('card-save'));
    expect(server.sent('PATCH', `${BOARD}/cards/c1`)).toEqual([{ title: 'Renamed', series: [cpu({ label: 'CPU' }), ram()] }]);
    expect(has(w, 'card-source-missing')).toBe(false);
  });

  it('can drop the gone series, or be renamed with it', async () => {
    const { w, server } = await open({}, broken());
    await w.find(T('card-title')).setValue('Renamed');
    await click(w, T('card-save'));
    await click(w, `[data-card="c1"] ${T('card-edit')}`);
    await rows(w)[1]!.find(T('series-remove')).trigger('click');
    await click(w, T('card-save'));
    expect(server.sent('PATCH', `${BOARD}/cards/c1`)).toEqual([{ title: 'Renamed' }, { series: [cpu({ label: 'CPU' })] }]);
  });

  it('takes the layout from the preview’s own switch', async () => {
    const { w, server } = await open({}, wireCard({ series: [out(cpu()), out(ram())] }));
    await until(() => w.find(`${T('card-preview')} ${T('zoom-layout')}`).exists());
    await w.findAll(`${T('card-preview')} ${T('zoom-layout')} button`).find((b) => b.text() === 'Stacked')!.trigger('click');
    await click(w, T('card-save'));
    expect(server.sent('PATCH', `${BOARD}/cards/c1`)).toEqual([{ layout: 'stacked' }]);
  });

  it('says when someone else removed the card meanwhile, and reloads the board', async () => {
    const { w, server } = await open({}, wireCard());
    server.board.cards = [];
    await w.find(T('card-title')).setValue('Late');
    await click(w, T('card-save'));
    expect(text(w, 'card-problem')).toContain('This card no longer exists');
    await vi.waitFor(() => expect(w.findAll(T('board-card')).filter((c) => c.attributes('data-card') === 'c1')).toHaveLength(0));
  });
});
