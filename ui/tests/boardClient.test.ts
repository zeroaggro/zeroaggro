/** The project board's wire contract (docs/adr/0018-project-board.md): seven endpoints, their bodies and guards, and the demo's board under the same rules. */
import { describe, expect, it, vi } from 'vitest';
import { createBoardClient, toSeriesInput } from '../src/api/board';
import type { BoardSeriesInput, BoardSeriesSpec } from '../src/api/boardWire';
import { ApiError } from '../src/api/errors';
import { createFixtureApi } from '../src/api/fixture';
import { FIXTURE_NOW } from '../src/api/fixtures/clock';
import { adrError, json } from './adrFixtures';
import { noContent } from './authHarness';
import { cpu, FLEET, out, sessions, wireCard, wireData, wireFleet } from './boardHarness';
import { wireBoard } from './projectHarness';

const answer = (body: unknown, status = 200) => {
  const fetch = vi.fn(async (_url: string, _init?: RequestInit) => json(body, status));
  return { fetch, client: createBoardClient({ fetch }) };
};
const sent = (fetch: ReturnType<typeof answer>['fetch']) => {
  const [url, init] = fetch.mock.calls.at(-1)!;
  return { url, method: init?.method ?? 'GET', body: init?.body ? (JSON.parse(String(init.body)) as unknown) : undefined };
};
const spec = out(cpu({ label: 'CPU' })) as unknown as BoardSeriesSpec;

