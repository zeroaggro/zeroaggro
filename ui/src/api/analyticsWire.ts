/**
 * Exact TypeScript mirrors of the cloud's analytics dashboard API (ADR 0015,
 * cloud/internal/api/analytics.go and the JSON of cloud/internal/store/analytics_*.go), with
 * runtime guards. The shapes are already what the view needs, so they double as its models:
 * analytics.ts returns them as validated, nothing renames them.
 *
 * Like wire.ts, a guard checks every item, and one malformed item rejects the whole answer.
 * Unknown fields are ignored. Go encodes an empty result list of the store as `null` for some
 * fields (overview facets, top events, the events list, the histogram); those guards accept null,
 * and the parse functions below hand the view an empty array instead.
 */
import { guards, isWireResolution, type WireResolution, type WireTime } from './wire';

const { isObj, isStr, isNonEmpty, isNum, isInt, isBool, isTime, isNullable, isArrayOf, isOpt } = guards;

/** store.AnalyticsApp. Its key is never readable; create and rotate-key return it once. */
export interface AnalyticsApp {
  id: string;
  name: string;
  disabled: boolean;
  created_at: WireTime;
  /** When the key was last rotated; null: never. */
  rotated_at: WireTime | null;
}

/** The answer of create and rotate-key: the app and its plaintext key, shown once. */
export interface AnalyticsAppWithKey {
  app: AnalyticsApp;
  /** `za_pub_` and 32 lowercase hex digits (analytics.ValidatePublicKey). */
  key: string;
}

/** store.AnalyticsDrops: ingest drop counters (ADR 0015 section 5). */
export interface AnalyticsDrops {
  deduped: number;
  dropped_session_cap: number;
  dropped_name_cap: number;
  dropped_prop_keys: number;
}

/** store.AnalyticsDayCount: one UTC day (`YYYY-MM-DD`). */
export interface AnalyticsDayCount {
  day: string;
  count: number;
}

/** store.AnalyticsFacet: one value of a facet and its sessions. */
export interface AnalyticsFacet {
  value: string;
  sessions: number;
}

/** store.AnalyticsEventStat. `session_share` comes only from the events endpoint (omitempty). */
export interface AnalyticsEventStat {
  name: string;
  events: number;
  sessions: number;
  session_share?: number;
}

/** store.AnalyticsOverview. */
export interface AnalyticsOverview {
  /** Sessions whose first event lies in the range; prev_sessions over the equal range before it. */
  sessions: number;
  prev_sessions: number;
  /** Percentiles of the session duration; null without sessions. */
  duration_p50_ms: number | null;
  duration_p90_ms: number | null;
  /** Sent session.end / no session.end but gameplay events / only start and heartbeats. */
  ended: number;
  unfinished: number;
  heartbeat_only: number;
  /** Stored events received in the range. */
  events: number;
  /** The app's quota use on the current UTC day, unfiltered. */
  stored_today: number;
  daily_quota: number;
  drops: AnalyticsDrops;
  /** Sessions per UTC day of the range, oldest first. */
  daily: AnalyticsDayCount[];
  /** Sessions per value, each ignoring its own filter, most sessions first. */
  versions: AnalyticsFacet[];
  os_families: AnalyticsFacet[];
  /** The most frequent event names except session.heartbeat. */
  top_events: AnalyticsEventStat[];
}

/** store.AnalyticsTrendDay: one rolled-up UTC day (today is not in it). */
export interface AnalyticsTrendDay {
  day: string;
  sessions: number;
  ended: number;
  /** Events except session.heartbeat. */
  events: number;
  duration_p50_ms: number | null;
  duration_p90_ms: number | null;
}

