/**
 * The custom board without a DOM (issue #258): numbers and labels of a card, the drawer's draft
 * and validation, the wire parsers, the client's requests, and the demo's in-memory board.
 */
import { describe, expect, it } from 'vitest';
import { createAnalyticsClient, type AnalyticsStatInput } from '../src/api/analytics';
import {
  parseAnalyticsBoard,
  parseAnalyticsLive,
  parseAnalyticsPropBreakdown,
  parseAnalyticsStat,
  parseAnalyticsStatList,
  type AnalyticsPropKey,
  type AnalyticsStat,
} from '../src/api/analyticsWire';
import { ApiError, type ApiErrorCode } from '../src/api/errors';
import { createFixtureApi } from '../src/api/fixture';
import { FIXTURE_NOW } from '../src/api/fixtures/clock';
import type { FetchLike } from '../src/api/http';
import {
  barHeights,
  boardKinds,
  breakdownBars,
  counterHero,
  describeStatError,
  distFigures,
  draftInput,
  draftOf,
  fitDraft,
  formatStatNumber,
  fromStatFilters,
  movedIds,
  newDraft,
  orderedEntries,
  peakNote,
  pinSeed,
  sameSource,
  scopeLabel,
  sourceLabel,
  sparkStart,
  statInputProblem,
  statPatch,
  suggestTitle,
  unfilteredNote,
  type BoardScope,
} from '../src/domain/analyticsBoard';
import { encodeFacets, lastDaysWindow, type AnalyticsQuery, type PropFilter } from '../src/domain/analyticsQuery';
import { json } from './adrFixtures';
import { wireBoard, wireCounter, wireLive, wireStat } from './analyticsHarness';

const NOW = Date.parse('2026-12-13T12:30:00Z');
const ALL: BoardScope = { rangeLabel: 'Last 7 days', version: null, os: null };
const str = (key: string, value: string): PropFilter => ({ key, kind: 'string', value });
const stored = (key: string) => ({ key, kind: 'string' as const, value: 'v' });
const propKey = (k: string, kind: 'strings' | 'numbers' | 'bools'): AnalyticsPropKey => ({ key: k, events: 9, strings: 0, numbers: 0, bools: 0, [kind]: 9 });
const input = (over: Partial<AnalyticsStatInput> = {}): AnalyticsStatInput => ({
  title: 'Points',
  processor: 'sum',
  event_name: 'run.summary',
  prop_key: 'points',
  group_by: '',
  filters: [],
  unit: '',
  format: 'compact',
  hero: 'all_time',
  ...over,
});

