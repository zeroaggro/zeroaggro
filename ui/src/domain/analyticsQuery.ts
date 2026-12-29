/**
 * What an analytics query asks the cloud (ADR 0015 section 7, cloud/internal/api/analytics.go
 * `analyticsQuery`): the time window, the facet filters and, for the event endpoints, one event
 * name and typed prop = value filters. This module owns the wire rules of those parameters, so
 * a query the UI sends is one the server accepts:
 *
 * - `from` / `to`: RFC 3339 UTC, from before to, at most 366 days apart.
 * - `game_version` / `os_family`: repeatable, at most 32 values each.
 * - `name`: one event name, `^[a-z0-9][a-z0-9._-]{0,63}$`.
 * - `prop`: repeatable (at most 16, one per key), `key:type:value` with type string, number or
 *   bool. A string value is the rest of the parameter (it may contain ':'), a number a finite
 *   JSON number, a bool `true` or `false`.
 *
 * Every function here is pure.
 */

import type { SeriesWindow } from '../api/types';

const HOUR = 3_600_000;
const DAY = 24 * HOUR;

/** The ranges the view offers (approved mockup: 24h / 7d / 30d / 90d). */
export const ANALYTICS_RANGES = ['24h', '7d', '30d', '90d'] as const;
export type AnalyticsRange = (typeof ANALYTICS_RANGES)[number];

/** analytics.OSFamily: the closed enum of the wire contract. */
export const OS_FAMILIES = ['windows', 'linux', 'macos', 'android', 'ios', 'web', 'other'] as const;
export type OsFamily = (typeof OS_FAMILIES)[number];

export function isOsFamily(v: unknown): v is OsFamily {
  return typeof v === 'string' && (OS_FAMILIES as readonly string[]).includes(v);
}

/** store.MaxAnalyticsRange. */
export const MAX_RANGE_MS = 366 * DAY;
/** cloud maxFacetValues: repeated game_version and os_family values. */
export const MAX_FACET_VALUES = 32;
/** analytics.MaxPropsPerEvent: prop filters per query. */
export const MAX_PROP_FILTERS = 16;
/** analytics.MaxPropStringLen, in UTF-8 bytes. */
export const MAX_PROP_STRING_BYTES = 64;
/** analytics.MaxGameVersionLen, in bytes. */
export const MAX_GAME_VERSION_BYTES = 32;

/** A half-open time window [from, to) in epoch milliseconds. */
export interface TimeWindow {
  readonly from: number;
  readonly to: number;
}

/**
 * The window of `range` at `now`. Day ranges cover whole UTC days, today included: 7d is today
 * and the six days before it. 24h is the current UTC hour and the 23 before it. Both end at the
 * next boundary, so the window (and the query cache key) stays the same for a whole hour or day
 * instead of changing on every clock tick.
 */
export function rangeWindow(range: AnalyticsRange, now: number): TimeWindow {
  if (range === '24h') {
    const to = Math.floor(now / HOUR) * HOUR + HOUR;
    return { from: to - DAY, to };
  }
  const days = Number(range.slice(0, -1));
  const to = Math.floor(now / DAY) * DAY + DAY;
  return { from: to - days * DAY, to };
}

/** The window of `days` whole UTC days ending today; the longest is MAX_RANGE_MS. */
export function lastDaysWindow(days: number, now: number): TimeWindow {
  const to = Math.floor(now / DAY) * DAY + DAY;
  return { from: to - Math.min(days * DAY, MAX_RANGE_MS), to };
}

/** RFC 3339 in UTC as the server's shape check takes it: `2026-12-18T00:00:00Z`. */
export function rfc3339(ms: number): string {
  return new Date(ms).toISOString().replace('.000Z', 'Z');
}

/* ───────── Identifiers and values (public/pkg/analytics) ───────── */

const EVENT_NAME = /^[a-z0-9][a-z0-9._-]{0,63}$/;
const PROP_KEY = /^[a-z0-9][a-z0-9_.-]{0,31}$/;

/** analytics.ValidEventName. */
export function isValidEventName(s: string): boolean {
  return EVENT_NAME.test(s);
}

/** analytics.ValidPropKey. */
export function isValidPropKey(s: string): boolean {
  return PROP_KEY.test(s);
}

/** analytics.ValidGameVersion: 0..32 bytes of printable ASCII, no space at either end. "" is the omitted version. */
export function isValidGameVersion(s: string): boolean {
  return s.length <= MAX_GAME_VERSION_BYTES && /^[\x20-\x7e]*$/.test(s) && !/^ | $/.test(s);
}

const utf8 = new TextEncoder();
/** UTF-8 byte length (lengths in the contract are bytes, never UTF-16 units). */
export function utf8Bytes(s: string): number {
  return utf8.encode(s).length;
}

