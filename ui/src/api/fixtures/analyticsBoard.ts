/**
 * The demo's custom board: the stats of one app and their values over the synthetic sessions, with
 * the server's semantics. All-time, This Year and the daily totals ignore the version and OS filters; everything else keeps them.
 */
import { DAY_MS, utcDayKey, utcDayStart } from '../../domain/analytics';
import { DEFAULT_STAT_CAP, fromStatFilters, PROCESSORS, statInputProblem } from '../../domain/analyticsBoard';
import type { AnalyticsQuery, TimeWindow } from '../../domain/analyticsQuery';
import type { AnalyticsStatInput, AnalyticsStatPatch } from '../analytics';
import type {
  AnalyticsBoard,
  AnalyticsBoardEntry,
  AnalyticsBreakdownResult,
  AnalyticsBreakdownRow,
  AnalyticsCounterResult,
  AnalyticsLiveResponse,
  AnalyticsLiveResult,
  AnalyticsStat,
} from '../analyticsWire';
import { ApiError } from '../errors';
import { eventsIn, facetMatch, numericSummary, propMatches, type FxSession } from './analyticsSessions';

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const LIVE_WINDOW_MS = 3 * MINUTE;
const RATE_MINUTES = 10;
const BREAKDOWN_ROWS = 10;

/* ───────── Values ───────── */

const hasLevelEvents = (all: readonly FxSession[]) => all.some((s) => s.events.some((e) => e.name.startsWith('level.')));

export function liveResult(all: readonly FxSession[], q: AnalyticsQuery, now: number, levels: boolean): AnalyticsLiveResult {
  const day = all.filter((s) => s.start >= now - 2 * DAY_MS && facetMatch(s, q));
  const active = day.filter((s) => !s.ended && (s.events[s.events.length - 1]?.at ?? 0) > now - LIVE_WINDOW_MS);
  const inLevel = (s: FxSession) => s.events.filter((e) => e.name.startsWith('level.')).pop()?.name === 'level.start';
  const hour = Math.floor(now / HOUR) * HOUR;
  const spark = Array.from({ length: 24 }, (_, i) => {
    const from = hour - (23 - i) * HOUR;
    return day.filter((s) => s.events.some((e) => e.at >= from && e.at < from + HOUR)).length;
  });
  return {
    active_sessions: active.length,
    peak_24h: Math.max(active.length, ...spark),
    active_runs: levels ? active.filter(inLevel).length : null,
    spark_24h: spark,
  };
}

/** The events a stat reads in `window`, with the value each one adds. */
export function statRows(all: readonly FxSession[], stat: AnalyticsStat, q: AnalyticsQuery) {
  const filters = fromStatFilters(stat.filters);
  return eventsIn(all, q).flatMap(({ s, e }) => {
    if (e.name !== stat.event_name || !propMatches(e, filters)) return [];
    const v = stat.prop_key ? e.props[stat.prop_key] : 1;
    return typeof v === 'number' ? [{ s, e, v }] : [];
  });
}

function counterResult(all: readonly FxSession[], stat: AnalyticsStat, q: AnalyticsQuery, now: number): AnalyticsCounterResult {
  const rows = statRows(all, stat, { window: { from: 0, to: now + 1 }, versions: [], osFamilies: [] });
  const scoped = rows.filter((r) => facetMatch(r.s, q));
  const total = (list: typeof rows, w: TimeWindow) => list.reduce((n, r) => (r.e.at >= w.from && r.e.at < w.to ? n + r.v : n), 0);
  const today = utcDayStart(now);
  return {
    today: total(scoped, { from: today, to: now + 1 }),
    rate_per_min: total(scoped, { from: now - RATE_MINUTES * MINUTE, to: now + 1 }) / RATE_MINUTES,
    this_year: total(rows, { from: Date.UTC(new Date(now).getUTCFullYear(), 0, 1), to: now + 1 }),
    all_time: total(rows, { from: 0, to: now + 1 }),
    range_total: total(scoped, q.window),
    daily_7d: Array.from({ length: 7 }, (_, i) => {
      const from = today - (6 - i) * DAY_MS;
      return { day: utcDayKey(from), value: total(rows, { from, to: from + DAY_MS }) };
    }),
  };
}

