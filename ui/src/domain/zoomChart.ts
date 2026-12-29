/**
 * The pure half of the zoomable chart (components/charts/ZoomableChart.vue, approved mockup
 * docs/mockups/zeroaggro-project-workspace.html): the time window and how wheel, drag, brush and
 * keys change it, which resolution is shown, how series share axes, and the SVG geometry.
 *
 * All times are epoch milliseconds, all labels UTC (the server's buckets are UTC). A plot is
 * PLOT_W × PLOT_H units, stretched to its pixel size.
 */
import type { Resolution } from '../api/types';
import type { TimeWindow } from './analyticsQuery';
import { formatUtcDayMonth, NO_VALUE } from './format';

const SECOND = 1000;
const MINUTE = 60 * SECOND;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

export const PLOT_W = 1000;
export const PLOT_H = 100;
/** More series than this are never drawn in one chart: there are four colour and dash slots. */
export const MAX_ZOOM_SERIES = 4;
/** One plot has a left and a right axis. */
export const MAX_OVERLAY_UNITS = 2;
/** A count series with more buckets in view is drawn as a line instead of bars. */
const MAX_BARS = 130;

const clamp = (v: number, lo: number, hi: number) => Math.max(lo, Math.min(hi, v));

/* ───────── Series ───────── */

/** One series of a chart. Bucket widths may differ within a chart; its axis is then the finest one's (axisOf). */
export interface ZoomSeries {
  /** Unique within the chart. */
  id: string;
  label: string;
  /** Where it comes from, next to its name in a strip. */
  tag?: string;
  /** Names the Y-axis: series with the same unit share one in the overlay. */
  unit: string;
  /** Text after a formatted value, "" when `format` says it all; default: the unit. */
  suffix?: string;
  /** `count`: a value is a total per bucket and adds up; `gauge`: a level that is averaged. */
  kind: 'gauge' | 'count';
  format: (value: number) => string;
  /** False: the axis may start above zero, for levels whose changes are small (a tick rate). Default true. */
  fromZero?: boolean;
  /** The unit's ceiling (100 for a percentage). */
  max?: number;
  threshold?: { at: number; label: string };
  /** The exact total or average of the loaded window, if the server says it; else it is derived from the buckets. */
  inView?: number | null;
  /** What `inView` is, when it is neither a total nor an average ("max in view"). */
  inViewLabel?: string;
  startMs: number;
  stepMs: number;
  /** One per bucket from startMs on; null = no data, drawn as a gap and never as 0. */
  values: readonly (number | null)[];
}

const suffixOf = (s: ZoomSeries) => s.suffix ?? s.unit;

/** "42%", "37 sessions / day", "94 / 100 slots"; pass the bucket width to name a count's bucket. */
export function valueText(s: ZoomSeries, value: number | null, stepMs?: number): string {
  if (value === null) return NO_VALUE;
  const suffix = suffixOf(s);
  return s.format(value) + (suffix && ` ${suffix}`) + (s.kind === 'count' && stepMs ? ` / ${stepShort(stepMs)}` : '');
}

/** An axis label: a value without a "/ 100 slots"-style suffix. */
function axisText(s: ZoomSeries, value: number): string {
  return valueText(suffixOf(s).startsWith('/') ? { ...s, suffix: '' } : s, value, s.stepMs);
}

/** What the number next to a strip's name is while nothing is hovered. */
export function inViewCaption(s: ZoomSeries): string {
  return [suffixOf(s), s.inViewLabel ?? (s.kind === 'count' ? 'in view' : 'avg in view')].filter(Boolean).join(' ');
}

/** First and last index of the buckets that overlap `view`; last < first if none does. */
export function visibleBuckets(s: Pick<ZoomSeries, 'startMs' | 'stepMs' | 'values'>, view: TimeWindow): { first: number; last: number } {
  return {
    first: Math.max(0, Math.floor((view.from - s.startMs) / s.stepMs)),
    last: Math.min(s.values.length, Math.ceil((view.to - s.startMs) / s.stepMs)) - 1,
  };
}

/** The series whose buckets are the chart's points and the table's rows: the one with the finest. */
export function axisOf(series: readonly ZoomSeries[]): ZoomSeries | null {
  return series.reduce<ZoomSeries | null>((a, s) => (a && a.stepMs <= s.stepMs ? a : s), null);
}

/** The value of the bucket that holds `t`; null outside the data and in a gap. */
export function valueAt(s: ZoomSeries, t: number): number | null {
  return s.values[Math.floor((t - s.startMs) / s.stepMs)] ?? null;
}