function hasLoneSurrogate(s: string): boolean {
  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i);
    if (c >= 0xd800 && c <= 0xdbff) {
      const next = s.charCodeAt(i + 1);
      if (!(next >= 0xdc00 && next <= 0xdfff)) return true;
      i++;
    } else if (c >= 0xdc00 && c <= 0xdfff) {
      return true;
    }
  }
  return false;
}

// eslint-disable-next-line no-control-regex -- the contract's control-character ranges
const CONTROL = /[\u0000-\u001F\u007F-\u009F]/;

/**
 * Why `s` is not a valid string prop value, or null: at most 64 UTF-8 bytes, no control
 * characters (U+0000..U+001F, U+007F..U+009F), no U+FFFD and no unpaired surrogate (which
 * encodeURIComponent would throw on and Go would decode to U+FFFD).
 */
export function propStringProblem(s: string): string | null {
  if (hasLoneSurrogate(s) || s.includes('\uFFFD')) return 'contains an invalid character';
  if (CONTROL.test(s)) return 'must not contain control characters';
  if (utf8Bytes(s) > MAX_PROP_STRING_BYTES) return `must be at most ${MAX_PROP_STRING_BYTES} bytes of UTF-8`;
  return null;
}

const JSON_NUMBER = /^-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?$/;

/**
 * Reads a typed number: exactly a finite JSON number (no space, `+`, hex, `NaN` or `Infinity`),
 * as the server's `number` filter takes it. Null for anything else.
 */
export function parseJsonNumber(raw: string): number | null {
  if (!JSON_NUMBER.test(raw)) return null;
  const n = Number(raw);
  return Number.isFinite(n) ? n : null;
}

/* ───────── Prop filters ───────── */

export type PropFilterKind = 'string' | 'number' | 'bool';

/** One typed prop = value filter (store.AnalyticsPropMatch). */
export type PropFilter =
  | { readonly key: string; readonly kind: 'string'; readonly value: string }
  | { readonly key: string; readonly kind: 'number'; readonly value: number }
  | { readonly key: string; readonly kind: 'bool'; readonly value: boolean };

export type Parsed<T> = { ok: true; value: T } | { ok: false; error: string };

/** Builds a filter from what the user typed or picked, with the server's validation. */
export function parsePropFilter(key: string, kind: PropFilterKind, raw: string): Parsed<PropFilter> {
  if (!isValidPropKey(key)) return { ok: false, error: 'The key must be a prop key (a–z, 0–9, “.”, “_”, “-”; up to 32).' };
  if (kind === 'number') {
    const n = parseJsonNumber(raw.trim());
    return n === null ? { ok: false, error: 'Enter a number, e.g. 3 or 12.5.' } : { ok: true, value: { key, kind, value: n } };
  }
  if (kind === 'bool') {
    if (raw !== 'true' && raw !== 'false') return { ok: false, error: 'Pick true or false.' };
    return { ok: true, value: { key, kind, value: raw === 'true' } };
  }
  const problem = propStringProblem(raw);
  return problem ? { ok: false, error: `The value ${problem}.` } : { ok: true, value: { key, kind, value: raw } };
}

/** The filter's value as the user reads it (and as the `prop` parameter carries it). */
export function propFilterValueText(f: PropFilter): string {
  if (f.kind === 'bool') return f.value ? 'true' : 'false';
  if (f.kind === 'number') return String(f.value);
  return f.value;
}

/** The `prop` query parameter: `key:type:value`, before URL encoding. */
export function serializePropFilter(f: PropFilter): string {
  return `${f.key}:${f.kind}:${propFilterValueText(f)}`;
}

/** Same key and the same typed value. */
export function samePropFilter(a: PropFilter, b: PropFilter): boolean {
  return a.key === b.key && a.kind === b.kind && a.value === b.value;
}

/**
 * Adds `f`, replacing a filter on the same key (the server takes one per key). Refuses more than
 * `max`: a query's 17th by default.
 */
export function withPropFilter(filters: readonly PropFilter[], f: PropFilter, max = MAX_PROP_FILTERS): Parsed<PropFilter[]> {
  const rest = filters.filter((x) => x.key !== f.key);
  if (rest.length >= max) return { ok: false, error: `At most ${max} filters.` };
  return { ok: true, value: [...rest, f] };
}

/* ───────── Queries ───────── */

/** The parameters every analytics query takes (store.AnalyticsFilter). */
export interface AnalyticsQuery {
  readonly window: TimeWindow;
  /** Keep only these game versions ("" is the omitted version); empty: all. */
  readonly versions: readonly string[];
  /** Keep only these OS families; empty: all. */
  readonly osFamilies: readonly OsFamily[];
}

