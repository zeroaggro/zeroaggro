/**
 * Pure rules of the project board (#278, docs/adr/0018-project-board.md, approved mockup
 * docs/mockups/zeroaggro-project-workspace.html): what a card can show, how its numbers read, and
 * the draft behind the Add / Edit card drawer. No Vue, no I/O.
 */
import { toSeriesInput, type BoardCardInput, type BoardCardPatch } from '../api/board';
import {
  BOARD_WINDOWS,
  type BoardAgg,
  type BoardBreakdown,
  type BoardCard,
  type BoardCardData,
  type BoardDataSeries,
  type BoardKind,
  type BoardLayout,
  type BoardSeriesInput,
  type BoardWindow,
  type FleetDevice,
  type FleetHealth,
} from '../api/boardWire';
import type { AnalyticsStat } from '../api/analyticsWire';
import { ApiError, changeOutcomeUnknown } from '../api/errors';
import { coreNumber, diskLabels, metricLabel } from '../api/map';
import type { Issue, Node } from '../api/types';
import type { IconName } from '../components/icons';
import { formatCount, formatDuration, versionLabel } from './analytics';
import type { TimeWindow } from './analyticsQuery';
import { formatMillis, formatStatNumber, PROCESSORS } from './analyticsBoard';
import { formatMetricValue, formatUtcDayMonth, toMs } from './format';
import { nodeForIssue } from './issues';
import { nameFault } from './names';
import { plural } from './project';
import { normalizeSeverity, SEVERITY_ORDER } from './severity';
import { appPresets, devicePresets, MAX_OVERLAY_UNITS, MAX_ZOOM_SERIES, presetOf, type PresetId, type ZoomPreset, type ZoomSeries } from './zoomChart';
import { atSampleInterval } from './zoomSeries';

/** store: characters of a card's title and of a series' label. */
export const MAX_CARD_TITLE = 80;
export const MAX_SERIES_LABEL = 80;
/** store.MaxBoardCards: what a board holds until it told its own cap. */
export const DEFAULT_MAX_CARDS = 24;
export const DEFAULT_WINDOW: BoardWindow = '24h';

/* ───────── Kinds ───────── */

export interface KindSpec {
  name: string;
  description: string;
  icon: IconName;
  /** How many series it takes. */
  series: 0 | 1 | typeof MAX_ZOOM_SERIES;
}
export const KINDS: Readonly<Record<BoardKind, KindSpec>> = {
  chart: { name: 'Zoomable chart', description: 'Zoom, pan and brush. Up to 4 series.', icon: 'line', series: MAX_ZOOM_SERIES },
  kpi: { name: 'KPI number', description: 'One number with a small trend.', icon: 'hash', series: 1 },
  breakdown: { name: 'Breakdown', description: 'By version, CPU core, disk, folder or property.', icon: 'bars', series: 1 },
  distribution: { name: 'Distribution', description: 'Percentiles, average, min and max.', icon: 'dist', series: 1 },
  fleet_health: { name: 'Fleet Health', description: 'Healthy versus failing devices.', icon: 'heartbeat', series: 0 },
};
export const KIND_ORDER: readonly BoardKind[] = ['chart', 'kpi', 'breakdown', 'distribution', 'fleet_health'];

/* ───────── Aggregations ───────── */

export const AGGS: Readonly<Record<BoardAgg, { label: string; short: string; help: string }>> = {
  avg: { label: 'Average', short: 'avg', help: 'the mean over each bucket' },
  min: { label: 'Minimum', short: 'min', help: 'the lowest value' },
  max: { label: 'Maximum', short: 'max', help: 'the highest value' },
  sum: { label: 'Sum', short: 'sum', help: 'all values added up' },
  latest: { label: 'Latest value', short: 'latest', help: 'the newest sample; a chart draws the average' },
  count: { label: 'Count', short: 'count', help: 'how many there were' },
  total: { label: 'Total', short: 'total', help: 'everything added up' },
  p50: { label: 'Median (p50)', short: 'p50', help: 'half of the values are lower' },
  p90: { label: 'p90', short: 'p90', help: '90 % of the values are lower' },
  p95: { label: 'p95', short: 'p95', help: '95 % of the values are lower' },
  live: { label: 'Active now', short: 'now', help: 'sessions active right now' },
  rate: { label: 'Per minute', short: 'per minute', help: 'the total divided by the minutes' },
};
const DEVICE_AGGS: readonly BoardAgg[] = ['avg', 'min', 'max', 'sum', 'latest'];
const VALUE_AGGS: readonly BoardAgg[] = ['avg', 'min', 'max', 'p50', 'p90', 'p95'];
const LIVE_AGGS: readonly BoardAgg[] = ['live', 'avg', 'min', 'max'];
/** Their buckets add up; the others are levels. */
const ADDITIVE: readonly BoardAgg[] = ['count', 'total', 'sum'];

/** The aggregations of an app metric in the server's order, its default first; null for a stat that isn't known. */
function appAggs(metric: string, stat: Pick<AnalyticsStat, 'processor'> | undefined, kind: BoardKind): readonly BoardAgg[] | null {
  switch (metric) {
    case 'session_count':
      return kind === 'breakdown' ? ['count', 'total'] : ['count', 'total', 'rate'];
    case 'session_length_avg':
      return [...VALUE_AGGS, 'sum', 'total'];
    case 'session_length_total':
      return ['total', 'sum'];
    case 'live_sessions':
      return LIVE_AGGS;
  }
  switch (stat?.processor) {
    case 'live_sessions':
      return LIVE_AGGS;
    case 'sum':
      return ['sum', 'total', 'count', ...VALUE_AGGS, 'rate'];
    case 'count':
      return ['count', 'total', 'rate'];
    case 'stats':
      return [...VALUE_AGGS, 'sum', 'total', 'count', 'rate'];
    case 'breakdown':
      return ['total'];
    default:
      return null;
  }
}

