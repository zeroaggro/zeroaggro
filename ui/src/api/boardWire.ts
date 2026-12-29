/**
 * TypeScript mirrors of the project board API (docs/adr/0018-project-board.md): the DTOs of the
 * cloud's store package, 1:1, with runtime guards. As in ./wire.ts, one malformed item rejects the
 * whole response and unknown fields are ignored. This SPA ships inside the server it talks to, so
 * an unknown kind is a contract break and not a newer server.
 */
import { guards, isWireResolution, type WireResolution, type WireTime } from './wire';

const { isObj, isStr, isNonEmpty, isNum, isInt, isBool, isTime, isNullable, isArrayOf, isOpt } = guards;
const oneOf =
  <T extends string>(values: readonly T[]) =>
  (v: unknown): v is T =>
    typeof v === 'string' && (values as readonly string[]).includes(v);

/** store.BoardKind */
export const BOARD_KINDS = ['fleet_health', 'chart', 'kpi', 'breakdown', 'distribution'] as const;
export type BoardKind = (typeof BOARD_KINDS)[number];
/** store.BoardLayout */
export const BOARD_LAYOUTS = ['overlay', 'stacked'] as const;
export type BoardLayout = (typeof BOARD_LAYOUTS)[number];
/** The windows a card can be saved with, shortest first. */
export const BOARD_WINDOWS = ['1h', '24h', '7d', '30d', '90d', '365d'] as const;
export type BoardWindow = (typeof BOARD_WINDOWS)[number];
/** store.BoardAgg: what a bucket and the headline are made of. */
export const BOARD_AGGS = ['avg', 'min', 'max', 'sum', 'latest', 'count', 'total', 'p50', 'p90', 'p95', 'live', 'rate'] as const;
export type BoardAgg = (typeof BOARD_AGGS)[number];
export const BOARD_SOURCES = ['device', 'app'] as const;
export type BoardSource = (typeof BOARD_SOURCES)[number];

/** What a series shows: the part of it a client sends (store.BoardSeriesSpec). */
export interface BoardSeriesInput {
  source: BoardSource;
  device_id?: string;
  source_id?: string;
  app_id?: string;
  metric: string;
  agg?: BoardAgg;
  label?: string;
}
/** A series as the server returns it; `unit` and `missing` are output only and refused on input. */
export interface BoardSeriesSpec extends BoardSeriesInput {
  /** "percent", "bytes", "sessions", a stat's unit, …; "" when the metric has none. */
  unit: string;
  /** Its device, source, app or stat is gone. */
  missing: boolean;
}

export interface BoardCard {
  id: string;
  position: number;
  title: string;
  kind: BoardKind;
  layout: BoardLayout;
  window: BoardWindow;
  series: BoardSeriesSpec[];
  /** Any series is missing. */
  source_missing: boolean;
  created_at: WireTime;
  updated_at: WireTime;
}

/** The wire's severity strings; another one still counts as an open issue. */
export type BoardSeverity = 'info' | 'warn' | 'critical' | (string & {});
export interface FleetDevice {
  id: string;
  name: string;
  kind: 'agent' | 'relay';
  status: 'ok' | 'late' | 'missing' | 'never_seen';
  open_issues: number;
  worst_severity: BoardSeverity | null;
}
export interface FleetHealth {
  total_devices: number;
  /** Devices whose status is ok or late. */
  healthy_devices: number;
  agents: number;
  relays: number;
  /** Of the whole project, also of sources without a device. */
  open_issues: number;
  worst_severity: BoardSeverity | null;
  devices: FleetDevice[];
}

export interface BoardResponse {
  evaluated_at: WireTime;
  max_cards: number;
  /** The metric ranges the project's plan allows. */
  allowed_metric_ranges: string[];
  fleet_health: FleetHealth;
  cards: BoardCard[];
}

export interface BoardPoint {
  ts: WireTime;
  value: number | null;
  min?: number;
  max?: number;
  count?: number;
}
export interface BoardSummary {
  in_view: number | null;
  latest: number | null;
  today?: number;
  yesterday?: number;
  all_time?: number;
  peak_24h?: number;
  avg_24h?: number;
}
export interface BoardBreakdown {
  /** At most ten, largest first; "" is a version without a name. */
  rows: { label: string; value: number }[];
  /** Null where a sum says nothing (devices, percentages). */
  total: number | null;
  other: number | null;
}
export interface BoardDistribution {
  count: number;
  sum: number;
  min: number;
  max: number;
  avg: number;
  p50: number;
  p90: number;
  p95: number;
}
export interface BoardDataSeries {
  index: number;
  label: string;
  unit: string;
  source: BoardSource;
  missing: boolean;
  /** Every series has the same timestamps; empty for a missing series and for a breakdown. */
  points: BoardPoint[];
  summary: BoardSummary;
  breakdown?: BoardBreakdown;
  /** Absent while there is no value in the window. */
  distribution?: BoardDistribution;
}
export interface BoardCardData {
  evaluated_at: WireTime;
  kind: BoardKind;
  resolution: WireResolution;
  bucket_sec: number;
  from: WireTime;
  /** Exclusive. */
  to: WireTime;
  /** The layout that works: more than two units are always stacked. */
  layout_hint: BoardLayout;
  series: BoardDataSeries[];
}