/** The event endpoints' parameters (store.AnalyticsEventQuery). */
export interface AnalyticsEventQuery extends AnalyticsQuery {
  /** One event name; required by the prop breakdown. */
  readonly name?: string;
  readonly props: readonly PropFilter[];
}

/** Where the Events & KV Explorer starts. */
export interface ExplorerPreset {
  name: string;
  filters: readonly PropFilter[];
  /** The prop key to break down; else the event's most frequent one. */
  prop?: string;
}

/** Why the server would refuse `q` (the parameter and a reason), or null. */
export function analyticsQueryProblem(q: AnalyticsQuery | AnalyticsEventQuery): { param: string; reason: string } | null {
  const { from, to } = q.window;
  if (!Number.isFinite(from) || !Number.isFinite(to) || !(from < to)) return { param: 'to', reason: 'must be after from' };
  if (to - from > MAX_RANGE_MS) return { param: 'to', reason: 'the range must not exceed 366 days' };
  if (q.versions.length > MAX_FACET_VALUES || !q.versions.every(isValidGameVersion)) return { param: 'game_version', reason: 'invalid game version' };
  if (q.osFamilies.length > MAX_FACET_VALUES || !q.osFamilies.every(isOsFamily)) return { param: 'os_family', reason: 'unknown OS family' };
  if ('props' in q) {
    if (q.name !== undefined && !isValidEventName(q.name)) return { param: 'name', reason: 'must be a valid event name' };
    if (q.props.length > MAX_PROP_FILTERS) return { param: 'prop', reason: 'at most 16 prop filters' };
    const keys = new Set<string>();
    for (const f of q.props) {
      if (keys.has(f.key)) return { param: 'prop', reason: 'each prop key may be filtered once' };
      keys.add(f.key);
      const again = parsePropFilter(f.key, f.kind, propFilterValueText(f));
      if (!again.ok) return { param: 'prop', reason: again.error };
    }
  }
  return null;
}

/** A query the server would refuse: a bug in the caller, never user input that got through. */
export class AnalyticsQueryError extends Error {
  override readonly name = 'AnalyticsQueryError';
  constructor(readonly param: string, reason: string) {
    super(`analytics query: ${param} ${reason}`);
  }
}

const facetParts = (q: Pick<AnalyticsQuery, 'versions' | 'osFamilies'>): string[] => [
  ...q.versions.map((v) => `game_version=${encodeURIComponent(v)}`),
  ...q.osFamilies.map((o) => `os_family=${encodeURIComponent(o)}`),
];

/** The time selection of a series request: `range`, or `from` and `to`; then `min_tier`. */
export function encodeSeriesWindow(w: SeriesWindow): string {
  const time = w.range !== undefined ? [`range=${w.range}`] : [`from=${encodeURIComponent(rfc3339(w.from))}`, `to=${encodeURIComponent(rfc3339(w.to))}`];
  return [...time, ...(w.minTier ? [`min_tier=${w.minTier}`] : [])].join('&');
}

/** store.AnalyticsMetric: a session metric, or a sum or count stat of the board by its ID. */
export type AppSeriesMetric = 'session_count' | 'session_length_avg' | 'session_length_total' | `stat:${string}`;

/** What `…/series` answers: one metric of an app over a window, for some versions and OS families. */
export type AppSeriesQuery = SeriesWindow & {
  metric: AppSeriesMetric;
  versions?: readonly string[];
  osFamilies?: readonly OsFamily[];
};

export function encodeAppSeriesQuery(q: AppSeriesQuery): string {
  return [`metric=${encodeURIComponent(q.metric)}`, encodeSeriesWindow(q), ...facetParts({ versions: q.versions ?? [], osFamilies: q.osFamilies ?? [] })].join('&');
}

/** Only the facets of `q`, for the live endpoint: it refuses a range. Empty without a filter. */
export function encodeFacets(q: AnalyticsQuery): string {
  const problem = analyticsQueryProblem(q);
  if (problem) throw new AnalyticsQueryError(problem.param, problem.reason);
  return facetParts(q).join('&');
}

/**
 * The query string (without `?`) of `q`, in a fixed order: from, to, game_version…,
 * os_family…, name, prop…. Throws AnalyticsQueryError for a query the server would refuse.
 */
export function encodeAnalyticsQuery(q: AnalyticsQuery | AnalyticsEventQuery): string {
  const problem = analyticsQueryProblem(q);
  if (problem) throw new AnalyticsQueryError(problem.param, problem.reason);
  const enc = encodeURIComponent;
  const parts = [`from=${enc(rfc3339(q.window.from))}`, `to=${enc(rfc3339(q.window.to))}`, ...facetParts(q)];
  if ('props' in q) {
    if (q.name !== undefined) parts.push(`name=${enc(q.name)}`);
    for (const f of q.props) parts.push(`prop=${enc(serializePropFilter(f))}`);
  }
  return parts.join('&');
}