export function breakdownResult(all: readonly FxSession[], stat: AnalyticsStat, q: AnalyticsQuery): AnalyticsBreakdownResult {
  const groups = new Map<string, AnalyticsBreakdownRow>();
  for (const { e, v } of statRows(all, stat, q)) {
    const g = e.props[stat.group_by];
    if (g === undefined || typeof g === 'number') continue;
    const kind = typeof g === 'boolean' ? 'bool' : 'string';
    const row = groups.get(`${kind}:${g}`) ?? { value: String(g), kind, value_total: 0, events: 0 };
    row.value_total += v;
    row.events++;
    groups.set(`${kind}:${g}`, row);
  }
  const rows = [...groups.values()].sort((a, b) => b.value_total - a.value_total || (a.value < b.value ? -1 : 1));
  const rest = rows.slice(BREAKDOWN_ROWS);
  const sum = (list: readonly AnalyticsBreakdownRow[]) => list.reduce((n, r) => n + r.value_total, 0);
  return {
    total: sum(rows),
    mode: stat.prop_key ? 'sum' : 'count',
    rows: rows.slice(0, BREAKDOWN_ROWS),
    other_total: sum(rest),
    other_events: rest.reduce((n, r) => n + r.events, 0),
  };
}

function boardEntry(all: readonly FxSession[], stat: AnalyticsStat, q: AnalyticsQuery, now: number, levels: boolean): AnalyticsBoardEntry {
  switch (stat.processor) {
    case 'live_sessions':
      return { stat, live: liveResult(all, q, now, levels) };
    case 'sum':
    case 'count':
      return { stat, counter: counterResult(all, stat, q, now) };
    case 'breakdown':
      return { stat, breakdown: breakdownResult(all, stat, q) };
    case 'stats': {
      // Like the cloud: no distribution when no event has a value.
      const n = numericSummary(statRows(all, stat, q).map((r) => r.v));
      return n ? { stat, distribution: { count: n.count, sum: n.sum, min: n.min, max: n.max, avg: n.avg, p50: n.p50, p90: n.p90 } } : { stat };
    }
  }
}

export function evaluateBoard(all: readonly FxSession[], stats: readonly AnalyticsStat[], q: AnalyticsQuery, now: number): AnalyticsBoard {
  const levels = hasLevelEvents(all);
  return {
    evaluated_at: new Date(now).toISOString(),
    cap: DEFAULT_STAT_CAP,
    has_level_events: levels,
    stats: stats.map((s) => boardEntry(all, s, q, now, levels)),
  };
}

export function evaluateLive(all: readonly FxSession[], q: AnalyticsQuery, now: number): AnalyticsLiveResponse {
  const levels = hasLevelEvents(all);
  return { evaluated_at: new Date(now).toISOString(), has_level_events: levels, live: liveResult(all, q, now, levels) };
}

/* ───────── The stats of one app ───────── */

/** The board Starfall starts with. */
export const STARFALL_STATS: readonly AnalyticsStatInput[] = [
  { title: 'Live Online', processor: 'live_sessions', event_name: '', prop_key: '', group_by: '', filters: [], unit: '', format: 'number', hero: '' },
  { title: 'Coins Spent', processor: 'sum', event_name: 'shop.buy', prop_key: 'price', group_by: '', filters: [], unit: 'coins', format: 'compact', hero: 'all_time' },
  {
    title: 'Levels Cleared',
    processor: 'count',
    event_name: 'level.end',
    prop_key: '',
    group_by: '',
    filters: [{ key: 'outcome', kind: 'string', value: 'pass' }],
    unit: 'clears',
    format: 'compact',
    hero: 'today',
  },
  { title: 'Level Duration', processor: 'stats', event_name: 'level.end', prop_key: 'duration_ms', group_by: '', filters: [], unit: '', format: 'duration_ms', hero: '' },
  { title: 'Coins by Item', processor: 'breakdown', event_name: 'shop.buy', prop_key: 'price', group_by: 'item', filters: [], unit: 'coins', format: 'compact', hero: '' },
  { title: 'Ads by Placement', processor: 'breakdown', event_name: 'ad.watch', prop_key: '', group_by: 'placement', filters: [], unit: 'views', format: 'compact', hero: '' },
];

