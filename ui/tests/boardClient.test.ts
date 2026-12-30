/** The project board's wire contract (docs/adr/0018-project-board.md): seven endpoints, their bodies and guards, and the demo's board under the same rules. */
import { describe, expect, it, vi } from 'vitest';
import { createBoardClient, toSeriesInput } from '../src/api/board';
import type { BoardSeriesInput, BoardSeriesSpec } from '../src/api/boardWire';
import { ApiError } from '../src/api/errors';
import { createFixtureApi } from '../src/api/fixture';
import { FIXTURE_NOW } from '../src/api/fixtures/clock';
import { MAX_CARD_TITLE } from '../src/domain/projectBoard';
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

  it('adds Fleet Health once and only adds the host chart on its first check-in', async () => {
    const { board, agents, demo } = createFixtureApi();
    const cards = async () => (await board.getBoard('game')).cards;
    const fleet = (await cards()).find((c) => c.kind === 'fleet_health')!;
    await board.deleteCard('game', fleet.id);
    const before = await cards();
    const relay = await agents.createAgent('game', { kind: 'relay', name: 'Relay', add_starter_card: true });
    demo!.simulateHeartbeat('game', relay.agent.id);
    const withFleet = await cards();
    expect(withFleet).toHaveLength(before.length + 1);
    expect(withFleet.at(-1)).toMatchObject({ kind: 'fleet_health', title: 'Fleet Health', series: [] });

    const { agent } = await agents.createAgent('game', { kind: 'agent', name: 'Host', add_starter_card: true });
    expect(await cards()).toEqual(withFleet);
    demo!.simulateHeartbeat('game', agent.id);
    const after = await cards();
    expect(after).toHaveLength(withFleet.length + 1);
    const chart = after.at(-1)!;
    const target = { source: 'device', device_id: agent.id, source_id: `${agent.id}/system`, agg: 'avg', missing: false };
    expect(chart).toMatchObject({
      title: 'Host · CPU & RAM', kind: 'chart', layout: 'overlay', window: '24h',
      series: [{ ...target, metric: 'cpu_usage_percent' }, { ...target, metric: 'memory_usage_percent' }],
    });
    await board.deleteCard('game', chart.id);
    await board.deleteCard('game', withFleet.at(-1)!.id);
    demo!.simulateHeartbeat('game', agent.id);
    expect(await cards()).toEqual(before);
  });

  it('keeps the Sessions suffix when clipping a long app name by code point', async () => {
    const { board, analytics } = createFixtureApi();
    const { app } = await analytics.createApp('home', { name: '🪐'.repeat(90), add_starter_card: true });
    const chart = (await board.getBoard('home')).cards.at(-1)!;
    const suffix = '… · Sessions';
    const target = { source: 'app', app_id: app.id, missing: false };
    expect(chart).toMatchObject({
      title: '🪐'.repeat(MAX_CARD_TITLE - suffix.length) + suffix, kind: 'chart', layout: 'overlay', window: '7d',
      series: [{ ...target, metric: 'session_count', agg: 'count' }, { ...target, metric: 'session_length_avg', agg: 'avg' }],
    });
  });

  it('leaves no space before the ellipsis of a clipped device name, like the cloud', async () => {
    const { board, agents, demo } = createFixtureApi();
    const { agent } = await agents.createAgent('home', { kind: 'agent', name: `srv${' '.repeat(70)}end`, add_starter_card: true });
    demo!.simulateHeartbeat('home', agent.id);
    expect((await board.getBoard('home')).cards.at(-1)!.title).toBe('srv… · CPU & RAM');
  });

  it('leaves the board alone without an explicit opt-in, even on first heartbeat', async () => {
    const { board, analytics, agents, demo } = createFixtureApi();
    const fleet = (await board.getBoard('home')).cards.find((c) => c.kind === 'fleet_health')!;
    await board.deleteCard('home', fleet.id);
    const before = await board.getBoard('home');
    const { agent } = await agents.createAgent('home', { kind: 'agent', name: 'Host' });
    demo!.simulateHeartbeat('home', agent.id);
    await analytics.createApp('home', { name: 'Game', add_starter_card: false });
    expect((await board.getBoard('home')).cards).toEqual(before.cards);
  });

  it('still creates devices and apps when the board is full and never retries a skipped chart', async () => {
    const { board, analytics, agents, demo } = createFixtureApi();
    const { cards, max_cards } = await board.getBoard('game');
    await board.deleteCard('game', cards.find((c) => c.kind === 'fleet_health')!.id);
    for (let i = cards.length - 1; i < max_cards; i++) await board.createCard('game', input([eu1('cpu_usage_percent')]));
    const full = await board.getBoard('game');
    const { agent } = await agents.createAgent('game', { kind: 'agent', name: 'Host', add_starter_card: true });
    const { app } = await analytics.createApp('game', { name: 'Game', add_starter_card: true });
    expect(app.name).toBe('Game');
    demo!.simulateHeartbeat('game', agent.id);
    expect((await board.getBoard('game')).cards).toEqual(full.cards);
    await board.deleteCard('game', full.cards.at(-1)!.id);
    demo!.simulateHeartbeat('game', agent.id);
    expect((await board.getBoard('game')).cards).toEqual(full.cards.slice(0, -1));
  });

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
