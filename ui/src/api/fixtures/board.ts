/**
 * The demo's project board: its cards in memory under the cloud's rules, and their values from the
 * demo's devices and apps (cloud/internal/store/board_data.go).
 */
import { DAY_MS, utcDayStart } from '../../domain/analytics';
import { DEFAULT_MAX_CARDS, deviceMetricUnit, fleetFromNodes, KINDS, MAX_CARD_TITLE, starterCardTitle } from '../../domain/projectBoard';
import { metricLabel } from '../map';
import { nameFault } from '../../domain/names';
import { toMs } from '../../domain/format';
import { planLayout } from '../../domain/zoomChart';
import type { AnalyticsStat } from '../analyticsWire';
import { toSeriesInput, type BoardCardInput, type BoardClient, type BoardPreviewInput } from '../board';
import type { BoardAgg, BoardBreakdown, BoardCard, BoardCardData, BoardDataSeries, BoardKind, BoardLayout, BoardSeriesInput, BoardWindow } from '../boardWire';
import { ApiError } from '../errors';
import { RESOLUTIONS, type Issue, type Node, type Resolution, type SeriesWindow } from '../types';
import type { FixtureApp } from './analytics';
import { breakdownResult, liveResult, statRows } from './analyticsBoard';
import { RAW_DAYS, resolutionOf as appResolution } from './analyticsSeries';
import { numericSummary, olderSessionsAt, type FxSession } from './analyticsSessions';
import { FIXTURE_NOW } from './clock';
import { fixtureMetrics, resolutionOf as deviceResolution, STEP } from './series';

const HOUR = 3_600_000;
const WINDOW_MS: Record<BoardWindow, number> = { '1h': HOUR, '24h': DAY_MS, '7d': 7 * DAY_MS, '30d': 30 * DAY_MS, '90d': 90 * DAY_MS, '365d': 365 * DAY_MS };
const TOP_ROWS = 10;

export interface BoardWorld {
  known: (projectId: string, path: string) => void;
  nodes: (projectId: string) => readonly Node[];
  openIssues: (projectId: string) => readonly Issue[];
  apps: (projectId: string) => readonly FixtureApp[];
}

/* ───────── Values ───────── */

interface Axis {
  start: number;
  step: number;
  n: number;
  resolution: Resolution;
}
interface Row {
  at: number;
  value: number;
}
const ADDITIVE: readonly BoardAgg[] = ['count', 'sum', 'total', 'rate'];

/** One bucket's values under an aggregation; nothing at all is 0 for a count or a total. */
function aggregate(values: readonly number[], agg: BoardAgg, minutes: number): number | null {
  if (agg === 'count') return values.length;
  if (agg === 'sum' || agg === 'total') return values.reduce((a, b) => a + b, 0);
  if (agg === 'rate') return values.reduce((a, b) => a + b, 0) / Math.max(1, minutes);
  const s = numericSummary(values);
  if (!s) return null;
  switch (agg) {
    case 'min':
    case 'max':
    case 'p50':
    case 'p90':
    case 'p95':
      return s[agg];
    default:
      return s.avg;
  }
}

type Values = Pick<BoardDataSeries, 'points' | 'summary'> & Partial<Pick<BoardDataSeries, 'breakdown' | 'distribution'>>;
const EMPTY: Values = { points: [], summary: { in_view: null, latest: null } };
const newest = (v: readonly (number | null)[]) => v.filter((x) => x !== null).pop() ?? null;
const inTotal = (rows: readonly { value: number }[]) => rows.reduce((n, r) => n + r.value, 0);

/** The averages of a device metric on `axis`: the drawn profiles, or a disk that slowly fills. */
function deviceValues(node: Node, axis: Axis) {
  const window: SeriesWindow = { from: axis.start, to: axis.start + axis.n * axis.step, ...(axis.resolution === 'raw' ? {} : { minTier: axis.resolution }) };
  // All cores of a breakdown come from one metrics answer.
  const { series } = fixtureMetrics(node.id, window, node.latest);
  return (metric: string): (number | null)[] => {
    const known = series.find((s) => s.metric_name === metric);
    if (known) return Array.from({ length: axis.n }, (_, i) => known.values[i] ?? null);
    const now = node.latest.find((m) => m.metric_name === metric)?.value;
    if (now === undefined) return [];
    const grows = !metric.endsWith('_total_bytes');
    return Array.from({ length: axis.n }, (_, i) => {
      const days = (FIXTURE_NOW - (axis.start + i * axis.step)) / DAY_MS;
      return days < 0 ? null : now * (grows ? Math.max(0.4, 1 - days * 0.0021) : 1);
    });
  };
}