/** Total (count) or average (gauge) of the buckets whose middle is in view; null without data. */
export function inViewValue(s: ZoomSeries, view: TimeWindow): number | null {
  if (s.inView !== undefined) return s.inView;
  const { first, last } = visibleBuckets(s, view);
  let sum = 0;
  let n = 0;
  for (let i = first; i <= last; i++) {
    const v = s.values[i] ?? null;
    const mid = s.startMs + (i + 0.5) * s.stepMs;
    if (v === null || mid < view.from || mid > view.to) continue;
    sum += v;
    n++;
  }
  if (!n) return null;
  return s.kind === 'count' ? sum : sum / n;
}

/* ───────── Presets ───────── */

export type PresetId = '1h' | '6h' | '24h' | '48h' | '7d' | '30d' | '90d' | '365d';
export interface ZoomPreset {
  id: PresetId;
  label: string;
  ms: number;
}
/** Every preset, shortest first. */
const PRESETS: readonly ZoomPreset[] = [
  { id: '1h', label: '1h', ms: HOUR },
  { id: '6h', label: '6h', ms: 6 * HOUR },
  { id: '24h', label: '24h', ms: DAY },
  { id: '48h', label: '48h', ms: 2 * DAY },
  { id: '7d', label: '7d', ms: 7 * DAY },
  { id: '30d', label: '30d', ms: 30 * DAY },
  { id: '90d', label: '90d', ms: 90 * DAY },
  { id: '365d', label: '1y', ms: 365 * DAY },
];
/** The relay keeps raw samples only, for 48 hours. */
const RELAY_PRESETS: readonly PresetId[] = ['1h', '6h', '24h', '48h'];
/** The daily analytics rollups are kept for a year on every plan. */
const APP_PRESETS: readonly PresetId[] = ['1h', '24h', '7d', '30d', '90d', '365d'];

const presetsOf = (ids: readonly string[]) => PRESETS.filter((p) => ids.includes(p.id));

/** A device chart's presets: what the project's plan keeps (`metric_ranges`), or the relay's 48 hours. */
export function devicePresets(metricRanges: readonly string[], onRelay: boolean): ZoomPreset[] {
  return presetsOf(onRelay ? RELAY_PRESETS : metricRanges.filter((r) => r !== '6h'));
}
export const appPresets = (): ZoomPreset[] => presetsOf(APP_PRESETS);

/* ───────── The window ───────── */

export interface WindowLimits {
  now: number;
  minSpan: number;
  /** How far back the data goes; also the longest window. */
  maxSpan: number;
}

/** Share of the window that still counts as "at now" and "this preset". */
const SNAP = 0.004;

/** The nearest window that is neither too short nor too long and lies between the retention bound and now. */
export function clampWindow(w: TimeWindow, { now, minSpan, maxSpan }: WindowLimits): TimeWindow {
  const span = clamp(w.to - w.from, minSpan, maxSpan);
  const to = clamp((w.from + w.to + span) / 2, now - maxSpan + span, now);
  return { from: to - span, to };
}

/** Moves the window by `ms` (positive: later), stopping at the bounds without changing its length. */
export function panWindow(w: TimeWindow, ms: number, limits: WindowLimits): TimeWindow {
  return clampWindow({ from: w.from + ms, to: w.to + ms }, limits);
}

/** Scales the window's length by `factor` (< 1 zooms in), keeping the instant at `at` (0 = left edge, 1 = right edge) in place. */
export function zoomWindow(w: TimeWindow, factor: number, at: number, limits: WindowLimits): TimeWindow {
  const span = w.to - w.from;
  const next = clamp(span * factor, limits.minSpan, limits.maxSpan);
  const from = w.from + at * span - at * next;
  return clampWindow({ from, to: from + next }, limits);
}

/** The window between two points of the plot (0..1, in either order). */
export function brushWindow(w: TimeWindow, a: number, b: number, limits: WindowLimits): TimeWindow {
  const span = w.to - w.from;
  const [lo, hi] = [clamp(Math.min(a, b), 0, 1), clamp(Math.max(a, b), 0, 1)];
  return clampWindow({ from: w.from + lo * span, to: w.from + hi * span }, limits);
}

/** The zoom factor of one wheel event (deltaMode 1 counts lines). */
export function wheelFactor(deltaY: number, deltaMode: number): number {
  return Math.exp(clamp(deltaY * (deltaMode === 1 ? 32 : 1), -400, 400) * 0.0016);
}