/** store.AnalyticsLevel. */
export interface AnalyticsLevel {
  level: string;
  /** level.start events, and the sessions with a start or end of the level. */
  starts: number;
  sessions: number;
  passes: number;
  fails: number;
  abandons: number;
  pass_rate: number;
  fail_rate: number;
  abandon_rate: number;
  /** level.start events without a matching level.end in their session. */
  unfinished: number;
  /** Single-attempt time to pass. */
  pass_time_p50_ms: number | null;
  pass_time_p90_ms: number | null;
  /** Sessions that passed the level, and over them: time spent in the level up to the first pass. */
  sessions_passed: number;
  time_to_pass_p50_ms: number | null;
  time_to_pass_p90_ms: number | null;
  /** elapsed_ms at the first pass: time since the session started. */
  elapsed_at_pass_p50_ms: number | null;
  elapsed_at_pass_p90_ms: number | null;
  passed_first_attempt: number;
  passed_second_attempt: number;
  passed_later_attempt: number;
}

/** store.AnalyticsPropKey: one prop key of an event and how often each value type occurs. */
export interface AnalyticsPropKey {
  key: string;
  events: number;
  strings: number;
  numbers: number;
  bools: number;
}

/** store.AnalyticsEvents. */
export interface AnalyticsEvents {
  /** Sessions with any event in the range and facets (not narrowed by name or props). */
  sessions: number;
  /** Event names matching the query, most frequent first. */
  events: AnalyticsEventStat[];
  /** Prop keys of the matching events of the named event; empty without a name. */
  prop_keys: AnalyticsPropKey[];
}

/** store.AnalyticsPropValueCount. */
export interface AnalyticsPropValueCount {
  value: string;
  kind: 'string' | 'bool';
  events: number;
  sessions: number;
}

/** store.AnalyticsBucket: [from, to); the last bucket includes max. */
export interface AnalyticsBucket {
  from: number;
  to: number;
  count: number;
}

/** store.AnalyticsNumericStats. */
export interface AnalyticsNumericStats {
  count: number;
  /** Omitted by a cloud from before the custom board. */
  sum?: number;
  min: number;
  max: number;
  avg: number;
  p50: number;
  p90: number;
  p95: number;
  histogram: AnalyticsBucket[];
}

/** store.AnalyticsPropBreakdown. */
export interface AnalyticsPropBreakdown {
  /** Events of the query, and those of them without the prop. */
  events: number;
  missing: number;
  /** Top string and bool values, most events first; other_events counts the rest. */
  values: AnalyticsPropValueCount[];
  other_events: number;
  /** Null when the prop has no numeric values. */
  numeric: AnalyticsNumericStats | null;
}

/* ───────── Custom board (#258) ───────── */

/** What a stat computes. */
export type StatProcessor = 'live_sessions' | 'sum' | 'count' | 'stats' | 'breakdown';
export type StatFormat = 'number' | 'compact' | 'duration_ms' | 'percent';
/** The big number of a sum or count card; '' for the other post-processors. */
export type StatHero = '' | 'all_time' | 'today' | 'rate_min' | 'this_year' | 'range';

/** One typed prop = value filter; the value is always text. */
export interface AnalyticsStatFilter {
  key: string;
  kind: 'string' | 'number' | 'bool';
  value: string;
}

/** store.AnalyticsStat: one card's definition. Fields its post-processor doesn't take are ''. */
export interface AnalyticsStat {
  id: string;
  /** Unique per app, ascending in board order; may have gaps. */
  position: number;
  title: string;
  processor: StatProcessor;
  event_name: string;
  prop_key: string;
  group_by: string;
  filters: AnalyticsStatFilter[];
  unit: string;
  format: StatFormat;
  hero: StatHero;
  created_at: WireTime;
  updated_at: WireTime;
}

export interface AnalyticsLiveResult {
  active_sessions: number;
  peak_24h: number;
  /** Active sessions inside a level; null when the app sends no level events. */
  active_runs: number | null;
  /** Sessions active per UTC clock hour, 24 points, the current hour last. */
  spark_24h: number[];
}

export interface AnalyticsDayValue {
  day: string;
  value: number;
}

