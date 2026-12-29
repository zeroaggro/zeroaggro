/**
 * Pure helpers of the Analytics view (ADR 0015): number and duration formatting, UTC day
 * arithmetic, level sorting, the sessions chart's buckets and the quota state. No Vue, no I/O.
 */
import type {
  AnalyticsDayCount,
  AnalyticsDrops,
  AnalyticsLevel,
  AnalyticsOverview,
  AnalyticsPropKey,
  AnalyticsTrendDay,
} from '../api/analyticsWire';
import { ApiError, changeOutcomeUnknown } from '../api/errors';
import type { PropFilterKind, TimeWindow } from './analyticsQuery';
import { formatCount } from './format';
import { MAX_NAME, nameFault } from './names';

export { changeOutcomeUnknown, formatCount };

export const DAY_MS = 86_400_000;

/* ───────── Formatting ───────── */

/** Axis labels: 950, 9,500, 12K, 1.2M. */
export function formatCompact(n: number): string {
  if (n >= 1e6) return `${(n / 1e6).toFixed(1).replace(/\.0$/, '')}M`;
  if (n >= 1e4) return `${Math.round(n / 1e3)}K`;
  return formatCount(n);
}

/** a / b, 0 when b is 0. */
export function ratio(a: number, b: number): number {
  return b ? a / b : 0;
}

/** 0.123 → "12%" (digits: decimals). */
export function formatPct(x: number, digits = 0): string {
  return `${(x * 100).toFixed(digits)}%`;
}