describe('card numbers', () => {
  it('formats each number format', () => {
    expect(formatStatNumber(999_999, 'compact')).toBe('999,999');
    expect(formatStatNumber(1_234_567, 'compact')).toBe('1.23M');
    expect(formatStatNumber(1_234_567, 'compact', 'hero')).toBe('1,234,567');
    expect(formatStatNumber(45_600_000, 'compact', 'hero')).toBe('45.6M');
    expect(formatStatNumber(1_234_567, 'number')).toBe('1,234,567');
    expect(formatStatNumber(0.256, 'percent')).toBe('25.6%');
    expect(formatStatNumber(350, 'duration_ms')).toBe('350 ms');
    expect(formatStatNumber(1500, 'duration_ms')).toBe('1.5 s');
    expect(formatStatNumber(185_000, 'duration_ms')).toBe('3m 05s');
  });

  it('never shows a small rate as zero', () => {
    expect(formatStatNumber(0.004, 'compact', 'rate')).toBe('<0.01');
    expect(formatStatNumber(0, 'compact', 'rate')).toBe('0');
    expect(formatStatNumber(4.2, 'number', 'rate')).toBe('4.2');
  });

  it('picks the hero and says what it covers', () => {
    const c = { today: 5, rate_per_min: 1.5, this_year: 70, all_time: 90, range_total: 30, daily_7d: [] };
    const hero = (h: AnalyticsStat['hero'], scope = ALL) => counterHero({ hero: h, format: 'number', unit: 'pts' }, c, scope, 2026);
    expect(hero('all_time')).toEqual({ value: '90', suffix: 'pts', sub: 'All-time total' });
    expect(hero('today').value).toBe('5');
    expect(hero('rate_min')).toMatchObject({ value: '1.5', suffix: 'pts /min' });
    expect(hero('this_year').sub).toContain('2026');
    expect(hero('range')).toMatchObject({ value: '30', sub: 'Last 7 days' });
    // Saved totals ignore the filter, and say so; the others follow it.
    const filtered = { ...ALL, version: '0.4.2' };
    expect(hero('all_time', filtered).sub).toContain('all versions');
    expect(hero('this_year', filtered).sub).toContain('all versions');
    expect(hero('today', filtered).sub).not.toContain('all versions');
  });

  it('names the filter and what ignores it', () => {
    expect(unfilteredNote(ALL)).toBeNull();
    expect(unfilteredNote({ ...ALL, version: '1.0' })).toBe('all versions');
    expect(unfilteredNote({ ...ALL, os: 'linux' })).toBe('all OS');
    expect(unfilteredNote({ ...ALL, version: '1.0', os: 'linux' })).toBe('all versions & OS');
    expect(scopeLabel({ ...ALL, version: '1.0', os: 'linux' })).toBe('1.0 · linux');
  });

  it('scales bars from zero and keeps negative days flat', () => {
    expect(barHeights([0, 5, 10])).toEqual([0, 50, 100]);
    expect(barHeights([-5, 10])).toEqual([0, 100]);
    expect(barHeights([0, 0])).toEqual([0, 0]);
  });

  it('dates the 24h peak', () => {
    const spark = Array.from({ length: 24 }, (_, i) => (i === 20 ? 9 : 1));
    const live = { active_sessions: 2, peak_24h: 9, active_runs: null, spark_24h: spark };
    expect(peakNote(live, NOW)).toBe('at 09:00 UTC');
    expect(peakNote({ ...live, active_sessions: 9 }, NOW)).toBe('right now');
    expect(sparkStart(live, NOW)).toBe('13:00');
  });

  it('folds a breakdown into the top values and Other', () => {
    const row = (value: string, n: number) => ({ value, kind: 'string' as const, value_total: n, events: n });
    const b = {
      total: 100,
      mode: 'count' as const,
      rows: [row('a', 40), row('b', 20), row('c', 10), row('d', 10), row('', 5), row('f', 5)],
      other_total: 10,
      other_events: 10,
    };
    const bars = breakdownBars(b, 'compact');
    expect(bars.map((r) => [r.label, r.value, r.share])).toEqual([
      ['a', '40', '40%'],
      ['b', '20', '20%'],
      ['c', '10', '10%'],
      ['d', '10', '10%'],
      ['(empty)', '5', '5%'],
      ['Other', '15', '15%'],
    ]);
    expect(bars[0]!.width).toBe(100);
    expect(bars.at(-1)!.other).toBe(true);
    expect(breakdownBars({ ...b, rows: [row('a', 40)], other_total: 0, other_events: 0 }, 'compact')).toHaveLength(1);
  });

  it('lists all six distribution figures', () => {
    const d = { count: 1200, sum: 9, min: 1000, max: 90_000, avg: 2000, p50: 1500, p90: 60_000 };
    expect(distFigures(d, 'duration_ms').map((f) => f.label)).toEqual(['avg', 'p50', 'p90', 'min', 'max', 'n']);
    expect(distFigures(d, 'duration_ms').map((f) => f.value)).toEqual(['2.0 s', '1.5 s', '1m 00s', '1.0 s', '1m 30s', '1,200']);
  });

  it('describes sources and the board', () => {
    expect(sourceLabel(input())).toBe('sum · run.summary.points');
    expect(sourceLabel(input({ processor: 'count' }))).toBe('count · run.summary');
    expect(sourceLabel(input({ processor: 'breakdown', group_by: 'mode' }))).toBe('breakdown · SUM(points) by mode');
    expect(sourceLabel(input({ processor: 'breakdown', group_by: 'mode', prop_key: '' }))).toBe('breakdown · COUNT by mode');
    expect(sourceLabel(input({ processor: 'live_sessions' }))).toBe('live · session.heartbeat');
    expect(boardKinds([{ processor: 'live_sessions' }, { processor: 'sum' }])).toBe('live + all-time totals');
    expect(boardKinds([{ processor: 'stats' }])).toBe('range stats');
  });
});