/** this_year, all_time and daily_7d are saved totals: they ignore the version and OS filters. */
export interface AnalyticsCounterResult {
  today: number;
  rate_per_min: number;
  this_year: number;
  all_time: number;
  range_total: number;
  /** The 7 UTC days ending today. */
  daily_7d: AnalyticsDayValue[];
}

export interface AnalyticsDistResult {
  count: number;
  sum: number;
  min: number;
  max: number;
  avg: number;
  p50: number;
  p90: number;
}

export interface AnalyticsBreakdownRow {
  value: string;
  kind: 'string' | 'bool';
  value_total: number;
  events: number;
}

export interface AnalyticsBreakdownResult {
  total: number;
  mode: 'sum' | 'count';
  /** The largest groups first; other_* count the rest. */
  rows: AnalyticsBreakdownRow[];
  other_total: number;
  other_events: number;
}

/** A stat and its one result. A distribution without values is omitted. */
export interface AnalyticsBoardEntry {
  stat: AnalyticsStat;
  live?: AnalyticsLiveResult | null;
  counter?: AnalyticsCounterResult | null;
  distribution?: AnalyticsDistResult | null;
  breakdown?: AnalyticsBreakdownResult | null;
}

/** GET …/board: every stat of the app in board order, evaluated for one range and filter. */
export interface AnalyticsBoard {
  evaluated_at: WireTime;
  /** Most stats an app can have. */
  cap: number;
  has_level_events: boolean;
  stats: AnalyticsBoardEntry[];
}

/** GET …/board/live: the live card alone. */
export interface AnalyticsLiveResponse {
  evaluated_at: WireTime;
  has_level_events: boolean;
  live: AnalyticsLiveResult;
}

/* ───────── Guards ───────── */

const isCount = (v: unknown): v is number => isInt(v) && v >= 0;
const isDay = (v: unknown): v is string => isStr(v) && /^\d{4}-\d{2}-\d{2}$/.test(v);
const isMs = isNullable(isNum);
const PUBLIC_KEY = /^za_pub_[0-9a-f]{32}$/;
/** A list Go may encode as null when it is empty. */
const isList = <T>(item: (v: unknown) => v is T) => (v: unknown): v is T[] | null => v === null || isArrayOf(item)(v);
const list = <T>(v: T[] | null): T[] => v ?? [];

export function isAnalyticsApp(v: unknown): v is AnalyticsApp {
  return isObj(v) && isNonEmpty(v.id) && isStr(v.name) && isBool(v.disabled) && isTime(v.created_at) && isNullable(isTime)(v.rotated_at);
}

export function parseAnalyticsAppList(v: unknown): AnalyticsApp[] | undefined {
  return isList(isAnalyticsApp)(v) ? list(v) : undefined;
}

export function isAnalyticsAppWithKey(v: unknown): v is AnalyticsAppWithKey {
  return isObj(v) && isAnalyticsApp(v.app) && isStr(v.key) && PUBLIC_KEY.test(v.key);
}

function isDrops(v: unknown): v is AnalyticsDrops {
  return isObj(v) && isCount(v.deduped) && isCount(v.dropped_session_cap) && isCount(v.dropped_name_cap) && isCount(v.dropped_prop_keys);
}

const isDayCount = (v: unknown): v is AnalyticsDayCount => isObj(v) && isDay(v.day) && isCount(v.count);
const isFacet = (v: unknown): v is AnalyticsFacet => isObj(v) && isStr(v.value) && isCount(v.sessions);
const isEventStat = (v: unknown): v is AnalyticsEventStat =>
  isObj(v) && isNonEmpty(v.name) && isCount(v.events) && isCount(v.sessions) && isOpt(isNum)(v.session_share);

type Nullable<T, K extends keyof T> = Omit<T, K> & { [P in K]: T[P] | null };
type WireOverview = Nullable<AnalyticsOverview, 'daily' | 'versions' | 'os_families' | 'top_events'>;

