/** The project board's pure rules (#278, docs/adr/0018-project-board.md): what a card can show, how its numbers read, and the draft behind the drawer. */
import { describe, expect, it } from 'vitest';
import type { AnalyticsStat } from '../src/api/analyticsWire';
import { BOARD_KINDS, type BoardCard, type BoardCardData, type BoardKind, type BoardSeriesInput } from '../src/api/boardWire';
import { ApiError } from '../src/api/errors';
import {
  aggChoices,
  breakdownRows,
  breakdownTotal,
  cardPatch,
  cardPresets,
  chartSeed,
  chartSeries,
  chooseEntity,
  chooseMetric,
  defaultDraft,
  describeBoardError,
  distributionFigures,
  draftAxes,
  draftInput,
  draftOfCard,
  draftOfSeed,
  draftProblem,
  errorPlace,
  fleetFace,
  kindAvailable,
  kpiFace,
  layoutAdvice,
  metricChoices,
  nextSeries,
  squeeze,
  statSeed,
  suggestCardTitle,
  valueLook,
  valueText,
  windowAllowed,
  windowOfPreset,
  windowOfView,
  withKind,
  type BoardCatalog,
  type CardDraft,
} from '../src/domain/projectBoard';
import { appPresets } from '../src/domain/zoomChart';
import { cpu, out, ram, sessions, wireCard, wireData, wireDevice, wireFleet } from './boardHarness';

const DAY = 86_400_000;
const NOW = Date.UTC(2026, 11, 11, 20);
const as = <T>(v: unknown) => v as T;
const series = (s: object) => as<BoardSeriesInput>(s);

const stat = (id: string, processor: AnalyticsStat['processor'], over: Partial<AnalyticsStat> = {}): AnalyticsStat =>
  as({ id, title: id, processor, event_name: 'e', prop_key: processor === 'count' ? '' : 'p', group_by: '', filters: [], unit: 'pts', format: 'compact', hero: 'all_time', position: 0, created_at: '', updated_at: '', ...over });
const catalog: BoardCatalog = {
  devices: [
    {
      id: 'nas-01', name: 'NAS', role: 'agent',
      metrics: ['players', 'memory_usage_percent', 'cpu_usage_percent', 'disk_root_1a2b_usage_percent', 'folder_backup_size_bytes'].map((metric) => ({ source_id: 'nas-01/host', metric })),
    },
    { id: 'pve-01', name: 'PVE', role: 'agent', metrics: [{ source_id: 'pve-01/host', metric: 'cpu_usage_percent' }] },
    { id: 'new-01', name: 'New', role: 'agent', metrics: [] },
  ],
  apps: [{ id: 'app_1', name: 'Starfall', stats: [stat('coins', 'sum'), stat('runs', 'count', { unit: 'runs' }), stat('fps', 'stats', { unit: 'ms' }), stat('maps', 'breakdown'), stat('now', 'live_sessions')] }],
};
const EMPTY: BoardCatalog = { devices: [], apps: [] };
const chart = (...s: object[]): CardDraft => draftOfSeed({ kind: 'chart', series: s.map(series) });
const choose = (s: object, kind: BoardKind) => metricChoices(series(s), kind, catalog).map((m) => m.metric);
const statOf = (id: string, over: object = {}) => series(sessions({ metric: `stat:${id}`, ...over }));