/** Whether the window ends at now; it then follows the clock. */
export function isLive(w: TimeWindow, now: number): boolean {
  return now - w.to < (w.to - w.from) * SNAP;
}

/** The preset the window shows, if any. */
export function presetOf(w: TimeWindow, now: number, presets: readonly ZoomPreset[]): ZoomPreset | null {
  const span = w.to - w.from;
  return (isLive(w, now) && presets.find((p) => Math.abs(p.ms - span) < span * SNAP)) || null;
}

export type ChartKey = { do: 'reset' } | { do: 'show'; window: TimeWindow };

/** What a key does: ← → pan (with Shift further), + − zoom, 0 or Home resets; null for any other key. */
export function chartKey(key: string, shift: boolean, w: TimeWindow, limits: WindowLimits): ChartKey | null {
  const step = (w.to - w.from) * (shift ? 0.5 : 0.15);
  switch (key) {
    case 'ArrowLeft':
      return { do: 'show', window: panWindow(w, -step, limits) };
    case 'ArrowRight':
      return { do: 'show', window: panWindow(w, step, limits) };
    case '+':
    case '=':
      return { do: 'show', window: zoomWindow(w, 0.5, 0.5, limits) };
    case '-':
    case '_':
      return { do: 'show', window: zoomWindow(w, 2, 0.5, limits) };
    case '0':
    case 'Home':
      return { do: 'reset' };
    default:
      return null;
  }
}

/**
 * The window to load for a view: snapped to a grid no wider than the buckets it is served with, so
 * a live view asks again once per bucket and not on every clock tick. It is never longer than the
 * view, because the server picks the resolution by the length and refuses more than the retention.
 * Its end may lie in the future; the server reads that as now.
 */
export function requestWindow(w: TimeWindow): TimeWindow {
  const span = w.to - w.from;
  const grid = span <= 6 * HOUR ? 30 * SECOND : span <= 3 * DAY ? 5 * MINUTE : HOUR;
  const to = Math.ceil(w.to / grid) * grid;
  return { from: to - Math.floor(span / grid) * grid, to };
}

/* ───────── Resolution and time labels ───────── */

/** The resolution pill: "raw 30s", "5m rollup". Without the server's word for it, the bucket width. */
export function resolutionLabel(resolution: Resolution | null | undefined, stepMs: number): string {
  if (!resolution) return `${stepLabel(stepMs)} buckets`;
  return resolution === 'raw' ? 'raw 30s' : `${resolution} rollup`;
}

const plain = (v: number) => String(Math.round(v * 10) / 10);

/** Bucket width: "30 s", "5 min", "1 hour", "1 day". */
export function stepLabel(stepMs: number): string {
  if (stepMs >= DAY) return stepMs === DAY ? '1 day' : `${plain(stepMs / DAY)} days`;
  if (stepMs >= HOUR) return stepMs === HOUR ? '1 hour' : `${plain(stepMs / HOUR)} hours`;
  return stepMs >= MINUTE ? `${plain(stepMs / MINUTE)} min` : `${plain(stepMs / SECOND)} s`;
}

/** As in "37 / day". */
function stepShort(stepMs: number): string {
  return stepLabel(stepMs).replace(/^1 (?=day|hour)/, '');
}

/** Length of a window: "42 min", "24 h", "30 d". */
export function spanLabel(ms: number): string {
  if (ms >= 2 * DAY) return `${plain(ms / DAY)} d`;
  return ms >= 2 * HOUR ? `${plain(ms / HOUR)} h` : `${Math.round(ms / MINUTE)} min`;
}

const DOW = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
const clock = (t: number) => new Date(t).toISOString().slice(11, 16);
const day = formatUtcDayMonth;
const year = (t: number) => new Date(t).getUTCFullYear();
const dayYear = (t: number) => `${day(t)} ${year(t)}`;

/** The window in words: "12 Nov – 11 Dec 2026", "11 Dec 2026, 14:00 – 15:00 UTC". */
export function rangeText({ from, to }: TimeWindow): string {
  if (to - from >= 2 * DAY) return `${year(from) === year(to) ? day(from) : dayYear(from)} – ${dayYear(to)}`;
  if (dayYear(from) === dayYear(to)) return `${dayYear(from)}, ${clock(from)} – ${clock(to)} UTC`;
  return `${day(from)} ${clock(from)} – ${day(to)} ${clock(to)} UTC`;
}