function isWireOverview(v: unknown): v is WireOverview {
  return (
    isObj(v) && isCount(v.sessions) && isCount(v.prev_sessions) && isMs(v.duration_p50_ms) && isMs(v.duration_p90_ms) &&
    isCount(v.ended) && isCount(v.unfinished) && isCount(v.heartbeat_only) && isCount(v.events) &&
    isCount(v.stored_today) && isCount(v.daily_quota) && isDrops(v.drops) && isList(isDayCount)(v.daily) &&
    isList(isFacet)(v.versions) && isList(isFacet)(v.os_families) && isList(isEventStat)(v.top_events)
  );
}

/** The validated overview with every list present, or undefined for a malformed answer. */
export function parseAnalyticsOverview(v: unknown): AnalyticsOverview | undefined {
  if (!isWireOverview(v)) return undefined;
  return { ...v, daily: list(v.daily), versions: list(v.versions), os_families: list(v.os_families), top_events: list(v.top_events) };
}

const isTrendDay = (v: unknown): v is AnalyticsTrendDay =>
  isObj(v) && isDay(v.day) && isCount(v.sessions) && isCount(v.ended) && isCount(v.events) && isMs(v.duration_p50_ms) && isMs(v.duration_p90_ms);

export function parseAnalyticsTrend(v: unknown): AnalyticsTrendDay[] | undefined {
  return isObj(v) && isList(isTrendDay)(v.days) ? list(v.days) : undefined;
}

/** One bucket: `value` is null when its data is no longer stored, and for an average without sessions. */
export interface AnalyticsSeriesPoint {
  ts: WireTime;
  value: number | null;
  /** Sessions, or the stat's events, behind the value. */
  count?: number | null;
  /** Smallest and largest value of a sum stat's events. */
  min?: number | null;
  max?: number | null;
}

/** store.AnalyticsSeries: a metric over the buckets of [from, to), oldest first. */
export interface AnalyticsSeries {
  metric: string;
  /** "sessions", "sec" or the stat's unit. */
  unit: string;
  resolution: WireResolution;
  from: WireTime;
  to: WireTime;
  step_sec: number;
  points: AnalyticsSeriesPoint[];
  /** Exact totals (or averages) from sums and counts; each null if unknown. */
  summary: {
    in_view: number | null;
    today: number | null;
    yesterday: number | null;
    /** Covers every version and OS family, so it is null with a filter. */
    all_time: number | null;
  };
}

const isMaybeNum = isOpt(isNullable(isNum));
const isSeriesPoint = (v: unknown): v is AnalyticsSeriesPoint =>
  isObj(v) && isTime(v.ts) && isNullable(isNum)(v.value) && isMaybeNum(v.count) && isMaybeNum(v.min) && isMaybeNum(v.max);
const isSeriesSummary = (v: unknown): v is AnalyticsSeries['summary'] =>
  isObj(v) && isNullable(isNum)(v.in_view) && isNullable(isNum)(v.today) && isNullable(isNum)(v.yesterday) && isNullable(isNum)(v.all_time);

export function parseAnalyticsSeries(v: unknown): AnalyticsSeries | undefined {
  const ok = (s: unknown): s is AnalyticsSeries =>
    isObj(s) && isStr(s.metric) && isStr(s.unit) && isWireResolution(s.resolution) && isTime(s.from) && isTime(s.to) &&
    isInt(s.step_sec) && s.step_sec > 0 && isArrayOf(isSeriesPoint)(s.points) && isSeriesSummary(s.summary);
  return ok(v) ? v : undefined;
}