describe('what a card can show', () => {
  it('keeps RAM in GB near CPU and RAM, with a final numeric group of cores and one breakdown family', () => {
    const metrics = ['cpu_core_10_usage_percent', 'memory_total_bytes', 'memory_used_bytes', 'cpu_core_2_usage_percent', 'memory_usage_percent', 'cpu_usage_percent']
      .map((metric) => ({ source_id: 'nas-01/host', metric }));
    const c = { devices: [{ ...catalog.devices[0]!, metrics }], apps: [] };
    for (const kind of ['chart', 'kpi', 'distribution'] as const) {
      expect(metricChoices(series(cpu()), kind, c).map((m) => m.label)).toEqual(['CPU', 'RAM', 'RAM (GB)', 'RAM total', 'CPU core 2', 'CPU core 10']);
    }
    expect(metricChoices(series(cpu()), 'breakdown', c)).toMatchObject([
      { metric: 'cpu_core_*_usage_percent', label: 'All CPU cores · usage', short: 'CPU core usage' },
    ]);
    const two = { devices: [{ ...c.devices[0]!, metrics: [...metrics, { source_id: 'nas-01/vm', metric: 'cpu_core_0_usage_percent' }] }], apps: [] };
    expect(metricChoices(series(cpu()), 'breakdown', two).map((m) => m.label)).toEqual(['All CPU cores · usage · nas-01/host', 'All CPU cores · usage · nas-01/vm']);
    expect(suggestCardTitle(chart(cpu({ metric: 'memory_used_bytes' }), cpu({ metric: 'cpu_core_2_usage_percent' })), c)).toBe('NAS · RAM (GB) & CPU core 2');
  });

  it('offers a device’s metrics with CPU and RAM first, and disk and folder families as breakdowns', () => {
    expect(choose(cpu(), 'chart').slice(0, 2)).toEqual(['cpu_usage_percent', 'memory_usage_percent']);
    expect(choose(cpu(), 'chart')).toHaveLength(5);
    expect(choose(cpu(), 'breakdown')).toEqual(['disk_*_usage_percent', 'folder_*_size_bytes']);
    expect(choose(cpu({ device_id: 'pve-01' }), 'breakdown')).toEqual([]);
  });

  it('offers an app’s sessions and only the stats that fit the kind', () => {
    expect(choose(sessions(), 'chart')).toEqual(['session_count', 'session_length_avg', 'session_length_total', 'live_sessions', 'stat:coins', 'stat:runs', 'stat:fps', 'stat:now']);
    expect(choose(sessions(), 'breakdown')).toEqual(['session_count', 'stat:maps']);
    expect(choose(sessions(), 'distribution')).toEqual(['session_length_avg', 'stat:coins', 'stat:fps']);
  });

  it('never offers count or rate for a distribution, whatever the metric', () => {
    for (const s of [cpu(), sessions({ metric: 'session_length_avg' }), statOf('coins'), statOf('fps')]) {
      const aggs = aggChoices(series(s), 'distribution', catalog);
      expect(aggs.length).toBeGreaterThan(0);
      expect(aggs).not.toContain('count');
      expect(aggs).not.toContain('rate');
    }
  });

  it('keeps every metric to the aggregations of ADR 0018', () => {
    const of = (s: object, kind: BoardKind = 'chart') => [...aggChoices(series(s), kind, catalog)].sort();
    expect(of(cpu())).toEqual(['avg', 'latest', 'max', 'min', 'sum']);
    expect(of(sessions())).toEqual(['count', 'rate', 'total']);
    expect(of(sessions(), 'breakdown')).toEqual(['count', 'total']);
    expect(of(sessions({ metric: 'session_length_total' }))).toEqual(['sum', 'total']);
    expect(of(sessions({ metric: 'live_sessions' }))).toEqual(['avg', 'live', 'max', 'min']);
    expect(of(statOf('now'))).toEqual(['avg', 'live', 'max', 'min']);
    expect(of(statOf('maps'), 'breakdown')).toEqual(['total']);
    // A stat that isn't known keeps what it was saved with.
    expect(of(statOf('gone', { agg: 'p90' }))).toEqual(['p90']);
  });

  it('knows which kinds a project has data for', () => {
    expect(BOARD_KINDS.filter((k) => kindAvailable(k, EMPTY))).toEqual(['fleet_health']);
    expect(BOARD_KINDS.every((k) => kindAvailable(k, catalog))).toBe(true);
    expect(kindAvailable('breakdown', { devices: [catalog.devices[1]!], apps: [] })).toBe(false);
  });
});