/* ───────── What a project can show ───────── */

export interface DeviceMetric {
  source_id: string;
  metric: string;
}
export interface CatalogDevice {
  id: string;
  name: string;
  role: Node['role'];
  /** What it reported last; empty before its first sample. */
  metrics: readonly DeviceMetric[];
}
export interface CatalogApp {
  id: string;
  name: string;
  /** The stats of its board; null while they load. */
  stats: readonly AnalyticsStat[] | null;
}
export interface BoardCatalog {
  devices: readonly CatalogDevice[];
  apps: readonly CatalogApp[];
}

export function catalogDevices(nodes: readonly Pick<Node, 'id' | 'name' | 'role' | 'latest'>[]): CatalogDevice[] {
  return nodes.map((n) => ({ id: n.id, name: n.name, role: n.role, metrics: n.latest.map((m) => ({ source_id: m.source_id, metric: m.metric_name })) }));
}

/** The unit of a device metric is the end of its name, as on the server. */
export function deviceMetricUnit(metric: string): string {
  return /_(percent|bytes|seconds|count)$/.exec(metric)?.[1] ?? '';
}

/** The metric families of a breakdown card. */
export const CORE_FAMILY = 'cpu_core_*_usage_percent';
const FAMILIES: readonly { pattern: string; matches: (metric: string) => boolean; label: string; short: string }[] = [
  { pattern: 'disk_*_usage_percent', matches: (m) => /^disk_.+_usage_percent$/.test(m), label: 'All disks · usage', short: 'Disk usage' },
  { pattern: 'disk_*_used_bytes', matches: (m) => /^disk_.+_used_bytes$/.test(m), label: 'All disks · used space', short: 'Used disk space' },
  { pattern: 'disk_*_total_bytes', matches: (m) => /^disk_.+_total_bytes$/.test(m), label: 'All disks · size', short: 'Disk size' },
  { pattern: 'folder_*_size_bytes', matches: (m) => /^folder_.+_size_bytes$/.test(m), label: 'All folders · size', short: 'Folder size' },
  { pattern: CORE_FAMILY, matches: (m) => coreNumber(m) !== null, label: 'All CPU cores · usage', short: 'CPU core usage' },
];

const SESSION_LABELS: Readonly<Record<string, string>> = {
  session_count: 'Session count',
  session_length_avg: 'Session length',
  session_length_total: 'Total session length',
  live_sessions: 'Live sessions',
};
const STAT_PREFIX = 'stat:';

export interface MetricChoice {
  /** Unique within one device or app. */
  id: string;
  metric: string;
  source_id?: string;
  label: string;
  /** Without what the select already says ("Disk usage" for "All disks · usage"). */
  short: string;
}

const deviceChoice = (m: DeviceMetric, label: string, short = label): MetricChoice => ({ id: `${m.source_id}|${m.metric}`, ...m, label, short });

function deviceChoices(d: CatalogDevice, kind: BoardKind): MetricChoice[] {
  const sources = [...new Set(d.metrics.map((m) => m.source_id))];
  if (kind === 'breakdown') {
    return FAMILIES.flatMap((f) => {
      const owners = sources.filter((s) => d.metrics.some((m) => m.source_id === s && f.matches(m.metric)));
      return owners.map((source_id) =>
        deviceChoice({ source_id, metric: f.pattern }, owners.length > 1 ? `${f.label} · ${source_id}` : f.label, f.short));
    });
  }
  const label = (m: DeviceMetric) => metricLabel(m.metric, deviceMetricUnit(m.metric));
  const rank = (m: MetricChoice) => {
    if (m.metric === 'cpu_usage_percent') return 0;
    if (m.metric === 'memory_usage_percent') return 1;
    if (m.metric === 'memory_used_bytes') return 2;
    const core = coreNumber(m.metric);
    return core === null ? 3 : 4 + core;
  };
  const names = d.metrics.map(label);
  return d.metrics
    .map((m, i) => {
      const name = names[i]!;
      // Two sources, or two units, may give the same words.
      const twice = names.filter((n) => n === name).length > 1;
      return deviceChoice(m, twice ? `${name} · ${m.metric} · ${m.source_id}` : name, name);
    })
    .sort((a, b) => rank(a) - rank(b) || a.label.localeCompare(b.label));
}

function appChoices(a: CatalogApp, kind: BoardKind): MetricChoice[] {
  const session = Object.keys(SESSION_LABELS).filter((m) => {
    if (kind === 'breakdown') return m === 'session_count';
    return kind !== 'distribution' || m === 'session_length_avg';
  });
  const stats = (a.stats ?? []).filter((s) => {
    if (kind === 'breakdown') return s.processor === 'breakdown';
    if (kind === 'distribution') return s.processor === 'sum' || s.processor === 'stats';
    return s.processor !== 'breakdown';
  });
  return [
    ...session.map((m) => ({ id: m, metric: m, label: kind === 'breakdown' ? 'Sessions by version' : SESSION_LABELS[m]!, short: kind === 'breakdown' ? 'Sessions by version' : SESSION_LABELS[m]! })),
    ...stats.map((s) => ({ id: STAT_PREFIX + s.id, metric: STAT_PREFIX + s.id, label: `${s.title} · ${PROCESSORS[s.processor].name}`, short: s.title })),
  ];
}