describe('order', () => {
  it('moves one place and stops at the ends', () => {
    expect(movedIds(['a', 'b', 'c'], 'b', -1)).toEqual(['b', 'a', 'c']);
    expect(movedIds(['a', 'b', 'c'], 'b', 1)).toEqual(['a', 'c', 'b']);
    expect(movedIds(['a', 'b'], 'a', -1)).toEqual(['a', 'b']);
    expect(movedIds(['a', 'b'], 'x', 1)).toEqual(['a', 'b']);
  });

  it('keeps entries the order does not name at the end', () => {
    const e = (id: string) => ({ stat: parseAnalyticsStat(wireStat({ id }))! });
    expect(orderedEntries([e('a'), e('b'), e('c')], ['c', 'a']).map((x) => x.stat.id)).toEqual(['c', 'a', 'b']);
  });
});

describe('the drawer’s draft', () => {
  it('sums a pinned number and groups by a pinned text, with the filters', () => {
    const filters = [str('mode', 'ranked'), str('item', 'sword')];
    expect(pinSeed('shop.buy', 'price', 'number', filters)).toEqual({ processor: 'sum', eventName: 'shop.buy', propKey: 'price', filters, skippedFilters: 0 });
    // The grouped key's own filter would leave one bar.
    expect(pinSeed('shop.buy', 'item', 'string', filters)).toEqual({ processor: 'breakdown', eventName: 'shop.buy', groupBy: 'item', filters: [filters[0]], skippedFilters: 0 });
  });

  it('takes at most four filters of a pin and counts the rest', () => {
    const seed = pinSeed('ev', 'n', 'number', ['a', 'b', 'c', 'd', 'e', 'f'].map((k) => str(k, 'x')));
    expect(seed.filters).toHaveLength(4);
    expect(seed.skippedFilters).toBe(2);
  });

  it('suggests a title from the source', () => {
    const d = newDraft({ processor: 'sum', eventName: 'run.summary', propKey: 'points_earned' });
    expect(suggestTitle(d)).toBe('Points Earned');
    expect(suggestTitle({ ...d, processor: 'count', filters: [str('outcome', 'pass')] })).toBe('Run Summary · Pass');
    expect(suggestTitle({ ...d, processor: 'count' })).toBe('Run Summary Count');
    expect(suggestTitle({ ...d, processor: 'breakdown', groupBy: 'mode' })).toBe('Points Earned by Mode');
    expect(suggestTitle({ ...d, processor: 'live_sessions' })).toBe('Live Online');
    expect([...suggestTitle({ ...d, processor: 'count', filters: [str('a', 'x'.repeat(200))] })]).toHaveLength(80);
  });

  it('sends only the fields the post-processor takes', () => {
    const d = { ...newDraft({ processor: 'sum', eventName: 'e', propKey: 'n', groupBy: 'g', filters: [str('k', 'v')] }), title: '  Mine ', unit: ' pts ' };
    expect(draftInput(d)).toEqual(input({ title: 'Mine', event_name: 'e', prop_key: 'n', filters: [stored('k')], unit: 'pts' }));
    expect(draftInput({ ...d, processor: 'count' })).toMatchObject({ prop_key: '', group_by: '', hero: 'all_time' });
    expect(draftInput({ ...d, processor: 'stats' })).toMatchObject({ prop_key: 'n', group_by: '', hero: '' });
    expect(draftInput({ ...d, processor: 'breakdown' })).toMatchObject({ prop_key: 'n', group_by: 'g', hero: '' });
    expect(draftInput({ ...d, processor: 'live_sessions' })).toMatchObject({ event_name: '', prop_key: '', group_by: '', filters: [], hero: '' });
  });

  it('starts milliseconds as a duration', () => {
    expect(newDraft({ processor: 'stats', propKey: 'duration_ms' }).format).toBe('duration_ms');
    expect(newDraft({ processor: 'stats', propKey: 'points' }).format).toBe('compact');
  });

  it('patches only the display fields that changed', () => {
    const stat = parseAnalyticsStat(wireStat())!;
    const same = draftInput(draftOf(stat));
    expect(statPatch(stat, same)).toEqual({});
    expect(statPatch(stat, { ...same, title: 'New', hero: 'today' })).toEqual({ title: 'New', hero: 'today' });
    expect(statPatch(stat, { ...same, event_name: 'other' })).toEqual({});
  });

  it('refuses what the cloud refuses', () => {
    const field = (over: Partial<AnalyticsStatInput>) => statInputProblem(input(over))?.field ?? null;
    expect(field({})).toBeNull();
    expect(field({ title: '  ' })).toBe('title');
    expect(field({ title: 'ü'.repeat(80) })).toBeNull();
    expect(field({ title: 'ü'.repeat(81) })).toBe('title');
    expect(field({ title: 'a\u0007b' })).toBe('title');
    expect(field({ unit: 'x'.repeat(17) })).toBe('unit');
    expect(field({ event_name: '' })).toBe('event_name');
    expect(field({ prop_key: '' })).toBe('prop_key');
    expect(field({ processor: 'stats', prop_key: '', hero: '' })).toBe('prop_key');
    expect(field({ processor: 'count', prop_key: '' })).toBeNull();
    expect(field({ processor: 'breakdown', group_by: '', hero: '' })).toBe('group_by');
    expect(field({ processor: 'breakdown', group_by: 'mode', prop_key: '', hero: '' })).toBeNull();
    expect(field({ processor: 'live_sessions', event_name: '', prop_key: '', hero: '' })).toBeNull();
    expect(field({ filters: ['a', 'b', 'c', 'd'].map(stored) })).toBeNull();
    expect(field({ filters: ['a', 'b', 'c', 'd', 'e'].map(stored) })).toBe('filters');
    expect(field({ filters: [stored('a'), stored('a')] })).toBe('filters');
    expect(field({ filters: [{ key: 'a', kind: 'number', value: 'abc' }] })).toBe('filters');
  });

  it('replaces what the picked event does not carry', () => {
    const keys = [propKey('level', 'numbers'), propKey('mode', 'strings'), propKey('won', 'bools')];
    const d = newDraft({ processor: 'sum', eventName: 'e', propKey: 'gone', groupBy: 'gone', filters: [str('gone', 'x'), str('mode', 'a')] });
    expect(fitDraft(d, keys)).toMatchObject({ propKey: 'level', groupBy: 'gone', filters: [str('mode', 'a')] });
    // A breakdown may count, so a missing number falls back to counting.
    expect(fitDraft({ ...d, processor: 'breakdown' }, keys)).toMatchObject({ propKey: '', groupBy: 'mode' });
    expect(fitDraft({ ...d, processor: 'breakdown', groupBy: 'won' }, keys).groupBy).toBe('won');
  });

  it('recognises a stat that reads the same', () => {
    const a = input({ filters: [stored('a'), stored('b')] });
    expect(sameSource(a, input({ title: 'Other', hero: 'today', filters: [stored('b'), stored('a')] }))).toBe(true);
    expect(sameSource(input(), input({ filters: [stored('a')] }))).toBe(false);
  });

  it('reads stored filters back as typed filters', () => {
    expect(
      fromStatFilters([
        { key: 'n', kind: 'number', value: '1.5' },
        { key: 'b', kind: 'bool', value: 'true' },
        { key: 'x', kind: 'number', value: 'no' },
      ]),
    ).toEqual([
      { key: 'n', kind: 'number', value: 1.5 },
      { key: 'b', kind: 'bool', value: true },
    ]);
  });
});