describe('board client', () => {
  it('reads the board as it is on the wire', async () => {
    const body = wireBoard({ cards: [FLEET, wireCard()], fleet_health: wireFleet(), later_field: 1 });
    const { client, fetch } = answer(body);
    expect(await client.getBoard('my/proj')).toEqual(body);
    expect(sent(fetch).url).toBe('/api/v1/projects/my%2Fproj/board');
  });

  it('asks for a card’s own window, a preset, or a part of time with a tier', async () => {
    const { client, fetch } = answer(wireData(wireCard()));
    await client.getCardData('home', 'c/1');
    expect(sent(fetch).url).toBe('/api/v1/projects/home/board/cards/c%2F1/data');
    await client.getCardData('home', 'c1', { range: '7d' });
    expect(sent(fetch).url).toBe('/api/v1/projects/home/board/cards/c1/data?range=7d');
    await client.getCardData('home', 'c1', { from: Date.UTC(2026, 11, 1), to: Date.UTC(2026, 11, 2), minTier: '1h' });
    expect(sent(fetch).url).toBe('/api/v1/projects/home/board/cards/c1/data?from=2026-12-01T00%3A00%3A00Z&to=2026-12-02T00%3A00%3A00Z&min_tier=1h');
  });

  it('never sends the server’s own fields of a series back', async () => {
    const { client, fetch } = answer(wireCard());
    const input = { title: 'CPU', kind: 'chart', layout: 'overlay', window: '24h', series: [spec] } as const;
    await client.createCard('home', { ...input, position: 2 });
    expect(sent(fetch)).toEqual({ url: '/api/v1/projects/home/board/cards', method: 'POST', body: { ...input, series: [cpu({ label: 'CPU' })], position: 2 } });
    await client.updateCard('home', 'c1', { series: [spec] });
    expect(sent(fetch)).toEqual({ url: '/api/v1/projects/home/board/cards/c1', method: 'PATCH', body: { series: [cpu({ label: 'CPU' })] } });
    await client.updateCard('home', 'c1', { title: 'New' });
    expect(sent(fetch).body).toEqual({ title: 'New' });
    expect(toSeriesInput(out(sessions({ label: '' }), 'sessions') as unknown as BoardSeriesSpec)).toEqual(sessions());
  });

  it('previews a preset or a part of time', async () => {
    const { client, fetch } = answer(wireData(wireCard()));
    await client.preview('home', { kind: 'chart', layout: 'stacked', series: [spec], window: { range: '30d' } });
    expect(sent(fetch)).toEqual({ url: '/api/v1/projects/home/board/preview', method: 'POST', body: { kind: 'chart', layout: 'stacked', series: [cpu({ label: 'CPU' })], range: '30d' } });
    await client.preview('home', { kind: 'kpi', series: [spec], window: { from: Date.UTC(2026, 11, 1), to: Date.UTC(2026, 11, 2), minTier: '1d' } });
    expect(sent(fetch).body).toEqual({ kind: 'kpi', series: [cpu({ label: 'CPU' })], from: '2026-12-01T00:00:00Z', to: '2026-12-02T00:00:00Z', min_tier: '1d' });
  });

  it('reorders with every ID and deletes without a body', async () => {
    const { client, fetch } = answer({ cards: [wireCard({ id: 'b' }), wireCard({ id: 'a', position: 1 })] });
    expect((await client.reorderCards('home', ['b', 'a'])).map((c) => c.id)).toEqual(['b', 'a']);
    expect(sent(fetch)).toEqual({ url: '/api/v1/projects/home/board/order', method: 'PUT', body: { card_ids: ['b', 'a'] } });
    const gone = vi.fn(async () => noContent());
    await expect(createBoardClient({ fetch: gone }).deleteCard('home', 'c1')).resolves.toBeUndefined();
    expect(gone).toHaveBeenCalledWith('/api/v1/projects/home/board/cards/c1', expect.objectContaining({ method: 'DELETE' }));
  });

  it('keeps the server’s code and field of a refusal', async () => {
    const { client } = answer(adrError('invalid_request', 'no such device', 'series[1].device_id'), 400);
    await expect(client.createCard('home', { title: 'x', kind: 'chart', layout: 'overlay', window: '24h', series: [] })).rejects.toMatchObject({ status: 400, code: 'invalid_request', field: 'series[1].device_id' });
  });

  it.each([
    ['an unknown kind', { cards: [wireCard({ kind: 'pie' })] }],
    ['an unknown window', { cards: [wireCard({ window: '6h' })] }],
    ['a series without `missing`', { cards: [{ ...wireCard(), series: [{ ...cpu(), unit: '' }] }] }],
    ['an unknown aggregation', { cards: [wireCard({ series: [out(cpu({ agg: 'mode' }))] as never })] }],
    ['no fleet health', { fleet_health: null }],
    ['a device in an unknown state', { fleet_health: wireFleet([{ id: 'x', name: 'x', kind: 'agent', status: 'odd', open_issues: 0, worst_severity: null }]) }],
    ['no cap', { max_cards: undefined }],
  ])('rejects a board with %s', async (_what, over) => {
    await expect(answer(wireBoard(over)).client.getBoard('home')).rejects.toBeInstanceOf(ApiError);
  });

  it('rejects values it can’t draw', async () => {
    for (const over of [{ bucket_sec: 0 }, { resolution: '2h' }, { layout_hint: 'pie' }, { series: [{ index: 0 }] }]) {
      await expect(answer(wireData(wireCard(), {}, over)).client.getCardData('home', 'c1')).rejects.toBeInstanceOf(ApiError);
    }
  });
});