const isLevel = (v: unknown): v is AnalyticsLevel =>
  isObj(v) && isStr(v.level) && isCount(v.starts) && isCount(v.sessions) && isCount(v.passes) && isCount(v.fails) && isCount(v.abandons) &&
  isNum(v.pass_rate) && isNum(v.fail_rate) && isNum(v.abandon_rate) && isCount(v.unfinished) &&
  isMs(v.pass_time_p50_ms) && isMs(v.pass_time_p90_ms) && isCount(v.sessions_passed) &&
  isMs(v.time_to_pass_p50_ms) && isMs(v.time_to_pass_p90_ms) && isMs(v.elapsed_at_pass_p50_ms) && isMs(v.elapsed_at_pass_p90_ms) &&
  isCount(v.passed_first_attempt) && isCount(v.passed_second_attempt) && isCount(v.passed_later_attempt);

export function parseAnalyticsLevels(v: unknown): AnalyticsLevel[] | undefined {
  return isObj(v) && isList(isLevel)(v.levels) ? list(v.levels) : undefined;
}

const isPropKey = (v: unknown): v is AnalyticsPropKey =>
  isObj(v) && isNonEmpty(v.key) && isCount(v.events) && isCount(v.strings) && isCount(v.numbers) && isCount(v.bools);

export function parseAnalyticsEvents(v: unknown): AnalyticsEvents | undefined {
  if (!isObj(v) || !isCount(v.sessions) || !isList(isEventStat)(v.events) || !isList(isPropKey)(v.prop_keys)) return undefined;
  return { sessions: v.sessions, events: list(v.events), prop_keys: list(v.prop_keys) };
}

const isValueCount = (v: unknown): v is AnalyticsPropValueCount =>
  isObj(v) && isStr(v.value) && (v.kind === 'string' || v.kind === 'bool') && isCount(v.events) && isCount(v.sessions);
const isBucket = (v: unknown): v is AnalyticsBucket => isObj(v) && isNum(v.from) && isNum(v.to) && isCount(v.count);
type WireNumeric = Nullable<AnalyticsNumericStats, 'histogram'>;
const isWireNumeric = (v: unknown): v is WireNumeric =>
  isObj(v) && isCount(v.count) && isOpt(isNum)(v.sum) && isNum(v.min) && isNum(v.max) && isNum(v.avg) && isNum(v.p50) && isNum(v.p90) && isNum(v.p95) &&
  isList(isBucket)(v.histogram);

export function parseAnalyticsPropBreakdown(v: unknown): AnalyticsPropBreakdown | undefined {
  if (
    !isObj(v) || !isCount(v.events) || !isCount(v.missing) || !isList(isValueCount)(v.values) || !isCount(v.other_events) ||
    !isNullable(isWireNumeric)(v.numeric)
  ) {
    return undefined;
  }
  const numeric = v.numeric === null ? null : { ...v.numeric, histogram: list(v.numeric.histogram) };
  return { events: v.events, missing: v.missing, values: list(v.values), other_events: v.other_events, numeric };
}

/* ── Custom board ── */

const oneOf = <T extends string>(...values: T[]) => (v: unknown): v is T => (values as unknown[]).includes(v);
const isProcessor = oneOf<StatProcessor>('live_sessions', 'sum', 'count', 'stats', 'breakdown');
const isFormat = oneOf<StatFormat>('number', 'compact', 'duration_ms', 'percent');
const isHero = oneOf<StatHero>('', 'all_time', 'today', 'rate_min', 'this_year', 'range');
const isStatFilter = (v: unknown): v is AnalyticsStatFilter =>
  isObj(v) && isNonEmpty(v.key) && oneOf('string', 'number', 'bool')(v.kind) && isStr(v.value);

type WireStat = Nullable<AnalyticsStat, 'filters'>;
const isWireStat = (v: unknown): v is WireStat =>
  isObj(v) && isNonEmpty(v.id) && isCount(v.position) && isStr(v.title) && isProcessor(v.processor) && isStr(v.event_name) && isStr(v.prop_key) &&
  isStr(v.group_by) && isList(isStatFilter)(v.filters) && isStr(v.unit) && isFormat(v.format) && isHero(v.hero) && isTime(v.created_at) && isTime(v.updated_at);