describe('numbers', () => {
  it.each([
    ['memory_used_bytes', 'bytes', 11.2e9, 'RAM (GB)', '11.2 GB', 'bytes'],
    ['cpu_core_7_usage_percent', 'percent', 42.2, 'CPU core 7', '42%', '%'],
  ] as const)('formats %s on a chart, KPI and distribution', (metric, unit, value, label, formatted, axis) => {
    const spec = series(cpu({ metric }));
    const data = as<BoardCardData>(wireData(wireCard()));
    const d = {
      ...data.series[0]!, label: `NAS · ${metric}`, unit, summary: { in_view: value, latest: value, avg_24h: value },
      distribution: { min: value, avg: value, max: value, p50: value, p90: value, p95: value, sum: value, count: 1 },
    };
    const line = chartSeries({ ...data, series: [d] }, [spec])[0]!;
    expect(line).toMatchObject({ label: `NAS · ${label}`, unit: axis, suffix: '' });
    expect(line.format(value)).toBe(formatted);
    expect(kpiFace(d, spec, data, '24h')).toMatchObject({ value: formatted, cells: [{ value: formatted }] });
    expect(distributionFigures(d, spec).slice(0, 6).map((f) => f.value)).toEqual(Array(6).fill(formatted));
  });

  it('names the busiest cores without reordering them', () => {
    const rows = breakdownRows({ rows: [{ label: '7', value: 87 }, { label: '0', value: 40 }], total: null, other: null }, 'percent', series(cpu({ metric: 'cpu_core_*_usage_percent' })));
    expect(rows.map((r) => [r.label, r.value])).toEqual([['Core 7', '87%'], ['Core 0', '40%']]);
  });

  const read = (unit: string, s: object, v: number) => {
    const look = valueLook(unit, series(s));
    return [look.axis, valueText(look, v), look.suffix];
  };
  it('reads each unit the way the rest of the dashboard does', () => {
    expect(read('percent', cpu(), 12.34)[0]).toBe('%');
    expect(valueLook('percent', series(cpu())).max).toBe(100);
    expect(valueLook('percent', series(cpu({ agg: 'sum' }))).max).toBeUndefined();
    // A length is minutes, all lengths together are hours.
    expect(read('sec', sessions({ metric: 'session_length_avg', agg: 'avg' }), 600)).toEqual(['minutes', '10m 00s', '']);
    expect(read('sec', sessions({ metric: 'session_length_total', agg: 'total' }), 36_000)).toEqual(['hours', '10.0', 'h']);
    expect(read('sessions/min', sessions({ agg: 'rate' }), 4.2)).toEqual(['sessions/min', '4.2', 'sessions/min']);
    // Players and TPS have no unit and don't share an axis.
    expect(read('', cpu({ metric: 'players' }), 94)[0]).not.toBe(read('', cpu({ metric: 'tps' }), 60)[0]);
    expect(valueText(valueLook('percent', series(cpu())), null)).toBe('—');
  });

  it('draws the series that still have a source, in their own place and scale', () => {
    const specs = [cpu({ label: 'CPU' }), ram(), sessions({ metric: 'session_length_total', agg: 'total' })];
    const card = wireCard({ series: [out(specs[0]!), out(specs[1]!, 'percent', true), out(specs[2]!, 'sec')] });
    const lines = chartSeries(as<BoardCardData>(wireData(card)), specs.map(series));
    expect(lines.map((l) => [l.id, l.kind, l.unit])).toEqual([['0', 'gauge', '%'], ['2', 'count', 'hours']]);
    expect(lines[1]!.values[0]).toBeCloseTo(40 / 3600);
    expect(lines[1]!.inView).toBeCloseTo(40 / 3600);
  });

  it('turns a KPI into a headline with what it means', () => {
    const d = as<BoardCardData>(wireData(wireCard({ kind: 'kpi', series: [out(sessions(), 'sessions')] })));
    const s = { ...d.series[0]!, summary: { in_view: 1200, latest: 7, today: 40, yesterday: 0 } };
    expect(kpiFace(s, series(sessions()), d, '30d')).toMatchObject({ value: '1,200', suffix: 'sessions', sub: 'count · last 30 days', bars: true, live: false, cells: [{ label: 'Today so far', value: '40 sessions' }, { label: 'Yesterday', value: '0 sessions' }] });
    expect(kpiFace(s, series(sessions({ metric: 'live_sessions', agg: 'live' })), d, '24h')).toMatchObject({ value: '7', live: true, sub: 'active right now' });
    expect(kpiFace(s, series(cpu({ agg: 'latest' })), d, '24h')).toMatchObject({ value: '7', sub: 'newest sample' });
    expect(kpiFace({ ...s, summary: { in_view: null, latest: null } }, series(sessions()), d, '24h').value).toBe('—');
  });

  it('squeezes many buckets into a small trend', () => {
    expect(squeeze([1, 2, 3, 4], 2, true)).toEqual([3, 7]);
    expect(squeeze([1, 3, null, null], 2, false)).toEqual([2]);
    expect(squeeze([1, 3, null, null], 2, true)).toEqual([4, 0]);
    expect(squeeze([], 10, true)).toEqual([]);
  });

  it('lists a breakdown with Other and shares, and disks without their slug’s hash', () => {
    const b = { rows: [{ label: '1.2.0', value: 60 }, { label: '', value: 30 }], total: 100, other: 10 };
    const rows = breakdownRows(b, 'sessions', series(sessions()));
    expect(rows.map((r) => [r.label, r.value, r.share])).toEqual([['1.2.0', '60 sessions', '60%'], [rows[1]!.label, '30 sessions', '30%'], ['Other', '10 sessions', '10%']]);
    expect(rows[1]!.label).not.toBe('');
    expect(rows[0]!.width).toBe(100);
    expect(breakdownTotal(b, 'sessions', series(sessions()))).toBe('100 sessions');

    const disks = breakdownRows({ rows: [{ label: 'data', value: 92 }, { label: 'root', value: 40 }], total: null, other: null }, 'percent', series(cpu({ metric: 'disk_*_usage_percent', agg: 'latest' })));
    expect(disks.map((r) => [r.label, r.share, r.width, r.warn])).toEqual([['data', '', 92, true], ['root', '', 40, false]]);
  });

  it('shows the seven figures of a distribution in order', () => {
    const d = as<BoardCardData>(wireData(wireCard({ kind: 'distribution' }))).series[0]!;
    expect(distributionFigures(d, series(cpu({ agg: 'p95' }))).map((f) => f.label)).toEqual(['min', 'p50', 'avg', 'p90', 'p95', 'max', 'count']);
    expect(distributionFigures({ ...d, distribution: undefined }, series(cpu()))).toEqual([]);
  });
});