/** A duration in milliseconds: "42s", "3m 05s", "1h 02m"; "–" for null (no data). */
export function formatDuration(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms)) return '–';
  const s = Math.max(0, Math.round(ms / 1000));
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${String(s % 60).padStart(2, '0')}s`;
  return `${Math.floor(m / 60)}h ${String(m % 60).padStart(2, '0')}m`;
}

/** A prop value for display: whole numbers with separators, others with up to 3 decimals. */
export function formatNumber(n: number): string {
  if (Number.isInteger(n)) return formatCount(n);
  return new Intl.NumberFormat('en-US', { maximumFractionDigits: 3 }).format(n);
}

/** The omitted game version ("") reads as "(no version)". */
export function versionLabel(v: string): string {
  return v === '' ? '(no version)' : v;
}

/* ───────── UTC days ───────── */

/** `YYYY-MM-DD` of the UTC day holding `ms`. */
export function utcDayKey(ms: number): string {
  return new Date(ms).toISOString().slice(0, 10);
}

/** Start (00:00 UTC) of the UTC day holding `ms`. */
export function utcDayStart(ms: number): number {
  return Math.floor(ms / DAY_MS) * DAY_MS;
}

/** Start of the UTC day `YYYY-MM-DD`. */
export function dayKeyMs(day: string): number {
  return Date.parse(`${day}T00:00:00Z`);
}

const MON = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];

/** "11 Dec" (UTC). */
export function formatDayShort(day: string): string {
  const d = new Date(dayKeyMs(day));
  return `${d.getUTCDate()} ${MON[d.getUTCMonth()]}`;
}

/** "11 Dec 2026, 20:42 UTC" for an ISO timestamp. */
export function formatUtcTime(iso: string): string {
  const d = new Date(iso);
  const hh = String(d.getUTCHours()).padStart(2, '0');
  const mm = String(d.getUTCMinutes()).padStart(2, '0');
  return `${d.getUTCDate()} ${MON[d.getUTCMonth()]} ${d.getUTCFullYear()}, ${hh}:${mm} UTC`;
}

/** Milliseconds until the next 00:00 UTC, when the daily quota resets. */
export function msUntilUtcMidnight(now: number): number {
  return utcDayStart(now) + DAY_MS - now;
}

/** "3h 18m" / "42m" for a countdown. */
export function formatCountdown(ms: number): string {
  const m = Math.max(0, Math.ceil(ms / 60_000));
  return m >= 60 ? `${Math.floor(m / 60)}h ${String(m % 60).padStart(2, '0')}m` : `${m}m`;
}

/* ───────── Overview ───────── */

/** Change of sessions against the previous equal range; null without earlier sessions. */
export function sessionDelta(o: Pick<AnalyticsOverview, 'sessions' | 'prev_sessions'>): number | null {
  return o.prev_sessions > 0 ? (o.sessions - o.prev_sessions) / o.prev_sessions : null;
}

/** Sessions that sent no session.end: crashed, killed or lost network. */
export function sessionsWithoutEnd(o: Pick<AnalyticsOverview, 'unfinished' | 'heartbeat_only'>): number {
  return o.unfinished + o.heartbeat_only;
}

export interface QuotaState {
  used: number;
  limit: number;
  /** used / limit, clamped to 0..1. */
  fill: number;
  /** The app stored its daily quota today: ingest answers 429 until 00:00 UTC. */
  reached: boolean;
}

export function quotaState(o: Pick<AnalyticsOverview, 'stored_today' | 'daily_quota'>): QuotaState {
  const fill = o.daily_quota > 0 ? Math.min(1, o.stored_today / o.daily_quota) : 0;
  return { used: o.stored_today, limit: o.daily_quota, fill, reached: o.daily_quota > 0 && o.stored_today >= o.daily_quota };
}

/** The ingest caps (public/pkg/analytics: MaxEventsPerSession, MaxDistinctNamesPerApp, MaxDistinctPropKeysPerApp). */
export const MAX_EVENTS_PER_SESSION = 500;
export const MAX_EVENT_NAMES = 256;
export const MAX_PROP_KEYS = 128;

/**
 * Why data is missing although ingest answered 204 (ADR 0015 section 5): one sentence per cap
 * that dropped something on the range's UTC days, for the whole app (the counters ignore the
 * version and OS filters). Duplicates from retried batches are not missing data.
 */
export function dropNotes(d: AnalyticsDrops): string[] {
  const out: string[] = [];
  const n = (v: number, one: string, many: string) => `${formatCount(v)} ${v === 1 ? one : many}`;
  if (d.dropped_session_cap > 0)
    out.push(`${n(d.dropped_session_cap, 'event was', 'events were')} dropped because a session already held ${MAX_EVENTS_PER_SESSION} events.`);
  if (d.dropped_name_cap > 0)
    out.push(`${n(d.dropped_name_cap, 'event was', 'events were')} dropped because the app already has ${MAX_EVENT_NAMES} event names.`);
  if (d.dropped_prop_keys > 0)
    out.push(`${n(d.dropped_prop_keys, 'property was', 'properties were')} removed because the app already has ${MAX_PROP_KEYS} property keys.`);
  return out;
}

/** The current overview holds no session and no event at all. */
export function isEmptyOverview(o: Pick<AnalyticsOverview, 'sessions' | 'events'>): boolean {
  return o.sessions === 0 && o.events === 0;
}

/** One bar of the sessions chart: a UTC day. */
export interface SessionBucket {
  day: string;
  sessions: number;
  /** From the daily rollup (closed days the window covers whole); null otherwise. */
  ended: number | null;
  /** Today: the day is still running. */
  partial: boolean;
}

/**
 * The chart's bars: the overview's sessions per day of the range, with the trend's rolled-up
 * figures for closed days. The rollup counts whole UTC days and outlives the raw events, so a day
 * the window covers whole takes the larger of both session counts (the raw count is 0 once its
 * events passed the plan's raw retention). A day the window cuts (the 24 h range) keeps the raw
 * count of its part and shows no rollup figures: they belong to the whole day. Today is marked
 * partial (the trend never holds it).
 */
export function sessionBuckets(daily: readonly AnalyticsDayCount[], trend: readonly AnalyticsTrendDay[], window: TimeWindow, now: number): SessionBucket[] {
  const today = utcDayKey(now);
  const byDay = new Map(trend.map((t) => [t.day, t]));
  return daily.map((d) => {
    const t = coversDay(window, d.day) ? byDay.get(d.day) : undefined;
    return {
      day: d.day,
      sessions: t ? Math.max(d.count, t.sessions) : d.count,
      ended: t ? t.ended : null,
      partial: d.day === today,
    };
  });
}

/**
 * The rolled-up trend holds a session or event; with `window`, only on days it covers whole (a
 * rollup counts its whole day, so a cut day's figure may lie outside the window).
 */
export function trendHasData(trend: readonly AnalyticsTrendDay[], window?: TimeWindow): boolean {
  return trend.some((t) => (t.sessions > 0 || t.events > 0) && (!window || coversDay(window, t.day)));
}

/** The window holds the whole UTC day `day` (`YYYY-MM-DD`). */
function coversDay(window: TimeWindow, day: string): boolean {
  const start = Date.parse(`${day}T00:00:00Z`);
  return start >= window.from && start + DAY_MS <= window.to;
}

/** Some bar counts more sessions than the raw events still hold: older days come from rollups. */
export function bucketsBeyondRaw(daily: readonly AnalyticsDayCount[], buckets: readonly SessionBucket[]): boolean {
  const raw = new Map(daily.map((d) => [d.day, d.count]));
  return buckets.some((b) => b.sessions > (raw.get(b.day) ?? 0));
}

/** One bar of a BarChart, with its tooltip. */
export interface ChartBar {
  label: string;
  value: number;
  /** A bucket that is still filling (today): drawn lighter. */
  partial?: boolean;
  tipTitle: string;
  tipRows: readonly (readonly [string, string])[];
}

/** The line and the area under it of a spark in a 100 × 30 box, scaled from zero; null for fewer than two points. */
export function sparkPaths(values: readonly number[]): { area: string; line: string } | null {
  if (values.length < 2) return null;
  const w = 100;
  const h = 30;
  const max = Math.max(...values, 1);
  const pts = values.map((v, i) => `${((i / (values.length - 1)) * w).toFixed(1)},${(h - 1.5 - (v / max) * (h - 5)).toFixed(1)}`);
  return { area: `M0,${h} L${pts.join(' L')} L${w},${h} Z`, line: `M${pts.join(' L')}` };
}

/* ───────── Levels ───────── */

const COLLATOR = new Intl.Collator('en', { numeric: true, sensitivity: 'base' });

/** Natural order: "1-2" before "1-10", "Level 9" before "Level 10"; ties broken by code units. */
export function naturalCompare(a: string, b: string): number {
  return COLLATOR.compare(a, b) || (a < b ? -1 : a > b ? 1 : 0);
}

export type LevelSort = 'order' | 'pass' | 'ttp';

export const LEVEL_SORTS: readonly { id: LevelSort; label: string }[] = [
  { id: 'order', label: 'Level order' },
  { id: 'pass', label: 'Lowest pass rate' },
  { id: 'ttp', label: 'Longest time to pass' },
];

/** Level.end events of a level: every attempt with an outcome. */
export function levelEnds(l: Pick<AnalyticsLevel, 'passes' | 'fails' | 'abandons'>): number {
  return l.passes + l.fails + l.abandons;
}

/**
 * A sorted copy. "order": natural order of the level values. "pass": lowest pass rate first,
 * levels without an ended attempt last. "ttp": longest median time to pass first, levels
 * nobody passed last. Ties fall back to natural order, so the order is stable.
 */
export function sortLevels(levels: readonly AnalyticsLevel[], mode: LevelSort): AnalyticsLevel[] {
  const natural = (a: AnalyticsLevel, b: AnalyticsLevel) => naturalCompare(a.level, b.level);
  const rows = [...levels];
  if (mode === 'pass') {
    const key = (l: AnalyticsLevel) => (levelEnds(l) ? l.pass_rate : Number.POSITIVE_INFINITY);
    return rows.sort((a, b) => key(a) - key(b) || natural(a, b));
  }
  if (mode === 'ttp') {
    const key = (l: AnalyticsLevel) => l.time_to_pass_p50_ms ?? Number.NEGATIVE_INFINITY;
    return rows.sort((a, b) => (key(a) === key(b) ? natural(a, b) : key(b) > key(a) ? 1 : -1));
  }
  return rows.sort(natural);
}

export interface PassTries {
  label: string;
  sessions: number;
  /** Share of the sessions that reached the level. */
  share: number;
  /** "Not passed" is drawn muted. */
  muted: boolean;
}

/** How many tries the sessions that reached a level needed until their first pass. */
export function passTries(l: AnalyticsLevel): PassTries[] {
  const notPassed = Math.max(0, l.sessions - l.sessions_passed);
  const rows: [string, number, boolean][] = [
    ['1st try', l.passed_first_attempt, false],
    ['2nd try', l.passed_second_attempt, false],
    ['3+ tries', l.passed_later_attempt, false],
    ['Not passed in the session', notPassed, true],
  ];
  return rows.map(([label, sessions, muted]) => ({ label, sessions, share: ratio(sessions, l.sessions), muted }));
}

/* ───────── Events ───────── */

/** The standard session and level events; everything else is a custom event. */
const STANDARD_EVENTS = new Set(['session.start', 'session.end', 'session.heartbeat', 'level.start', 'level.end']);

export function isStandardEvent(name: string): boolean {
  return STANDARD_EVENTS.has(name);
}

/** The value type a prop key mostly carries; a filter on it uses that kind. */
export function dominantKind(k: Pick<AnalyticsPropKey, 'strings' | 'numbers' | 'bools'>): PropFilterKind {
  if (k.numbers >= k.strings && k.numbers >= k.bools && k.numbers > 0) return 'number';
  if (k.bools > k.strings) return 'bool';
  return 'string';
}

/** The kinds a prop key carries, most frequent first. */
export function propKinds(k: Pick<AnalyticsPropKey, 'strings' | 'numbers' | 'bools'>): PropFilterKind[] {
  const all: [PropFilterKind, number][] = [
    ['string', k.strings],
    ['number', k.numbers],
    ['bool', k.bools],
  ];
  return all.filter(([, n]) => n > 0).sort((a, b) => b[1] - a[1]).map(([kind]) => kind);
}

export const KIND_SHORT: Record<PropFilterKind, string> = { string: 'str', number: 'num', bool: 'bool' };

/** Props named `…_ms` hold milliseconds by convention; their stats also read as durations. */
export function isMillisKey(key: string): boolean {
  return /_ms$/.test(key);
}

/* ───────── Apps ───────── */

/** Up to two letters for the app avatar: "Starfall Demo" → "SD", "starfall" → "ST". */
export function appInitials(name: string): string {
  const words = name.match(/[\p{L}\p{N}]+/gu) ?? [];
  if (words.length === 0) return '?';
  if (words.length === 1) return words[0]!.slice(0, 2).toUpperCase();
  return (words[0]![0]! + words[1]![0]!).toUpperCase();
}

/**
 * The cloud keeps only a hash of an app's key, so no part of an old key can be shown: the masked
 * form is the same for every app.
 */
export const MASKED_KEY = `za_pub_${'•'.repeat(12)}`;

/** Why the cloud would refuse `name` as an app name, or null. */
export function appNameProblem(name: string): string | null {
  switch (nameFault(name)) {
    case 'empty':
      return 'Give the app a name.';
    case 'too_long':
      return `Use at most ${MAX_NAME} characters.`;
    case 'control':
      return 'Remove control characters.';
    case null:
      return null;
  }
}

export type AppAction = 'create' | 'rename' | 'toggle' | 'rotate' | 'delete';

/** What went wrong with an app change, in one sentence for the drawer or the dialog. */
export function describeAppError(err: unknown, action: AppAction): string {
  if (!(err instanceof ApiError)) return 'Something went wrong. Try again.';
  if (changeOutcomeUnknown(err)) return unknownOutcome(action, err);
  switch (err.code) {
    case 'plan_limit_exceeded':
      return err.message ? `${err.message.replace(/\.?$/, '.')} Delete an app you no longer need or upgrade the plan.` : 'Your plan’s app limit is reached.';
    case 'forbidden':
      return 'Only owners and editors can change apps.';
    case 'not_found':
      return 'This app no longer exists. It was probably deleted elsewhere.';
    case 'invalid_request':
      return err.field === 'name' ? 'The cloud refused this name. Use 1–100 characters without control characters.' : 'The cloud refused the change.';
    case 'rate_limited':
      return 'Too many requests right now. Try again in a minute.';
    default:
      break;
  }
  return `Couldn’t ${APP_ACTION_WHAT[action]} (${err.status}).`;
}

const APP_ACTION_WHAT: Record<AppAction, string> = {
  create: 'create the app',
  rename: 'rename the app',
  toggle: 'change the app',
  rotate: 'rotate the key',
  delete: 'delete the app',
};

function unknownOutcome(action: AppAction, err: ApiError): string {
  const why = err.isNetwork ? 'The cloud didn’t answer' : err.status < 300 ? 'The cloud’s answer couldn’t be read' : `The cloud answered ${err.status}`;
  const base = `${why}, so it is unclear whether it could ${APP_ACTION_WHAT[action]}.`;
  switch (action) {
    case 'create':
      return `${base} Check the app list before creating it again: a created app’s key is only shown in the answer, so rotate its key if it is there.`;
    case 'rotate':
      return `${base} If it did, the old key already gets 401 and the new one was lost: rotate again to get a key you can copy.`;
    default:
      return `${base} The list is reloaded; check it before trying again.`;
  }
}