const toStat = (s: WireStat): AnalyticsStat => ({ ...s, filters: list(s.filters) });

export function parseAnalyticsStat(v: unknown): AnalyticsStat | undefined {
  return isWireStat(v) ? toStat(v) : undefined;
}

/** The answer of PUT …/stats/order: every stat in its new place. */
export function parseAnalyticsStatList(v: unknown): AnalyticsStat[] | undefined {
  return isObj(v) && isList(isWireStat)(v.stats) ? list(v.stats).map(toStat) : undefined;
}

const isLive = (v: unknown): v is AnalyticsLiveResult =>
  isObj(v) && isCount(v.active_sessions) && isCount(v.peak_24h) && isNullable(isCount)(v.active_runs) && isArrayOf(isCount)(v.spark_24h);
const isDayValue = (v: unknown): v is AnalyticsDayValue => isObj(v) && isDay(v.day) && isNum(v.value);
const isCounter = (v: unknown): v is AnalyticsCounterResult =>
  isObj(v) && isNum(v.today) && isNum(v.rate_per_min) && isNum(v.this_year) && isNum(v.all_time) && isNum(v.range_total) && isArrayOf(isDayValue)(v.daily_7d);
const isDist = (v: unknown): v is AnalyticsDistResult =>
  isObj(v) && isCount(v.count) && isNum(v.sum) && isNum(v.min) && isNum(v.max) && isNum(v.avg) && isNum(v.p50) && isNum(v.p90);
const isBreakdownRow = (v: unknown): v is AnalyticsBreakdownRow =>
  isObj(v) && isStr(v.value) && oneOf('string', 'bool')(v.kind) && isNum(v.value_total) && isCount(v.events);
type WireBreakdown = Nullable<AnalyticsBreakdownResult, 'rows'>;
const isWireBreakdown = (v: unknown): v is WireBreakdown =>
  isObj(v) && isNum(v.total) && oneOf('sum', 'count')(v.mode) && isList(isBreakdownRow)(v.rows) && isNum(v.other_total) && isCount(v.other_events);

/** A result field that may be omitted or null. */
const isMaybe = <T>(item: (v: unknown) => v is T) => isOpt(isNullable(item));
type WireEntry = Omit<AnalyticsBoardEntry, 'stat' | 'breakdown'> & { stat: WireStat; breakdown?: WireBreakdown | null };
const isWireEntry = (v: unknown): v is WireEntry =>
  isObj(v) && isWireStat(v.stat) && isMaybe(isLive)(v.live) && isMaybe(isCounter)(v.counter) && isMaybe(isDist)(v.distribution) && isMaybe(isWireBreakdown)(v.breakdown);
const toEntry = (e: WireEntry): AnalyticsBoardEntry => ({
  stat: toStat(e.stat),
  live: e.live ?? null,
  counter: e.counter ?? null,
  distribution: e.distribution ?? null,
  breakdown: e.breakdown ? { ...e.breakdown, rows: list(e.breakdown.rows) } : null,
});

export function parseAnalyticsBoard(v: unknown): AnalyticsBoard | undefined {
  if (!isObj(v) || !isTime(v.evaluated_at) || !isCount(v.cap) || !isBool(v.has_level_events) || !isList(isWireEntry)(v.stats)) return undefined;
  return { evaluated_at: v.evaluated_at, cap: v.cap, has_level_events: v.has_level_events, stats: list(v.stats).map(toEntry) };
}

export function parseAnalyticsLive(v: unknown): AnalyticsLiveResponse | undefined {
  if (!isObj(v) || !isTime(v.evaluated_at) || !isBool(v.has_level_events) || !isLive(v.live)) return undefined;
  return { evaluated_at: v.evaluated_at, has_level_events: v.has_level_events, live: v.live };
}