const deviceOf = (c: BoardCatalog, s: BoardSeriesInput) => c.devices.find((d) => d.id === s.device_id);
const appOf = (c: BoardCatalog, s: BoardSeriesInput) => c.apps.find((a) => a.id === s.app_id);
const statOf = (c: BoardCatalog, s: BoardSeriesInput) => appOf(c, s)?.stats?.find((x) => STAT_PREFIX + x.id === s.metric);
const choiceId = (s: BoardSeriesInput) => (s.source === 'device' ? `${s.source_id}|${s.metric}` : s.metric);

/** What the row's device or app offers a card of this kind. */
export function metricChoices(s: BoardSeriesInput, kind: BoardKind, c: BoardCatalog): MetricChoice[] {
  if (s.source === 'device') {
    const d = deviceOf(c, s);
    return d ? deviceChoices(d, kind) : [];
  }
  const a = appOf(c, s);
  return a ? appChoices(a, kind) : [];
}
export const chosenMetric = choiceId;

/** What can be done with the series' values on this kind of card. Never empty for a known metric. */
export function aggChoices(s: BoardSeriesInput, kind: BoardKind, c: BoardCatalog): readonly BoardAgg[] {
  const all = s.source === 'device' ? DEVICE_AGGS : appAggs(s.metric, statOf(c, s), kind);
  if (!all) return s.agg ? [s.agg] : [];
  // A distribution describes the values themselves, in their unit.
  return kind === 'distribution' ? all.filter((a) => a !== 'count' && a !== 'rate') : all;
}

/** "eu-1" or "Starfall"; null when the project has it no more. */
export function entityName(s: BoardSeriesInput, c: BoardCatalog): string | null {
  return (s.source === 'device' ? deviceOf(c, s)?.name : appOf(c, s)?.name) ?? null;
}

/** "CPU", "Session length", "Coins Spent". `sent` is what the server calls the series ("Starfall · Coins Spent"), for a catalog without the app's stats. */
export function metricName(s: BoardSeriesInput, kind: BoardKind, c: BoardCatalog, sent = ''): string {
  if (s.source === 'device') {
    return FAMILIES.find((f) => f.pattern === s.metric)?.short ?? metricLabel(s.metric, deviceMetricUnit(s.metric));
  }
  if (kind === 'breakdown' && s.metric === 'session_count') return 'Sessions by version';
  const app = `${entityName(s, c)} · `;
  return SESSION_LABELS[s.metric] ?? statOf(c, s)?.title ?? ((sent.startsWith(app) ? sent.slice(app.length) : sent) || 'App stat');
}

/* ───────── Units and numbers ───────── */

export interface ValueLook {
  /** Names the Y-axis: series with the same one share it. */
  axis: string;
  /** Text after a formatted value; "" when the format says it all. */
  suffix: string;
  /** Turns the API's value into the chart's, whose round numbers are the axis labels. */
  scale: number;
  format: (scaled: number) => string;
  max?: number;
}
const compact = (v: number) => formatStatNumber(v, 'compact', 'dist');
const wholeHours = (h: number) => (h < 100 ? h.toFixed(1) : compact(Math.round(h)));

/** How the values of a series read. `unit` is the API's; a chart's axis can be finer than that. */
export function valueLook(unit: string, s: Pick<BoardSeriesInput, 'metric' | 'agg'>): ValueLook {
  const additive = s.agg !== undefined && ADDITIVE.includes(s.agg);
  switch (unit) {
    case 'percent':
      // Samples added up have no ceiling of 100.
      return { axis: '%', suffix: '', scale: 1, format: (v) => formatMetricValue(v, 'percent'), ...(s.agg === 'sum' ? {} : { max: 100 }) };
    case 'bytes':
      return { axis: 'bytes', suffix: '', scale: 1, format: (v) => formatMetricValue(v, 'bytes') };
    case 'seconds':
      return { axis: 'seconds', suffix: '', scale: 1, format: (v) => formatMetricValue(v, 'seconds') };
    case 'count':
      return { axis: 'count', suffix: '', scale: 1, format: compact };
    case 'sec':
      return additive || s.metric === 'session_length_total'
        ? { axis: 'hours', suffix: 'h', scale: 1 / 3600, format: wholeHours }
        : { axis: 'minutes', suffix: '', scale: 1 / 60, format: (v) => formatDuration(v * 60_000) };
    case 'ms':
      return { axis: 'time', suffix: '', scale: 1, format: formatMillis };
    case '':
      // 94 players and 60 TPS don't compare: a metric without a unit has an axis of its own.
      return { axis: s.metric.startsWith(STAT_PREFIX) ? 'value' : metricLabel(s.metric, ''), suffix: '', scale: 1, format: compact };
    default:
      return { axis: unit, suffix: unit, scale: 1, format: s.agg === 'rate' ? (v) => formatStatNumber(v, 'compact', 'rate') : compact };
  }
}

/** A value of the API in words: the number, and the unit that stands apart from it. */
export function valueText(look: ValueLook, value: number | null | undefined): string {
  return value === null || value === undefined ? '—' : look.format(value * look.scale);
}
const withSuffix = (look: ValueLook, value: number) => [valueText(look, value), look.suffix].filter(Boolean).join(' ');

/** The unit the server will give a draft's series, or null when it can't be told yet. */
export function draftUnit(s: BoardSeriesInput, c: BoardCatalog): string | null {
  if (s.source === 'device') return deviceMetricUnit(s.metric);
  const rate = s.agg === 'rate' ? '/min' : '';
  if (s.metric === 'session_count' || s.metric === 'live_sessions') return `sessions${rate}`;
  if (s.metric === 'session_length_avg' || s.metric === 'session_length_total') return 'sec';
  const stat = statOf(c, s);
  if (!stat) return null;
  if (stat.processor === 'live_sessions') return 'sessions';
  // Counting the events of a measured stat gives a number of events, not of its unit.
  if (s.agg === 'count' && stat.prop_key) return '';
  return stat.unit + rate;
}