function deviceData(kind: BoardKind, s: BoardSeriesInput, node: Node, axis: Axis): Values {
  const agg = s.agg ?? 'avg';
  const mine = node.latest.filter((m) => m.source_id === s.source_id);
  if (kind === 'breakdown') {
    const [head = '', tail = ''] = s.metric.split('*');
    const valuesFor = agg === 'latest' ? null : deviceValues(node, axis);
    const rows = mine
      .filter((m) => m.metric_name.startsWith(head) && m.metric_name.endsWith(tail) && m.metric_name.length > head.length + tail.length)
      .map((m) => ({
        label: m.metric_name.slice(head.length, m.metric_name.length - tail.length),
        value: valuesFor ? (aggregate(valuesFor(m.metric_name).filter((v) => v !== null), agg, 0) ?? 0) : m.value,
      }))
      .sort((a, b) => b.value - a.value);
    return { ...EMPTY, breakdown: { rows: rows.slice(0, TOP_ROWS), total: null, other: null } };
  }
  const values = deviceValues(node, axis)(s.metric);
  const known = values.filter((v) => v !== null);
  const day = { start: FIXTURE_NOW - DAY_MS, step: STEP['5m'], n: DAY_MS / STEP['5m'], resolution: '5m' as const };
  const last24 = deviceValues(node, day)(s.metric).filter((v) => v !== null);
  const latest = mine.find((m) => m.metric_name === s.metric)?.value ?? null;
  const dist = kind === 'distribution' ? numericSummary(known) : null;
  return {
    points: values.map((value, i) => ({ ts: new Date(axis.start + i * axis.step).toISOString(), value })),
    summary: {
      in_view: agg === 'latest' ? newest(values) : known.length ? aggregate(known, agg, 0) : null,
      latest,
      ...(last24.length ? { peak_24h: Math.max(...last24), avg_24h: inTotal(last24.map((value) => ({ value }))) / last24.length } : {}),
    },
    ...(dist ? { distribution: dist } : {}),
  };
}

/** The clock is pinned, so what an app's metric reads never changes until its stat does. */
const rowCache = new Map<string, Row[]>();
function appRows(app: FixtureApp, stat: AnalyticsStat | undefined): Row[] {
  const key = stat ? JSON.stringify([app.id, stat.event_name, stat.prop_key, stat.filters]) : app.id;
  const hit = rowCache.get(key);
  if (hit) return hit;
  const all = app.sessions;
  const rows = stat
    ? statRows(all, stat, { window: { from: 0, to: FIXTURE_NOW + 1 }, versions: [], osFamilies: [] }).map(({ e, v }) => ({ at: e.at, value: v }))
    : (all.length ? [...olderSessionsAt(FIXTURE_NOW), ...all] : []).map((x) => ({ at: x.start, value: x.durationMs / 1000 }));
  rowCache.set(key, rows);
  return rows;
}

function buckets(rows: readonly Row[], axis: Axis): number[][] {
  const out: number[][] = Array.from({ length: axis.n }, () => []);
  for (const r of rows) out[Math.floor((r.at - axis.start) / axis.step)]?.push(r.value);
  return out;
}

/** Sessions active per bucket; one longer than an hour takes the average or an extreme of its hours. */
function liveValues(all: readonly FxSession[], axis: Axis, agg: BoardAgg): (number | null)[] {
  const step = Math.min(axis.step, HOUR);
  const per = axis.step / step;
  const active = new Array<number>(axis.n * per).fill(0);
  for (const s of all) {
    const first = Math.max(0, Math.floor((s.start - axis.start) / step));
    const last = Math.min(active.length - 1, Math.floor((s.start + s.durationMs - axis.start) / step));
    for (let i = first; i <= last; i++) active[i]!++;
  }
  const rawFrom = utcDayStart(FIXTURE_NOW) - RAW_DAYS * DAY_MS;
  return Array.from({ length: axis.n }, (_, i) => {
    const at = axis.start + i * axis.step;
    if (at < rawFrom || at > FIXTURE_NOW) return null;
    const hours = active.slice(i * per, (i + 1) * per).filter((_n, h) => at + h * step <= FIXTURE_NOW);
    return aggregate(hours, agg, 0);
  });
}