describe('fleet health', () => {
  const face = (...d: Record<string, unknown>[]) => fleetFace(as(wireFleet(d.map((x) => wireDevice(x)))));
  it('says in one line how the devices are', () => {
    expect(face({}, { id: 'b' })).toEqual({ tone: 'ok', title: 'All good', sub: '2 / 2 devices healthy' });
    expect(face({}, { id: 'b', open_issues: 1, worst_severity: 'warn' })).toMatchObject({ tone: 'warn', title: 'Degraded', sub: '2 / 2 devices healthy · 1 with open issues' });
    expect(face({}, { id: 'b', status: 'missing', open_issues: 1, worst_severity: 'critical' })).toMatchObject({ tone: 'crit', title: 'Critical', sub: '1 / 2 devices healthy · 1 unreachable' });
    expect(face({ status: 'never_seen' })).toMatchObject({ tone: 'pend', sub: '0 / 1 devices healthy · 1 waiting for a first heartbeat' });
    expect(face()).toMatchObject({ tone: 'pend', title: 'No devices yet' });
  });
  it('doesn’t claim all is good while something without a device is open', () => {
    expect(fleetFace(as(wireFleet(undefined, { open_issues: 1, worst_severity: 'critical' })))).toMatchObject({ tone: 'ok', title: 'Devices healthy' });
  });
});