/* ───────── Charts ───────── */

/** The series a card's answer draws, on the shared chart. Those whose source is gone are left out. */
export function chartSeries(data: BoardCardData, specs: readonly BoardSeriesInput[]): ZoomSeries[] {
  const stepMs = data.bucket_sec * 1000;
  return data.series.flatMap((d) => {
    const spec = specs[d.index];
    if (!spec || d.missing || !d.points.length) return [];
    const look = valueLook(d.unit, spec);
    const agg = spec.agg;
    const series: ZoomSeries = {
      id: String(d.index),
      // The server's default is "device · wire_name". Keep the device and any explicit label.
      label: spec.source === 'device' && !spec.label && d.label.endsWith(` · ${spec.metric}`)
        ? d.label.slice(0, -spec.metric.length) + metricLabel(spec.metric, d.unit)
        : d.label,
      unit: look.axis,
      suffix: look.suffix,
      kind: agg !== undefined && ADDITIVE.includes(agg) ? 'count' : 'gauge',
      format: look.format,
      ...(look.max === undefined ? {} : { max: look.max }),
      inView: d.summary.in_view === null ? null : d.summary.in_view * look.scale,
      ...(agg === undefined || agg === 'avg' || ADDITIVE.includes(agg) ? {} : { inViewLabel: agg === 'latest' ? 'latest' : `${AGGS[agg === 'live' ? 'avg' : agg].short} in view` }),
      startMs: toMs(d.points[0]!.ts) ?? 0,
      stepMs,
      values: d.points.map((p) => (p.value === null ? null : p.value * look.scale)),
    };
    // Raw buckets are 30 s wide, but most agents sample every minute.
    return [data.resolution === 'raw' && d.source === 'device' ? atSampleInterval(series) : series];
  });
}

/** Which windows a card can have: a plan limits what its devices keep; app rollups last a year on every plan. */
export function windowAllowed(w: BoardWindow, series: readonly Pick<BoardSeriesInput, 'source'>[], allowed: readonly string[]): boolean {
  return allowed.includes(w) || !series.some((s) => s.source === 'device');
}

export function cardPresets(series: readonly Pick<BoardSeriesInput, 'source'>[], allowed: readonly string[]): ZoomPreset[] {
  return series.some((s) => s.source === 'device') ? devicePresets(allowed, false) : appPresets();
}

/** The longest window of the plan: "30d". */
export function planCeiling(allowed: readonly string[]): BoardWindow | null {
  return [...BOARD_WINDOWS].reverse().find((w) => allowed.includes(w)) ?? null;
}

const WINDOW_WORDS: Readonly<Record<BoardWindow, string>> = {
  '1h': 'last hour', '24h': 'last 24 h', '7d': 'last 7 days', '30d': 'last 30 days', '90d': 'last 90 days', '365d': 'last year',
};
export const windowWords = (w: BoardWindow) => WINDOW_WORDS[w];
export const windowLabel = (w: BoardWindow) => (w === '365d' ? '1y' : w);

/* ───────── KPI ───────── */

export interface KpiCell {
  label: string;
  value: string;
}
export interface KpiFace {
  value: string;
  suffix: string;
  /** What the number is: "avg · last 24 h". */
  sub: string;
  live: boolean;
  cells: KpiCell[];
  /** The trend, null where a bucket has no data. */
  trend: (number | null)[];
  bars: boolean;
  from: string;
  to: string;
}

export function kpiFace(d: BoardDataSeries, spec: BoardSeriesInput, data: Pick<BoardCardData, 'from' | 'to'>, window: BoardWindow): KpiFace {
  const look = valueLook(d.unit, spec);
  const agg = spec.agg ?? 'avg';
  const live = agg === 'live';
  const current = live || agg === 'latest';
  const s = d.summary;
  const cell = (label: string, v: number | undefined): KpiCell[] => (v === undefined ? [] : [{ label, value: withSuffix(look, v) }]);
  const from = toMs(data.from) ?? 0;
  const to = toMs(data.to) ?? 0;
  const clock = (ms: number) => `${new Date(ms).toISOString().slice(11, 16)} UTC`;
  return {
    value: valueText(look, current ? s.latest : s.in_view),
    suffix: look.suffix,
    sub: live ? 'active right now' : current ? 'newest sample' : `${AGGS[agg].short} · ${windowWords(window)}`,
    live,
    cells: [
      ...cell('Today so far', s.today),
      ...cell('Yesterday', s.yesterday),
      ...cell('All time', s.all_time),
      ...cell('Peak · 24 h', s.peak_24h),
      ...cell('Avg · 24 h', s.avg_24h),
    ],
    trend: d.points.map((p) => p.value),
    bars: ADDITIVE.includes(agg),
    from: to - from >= 2 * 86_400_000 ? formatUtcDayMonth(from) : clock(from),
    to: 'now',
  };
}

/** `n` values from many, for a trend a few hundred pixels wide: sums of counts, averages of levels. */
export function squeeze(values: readonly (number | null)[], n: number, sum: boolean): number[] {
  const per = Math.max(1, Math.ceil(values.length / n));
  const out: number[] = [];
  for (let i = 0; i < values.length; i += per) {
    const known = values.slice(i, i + per).filter((v) => v !== null);
    if (!known.length) {
      if (sum) out.push(0);
      continue;
    }
    const total = known.reduce((a, b) => a + b, 0);
    out.push(sum ? total : total / known.length);
  }
  return out;
}