function appData(kind: BoardKind, s: BoardSeriesInput, app: FixtureApp, stat: AnalyticsStat | undefined, axis: Axis): Values {
  const agg = s.agg ?? 'count';
  const end = axis.start + axis.n * axis.step;
  const window = { window: { from: axis.start, to: end }, versions: [], osFamilies: [] };
  if (kind === 'breakdown') {
    const b = stat ? statBreakdown(app, stat, window) : versionBreakdown(app, axis);
    return { points: [], summary: { in_view: b.total, latest: null }, breakdown: b };
  }
  const ts = (i: number) => new Date(axis.start + i * axis.step).toISOString();
  if (s.metric === 'live_sessions' || stat?.processor === 'live_sessions') {
    const values = liveValues(app.sessions, axis, agg);
    const live = liveResult(app.sessions, window, FIXTURE_NOW, false);
    return {
      points: values.map((value, i) => ({ ts: ts(i), value })),
      summary: { in_view: aggregate(values.filter((v) => v !== null), agg, 0), latest: live.active_sessions, peak_24h: live.peak_24h, avg_24h: live.spark_24h.reduce((a, b) => a + b, 0) / live.spark_24h.length },
    };
  }
  const rows = appRows(app, stat);
  const inView = rows.filter((r) => r.at >= axis.start && r.at < end);
  const minutes = axis.step / 60_000;
  const values = buckets(rows, axis).map((v) => aggregate(v, agg, minutes));
  const today = utcDayStart(FIXTURE_NOW);
  const total = (from: number, to: number) => aggregate(rows.filter((r) => r.at >= from && r.at < to).map((r) => r.value), agg, (Math.min(to, FIXTURE_NOW) - from) / 60_000) ?? 0;
  const dist = kind === 'distribution' ? numericSummary(inView.map((r) => r.value)) : null;
  return {
    points: values.map((value, i) => ({ ts: ts(i), value })),
    summary: {
      in_view: aggregate(inView.map((r) => r.value), agg, (Math.min(end, FIXTURE_NOW) - axis.start) / 60_000),
      latest: newest(values),
      ...(ADDITIVE.includes(agg) ? { today: total(today, today + DAY_MS), yesterday: total(today - DAY_MS, today) } : {}),
      ...(ADDITIVE.includes(agg) && agg !== 'rate' ? { all_time: total(0, FIXTURE_NOW + 1) } : {}),
    },
    ...(dist ? { distribution: dist } : {}),
  };
}

function statBreakdown(app: FixtureApp, stat: AnalyticsStat, q: Parameters<typeof breakdownResult>[2]): BoardBreakdown {
  const b = breakdownResult(app.sessions, stat, q);
  return { rows: b.rows.map((r) => ({ label: r.value, value: r.value_total })), total: b.total, other: b.other_total };
}
function versionBreakdown(app: FixtureApp, axis: Axis): BoardBreakdown {
  const by = new Map<string, number>();
  const all = app.sessions.length ? [...olderSessionsAt(FIXTURE_NOW), ...app.sessions] : [];
  const list = all.filter((x) => x.start >= axis.start && x.start < axis.start + axis.n * axis.step);
  for (const x of list) by.set(x.version, (by.get(x.version) ?? 0) + 1);
  const rows = [...by].map(([label, value]) => ({ label, value })).sort((a, b) => b.value - a.value);
  return { rows: rows.slice(0, TOP_ROWS), total: list.length, other: inTotal(rows.slice(TOP_ROWS)) };
}

/* ───────── Cards ───────── */

type Stored = Omit<BoardCard, 'series' | 'source_missing' | 'position'> & { series: BoardSeriesInput[] };