/** The bucket that starts at `t`: "Fri 11 Dec 2026" for a whole UTC day, else "11 Dec 14:05 UTC". */
export function bucketText(t: number, stepMs: number): string {
  if (stepMs >= DAY) return `${DOW[new Date(t).getUTCDay()]} ${dayYear(t)}`;
  return `${day(t)} ${stepMs >= MINUTE ? clock(t) : new Date(t).toISOString().slice(11, 19)} UTC`;
}

/** The oldest data the chart can show, for the history track. */
export function historyStart(limits: WindowLimits): string {
  const from = limits.now - limits.maxSpan;
  return limits.maxSpan >= 60 * DAY ? dayYear(from) : `${day(from)} ${clock(from)}`;
}

const TICK_STEPS = [1, 2, 5, 10, 15, 20, 30, 60, 120, 180, 240, 360, 480, 720, 1440, 2880, 4320, 10_080, 20_160].map((m) => m * MINUTE);
/** Pixels one label of the time axis needs. */
const TICK_PX = 96;
/** Labels nearer to an edge would be cut off. */
const TICK_EDGE_PX = 30;

export interface TimeTick {
  px: number;
  label: string;
}

/** Labels of the time axis of a chart `width` pixels wide: round UTC times, whole days or months. */
export function timeTicks(view: TimeWindow, width: number): TimeTick[] {
  const span = view.to - view.from;
  const max = Math.max(2, Math.floor(width / TICK_PX));
  const at: [number, string][] = [];
  const step = TICK_STEPS.find((s) => span / s <= max);
  if (step) {
    for (let t = Math.ceil(view.from / step) * step; t <= view.to; t += step) at.push([t, step < DAY && t % DAY ? clock(t) : day(t)]);
  } else {
    const months = span / (30.5 * DAY);
    const every = [1, 2, 3, 4, 6].find((k) => months / k <= max) ?? 12;
    const start = new Date(view.from);
    for (let m = start.getUTCMonth() + 1; ; m++) {
      const t = Date.UTC(start.getUTCFullYear(), m, 1);
      if (t > view.to) break;
      const month = m % 12;
      if (month % every === 0) at.push([t, month ? day(t).slice(2) : `${day(t).slice(2)} ${year(t)}`]);
    }
  }
  return at.map(([t, label]) => ({ px: ((t - view.from) / span) * width, label })).filter(({ px }) => px >= TICK_EDGE_PX && px <= width - TICK_EDGE_PX);
}

/* ───────── Layout ───────── */

export type ChartLayout = 'overlay' | 'stacked';

export interface LayoutPlan {
  layout: ChartLayout;
  /** Distinct units of the visible series, in order: the overlay's left and right axis. */
  units: string[];
  overlayAllowed: boolean;
  /** Why it is stacked, or which axis is which; "" when there is nothing to say. */
  note: string;
}

/** Overlay is one plot with at most two units; more units in view are always stacked. */
export function planLayout(visible: readonly ZoomSeries[], wanted: ChartLayout): LayoutPlan {
  const units = [...new Set(visible.map((s) => s.unit))];
  const overlayAllowed = units.length <= MAX_OVERLAY_UNITS;
  const layout = overlayAllowed ? wanted : 'stacked';
  let note = '';
  if (!overlayAllowed) note = `${units.length} units in view (${units.join(', ')}): Overlay needs ${MAX_OVERLAY_UNITS} or fewer, so the series are stacked`;
  else if (layout === 'overlay' && units.length === 2) note = `Left axis: ${units[0]} · right axis: ${units[1]}`;
  return { layout, units, overlayAllowed, note };
}

/* ───────── Geometry ───────── */

/** The smallest round number ≥ v (1, 1.5, 2, 3, 4, 5, 6, 8 × 10^k). */
export function niceCeil(v: number): number {
  if (!(v > 0)) return 1;
  const p = 10 ** Math.floor(Math.log10(v));
  // The tolerance keeps 0.3 at 0.3: 0.3 / 0.1 is slightly more than 3.
  return ([1, 1.5, 2, 3, 4, 5, 6, 8].find((m) => m * p >= v * (1 - 1e-9)) ?? 10) * p;
}

export interface YAxis {
  lo: number;
  hi: number;
}

/**
 * The value range of series that share an axis, over the buckets in view: from 0, unless every one
 * of them allows a tight range or a value is negative; capped where all have a ceiling.
 */