/* ───────── Breakdown and distribution ───────── */

export interface BreakdownRow {
  id: string;
  label: string;
  value: string;
  /** "42%" of the total; "" where the rows don't add up to one. */
  share: string;
  /** Percent of the longest bar, or of 100 for percentages. */
  width: number;
  warn: boolean;
  other: boolean;
}

/** A disk or folder this full turns to the warning colour, as on the device's page. */
const WARN_PERCENT = 80;

export function breakdownRows(b: BoardBreakdown, unit: string, spec: BoardSeriesInput): BreakdownRow[] {
  const look = valueLook(unit, spec);
  // A disk's label is its slug, which ends in a hash that only tells equal names apart.
  const disks = spec.source === 'device' && spec.metric.startsWith('disk_') ? diskLabels(b.rows.map((r) => r.label)) : null;
  const name = (label: string) => {
    if (spec.source === 'app' && spec.metric === 'session_count') return versionLabel(label);
    if (spec.metric === CORE_FAMILY) return `Core ${label}`;
    return (disks?.get(label) ?? label) || '(empty)';
  };
  const rows = b.rows.map((r, i) => ({ id: `${i}:${r.label}`, label: name(r.label), n: r.value, other: false }));
  if (b.other !== null && b.other > 0) rows.push({ id: 'other', label: 'Other', n: b.other, other: true });
  const max = look.max ?? Math.max(...rows.map((r) => r.n), 0);
  return rows.map(({ n, ...r }) => ({
    ...r,
    value: withSuffix(look, n),
    share: b.total ? `${Math.round((n / b.total) * 100)}%` : '',
    width: max > 0 ? Math.min(100, Math.max(0, (n / max) * 100)) : 0,
    warn: unit === 'percent' && n >= WARN_PERCENT,
  }));
}
export function breakdownTotal(b: BoardBreakdown, unit: string, spec: BoardSeriesInput): string | null {
  return b.total === null ? null : withSuffix(valueLook(unit, spec), b.total);
}

export function distributionFigures(d: BoardDataSeries, spec: BoardSeriesInput): { label: string; value: string }[] {
  const x = d.distribution;
  if (!x) return [];
  // The figures describe single values, whatever the series' own aggregation is.
  const look = valueLook(d.unit, { metric: spec.metric, agg: 'avg' });
  const f = (v: number) => valueText(look, v);
  return [
    { label: 'min', value: f(x.min) },
    { label: 'p50', value: f(x.p50) },
    { label: 'avg', value: f(x.avg) },
    { label: 'p90', value: f(x.p90) },
    { label: 'p95', value: f(x.p95) },
    { label: 'max', value: f(x.max) },
    { label: 'count', value: formatCount(x.count) },
  ];
}

/* ───────── Fleet health ───────── */

export type FleetTone = 'ok' | 'warn' | 'crit' | 'pend';

export function fleetDeviceTone(d: FleetDevice): FleetTone {
  if (d.status === 'missing') return 'crit';
  if (d.open_issues > 0) return d.worst_severity === 'critical' ? 'crit' : 'warn';
  return d.status === 'never_seen' ? 'pend' : 'ok';
}
export function fleetDeviceText(d: FleetDevice): string {
  const state = { ok: 'healthy', late: 'late', missing: 'unreachable', never_seen: 'waiting for its first heartbeat' }[d.status];
  return d.open_issues ? `${state}, ${plural(d.open_issues, 'open issue', 'open issues')}` : state;
}

export interface FleetFace {
  tone: FleetTone;
  title: string;
  sub: string;
}
/** The one line everybody reads first. `noun`: "devices", "LAN devices". */
export function fleetFace(f: FleetHealth, noun = 'devices'): FleetFace {
  if (!f.total_devices) return { tone: 'pend', title: 'No devices yet', sub: 'Add a device to see its health here.' };
  const tones = f.devices.map(fleetDeviceTone);
  const missing = f.devices.filter((d) => d.status === 'missing').length;
  const waiting = f.devices.filter((d) => d.status === 'never_seen').length;
  const affected = f.devices.filter((d) => d.open_issues > 0 && d.status !== 'missing').length;
  const sub = [
    `${f.healthy_devices} / ${f.total_devices} ${noun} healthy`,
    missing ? `${missing} unreachable` : '',
    affected ? `${affected} with open issues` : '',
    waiting ? `${waiting} waiting for a first heartbeat` : '',
  ].filter(Boolean).join(' · ');
  if (tones.includes('crit')) return { tone: 'crit', title: 'Critical', sub };
  if (tones.includes('warn')) return { tone: 'warn', title: 'Degraded', sub };
  if (waiting) return { tone: 'pend', title: `${f.healthy_devices} / ${f.total_devices}`, sub };
  // Something without a device, such as a public check, can still be open.
  return { tone: 'ok', title: f.open_issues ? 'Devices healthy' : 'All good', sub };
}

/** The fleet as a relay shows it: the cloud's `fleet_health`, from what the relay does serve. */
export function fleetFromNodes(nodes: readonly Node[], openIssues: readonly Issue[]): FleetHealth {
  const worst = (list: readonly Issue[]) => SEVERITY_ORDER.find((s) => list.some((i) => normalizeSeverity(i.severity) === s)) ?? null;
  const devices = nodes.map((n): FleetDevice => {
    const own = openIssues.filter((i) => nodeForIssue(i, nodes)?.id === n.id);
    return { id: n.id, name: n.name, kind: n.role, status: n.status, open_issues: own.length, worst_severity: worst(own) };
  });
  const relays = devices.filter((d) => d.kind === 'relay').length;
  return {
    total_devices: devices.length,
    healthy_devices: devices.filter((d) => d.status === 'ok' || d.status === 'late').length,
    agents: devices.length - relays,
    relays,
    open_issues: openIssues.length,
    worst_severity: worst(openIssues),
    devices,
  };
}

