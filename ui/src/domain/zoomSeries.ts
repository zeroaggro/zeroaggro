/** API answers as the series of a zoomable chart (domain/zoomChart.ts). */
import type { AnalyticsSeries } from '../api/analyticsWire';
import { coreNumber } from '../api/map';
import type { MetricSeries, NodeMetrics } from '../api/types';
import { formatCompact, formatCount, formatDuration } from './analytics';
import { formatBytes, formatMetricValue, toMs } from './format';
import { MAX_ZOOM_SERIES, type ZoomSeries } from './zoomChart';

/** The axis a metric belongs on. Unitless metrics each get their own: 94 players and 60 TPS don't compare. */
function metricUnit(s: MetricSeries): string {
  if (s.format === 'percent') return '%';
  if (s.format === 'bytes') return 'bytes';
  if (s.format === 'seconds') return 'time';
  return s.unit && !s.unit.startsWith('/') ? s.unit : s.name;
}

/** Bucket widths for sparse samples, in buckets of the answer: up to an hour for raw ones. */
const WIDER = [1, 2, 3, 4, 5, 10, 20, 30, 60, 120];
/** Two lone samples count as neighbours up to the longest default interval, a relay collector's. */
const LONE_PAIR_MS = 5 * 60_000;

/**
 * The series in buckets no narrower than its samples are apart. Raw buckets are 30 s wide, but an
 * agent samples every minute and a relay collector every five: most buckets would be empty
 * without anything missing. Where a sample really is missing, the bucket stays null.
 */
export function atSampleInterval(s: ZoomSeries): ZoomSeries {
  const known = s.values.flatMap((v, i) => (v === null ? [] : [i]));
  const gaps = known.slice(1).map((at, i) => at - known[i]!);
  if (!gaps.length || (gaps.length === 1 && gaps[0]! * s.stepMs > LONE_PAIR_MS)) return s;
  // Outages are far longer than the typical gap and don't count for the interval.
  const typical = [...gaps].sort((a, b) => a - b)[(gaps.length - 1) >> 1]!;
  const regular = gaps.filter((g) => g <= 2 * typical);
  const interval = regular.reduce((sum, g) => sum + g, 0) / regular.length;
  // 7% off, so that late samples (302 s apart) don't double the width.
  const width = WIDER.find((n) => n >= interval * 0.93) ?? Math.ceil(interval);
  if (width === 1) return s;

  const stepMs = width * s.stepMs;
  const startMs = Math.floor(s.startMs / stepMs) * stepMs;
  const bucketOf = (i: number) => Math.floor((s.startMs + i * s.stepMs - startMs) / stepMs);
  const samples: number[][] = Array.from({ length: bucketOf(s.values.length - 1) + 1 }, () => []);
  known.forEach((at, k) => {
    const v = s.values[at]!;
    samples[bucketOf(at)]!.push(v);
    // A sample that came a little late leaves a bucket empty although none is missing: the one before it still holds.
    const next = known[k + 1];
    if (next === undefined || next - at >= 1.75 * interval) return;
    for (let b = bucketOf(at) + 1; b < bucketOf(next); b++) samples[b]!.push(v);
  });
  return { ...s, startMs, stepMs, values: samples.map((b) => (b.length ? b.reduce((sum, v) => sum + v, 0) / b.length : null)) };
}

/** Capacity is context for values, never a ceiling on the shared bytes axis. */
function metricSuffix(s: MetricSeries, m: NodeMetrics): string {
  if (s.metric_name !== 'memory_used_bytes') return s.unit;
  const total = m.series.find((t) => t.source_id === s.source_id && t.metric_name === 'memory_total_bytes');
  if (total) {
    for (let i = total.values.length - 1; i >= 0; i--) {
      const v = total.values[i];
      if (v != null) return `/ ${formatBytes(v)}`;
    }
  }
  return s.unit;
}

/** Every metric of a device's answer, in its order. */
export function deviceSeries(m: NodeMetrics): ZoomSeries[] {
  const startMs = toMs(m.start_at) ?? 0;
  return m.series.map((s) => atSampleInterval({
    id: s.metric,
    label: s.name,
    tag: s.source_label,
    unit: metricUnit(s),
    suffix: metricSuffix(s, m),
    kind: 'gauge',
    format: (v) => formatMetricValue(v, s.format),
    fromZero: s.from_zero,
    ...(s.format === 'percent' ? { max: 100 } : {}),
    ...(s.threshold ? { threshold: s.threshold } : {}),
    startMs,
    stepMs: m.step_sec * 1000,
    values: s.values,
  }));
}

/** Reserve places for distinct picks in this answer. Fill from the front with the usual defaults. */
export function chartedMetrics(m: NodeMetrics, picks: readonly string[]): string[] {
  const picked = [...new Set(picks)].filter((id) => m.series.some((s) => s.metric === id)).slice(0, MAX_ZOOM_SERIES);
  const rank = (s: MetricSeries) => (s.name === 'CPU' ? 0 : s.name === 'RAM' ? 1 : s.group === 'custom' ? 2 : 3);
  const defaults = m.series
    .filter((s) => !picked.includes(s.metric) && coreNumber(s.metric_name) === null && !['memory_used_bytes', 'memory_total_bytes'].includes(s.metric_name))
    .sort((a, b) => rank(a) - rank(b))
    .slice(0, MAX_ZOOM_SERIES - picked.length);
  return [...defaults.map((s) => s.metric), ...picked];
}

const HOUR_SEC = 3600;

/** How an app metric's value (in the API's unit) reads: "1,204", "23m 10s", "412 h". */
export function appValueText(metric: SessionMetric, value: number | null): string {
  if (value === null) return '—';
  const s = SESSION_METRICS[metric];
  return s.format(value * s.scale) + (metric === 'session_length_total' ? ' h' : '');
}

const hours = (h: number) => (h < 100 ? h.toFixed(1) : formatCompact(Math.round(h)));

export type SessionMetric = 'session_count' | 'session_length_avg' | 'session_length_total';
/** `scale` turns the API's unit into the chart's, whose round numbers are the axis labels: minutes for an average, hours for a total. */
const SESSION_METRICS: Record<SessionMetric, Pick<ZoomSeries, 'label' | 'unit' | 'suffix' | 'kind' | 'format'> & { scale: number }> = {
  session_count: { label: 'Session count', unit: 'sessions', kind: 'count', format: (v) => formatCount(Math.round(v)), scale: 1 },
  session_length_avg: { label: 'Avg session length', unit: 'time', suffix: '', kind: 'gauge', format: (v) => formatDuration(v * 60_000), scale: 1 / 60 },
  session_length_total: { label: 'Total session length', unit: 'h', kind: 'count', format: hours, scale: 1 / HOUR_SEC },
};
export const sessionMetricLabel = (metric: SessionMetric) => SESSION_METRICS[metric].label;

/** One session metric of an app. */
export function sessionSeries(metric: SessionMetric, s: AnalyticsSeries): ZoomSeries {
  const { scale, ...look } = SESSION_METRICS[metric];
  return {
    id: metric,
    ...look,
    inView: s.summary.in_view === null ? null : s.summary.in_view * scale,
    startMs: toMs(s.from) ?? 0,
    stepMs: s.step_sec * 1000,
    values: s.points.map((p) => (p.value === null ? null : p.value * scale)),
  };
}