describe('what went wrong', () => {
  const err = (status: number, code: ApiErrorCode) => new ApiError(status, '/x', 'an app can have at most 24 stats', code);

  it('explains the cloud’s answers', () => {
    expect(describeStatError(err(409, 'conflict'), 'create')).toBe('An app can have at most 24 stats.');
    expect(describeStatError(err(403, 'forbidden'), 'delete')).toContain('owners and editors');
    expect(describeStatError(err(404, 'not_found'), 'update')).toContain('This stat no longer exists');
    expect(describeStatError(err(404, 'not_found'), 'create')).toContain('This app no longer exists');
    expect(describeStatError(err(400, 'invalid_request'), 'reorder')).toContain('new order wasn’t saved');
    expect(describeStatError(err(503, 'unavailable'), 'create')).toContain('unclear');
    expect(describeStatError(new Error('x'), 'create')).toContain('Something went wrong');
  });
});

/* ───────── Wire ───────── */

describe('board wire parsers', () => {
  it('reads a board; null lists and results are empty', () => {
    const b = parseAnalyticsBoard(wireBoard([{ stat: wireStat({ filters: null }), counter: wireCounter(), live: null }]))!;
    expect(b.cap).toBe(24);
    expect(b.stats[0]).toMatchObject({ stat: { filters: [] }, counter: { all_time: 1_234_567 }, live: null, breakdown: null });
    expect(parseAnalyticsBoard({ ...wireBoard([]), stats: null })!.stats).toEqual([]);
  });

  it('refuses malformed boards', () => {
    const one = (over: object) => parseAnalyticsBoard(wireBoard([{ stat: wireStat(), counter: wireCounter(), ...over }]));
    expect(one({})).toBeDefined();
    expect(one({ counter: wireCounter({ all_time: '7' }) })).toBeUndefined();
    expect(one({ counter: wireCounter({ rate_per_min: Number.NaN }) })).toBeUndefined();
    expect(one({ stat: wireStat({ processor: 'median' }) })).toBeUndefined();
    expect(one({ stat: wireStat({ hero: 'week' }) })).toBeUndefined();
    expect(one({ stat: wireStat({ format: 'hex' }) })).toBeUndefined();
    const rows = [{ value: 'a', kind: 'number', value_total: 1, events: 1 }];
    expect(one({ breakdown: { total: 1, mode: 'sum', rows, other_total: 0, other_events: 0 } })).toBeUndefined();
    expect(parseAnalyticsBoard({ ...wireBoard([]), cap: undefined })).toBeUndefined();
    expect(parseAnalyticsBoard(null)).toBeUndefined();
  });

  it('reads the live card, with and without active runs', () => {
    expect(parseAnalyticsLive(wireLive())!.live.active_runs).toBe(3);
    expect(parseAnalyticsLive(wireLive({ active_runs: null }))!.live.active_runs).toBeNull();
    expect(parseAnalyticsLive(wireLive({ spark_24h: null }))).toBeUndefined();
    expect(parseAnalyticsLive(wireLive({ active_sessions: -1 }))).toBeUndefined();
  });

  it('reads one stat and a list of stats', () => {
    expect(parseAnalyticsStat(wireStat())!.title).toBe('Points Earned');
    expect(parseAnalyticsStat(wireStat({ id: '' }))).toBeUndefined();
    expect(parseAnalyticsStatList({ stats: [wireStat()] })).toHaveLength(1);
    expect(parseAnalyticsStatList([wireStat()])).toBeUndefined();
  });

  it('takes the numeric sum when it is sent, and only a finite one', () => {
    const prop = (over: object) =>
      parseAnalyticsPropBreakdown({
        events: 2,
        missing: 0,
        values: null,
        other_events: 0,
        numeric: { count: 2, min: 1, max: 3, avg: 2, p50: 2, p90: 3, p95: 3, histogram: [{ from: 1, to: 3, count: 2 }], ...over },
      });
    expect(prop({ sum: 4 })!.numeric!.sum).toBe(4);
    expect(prop({})!.numeric!.sum).toBeUndefined();
    expect(prop({ sum: 'four' })).toBeUndefined();
    expect(prop({ sum: Infinity })).toBeUndefined();
  });
});