const invalid = (path: string, message: string, field?: string) => new ApiError(400, path, message, 'invalid_request', field);
const notFound = (path: string) => new ApiError(404, path, 'not found', 'not_found');
const conflict = (path: string, message: string) => new ApiError(409, path, message, 'conflict');

/** One app's stats in board order, changed under the cloud's rules and error codes. */
export class FixtureStats {
  private stats: AnalyticsStat[] = [];

  constructor(
    private readonly now: () => number,
    private readonly newId: () => string,
    initial: readonly AnalyticsStatInput[] = [],
  ) {
    for (const input of initial) this.create(input, 'fixture:analytics/stats');
  }

  list(): readonly AnalyticsStat[] {
    return this.stats;
  }

  create(input: AnalyticsStatInput, path: string): AnalyticsStat {
    const problem = statInputProblem(input);
    if (problem) throw invalid(path, problem.message, problem.field);
    if (this.stats.length >= DEFAULT_STAT_CAP) throw conflict(path, `an app can have at most ${DEFAULT_STAT_CAP} stats; delete one first`);
    if (input.processor === 'live_sessions' && this.stats.some((s) => s.processor === 'live_sessions')) {
      throw conflict(path, 'this app already has a live_sessions stat');
    }
    const at = new Date(this.now()).toISOString();
    const stat: AnalyticsStat = {
      ...input,
      id: this.newId(),
      position: Math.max(-1, ...this.stats.map((s) => s.position)) + 1,
      title: input.title.trim(),
      unit: input.unit.trim(),
      hero: PROCESSORS[input.processor].totals ? input.hero || 'all_time' : '',
      created_at: at,
      updated_at: at,
    };
    this.stats = [...this.stats, stat];
    return stat;
  }

  update(id: string, patch: AnalyticsStatPatch, path: string): AnalyticsStat {
    const before = this.stats.find((s) => s.id === id);
    if (!before) throw notFound(path);
    if (Object.values(patch).every((v) => v === undefined)) throw invalid(path, 'nothing to change');
    const next: AnalyticsStat = {
      ...before,
      title: (patch.title ?? before.title).trim(),
      unit: (patch.unit ?? before.unit).trim(),
      format: patch.format ?? before.format,
      hero: patch.hero ?? before.hero,
      updated_at: new Date(this.now()).toISOString(),
    };
    const problem = statInputProblem(next);
    if (problem) throw invalid(path, problem.message, problem.field);
    if (PROCESSORS[next.processor].totals !== (next.hero !== '')) throw invalid(path, 'unknown hero', 'hero');
    this.stats = this.stats.map((s) => (s.id === id ? next : s));
    return next;
  }

  reorder(ids: readonly string[], path: string): AnalyticsStat[] {
    const byId = new Map(this.stats.map((s) => [s.id, s]));
    if (ids.length !== byId.size || new Set(ids).size !== ids.length || !ids.every((id) => byId.has(id))) {
      throw invalid(path, 'must list every stat of the app exactly once', 'stat_ids');
    }
    this.stats = ids.map((id, position) => ({ ...byId.get(id)!, position }));
    return this.stats;
  }

  remove(id: string, path: string): void {
    if (!this.stats.some((s) => s.id === id)) throw notFound(path);
    this.stats = this.stats.filter((s) => s.id !== id);
  }
}