/* ───────── Draft ───────── */

/** A row of the series builder. */
export interface SeriesDraft extends BoardSeriesInput {
  /** Stays with the row while its fields change. */
  key: number;
  /** Saved, but its device, app or stat is gone. It is kept until it is replaced or removed. */
  missing: boolean;
}
export interface CardDraft {
  kind: BoardKind;
  /** Empty stands for the suggested one. */
  title: string;
  window: BoardWindow;
  layout: BoardLayout;
  series: readonly SeriesDraft[];
}
/** Where the drawer starts when something is pinned. */
export interface CardSeed {
  kind: BoardKind;
  title?: string;
  window?: BoardWindow;
  layout?: BoardLayout;
  series?: readonly BoardSeriesInput[];
}

let lastKey = 0;
const row = (s: BoardSeriesInput, missing = false): SeriesDraft => ({ ...toSeriesInput(s), key: ++lastKey, missing });

export function draftOfCard(card: BoardCard): CardDraft {
  return { kind: card.kind, title: card.title, window: card.window, layout: card.layout, series: card.series.map((s) => row(s, s.missing)) };
}
export function draftOfSeed(seed: CardSeed): CardDraft {
  return {
    kind: seed.kind,
    title: seed.title ?? '',
    window: seed.window ?? DEFAULT_WINDOW,
    layout: seed.layout ?? (seed.kind === 'chart' && (seed.series?.length ?? 0) > 1 ? 'stacked' : 'overlay'),
    series: (seed.series ?? []).slice(0, KINDS[seed.kind].series).map((s) => row(s)),
  };
}

/** The first choice of a device or app for a card of this kind, or null when it has none. */
function firstOf(kind: BoardKind, c: BoardCatalog, target: BoardSeriesInput, taken: readonly BoardSeriesInput[] = []): BoardSeriesInput | null {
  const used = new Set(taken.map((s) => `${s.source}:${s.device_id ?? s.app_id}:${choiceId(s)}`));
  const pick = metricChoices(target, kind, c).find((m) => !used.has(`${target.source}:${target.device_id ?? target.app_id}:${m.id}`));
  return pick ? withMetric(target, pick, kind, c) : null;
}

const atDevice = (id: string): BoardSeriesInput => ({ source: 'device', device_id: id, metric: '' });
const atApp = (id: string): BoardSeriesInput => ({ source: 'app', app_id: id, metric: '' });
const anywhere = (c: BoardCatalog) => [...c.devices.map((d) => atDevice(d.id)), ...c.apps.map((a) => atApp(a.id))];

/** The aggregation a new series starts with: disks and headline numbers are about now, the rest is averaged. */
function defaultAgg(s: BoardSeriesInput, kind: BoardKind, c: BoardCatalog): BoardAgg | undefined {
  const all = aggChoices(s, kind, c);
  if (s.source === 'device' && (kind === 'kpi' || kind === 'breakdown')) return 'latest';
  return all[0];
}

function withMetric(s: BoardSeriesInput, m: MetricChoice, kind: BoardKind, c: BoardCatalog): BoardSeriesInput {
  const next: BoardSeriesInput = { ...s, metric: m.metric, ...(s.source === 'device' ? { source_id: m.source_id } : {}) };
  const agg = next.agg && aggChoices(next, kind, c).includes(next.agg) ? next.agg : defaultAgg(next, kind, c);
  return { ...next, agg };
}

/** The row after its metric was chosen. The aggregation stays if the new metric has it. */
export function chooseMetric(r: SeriesDraft, id: string, kind: BoardKind, c: BoardCatalog): SeriesDraft {
  const m = metricChoices(r, kind, c).find((x) => x.id === id);
  return m ? { ...withMetric(r, m, kind, c), key: r.key, missing: false } : r;
}

/** The row after its device or app was chosen: the same metric if that one has it, else its first. */
export function chooseEntity(r: SeriesDraft, source: BoardSeriesInput['source'], id: string, kind: BoardKind, c: BoardCatalog): SeriesDraft {
  const target: BoardSeriesInput = { ...(source === 'device' ? atDevice(id) : atApp(id)), ...(r.agg && r.source === source ? { agg: r.agg } : {}), ...(r.label ? { label: r.label } : {}) };
  const same = r.source === source ? metricChoices(target, kind, c).find((m) => m.metric === r.metric) : undefined;
  const next = same ? withMetric(target, same, kind, c) : (firstOf(kind, c, target) ?? target);
  return { ...next, key: r.key, missing: false };
}

/** One more row: the next metric of the last row's device or app, else the first unused one anywhere; null when there is none. */
export function nextSeries(d: CardDraft, c: BoardCatalog): SeriesDraft | null {
  const last = d.series[d.series.length - 1];
  const start = last ? [last.source === 'device' ? atDevice(last.device_id ?? '') : atApp(last.app_id ?? '')] : [];
  for (const target of [...start, ...anywhere(c)]) {
    const s = firstOf(d.kind, c, target, d.series);
    if (s) return row(s);
  }
  return null;
}

