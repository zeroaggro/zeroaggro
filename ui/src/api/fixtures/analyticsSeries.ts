/**
 * The demo's `…/series`: a metric over the synthetic sessions with the cloud's buckets and totals
 * (cloud/internal/store/analytics_series.go), a full year back.
 */
import { DAY_MS, utcDayStart } from '../../domain/analytics';
import type { AppSeriesQuery } from '../../domain/analyticsQuery';
import type { AnalyticsSeries, AnalyticsSeriesPoint, AnalyticsStat } from '../analyticsWire';
import type { MetricRange, Resolution } from '../types';
import { statRows } from './analyticsBoard';
import { facetMatch, olderSessionsAt, type FxSession, type FxSessionStart } from './analyticsSessions';

const HOUR = 3_600_000;
const STEP: Record<Exclude<Resolution, 'raw'>, number> = { '5m': 5 * 60_000, '1h': HOUR, '1d': DAY_MS };
const RANGE_MS: Record<MetricRange, number> = { '1h': HOUR, '6h': 6 * HOUR, '24h': DAY_MS, '7d': 7 * DAY_MS, '30d': 30 * DAY_MS, '90d': 90 * DAY_MS, '365d': 365 * DAY_MS };
/** How long the demo's plan keeps raw sessions, which the 5-minute buckets need. */
export const RAW_DAYS = 90;

/** One session, or one event of a stat, with the value it adds. */
interface Row {
  at: number;
  value: number;
}
interface Cell {
  n: number;
  sum: number;
  min: number;
  max: number;
}

function cellsOf(rows: readonly Row[], from: number, to: number, step: number): (Cell | undefined)[] {
  const cells: (Cell | undefined)[] = new Array(Math.ceil((to - from) / step)).fill(undefined);
  for (const { at, value } of rows) {
    if (at < from || at >= to) continue;
    const i = Math.floor((at - from) / step);
    const c = cells[i];
    cells[i] = c ? { n: c.n + 1, sum: c.sum + value, min: Math.min(c.min, value), max: Math.max(c.max, value) } : { n: 1, sum: value, min: value, max: value };
  }
  return cells;
}

export function resolutionOf(q: Pick<AppSeriesQuery, 'minTier'>, from: number, to: number, now: number): Exclude<Resolution, 'raw'> {
  const span = to - from;
  const fine = q.minTier === '5m' ? DAY_MS : 6 * HOUR;
  if ((!q.minTier || q.minTier === '5m') && span <= fine && from >= utcDayStart(now) - RAW_DAYS * DAY_MS) return '5m';
  return q.minTier !== '1d' && span <= 7 * DAY_MS ? '1h' : '1d';
}

/** `stat`: the board's stat a `stat:…` metric names. */
export function evaluateSeries(all: readonly FxSession[], q: AppSeriesQuery, stat: AnalyticsStat | null, now: number): AnalyticsSeries {
  const facets = { versions: q.versions ?? [], osFamilies: q.osFamilies ?? [], window: { from: 0, to: now + 1 } };
  const everyone = { ...facets, versions: [], osFamilies: [] };
  const sessions: readonly FxSessionStart[] = all.length ? [...olderSessionsAt(now), ...all] : [];
  const rows = (f: typeof facets): Row[] =>
    stat
      ? statRows(all, stat, f).map(({ e, v }) => ({ at: e.at, value: v }))
      : sessions.filter((s) => facetMatch(s, f)).map((s) => ({ at: s.start, value: s.durationMs / 1000 }));
  const metric = (c: Cell | undefined): number | null => {
    if (q.metric === 'session_length_avg') return c ? c.sum / c.n : null;
    return (q.metric === 'session_count' ? c?.n : c?.sum) ?? 0;
  };

  const to = q.range !== undefined ? now : Math.min(q.to, now);
  const from = q.range !== undefined ? now - RANGE_MS[q.range] : q.from;
  const resolution = resolutionOf(q, from, to, now);
  const step = STEP[resolution];
  const start = Math.floor(from / step) * step;
  const end = Math.ceil(to / step) * step;
  const matching = rows(facets);
  const total = (list: readonly Row[], a: number, b: number) => metric(cellsOf(list, a, b, b - a)[0]);
  const today = utcDayStart(now);
  const points = cellsOf(matching, start, end, step).map((c, i): AnalyticsSeriesPoint => ({
    ts: new Date(start + i * step).toISOString(),
    value: metric(c),
    count: c?.n ?? 0,
    ...(stat?.processor === 'sum' ? { min: c?.min ?? null, max: c?.max ?? null } : {}),
  }));
  return {
    metric: q.metric,
    unit: stat ? stat.unit : q.metric === 'session_count' ? 'sessions' : 'sec',
    resolution,
    from: new Date(start).toISOString(),
    to: new Date(end).toISOString(),
    step_sec: step / 1000,
    points,
    summary: {
      in_view: total(matching, start, end),
      today: total(matching, today, today + DAY_MS),
      yesterday: total(matching, today - DAY_MS, today),
      all_time: facets.versions.length || facets.osFamilies.length ? null : total(rows(everyone), 0, now + 1),
    },
  };
}