/* ───────── Guards ───────── */

const isStrOrNull = isNullable(isStr);
const isNumOrNull = isNullable(isNum);

function isSeries(v: unknown): v is BoardSeriesSpec {
  return (
    isObj(v) && oneOf(BOARD_SOURCES)(v.source) && isOpt(isStr)(v.device_id) && isOpt(isStr)(v.source_id) && isOpt(isStr)(v.app_id) &&
    isNonEmpty(v.metric) && isOpt(oneOf(BOARD_AGGS))(v.agg) && isOpt(isStr)(v.label) && isStr(v.unit) && isBool(v.missing)
  );
}

export function isBoardCard(v: unknown): v is BoardCard {
  return (
    isObj(v) && isNonEmpty(v.id) && isInt(v.position) && isStr(v.title) && oneOf(BOARD_KINDS)(v.kind) && oneOf(BOARD_LAYOUTS)(v.layout) &&
    oneOf(BOARD_WINDOWS)(v.window) && isArrayOf(isSeries)(v.series) && isBool(v.source_missing) && isTime(v.created_at) && isTime(v.updated_at)
  );
}

const isFleetDevice = (v: unknown): v is FleetDevice =>
  isObj(v) && isNonEmpty(v.id) && isStr(v.name) && oneOf(['agent', 'relay'])(v.kind) && oneOf(['ok', 'late', 'missing', 'never_seen'])(v.status) &&
  isInt(v.open_issues) && isStrOrNull(v.worst_severity);

function isFleetHealth(v: unknown): v is FleetHealth {
  return (
    isObj(v) && isInt(v.total_devices) && isInt(v.healthy_devices) && isInt(v.agents) && isInt(v.relays) && isInt(v.open_issues) &&
    isStrOrNull(v.worst_severity) && isArrayOf(isFleetDevice)(v.devices)
  );
}

export function isBoardResponse(v: unknown): v is BoardResponse {
  return (
    isObj(v) && isTime(v.evaluated_at) && isInt(v.max_cards) && isArrayOf(isStr)(v.allowed_metric_ranges) && isFleetHealth(v.fleet_health) &&
    isArrayOf(isBoardCard)(v.cards)
  );
}

export function isBoardOrder(v: unknown): v is { cards: BoardCard[] } {
  return isObj(v) && isArrayOf(isBoardCard)(v.cards);
}

const isPoint = (v: unknown): v is BoardPoint =>
  isObj(v) && isTime(v.ts) && isNumOrNull(v.value) && isOpt(isNum)(v.min) && isOpt(isNum)(v.max) && isOpt(isNum)(v.count);
const isSummary = (v: unknown): v is BoardSummary =>
  isObj(v) && isNumOrNull(v.in_view) && isNumOrNull(v.latest) &&
  [v.today, v.yesterday, v.all_time, v.peak_24h, v.avg_24h].every((x) => isOpt(isNum)(x));
const isRow = (v: unknown): v is { label: string; value: number } => isObj(v) && isStr(v.label) && isNum(v.value);
const isBreakdown = (v: unknown): v is BoardBreakdown => isObj(v) && isArrayOf(isRow)(v.rows) && isNumOrNull(v.total) && isNumOrNull(v.other);
const isDistribution = (v: unknown): v is BoardDistribution =>
  isObj(v) && [v.count, v.sum, v.min, v.max, v.avg, v.p50, v.p90, v.p95].every(isNum);

function isDataSeries(v: unknown): v is BoardDataSeries {
  return (
    isObj(v) && isInt(v.index) && isStr(v.label) && isStr(v.unit) && oneOf(BOARD_SOURCES)(v.source) && isBool(v.missing) &&
    isArrayOf(isPoint)(v.points) && isSummary(v.summary) && isOpt(isBreakdown)(v.breakdown) && isOpt(isDistribution)(v.distribution)
  );
}

export function isBoardCardData(v: unknown): v is BoardCardData {
  return (
    isObj(v) && isTime(v.evaluated_at) && oneOf(BOARD_KINDS)(v.kind) && isWireResolution(v.resolution) && isInt(v.bucket_sec) && v.bucket_sec > 0 &&
    isTime(v.from) && isTime(v.to) && oneOf(BOARD_LAYOUTS)(v.layout_hint) && isArrayOf(isDataSeries)(v.series)
  );
}