/** The draft as another kind of card. Rows that don't fit it move to the nearest thing that does. */
export function withKind(d: CardDraft, kind: BoardKind, c: BoardCatalog): CardDraft {
  const rows = d.series.slice(0, KINDS[kind].series).map((r) => {
    if (r.missing) return r;
    const m = metricChoices(r, kind, c).find((x) => x.id === choiceId(r));
    const fit = m ? withMetric(r, m, kind, c) : [r.source === 'device' ? atDevice(r.device_id ?? '') : atApp(r.app_id ?? ''), ...anywhere(c)].map((t) => firstOf(kind, c, t)).find((x) => x !== null);
    return fit ? { ...fit, ...(r.label ? { label: r.label } : {}), key: r.key, missing: false } : r;
  });
  const next: CardDraft = { ...d, kind, series: rows };
  if (KINDS[kind].series === 0 || rows.length) return next;
  const first = nextSeries(next, c);
  return { ...next, series: first ? [first] : [] };
}

/** What a new card starts as: the first app's sessions, else the first device's CPU, else the fleet. */
export function defaultDraft(c: BoardCatalog): CardDraft {
  const app = c.apps[0];
  const seriesDraft = app ? firstOf('chart', c, atApp(app.id)) : c.devices.map((d) => firstOf('chart', c, atDevice(d.id))).find((s) => s !== null);
  return draftOfSeed(seriesDraft ? { kind: 'chart', window: app ? '30d' : '24h', series: [seriesDraft] } : { kind: 'fleet_health' });
}

/** Whether the project has anything this kind of card could show. */
export function kindAvailable(kind: BoardKind, c: BoardCatalog): boolean {
  return kind === 'fleet_health' || anywhere(c).some((t) => metricChoices(t, kind, c).length > 0);
}

const clip = (s: string, max: number) => ([...s].length > max ? `${[...s].slice(0, max - 1).join('')}…` : s);

/** Leave the metric readable even when the device or app name fills the whole title. */
export function starterCardTitle(name: string, metric: string): string {
  const suffix = ` · ${metric}`;
  const room = MAX_CARD_TITLE - [...suffix].length;
  return ([...name].length > room ? `${[...name].slice(0, room - 1).join('').trimEnd()}…` : name) + suffix;
}

/** "Fleet Health", "eu-1 · CPU", "eu-1 · CPU & RAM", "CPU, Session count & Live sessions". */
export function suggestCardTitle(d: Pick<CardDraft, 'kind' | 'series'>, c: BoardCatalog): string {
  if (d.kind === 'fleet_health') return KINDS.fleet_health.name;
  if (!d.series.length) return KINDS[d.kind].name;
  const names = [...new Set(d.series.map((s) => s.label || metricName(s, d.kind, c)))];
  const list = names.length > 1 ? `${names.slice(0, -1).join(', ')} & ${names[names.length - 1]}` : names[0]!;
  const entities = [...new Set(d.series.map((s) => `${s.source}:${s.device_id ?? s.app_id}`))];
  const entity = entities.length === 1 ? entityName(d.series[0]!, c) : null;
  return clip(entity && d.series[0]!.source === 'device' ? `${entity} · ${list}` : list, MAX_CARD_TITLE);
}

/** The axes the draft's series need, in order; null for one whose unit isn't known. */
export function draftAxes(series: readonly BoardSeriesInput[], c: BoardCatalog): (string | null)[] {
  return series.map((s) => {
    const unit = draftUnit(s, c);
    return unit === null ? null : valueLook(unit, s).axis;
  });
}

export interface LayoutAdvice {
  /** What the card will really use. */
  layout: BoardLayout;
  overlayAllowed: boolean;
  text: string;
}
export function layoutAdvice(d: CardDraft, c: BoardCatalog): LayoutAdvice {
  const units = [...new Set(draftAxes(d.series, c).filter((u) => u !== null))];
  if (d.series.length < 2) return { layout: d.layout, overlayAllowed: true, text: 'Add a second series to compare them on one time axis, for example CPU and RAM next to the session count.' };
  if (units.length > MAX_OVERLAY_UNITS) {
    return { layout: 'stacked', overlayAllowed: false, text: `${units.length} units (${units.join(', ')}): Overlay draws at most ${MAX_OVERLAY_UNITS} Y-axes, so this card uses Stacked strips.` };
  }
  if (d.layout === 'stacked') return { layout: 'stacked', overlayAllowed: true, text: 'One strip per series, each with its own scale. Zoom, pan and the hover line stay in sync.' };
  const text = units.length === 2
    ? `One plot with two Y-axes: ${units[0]} on the left, ${units[1]} on the right. A third unit needs Stacked strips.`
    : `One plot with one Y-axis${units[0] ? ` in ${units[0]}` : ''}. A series with another unit gets the right axis.`;
  return { layout: 'overlay', overlayAllowed: true, text };
}

/** Why the draft can't be saved yet, or null. The server checks the rest. */
export function draftProblem(d: CardDraft): string | null {
  const limit = KINDS[d.kind].series;
  if (limit > 0 && !d.series.length) return 'Pick something to show.';
  if (d.series.some((s) => !s.metric)) return 'Pick a metric for every series.';
  return titleProblem(d.title);
}
export function titleProblem(title: string): string | null {
  switch (nameFault(title, MAX_CARD_TITLE)) {
    case 'too_long':
      return `At most ${MAX_CARD_TITLE} characters.`;
    case 'control':
      return 'The title can’t contain control characters.';
    default:
      return null;
  }
}

/** What is sent: never the server's own `unit` and `missing`. */
export function draftInput(d: CardDraft, c: BoardCatalog): BoardCardInput {
  return {
    title: d.title.trim() || suggestCardTitle(d, c),
    kind: d.kind,
    layout: d.kind === 'chart' ? layoutAdvice(d, c).layout : 'overlay',
    window: d.window,
    series: d.series.map(toSeriesInput),
  };
}