describe('the draft', () => {
  it('starts with the first app’s sessions, else a device’s CPU, else the fleet', () => {
    expect(defaultDraft(catalog)).toMatchObject({ kind: 'chart', window: '30d', series: [sessions()] });
    expect(defaultDraft({ ...catalog, apps: [] })).toMatchObject({ kind: 'chart', window: '24h', series: [cpu()] });
    expect(defaultDraft(EMPTY)).toMatchObject({ kind: 'fleet_health', series: [] });
  });

  it('adds the next unused metric of the same device, then of any other', () => {
    expect(nextSeries(chart(cpu()), catalog)).toMatchObject(ram());
    const all = { devices: [catalog.devices[1]!], apps: [] };
    expect(nextSeries(chart(cpu({ device_id: 'pve-01', source_id: 'pve-01/host' })), all)).toBeNull();
    expect(nextSeries(chart(cpu({ device_id: 'pve-01', source_id: 'pve-01/host' })), catalog)).toMatchObject({ device_id: 'nas-01' });
  });

  it('keeps the metric when another device has it, and the aggregation when the metric has it', () => {
    const [row] = chart(cpu({ agg: 'max', label: 'Mine' })).series;
    expect(chooseEntity(row!, 'device', 'pve-01', 'chart', catalog)).toMatchObject({ key: row!.key, device_id: 'pve-01', source_id: 'pve-01/host', metric: 'cpu_usage_percent', agg: 'max', label: 'Mine' });
    const app = chooseEntity(row!, 'app', 'app_1', 'chart', catalog);
    expect(app).toMatchObject({ source: 'app', app_id: 'app_1', metric: 'session_count', agg: 'count' });
    expect(app.device_id).toBeUndefined();
    expect(chooseMetric(row!, 'nas-01/host|memory_usage_percent', 'chart', catalog)).toMatchObject({ metric: 'memory_usage_percent', agg: 'max' });
    expect(chooseMetric(app, 'session_length_avg', 'chart', catalog).agg).toBe('avg');
  });

  it('fits its rows to another kind and keeps a gone one as it is', () => {
    expect(withKind(chart(cpu(), ram()), 'breakdown', catalog).series).toMatchObject([{ metric: 'disk_*_usage_percent', agg: 'latest' }]);
    expect(withKind(chart(sessions({ agg: 'rate' })), 'distribution', catalog).series).toMatchObject([{ metric: 'session_length_avg', agg: 'avg' }]);
    expect(withKind(chart(cpu()), 'fleet_health', catalog).series).toEqual([]);
    expect(withKind(draftOfSeed({ kind: 'fleet_health' }), 'kpi', catalog).series).toHaveLength(1);
    const gone = draftOfCard(as<BoardCard>(wireCard({ series: [out(cpu({ device_id: 'x' }), 'percent', true)] })));
    expect(withKind(gone, 'kpi', catalog).series).toMatchObject([{ device_id: 'x', missing: true }]);
  });

  it('stacks more than two units and says so', () => {
    const two = { ...chart(cpu(), sessions()), layout: 'overlay' as const };
    expect(layoutAdvice(two, catalog)).toMatchObject({ layout: 'overlay', overlayAllowed: true, text: expect.stringContaining('% on the left, sessions on the right') });
    const three = { ...chart(cpu(), sessions(), sessions({ metric: 'session_length_avg', agg: 'avg' })), layout: 'overlay' as const };
    expect(draftAxes(three.series, catalog)).toEqual(['%', 'sessions', 'minutes']);
    expect(layoutAdvice(three, catalog)).toMatchObject({ layout: 'stacked', overlayAllowed: false, text: expect.stringContaining('3 units') });
    expect(draftInput(three, catalog).layout).toBe('stacked');
  });

  it('suggests a title from what it shows', () => {
    expect(suggestCardTitle(chart(cpu(), ram()), catalog)).toBe('NAS · CPU & RAM');
    expect(suggestCardTitle(chart(cpu(), sessions()), catalog)).toBe('CPU & Session count');
    expect(suggestCardTitle({ kind: 'fleet_health', series: [] }, catalog)).toBe('Fleet Health');
    expect([...suggestCardTitle(chart(cpu({ label: 'x'.repeat(80) })), catalog)]).toHaveLength(80);
  });

  it('sends the suggested title and never `unit`, `missing` or its own key', () => {
    const card = as<BoardCard>(wireCard({ title: ' ', series: [out(cpu())] }));
    expect(draftInput(draftOfCard(card), catalog)).toEqual({ title: 'NAS · CPU', kind: 'chart', layout: 'overlay', window: '24h', series: [cpu()] });
  });

  it('patches only what changed', () => {
    const card = as<BoardCard>(wireCard({ series: [out(cpu()), out(ram({ device_id: 'x' }), 'percent', true)] }));
    const d = draftOfCard(card);
    expect(cardPatch(card, draftInput(d, catalog))).toEqual({});
    expect(cardPatch(card, draftInput({ ...d, title: 'New' }, catalog))).toEqual({ title: 'New' });
    expect(cardPatch(card, draftInput({ ...d, series: d.series.slice(0, 1) }, catalog))).toEqual({ series: [cpu()] });
  });

  it('says why it can’t be saved yet', () => {
    expect(draftProblem(chart())).toBe('Pick something to show.');
    expect(draftProblem(chart({ source: 'device', device_id: 'new-01', metric: '' }))).toBe('Pick a metric for every series.');
    expect(draftProblem({ ...chart(cpu()), title: 'x'.repeat(81) })).toContain('80');
    expect(draftProblem(chart(cpu()))).toBeNull();
    expect(draftProblem(draftOfSeed({ kind: 'fleet_health' }))).toBeNull();
  });
});