export function yAxis(series: readonly ZoomSeries[], view: TimeWindow): YAxis {
  let min = Infinity;
  let max = -Infinity;
  for (const s of series) {
    const { first, last } = visibleBuckets(s, view);
    for (let i = first; i <= last; i++) {
      const v = s.values[i] ?? null;
      if (v === null) continue;
      min = Math.min(min, v);
      max = Math.max(max, v);
    }
  }
  if (max === -Infinity) return { lo: 0, hi: 1 };
  let lo = min < 0 ? -niceCeil(-min * 1.12) : 0;
  let hi = max > 0 ? niceCeil(max * 1.12) : min < 0 ? 0 : 1;
  if (min >= 0 && series.every((s) => s.fromZero === false)) {
    const step = niceCeil(Math.max(max - min, max * 0.02) / 2);
    lo = Math.max(0, Math.floor((min - step * 0.4) / step) * step);
    hi = Math.ceil((max + step * 0.2) / step) * step;
  }
  const ceilings = series.map((s) => s.max ?? Infinity);
  hi = Math.min(hi, Math.max(...ceilings));
  return hi > lo ? { lo, hi } : { lo, hi: lo + 1 };
}

/** Y in plot units, with a little air at both ends. */
export const yOf = (v: number, { lo, hi }: YAxis) => 98 - ((v - lo) / (hi - lo)) * 94;

/** The labels at the top and bottom of an axis; the bottom one only if it isn't 0. */
export function axisLabels(s: ZoomSeries, axis: YAxis): { top: string; bottom: string } {
  return { top: axisText(s, axis.hi), bottom: axis.lo === 0 ? '' : s.format(axis.lo) };
}

const r1 = (v: number) => String(Math.round(v * 10) / 10);

export interface SeriesPaths {
  line: string;
  /** Buckets without a neighbour: a line can't show them, so they are dots. */
  lone: string;
  area: string;
  bars: string;
}

/**
 * The SVG paths of a series: bars for a count with few buckets (if `bars`), else a line through the
 * bucket middles, with the area under it when the axis starts at 0. The line reaches one bucket
 * beyond the view on both sides. A null bucket breaks line and area.
 */
export function seriesPaths(s: ZoomSeries, view: TimeWindow, axis: YAxis, bars: boolean): SeriesPaths {
  const span = view.to - view.from;
  const x = (t: number) => ((t - view.from) / span) * PLOT_W;
  const { first, last } = visibleBuckets(s, view);
  if (bars && s.kind === 'count' && last - first < MAX_BARS) {
    const w = (s.stepMs / span) * PLOT_W;
    const gap = Math.min(w * 0.16, 2.4);
    let d = '';
    for (let i = first; i <= last; i++) {
      const v = s.values[i] ?? null;
      if (v !== null) d += `M${r1(x(s.startMs + i * s.stepMs) + gap / 2)} ${PLOT_H}V${r1(Math.min(yOf(v, axis), 99))}h${r1(w - gap)}V${PLOT_H}Z`;
    }
    return { line: '', lone: '', area: '', bars: d };
  }
  let line = '';
  let lone = '';
  let area = '';
  let run: string[] = [];
  let [runFrom, runTo] = [0, 0];
  const close = () => {
    if (run.length === 1) lone += `M${run[0]}h.01`;
    if (run.length < 2) {
      run = [];
      return;
    }
    line += `M${run.join('L')}`;
    if (axis.lo === 0) area += `M${r1(runFrom)} ${PLOT_H}L${run.join('L')}L${r1(runTo)} ${PLOT_H}Z`;
    run = [];
  };
  for (let i = Math.max(0, first - 1); i <= Math.min(s.values.length - 1, last + 1); i++) {
    const v = s.values[i] ?? null;
    if (v === null) {
      close();
      continue;
    }
    runTo = x(s.startMs + (i + 0.5) * s.stepMs);
    if (!run.length) runFrom = runTo;
    run.push(`${r1(runTo)} ${r1(yOf(v, axis))}`);
  }
  close();
  return { line, lone, area, bars: '' };
}

/** Where the tooltip goes: right of the cursor, left of it near the right edge, always inside the chart. */
export function tipPosition(x: number, y: number, tip: { w: number; h: number }, area: { w: number; h: number }): { left: number; top: number } {
  const gap = 14;
  const left = x + gap + tip.w > area.w ? x - gap - tip.w : x + gap;
  return { left: clamp(left, 0, Math.max(0, area.w - tip.w)), top: clamp(y - tip.h / 2, 0, Math.max(0, area.h - tip.h)) };
}