/** Only what the user changed: a rename must not fail on a series whose source is gone. */
export function cardPatch(card: BoardCard, next: BoardCardInput): BoardCardPatch {
  const now: BoardCardPatch = { title: card.title, kind: card.kind, layout: card.layout, window: card.window, series: card.series.map(toSeriesInput) };
  const keys = Object.keys(now) as (keyof BoardCardPatch)[];
  return Object.fromEntries(keys.filter((k) => JSON.stringify(next[k]) !== JSON.stringify(now[k])).map((k) => [k, next[k]]));
}

/* ───────── Pinning ───────── */

/** The card window for what a chart shows: the preset, or the next shorter one a card can have. */
export function windowOfPreset(p: PresetId): BoardWindow {
  if ((BOARD_WINDOWS as readonly string[]).includes(p)) return p as BoardWindow;
  return p === '48h' ? '24h' : '1h';
}

const WINDOW_SPAN: Readonly<Record<BoardWindow, number>> = { '1h': 1 / 24, '24h': 1, '7d': 7, '30d': 30, '90d': 90, '365d': 365 };
/** The card window for a chart zoomed to anywhere: its preset, else the shortest that holds as much time. */
export function windowOfView(w: TimeWindow, now: number, presets: readonly ZoomPreset[]): BoardWindow {
  const preset = presetOf(w, now, presets);
  if (preset) return windowOfPreset(preset.id);
  const days = (w.to - w.from) / 86_400_000;
  return BOARD_WINDOWS.find((x) => WINDOW_SPAN[x] >= days) ?? '365d';
}

/** What is visible of a chart as a card. Without a visible series the chart shows all, and so does the card. */
export function chartSeed(shown: readonly { id: string; spec: BoardSeriesInput }[], hidden: readonly string[], layout: BoardLayout, window: BoardWindow): CardSeed | null {
  const visible = shown.filter((s) => !hidden.includes(s.id));
  const series = (visible.length ? visible : shown).map((s) => s.spec);
  return series.length ? { kind: 'chart', layout, window, series } : null;
}

/** An app stat as a card: what each of its processors shows best. */
export function statSeed(appId: string, stat: Pick<AnalyticsStat, 'id' | 'title' | 'processor' | 'hero'>, window: BoardWindow): CardSeed {
  const series = (agg: BoardAgg): BoardSeriesInput[] => [{ source: 'app', app_id: appId, metric: STAT_PREFIX + stat.id, agg }];
  switch (stat.processor) {
    case 'breakdown':
      return { kind: 'breakdown', title: stat.title, window, series: series('total') };
    case 'stats':
      return { kind: 'distribution', title: stat.title, window, series: series('avg') };
    case 'live_sessions':
      return { kind: 'kpi', title: stat.title, window: '24h', series: series('live') };
    default:
      return { kind: 'kpi', title: stat.title, window, series: series(stat.hero === 'rate_min' ? 'rate' : stat.processor === 'count' ? 'count' : 'sum') };
  }
}

/* ───────── Failures ───────── */

export type BoardAction = 'load' | 'create' | 'update' | 'delete' | 'reorder' | 'preview';
const ACTION_WHAT: Readonly<Record<BoardAction, string>> = {
  load: 'load the card',
  create: 'add the card',
  update: 'save the card',
  delete: 'remove the card',
  reorder: 'save the new order',
  preview: 'load the preview',
};
const sentence = (s: string) => `${s.charAt(0).toUpperCase()}${s.slice(1).replace(/\.?$/, '.')}`;

/** What went wrong, in one sentence for the drawer, a card or the board. */
export function describeBoardError(err: unknown, action: BoardAction): string {
  if (!(err instanceof ApiError)) return 'Something went wrong. Try again.';
  const what = ACTION_WHAT[action];
  const reads = action === 'load' || action === 'preview';
  if (!reads && changeOutcomeUnknown(err)) {
    const why = err.isNetwork ? 'The cloud didn’t answer' : err.status < 300 ? 'The cloud’s answer couldn’t be read' : `The cloud answered ${err.status}`;
    return `${why}, so it is unclear whether it could ${what}. The board is reloaded; check it before trying again.`;
  }
  switch (err.code) {
    case 'plan_limit_exceeded':
      return 'Your plan doesn’t keep data for this long. Pick a shorter window.';
    case 'email_unverified':
      return 'Confirm your email address first, then try again.';
    case 'conflict':
      return sentence(err.message);
    case 'forbidden':
      return 'Only owners and editors can change the board.';
    case 'not_found':
      return action === 'create' || action === 'preview' ? 'This project no longer exists, or you are no longer a member.' : 'This card no longer exists. It was probably removed by someone else.';
    case 'invalid_request':
    case 'invalid_query':
      return action === 'reorder' ? 'The board changed meanwhile, so the new order wasn’t saved. It is reloaded.' : sentence(err.message);
    case 'rate_limited':
      return 'Too many requests right now. Try again in a minute.';
    default:
      return err.isNetwork ? `Couldn’t ${what}: the cloud didn’t answer.` : `Couldn’t ${what} (${err.status}).`;
  }
}

/** Where in the form a refusal belongs: the row of `series[1].metric`, the title, … */
export function errorPlace(err: unknown): { row: number; part: string } | 'title' | 'window' | 'form' {
  const field = err instanceof ApiError ? (err.field ?? '') : '';
  const m = /^series\[(\d+)\](?:\.(\w+))?$/.exec(field);
  if (m) return { row: Number(m[1]), part: m[2] ?? '' };
  if (field === 'title') return 'title';
  if (field === 'window' || field === 'range' || (err instanceof ApiError && err.code === 'plan_limit_exceeded')) return 'window';
  return 'form';
}