describe('board client', () => {
  const BASE = '/api/v1/projects/p/analytics/apps/a';
  const q: AnalyticsQuery = { window: lastDaysWindow(7, NOW), versions: ['0.4.2'], osFamilies: ['linux'] };
  function client(answer: unknown, status = 200) {
    const calls: { method: string; url: string; body: unknown }[] = [];
    const fetch: FetchLike = async (url, init) => {
      calls.push({ method: init?.method ?? 'GET', url, body: init?.body ? JSON.parse(String(init.body)) : undefined });
      return status === 204 ? new Response(null, { status }) : json(answer, status);
    };
    return { calls, api: createAnalyticsClient({ fetch }) };
  }

  it('asks for the board with range and facets, and for the live card with the facets alone', async () => {
    const b = client(wireBoard([]));
    await b.api.board('p', 'a', q);
    expect(b.calls[0]!.url).toMatch(/\/analytics\/apps\/a\/board\?from=.*&to=.*&game_version=0\.4\.2&os_family=linux$/);
    const l = client(wireLive());
    await l.api.boardLive('p', 'a', q);
    expect(l.calls[0]!.url).toBe(`${BASE}/board/live?game_version=0.4.2&os_family=linux`);
    await l.api.boardLive('p', 'a', { ...q, versions: [], osFamilies: [] });
    expect(l.calls[1]!.url).toBe(`${BASE}/board/live`);
    expect(encodeFacets({ ...q, versions: [''] })).toBe('game_version=&os_family=linux');
  });

  it('sends each change as the contract says', async () => {
    const s = client(wireStat(), 201);
    await s.api.createStat('p', 'a', input());
    await s.api.updateStat('p', 'a', 's1', { title: 'New' });
    expect(s.calls).toEqual([
      { method: 'POST', url: `${BASE}/stats`, body: input() },
      { method: 'PATCH', url: `${BASE}/stats/s1`, body: { title: 'New' } },
    ]);
    const o = client({ stats: [wireStat({ id: 'b' }), wireStat({ id: 'a' })] });
    expect((await o.api.reorderStats('p', 'a', ['b', 'a'])).map((x) => x.id)).toEqual(['b', 'a']);
    expect(o.calls).toEqual([{ method: 'PUT', url: `${BASE}/stats/order`, body: { stat_ids: ['b', 'a'] } }]);
    const d = client(null, 204);
    await d.api.deleteStat('p', 'a', 's1');
    expect(d.calls).toEqual([{ method: 'DELETE', url: `${BASE}/stats/s1`, body: {} }]);
  });
});