const device = (device_id: string, source_id: string, metric: string, agg: BoardAgg, label?: string): BoardSeriesInput => ({ source: 'device', device_id, source_id, metric, agg, ...(label ? { label } : {}) });
const starfall = (metric: string, agg: BoardAgg, label?: string): BoardSeriesInput => ({ source: 'app', app_id: 'app_starfall', metric, agg, ...(label ? { label } : {}) });
type Seed = [title: string, kind: BoardKind, layout: BoardLayout, window: BoardWindow, series: BoardSeriesInput[]];
/** The boards the demo starts with: every kind of card, and devices next to an app on one time axis. */
const SEEDS: Record<string, Seed[]> = {
  home: [
    ['Fleet Health', 'fleet_health', 'overlay', '24h', []],
    ['nas-01 · CPU & RAM', 'chart', 'overlay', '24h', [device('nas-01', 'src_nas_sys', 'cpu_usage_percent', 'avg', 'CPU'), device('nas-01', 'src_nas_sys', 'memory_usage_percent', 'avg', 'RAM')]],
    ['Disks on nas-01', 'breakdown', 'overlay', '24h', [device('nas-01', 'src_nas_sys', 'disk_*_usage_percent', 'latest')]],
    ['pve-01 · RAM', 'kpi', 'overlay', '7d', [device('pve-01', 'src_pve_sys', 'memory_usage_percent', 'latest')]],
  ],
  game: [
    ['Fleet Health', 'fleet_health', 'overlay', '24h', []],
    ['Server load vs. players', 'chart', 'overlay', '24h', [
      device('eu-1', 'src_eu1_sys', 'cpu_usage_percent', 'avg', 'CPU'),
      device('eu-1', 'src_eu1_sys', 'memory_usage_percent', 'avg', 'RAM'),
      starfall('live_sessions', 'live', 'Live sessions'),
      starfall('session_count', 'count', 'Session count'),
    ]],
    ['Sessions', 'kpi', 'overlay', '30d', [starfall('session_count', 'count')]],
    ['Playing now', 'kpi', 'overlay', '24h', [starfall('live_sessions', 'live')]],
    ['Disks on eu-1', 'breakdown', 'overlay', '24h', [device('eu-1', 'src_eu1_sys', 'disk_*_usage_percent', 'latest')]],
    ['Session length', 'distribution', 'overlay', '7d', [starfall('session_length_avg', 'avg')]],
    ['Sessions by day', 'chart', 'overlay', '30d', [starfall('session_count', 'count')]],
  ],
};

type Starter =
  | { kind: 'device'; node: Node }
  | { kind: 'vitals'; node: Node; sourceId: string }
  | { kind: 'app'; id: string; name: string };

export interface FixtureBoard extends BoardClient {
  addStarterCard(projectId: string, starter: Starter): void;
}