describe('windows', () => {
  it('limits devices to the plan, and apps to nothing', () => {
    const allowed = ['1h', '6h', '24h', '7d'];
    expect(windowAllowed('30d', [series(cpu())], allowed)).toBe(false);
    expect(windowAllowed('7d', [series(cpu())], allowed)).toBe(true);
    expect(windowAllowed('365d', [series(sessions())], allowed)).toBe(true);
    expect(windowAllowed('365d', [series(sessions()), series(cpu())], allowed)).toBe(false);
    expect(cardPresets([series(cpu())], allowed).map((p) => p.id)).not.toContain('30d');
    expect(cardPresets([series(sessions())], allowed).map((p) => p.id)).toContain('365d');
  });

  it('finds the card’s window for what a chart shows', () => {
    expect(windowOfPreset('6h')).toBe('1h');
    expect(windowOfPreset('48h')).toBe('24h');
    expect(windowOfPreset('90d')).toBe('90d');
    expect(windowOfView({ from: NOW - 30 * DAY, to: NOW }, NOW, appPresets())).toBe('30d');
    expect(windowOfView({ from: NOW - 20 * DAY, to: NOW - 10 * DAY }, NOW, appPresets())).toBe('30d');
    expect(windowOfView({ from: NOW - 900 * DAY, to: NOW - DAY }, NOW, appPresets())).toBe('365d');
  });
});

describe('pinning', () => {
  it('takes the visible series of a chart, or all when none is', () => {
    const shown = [{ id: 'cpu', spec: series(cpu()) }, { id: 'ram', spec: series(ram()) }];
    expect(chartSeed(shown, ['ram'], 'overlay', '7d')).toEqual({ kind: 'chart', layout: 'overlay', window: '7d', series: [cpu()] });
    expect(chartSeed(shown, ['ram', 'cpu'], 'stacked', '7d')?.series).toHaveLength(2);
    expect(chartSeed([], [], 'stacked', '7d')).toBeNull();
  });

  it('shows each processor of a stat as what it reads best', () => {
    const seed = (p: AnalyticsStat['processor'], over = {}) => {
      const s = statSeed('app_1', stat('x', p, over), '30d');
      return [s.kind, s.series![0]!.agg, s.window];
    };
    expect(seed('sum')).toEqual(['kpi', 'sum', '30d']);
    expect(seed('sum', { hero: 'rate_min' })).toEqual(['kpi', 'rate', '30d']);
    expect(seed('count')).toEqual(['kpi', 'count', '30d']);
    expect(seed('stats')).toEqual(['distribution', 'avg', '30d']);
    expect(seed('breakdown')).toEqual(['breakdown', 'total', '30d']);
    expect(seed('live_sessions')).toEqual(['kpi', 'live', '24h']);
  });
});

describe('refusals', () => {
  const err = (status: number, code: string, message = 'm', field?: string) => new ApiError(status, '/x', message, code as never, field);
  it('points at the field the server names', () => {
    expect(errorPlace(err(400, 'invalid_request', 'm', 'series[2].metric'))).toEqual({ row: 2, part: 'metric' });
    expect(errorPlace(err(400, 'invalid_request', 'm', 'series[1]'))).toEqual({ row: 1, part: '' });
    expect(errorPlace(err(400, 'invalid_request', 'm', 'title'))).toBe('title');
    expect(errorPlace(err(403, 'plan_limit_exceeded'))).toBe('window');
    expect(errorPlace(err(400, 'invalid_request', 'm', 'series'))).toBe('form');
    expect(errorPlace(new Error('x'))).toBe('form');
  });

  it('says what to do about it', () => {
    expect(describeBoardError(err(403, 'plan_limit_exceeded'), 'load')).toContain('shorter window');
    expect(describeBoardError(err(403, 'email_unverified'), 'create')).toBe('Confirm your email address first, then try again.');
    expect(describeBoardError(err(409, 'conflict', 'a board holds at most 24 cards'), 'create')).toBe('A board holds at most 24 cards.');
    expect(describeBoardError(err(404, 'not_found'), 'update')).toContain('no longer exists');
    expect(describeBoardError(err(502, 'unavailable'), 'create')).toContain('unclear');
    expect(describeBoardError(err(502, 'unavailable'), 'preview')).not.toContain('unclear');
  });
});