/* ───────── The demo's board ───────── */

describe('demo board', () => {
  const api = () => createFixtureApi().analytics;
  const week: AnalyticsQuery = { window: lastDaysWindow(7, FIXTURE_NOW), versions: [], osFamilies: [] };
  const board = (a: ReturnType<typeof api>, q = week) => a.board('game', 'app_starfall', q);
  const titled = (b: Awaited<ReturnType<typeof board>>, title: string) => b.stats.find((e) => e.stat.title === title)!;

  it('starts with every post-processor, and each answers with its own result', async () => {
    const b = await board(api());
    expect(new Set(b.stats.map((e) => e.stat.processor))).toEqual(new Set(['live_sessions', 'sum', 'count', 'stats', 'breakdown']));
    for (const e of b.stats) {
      const result = { live_sessions: e.live, sum: e.counter, count: e.counter, stats: e.distribution, breakdown: e.breakdown }[e.stat.processor];
      expect(result, e.stat.title).toBeTruthy();
    }
    const live = b.stats[0]!.live!;
    expect(live.active_sessions).toBeGreaterThan(0);
    expect(live.active_runs).toBeGreaterThan(0);
    expect(live.spark_24h).toHaveLength(24);
    expect(live.peak_24h).toBeGreaterThanOrEqual(live.active_sessions);
  });

  it('agrees with the Explorer on the same range', async () => {
    const a = api();
    const b = await board(a);
    const price = await a.prop('game', 'app_starfall', 'price', { ...week, name: 'shop.buy', props: [] });
    expect(titled(b, 'Coins Spent').counter!.range_total).toBe(price.numeric!.sum);
    const items = titled(b, 'Coins by Item').breakdown!;
    expect(items.total).toBe(price.numeric!.sum);
    expect(items.rows.reduce((n, r) => n + r.value_total, items.other_total)).toBe(items.total);
  });

  it('narrows the range by version and OS, but not the saved totals', async () => {
    const a = api();
    const all = titled(await board(a), 'Coins Spent').counter!;
    const linux = titled(await board(a, { ...week, osFamilies: ['linux'] }), 'Coins Spent').counter!;
    expect(linux.range_total).toBeLessThan(all.range_total);
    expect(linux.this_year).toBe(all.this_year);
    expect(linux.all_time).toBe(all.all_time);
    expect(linux.daily_7d).toEqual(all.daily_7d);
    expect(all.daily_7d).toHaveLength(7);
    expect(all.daily_7d.at(-1)!.value).toBe(all.today);
  });

  it('adds, edits, reorders and deletes under the cloud’s rules', async () => {
    const a = api();
    const refusal = (p: Promise<unknown>) =>
      p.then(
        () => null,
        (e: ApiError) => `${e.status} ${e.code} ${e.field ?? ''}`.trim(),
      );
    const stat = await a.createStat('game', 'app_demo', input());
    expect(stat).toMatchObject({ title: 'Points', position: 0 });
    expect((await a.updateStat('game', 'app_demo', stat.id, { title: 'Score', hero: 'today' })).title).toBe('Score');
    const live = input({ title: 'Live', processor: 'live_sessions', event_name: '', prop_key: '', hero: '' });
    const second = await a.createStat('game', 'app_demo', live);
    expect(await refusal(a.createStat('game', 'app_demo', live))).toBe('409 conflict');
    expect(await refusal(a.createStat('game', 'app_demo', input({ title: '' })))).toBe('400 invalid_request title');
    expect((await a.reorderStats('game', 'app_demo', [second.id, stat.id])).map((s) => s.id)).toEqual([second.id, stat.id]);
    expect(await refusal(a.reorderStats('game', 'app_demo', [stat.id]))).toBe('400 invalid_request stat_ids');
    await a.deleteStat('game', 'app_demo', stat.id);
    expect(await refusal(a.deleteStat('game', 'app_demo', stat.id))).toBe('404 not_found');
    expect((await a.board('game', 'app_demo', week)).stats.map((e) => e.stat.id)).toEqual([second.id]);
    for (let i = 1; i < 24; i++) await a.createStat('game', 'app_demo', input({ title: `S${i}` }));
    expect(await refusal(a.createStat('game', 'app_demo', input()))).toBe('409 conflict');
  });
});