export function createFixtureBoardClient(world: BoardWorld): FixtureBoard {
  const now = () => new Date(FIXTURE_NOW).toISOString();
  let lastId = 0;
  const boards = new Map<string, Stored[]>();
  const boardOf = (projectId: string, path: string): Stored[] => {
    world.known(projectId, path);
    let b = boards.get(projectId);
    if (!b) {
      b = (SEEDS[projectId] ?? []).map(([title, kind, layout, window, series]) => ({ id: `card_demo${++lastId}`, title, kind, layout, window, series, created_at: now(), updated_at: now() }));
      boards.set(projectId, b);
    }
    return b;
  };

  const statOf = (app: FixtureApp | undefined, s: BoardSeriesInput) => app?.stats.find((x) => `stat:${x.id}` === s.metric);
  /** What the series points at; null when it is gone. */
  function target(projectId: string, s: BoardSeriesInput): { node: Node } | { app: FixtureApp; stat: AnalyticsStat | undefined } | null {
    if (s.source === 'device') {
      const node = world.nodes(projectId).find((n) => n.id === s.device_id);
      return node?.latest.some((m) => m.source_id === s.source_id) ? { node } : null;
    }
    const app = world.apps(projectId).find((a) => a.id === s.app_id);
    const stat = statOf(app, s);
    return !app || (s.metric.startsWith('stat:') && !stat) ? null : { app, stat };
  }
  function unitOf(s: BoardSeriesInput, stat: AnalyticsStat | undefined): string {
    if (s.source === 'device') return deviceMetricUnit(s.metric);
    const rate = s.agg === 'rate' ? '/min' : '';
    if (s.metric.startsWith('session_length')) return 'sec';
    if (!stat || stat.processor === 'live_sessions') return `sessions${rate}`;
    return s.agg === 'count' && stat.prop_key ? '' : stat.unit + rate;
  }
  const APP_NAMES: Record<string, string> = { session_count: 'Session count', session_length_avg: 'Session length', session_length_total: 'Total session length', live_sessions: 'Live sessions' };

  function view(projectId: string, c: Stored, position: number): BoardCard {
    const series = c.series.map((s) => {
      const t = target(projectId, s);
      return { ...s, unit: unitOf(s, t && 'app' in t ? t.stat : undefined), missing: !t };
    });
    return { ...c, series, position, source_missing: series.some((s) => s.missing) };
  }

  function evaluate(projectId: string, card: Pick<Stored, 'kind' | 'layout' | 'series'>, w: SeriesWindow, path: string): BoardCardData {
    const to = w.range !== undefined ? FIXTURE_NOW : Math.min(w.to, FIXTURE_NOW);
    const from = w.range !== undefined ? FIXTURE_NOW - (WINDOW_MS as Record<string, number>)[w.range]! : w.from;
    if (to <= from) throw new ApiError(400, path, 'from must be before to', 'invalid_query', 'from');
    const needs: Resolution[] = [
      w.minTier ?? 'raw',
      ...(card.series.some((s) => s.source === 'device') ? [deviceResolution(from, to, w.minTier ?? 'raw')] : []),
      ...(card.series.some((s) => s.source === 'app') ? [appResolution(w, from, to, FIXTURE_NOW)] : []),
    ];
    const resolution = RESOLUTIONS[Math.max(...needs.map((r) => RESOLUTIONS.indexOf(r)))]!;
    const step = STEP[resolution];
    const start = Math.floor(from / step) * step;
    const axis: Axis = { start, step, n: Math.max(1, Math.ceil((to - start) / step)), resolution };
    const series = card.series.map((s, index): BoardDataSeries => {
      const t = target(projectId, s);
      const stat = t && 'app' in t ? t.stat : undefined;
      const base = { index, unit: unitOf(s, stat), source: s.source, missing: !t };
      if (!t) return { ...base, label: s.label ?? s.metric, ...EMPTY };
      const name = 'node' in t ? `${t.node.name} · ${metricLabel(s.metric, deviceMetricUnit(s.metric))}` : `${t.app.name} · ${stat?.title ?? APP_NAMES[s.metric] ?? s.metric}`;
      return { ...base, label: s.label ?? name, ...('node' in t ? deviceData(card.kind, s, t.node, axis) : appData(card.kind, s, t.app, stat, axis)) };
    });
    const units = series.map((s) => ({ unit: s.unit }) as Parameters<typeof planLayout>[0][number]);
    return {
      evaluated_at: now(), kind: card.kind, resolution, bucket_sec: step / 1000,
      from: new Date(start).toISOString(), to: new Date(start + axis.n * step).toISOString(),
      layout_hint: planLayout(units, card.layout).layout, series,
    };
  }

  /** The refusals the demo can run into; the drawer offers nothing else the cloud would refuse. */
  function check(projectId: string, card: Pick<BoardCardInput, 'kind' | 'series'> & { title?: string }, path: string, before: readonly BoardSeriesInput[] = []): void {
    const refuse = (message: string, field: string) => new ApiError(400, path, message, 'invalid_request', field);
    if (card.title !== undefined && nameFault(card.title, MAX_CARD_TITLE)) throw refuse(`title must be 1 to ${MAX_CARD_TITLE} characters`, 'title');
    const max = KINDS[card.kind].series;
    if (max === 0 ? card.series.length > 0 : card.series.length < 1 || card.series.length > max) throw refuse(`a ${card.kind} card takes ${max === 4 ? '1 to 4' : max} series`, 'series');
    const keys = card.series.map((s) => JSON.stringify([s.source, s.device_id, s.source_id, s.app_id, s.metric, s.agg]));
    card.series.forEach((s, i) => {
      if (keys.indexOf(keys[i]!) !== i) throw refuse('the same series twice', `series[${i}]`);
      const kept = before.some((b) => b.source === s.source && b.device_id === s.device_id && b.source_id === s.source_id && b.app_id === s.app_id && b.metric === s.metric);
      if (!kept && !target(projectId, s)) throw refuse(`no such ${s.source}`, `series[${i}].${s.source}_id`);
    });
  }
  const find = (b: Stored[], id: string, path: string): Stored => {
    const c = b.find((x) => x.id === id);
    if (!c) throw new ApiError(404, path, 'not found', 'not_found');
    return c;
  };
  const cards = (projectId: string, b: Stored[]) => b.map((c, i) => view(projectId, c, i));

  function insert(b: Stored[], input: BoardCardInput): Stored {
    const c: Stored = {
      id: `card_demo${++lastId}`, title: input.title.trim(), kind: input.kind, layout: input.layout, window: input.window,
      series: input.series.map(toSeriesInput), created_at: now(), updated_at: now(),
    };
    b.splice(input.position ?? b.length, 0, c);
    return c;
  }

  // Only hosts created with the option get a chart. Removing a pending device releases it too.
  const awaitingVitals = new WeakSet<Node>();
  return {
    addStarterCard(projectId, starter) {
      const b = boardOf(projectId, `fixture:board/${projectId}`);
      if (starter.kind === 'device' && starter.node.role === 'agent') awaitingVitals.add(starter.node);
      if (starter.kind === 'vitals' && !awaitingVitals.delete(starter.node)) return;
      if (b.length >= DEFAULT_MAX_CARDS) return;
      switch (starter.kind) {
        case 'device':
          if (!b.some((c) => c.kind === 'fleet_health')) {
            insert(b, { title: KINDS.fleet_health.name, kind: 'fleet_health', layout: 'overlay', window: '24h', series: [] });
          }
          break;
        case 'vitals':
          insert(b, {
            title: starterCardTitle(starter.node.name, 'CPU & RAM'), kind: 'chart', layout: 'overlay', window: '24h',
            series: [
              device(starter.node.id, starter.sourceId, 'cpu_usage_percent', 'avg', 'CPU'),
              device(starter.node.id, starter.sourceId, 'memory_usage_percent', 'avg', 'RAM'),
            ],
          });
          break;
        case 'app':
          insert(b, {
            title: starterCardTitle(starter.name, 'Sessions'), kind: 'chart', layout: 'overlay', window: '7d',
            series: [
              { source: 'app', app_id: starter.id, metric: 'session_count', agg: 'count' },
              { source: 'app', app_id: starter.id, metric: 'session_length_avg', agg: 'avg' },
            ],
          });
      }
    },
    async getBoard(projectId) {
      const b = boardOf(projectId, `fixture:board/${projectId}`);
      return {
        evaluated_at: now(),
        max_cards: DEFAULT_MAX_CARDS,
        allowed_metric_ranges: ['1h', '6h', '24h', '7d', '30d', '90d', '365d'],
        fleet_health: fleetFromNodes(world.nodes(projectId), world.openIssues(projectId)),
        cards: cards(projectId, b),
      };
    },
    async getCardData(projectId, cardId, window) {
      const path = `fixture:board/${projectId}/${cardId}/data`;
      const c = find(boardOf(projectId, path), cardId, path);
      return evaluate(projectId, c, window ?? { range: c.window }, path);
    },
    async preview(projectId, input: BoardPreviewInput) {
      const path = `fixture:board/${projectId}/preview`;
      boardOf(projectId, path);
      // A series whose source is gone is answered as missing, not refused.
      check(projectId, input, path, input.series);
      return evaluate(projectId, { ...input, layout: input.layout ?? 'overlay', series: input.series.map(toSeriesInput) }, input.window, path);
    },
    async createCard(projectId, input) {
      const path = `fixture:board/${projectId}/cards`;
      const b = boardOf(projectId, path);
      if (b.length >= DEFAULT_MAX_CARDS) throw new ApiError(409, path, `a board holds at most ${DEFAULT_MAX_CARDS} cards`, 'conflict');
      check(projectId, input, path);
      const c = insert(b, input);
      return view(projectId, c, b.indexOf(c));
    },
    async updateCard(projectId, cardId, patch) {
      const path = `fixture:board/${projectId}/cards/${cardId}`;
      const b = boardOf(projectId, path);
      const c = find(b, cardId, path);
      const next = { ...c, ...patch, series: (patch.series ?? c.series).map(toSeriesInput) };
      check(projectId, next, path, c.series);
      // A second apart, so that a change is told from none although the demo's clock stands still.
      Object.assign(c, next, { title: next.title.trim(), updated_at: new Date((toMs(c.updated_at) ?? FIXTURE_NOW) + 1000).toISOString() });
      return view(projectId, c, b.indexOf(c));
    },
    async deleteCard(projectId, cardId) {
      const path = `fixture:board/${projectId}/cards/${cardId}`;
      const b = boardOf(projectId, path);
      b.splice(b.indexOf(find(b, cardId, path)), 1);
    },
    async reorderCards(projectId, cardIds) {
      const path = `fixture:board/${projectId}/order`;
      const b = boardOf(projectId, path);
      if (cardIds.length !== b.length || new Set(cardIds).size !== b.length || !b.every((c) => cardIds.includes(c.id))) {
        throw new ApiError(400, path, 'card_ids must name every card once', 'invalid_request', 'card_ids');
      }
      b.sort((x, y) => cardIds.indexOf(x.id) - cardIds.indexOf(y.id));
      return cards(projectId, b);
    },
  };
}