describe('demo board', () => {
  const api = () => createFixtureApi().board;
  const input = (series: BoardSeriesInput[], over = {}) => ({ title: 'T', kind: 'chart' as const, layout: 'overlay' as const, window: '24h' as const, series, ...over });
  const eu1 = (metric: string): BoardSeriesInput => ({ source: 'device', device_id: 'eu-1', source_id: 'src_eu1_sys', metric, agg: 'avg' });

  it('previews per-core and RAM data and the ten busiest cores of the demo server', async () => {
    const board = api();
    const window = { range: '1h' as const };
    const chart = await board.preview('game', { kind: 'chart', series: [eu1('memory_used_bytes'), eu1('cpu_core_10_usage_percent')], window });
    expect(chart.series.map((s) => s.unit)).toEqual(['bytes', 'percent']);
    expect(chart.series.every((s) => s.summary.latest !== null && s.points.some((p) => p.value !== null))).toBe(true);
    const data = await board.preview('game', { kind: 'breakdown', series: [eu1('cpu_core_*_usage_percent')], window });
    const rows = data.series[0]!.breakdown!.rows;
    expect(rows).toHaveLength(10);
    expect(rows).toEqual([...rows].sort((a, b) => b.value - a.value));
  });

  it('starts with every kind of card, each with values', async () => {
    const board = api();
    const { cards, max_cards, fleet_health } = await board.getBoard('game');
    expect(new Set(cards.map((c) => c.kind))).toEqual(new Set(['fleet_health', 'chart', 'kpi', 'breakdown', 'distribution']));
    expect(max_cards).toBe(24);
    expect(fleet_health.total_devices).toBe(fleet_health.devices.length);
    expect(cards.some((c) => c.source_missing)).toBe(false);
    for (const c of cards.filter((x) => x.kind !== 'fleet_health')) {
      const d = await board.getCardData('game', c.id);
      expect(d.series.map((s) => s.label), c.title).toHaveLength(c.series.length);
      for (const s of d.series) {
        const filled = s.breakdown ? s.breakdown.rows.length : s.distribution ? s.distribution.count : s.points.filter((p) => p.value !== null).length;
        expect(filled, `${c.title}: ${s.label}`).toBeGreaterThan(0);
      }
      // One time axis for all of them.
      expect(new Set(d.series.filter((s) => s.points.length).map((s) => JSON.stringify(s.points.map((p) => p.ts)))).size).toBeLessThanOrEqual(1);
    }
  });

  it('answers a zoomed window in the finest buckets it keeps', async () => {
    const board = api();
    const chart = (await board.getBoard('game')).cards.find((c) => c.title === 'Server load vs. players')!;
    const day = await board.getCardData('game', chart.id, { range: '24h' });
    const hour = await board.getCardData('game', chart.id, { from: FIXTURE_NOW - 3_600_000, to: FIXTURE_NOW });
    expect(hour.bucket_sec).toBeLessThanOrEqual(day.bucket_sec);
    // Percentages, sessions: two units still share a plot.
    expect(day.layout_hint).toBe('overlay');
  });

  it('adds, changes, moves and deletes in memory', async () => {
    const board = api();
    const before = (await board.getBoard('game')).cards;
    const made = await board.createCard('game', { ...input([eu1('cpu_usage_percent')]), position: 1 });
    expect(made).toMatchObject({ position: 1, title: 'T', series: [{ unit: 'percent', missing: false }] });
    expect(await board.updateCard('game', made.id, { title: 'CPU now', window: '7d' })).toMatchObject({ title: 'CPU now', window: '7d', kind: 'chart' });
    const ids = (await board.getBoard('game')).cards.map((c) => c.id);
    expect(ids).toEqual([before[0]!.id, made.id, ...before.slice(1).map((c) => c.id)]);
    expect((await board.reorderCards('game', [...ids].reverse())).map((c) => c.id)).toEqual([...ids].reverse());
    await expect(board.reorderCards('game', ids.slice(1))).rejects.toMatchObject({ code: 'invalid_request', field: 'card_ids' });
    await board.deleteCard('game', made.id);
    await expect(board.deleteCard('game', made.id)).rejects.toMatchObject({ code: 'not_found' });
  });

  it('refuses what the cloud refuses', async () => {
    const board = api();
    const cpuSeries = eu1('cpu_usage_percent');
    await expect(board.createCard('game', input([cpuSeries, cpuSeries]))).rejects.toMatchObject({ field: 'series[1]' });
    await expect(board.createCard('game', input([{ ...cpuSeries, device_id: 'gone' }]))).rejects.toMatchObject({ field: 'series[0].device_id' });
    await expect(board.createCard('game', input([], { kind: 'kpi' }))).rejects.toMatchObject({ field: 'series' });
    await expect(board.createCard('game', input([cpuSeries], { title: ' ' }))).rejects.toMatchObject({ field: 'title' });
    const { cards } = await board.getBoard('game');
    for (let i = cards.length; i < 24; i++) await board.createCard('game', input([], { kind: 'fleet_health' }));
    await expect(board.createCard('game', input([], { kind: 'fleet_health' }))).rejects.toMatchObject({ status: 409, code: 'conflict' });
    await expect(board.getBoard('nope')).rejects.toBeInstanceOf(ApiError);
  });
});
