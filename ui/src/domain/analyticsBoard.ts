/**
 * Pure helpers of the custom Analytics board (issue #258): what each post-processor takes, how a
 * card's numbers and labels read, and the draft of the Add / Edit stat drawer with the server's
 * validation. No Vue, no I/O.
 */
import type { AnalyticsStatInput, AnalyticsStatPatch } from '../api/analytics';
import type {
  AnalyticsBoardEntry,
  AnalyticsBreakdownResult,
  AnalyticsCounterResult,
  AnalyticsDistResult,
  AnalyticsLiveResult,
  AnalyticsPropKey,
  AnalyticsStat,
  AnalyticsStatFilter,
  StatFormat,
  StatHero,
  StatProcessor,
} from '../api/analyticsWire';
import { ApiError, changeOutcomeUnknown } from '../api/errors';
import type { IconName } from '../components/icons';
import { dominantKind, formatCount, formatDuration, formatNumber, isMillisKey, propKinds, ratio, versionLabel } from './analytics';
import {
  isValidEventName,
  isValidPropKey,
  parsePropFilter,
  propFilterValueText,
  type OsFamily,
  type PropFilter,
  type PropFilterKind,
} from './analyticsQuery';
import { nameFault } from './names';

/** store.MaxAnalyticsStatFilters, maxAnalyticsStatTitle and maxAnalyticsStatUnit (characters). */
export const MAX_STAT_FILTERS = 4;
export const MAX_STAT_TITLE = 80;
export const MAX_STAT_UNIT = 16;
/** store.MaxAnalyticsStats: what a board holds until it told its own cap. */
export const DEFAULT_STAT_CAP = 24;
/** The heartbeat every SDK sends by itself; it feeds Live Online and carries no props. */
export const LIVE_EVENT = 'session.heartbeat';
/** Values a breakdown card lists before the rest folds into "Other". */
export const CARD_ROWS = 5;

/* ───────── Post-processors ───────── */

export interface ProcessorSpec {
  name: string;
  description: string;
  icon: IconName;
  /** Reads an event the user picks (Live Online reads the heartbeats). */
  event: boolean;
  /** The measured numeric prop: none, needed, or optional (a breakdown counts without one). */
  prop: 'none' | 'required' | 'optional';
  group: boolean;
  /** Keeps all-time and daily totals, so it has a hero and its deletion loses data. */
  totals: boolean;
}

export const PROCESSORS: Readonly<Record<StatProcessor, ProcessorSpec>> = {
  live_sessions: { name: 'Live Online', description: 'Active sessions right now + 24h peak', icon: 'pulse', event: false, prop: 'none', group: false, totals: false },
  sum: { name: 'Total (Sum)', description: 'Add up a numeric property — Today, /min, Year, All-Time', icon: 'sigma', event: true, prop: 'required', group: false, totals: true },
  count: { name: 'Counter (Count)', description: 'Count matching events — Today, /min, Year, All-Time', icon: 'hash', event: true, prop: 'none', group: false, totals: true },
  stats: { name: 'Distribution', description: 'Avg, p50, p90, min, max over selected range', icon: 'dist', event: true, prop: 'required', group: false, totals: false },
  breakdown: { name: 'Breakdown', description: 'Sum or count grouped by a property, e.g. by level', icon: 'bars', event: true, prop: 'optional', group: true, totals: false },
};
export const PROCESSOR_IDS: readonly StatProcessor[] = ['live_sessions', 'sum', 'count', 'stats', 'breakdown'];

export type TotalsHero = Exclude<StatHero, ''>;
export const HEROES: readonly { id: TotalsHero; label: string }[] = [
  { id: 'all_time', label: 'All-Time' },
  { id: 'today', label: 'Today' },
  { id: 'rate_min', label: 'Rate /min' },
  { id: 'this_year', label: 'This Year' },
  { id: 'range', label: 'Selected range' },
];

export const FORMATS: readonly { id: StatFormat; label: string }[] = [
  { id: 'compact', label: 'Auto / Compact' },
  { id: 'number', label: 'Exact number' },
  { id: 'duration_ms', label: 'Duration (ms)' },
  { id: 'percent', label: 'Percent' },
];

/** The starting points an empty board offers. */
export const STAT_TEMPLATES: readonly { processor: StatProcessor; title: string; text: string; source: string }[] = [
  { processor: 'live_sessions', title: 'Live Online', text: 'How many sessions are active right now, plus the 24h peak.', source: `live · ${LIVE_EVENT}` },
  { processor: 'sum', title: 'Sum a numeric prop', text: 'An all-time total, e.g. points earned or coins spent.', source: 'sum · event.prop' },
  { processor: 'count', title: 'Count matching events', text: 'How often something happens, with optional filters.', source: 'count · event where prop = value' },
  { processor: 'breakdown', title: 'Group by property', text: 'A leaderboard: sum or count per level, mode or outcome.', source: 'breakdown · SUM(prop) by group' },
];

/* ───────── Numbers ───────── */

/** Whole numbers from 1,000 on, up to 2 decimals below. */
function formatExact(v: number): string {
  if (Math.abs(v) >= 1e15) return v.toExponential(2);
  return formatNumber(Math.abs(v) >= 1000 ? Math.round(v) : Number(v.toFixed(2)));
}

const UNITS = [
  [1e12, 'T'],
  [1e9, 'B'],
  [1e6, 'M'],
] as const;

/** Exact below a million, then three digits: 1.23M, 45.6M, 789M, 1.20B. */
function formatShort(v: number): string {
  const a = Math.abs(v);
  const unit = UNITS.find(([size]) => a >= size);
  if (!unit || a >= 1e15) return formatExact(v);
  const n = v / unit[0];
  return `${n.toFixed(Math.abs(n) >= 100 ? 0 : Math.abs(n) >= 10 ? 1 : 2)}${unit[1]}`;
}

/** A measured time, finer than formatDuration below a minute: "350 ms", "1.5 s", "3m 05s", "1,234h". */
export function formatMillis(ms: number): string {
  if (ms < 0) return `-${formatMillis(-ms)}`;
  if (ms < 999.5) return `${Math.round(ms)} ms`;
  if (ms < 59_950) return `${(ms / 1000).toFixed(1)} s`;
  if (ms < 100 * 3_600_000) return formatDuration(ms);
  return `${formatShort(Math.floor(ms / 3_600_000))}h`;
}

/** Where a number stands: the card's hero, a cell or bar, a rate per minute, or a distribution figure. */
export type StatNumberRole = 'hero' | 'cell' | 'rate' | 'dist';

/** A card's number in the stat's format. The unit is not part of it. */
export function formatStatNumber(v: number, format: StatFormat, role: StatNumberRole = 'cell'): string {
  if (format === 'duration_ms') return formatMillis(v);
  if (format === 'percent') return `${(v * 100).toFixed(1)}%`;
  const a = Math.abs(v);
  if (role === 'rate' && a > 0 && a < 0.01) return v > 0 ? '<0.01' : '>-0.01';
  if (role === 'rate' && a >= 1 && a < 10) return v.toFixed(1);
  if (role === 'dist' && a < 100 && !Number.isInteger(v)) return v.toFixed(1);
  if (format === 'number') return formatExact(v);
  // The hero has room for a few more digits than a cell.
  return role === 'hero' && a < 1e7 ? formatExact(v) : formatShort(v);
}

/* ───────── What a card says ───────── */

/** The view's range and filters, as a card describes them. */
export interface BoardScope {
  /** "Last 7 days". */
  rangeLabel: string;
  version: string | null;
  os: OsFamily | null;
}

export function isScoped(s: BoardScope): boolean {
  return s.version !== null || s.os !== null;
}

/** "0.4.2 · windows": the Version / OS filter; empty without one. */
export function scopeLabel(s: BoardScope): string {
  return [s.version === null ? null : versionLabel(s.version), s.os].filter((x) => x !== null).join(' · ');
}

/** What This Year and All-Time cover while a filter is set (saved totals ignore it); null without one. */
export function unfilteredNote(s: BoardScope): string | null {
  if (s.version !== null && s.os !== null) return 'all versions & OS';
  if (s.version !== null) return 'all versions';
  return s.os !== null ? 'all OS' : null;
}

export interface CounterHero {
  value: string;
  /** After the number: the unit, and "/min" for a rate. */
  suffix: string;
  sub: string;
}

/** The big number of a sum or count card. `year`: the UTC year the board was evaluated in. */
export function counterHero(stat: Pick<AnalyticsStat, 'hero' | 'format' | 'unit'>, c: AnalyticsCounterResult, scope: BoardScope, year: number): CounterHero {
  const note = unfilteredNote(scope);
  const saved = note ? ` · ${note}` : '';
  const at = (v: number, sub: string): CounterHero => ({ value: formatStatNumber(v, stat.format, 'hero'), suffix: stat.unit, sub });
  switch (stat.hero) {
    case 'today':
      return at(c.today, 'Today · since 00:00 UTC');
    case 'rate_min':
      return { value: formatStatNumber(c.rate_per_min, stat.format, 'rate'), suffix: `${stat.unit} /min`.trim(), sub: 'Per minute · last 10 minutes' };
    case 'this_year':
      return at(c.this_year, `This year · ${year}${saved}`);
    case 'range':
      return at(c.range_total, scope.rangeLabel);
    default:
      return at(c.all_time, `All-time total${saved}`);
  }
}

/** Bar heights in percent, scaled from zero to the largest value; negative totals stay flat. */
export function barHeights(values: readonly number[]): number[] {
  const max = Math.max(...values, 0);
  return values.map((v) => (max > 0 ? Math.max(0, (v / max) * 100) : 0));
}

const HOUR = 3_600_000;
const hourLabel = (ms: number) => `${String(new Date(ms).getUTCHours()).padStart(2, '0')}:00`;

/** Start of the spark's first UTC clock hour ("21:00"); the last point is the hour of `evaluatedAt`. */
export function sparkStart(live: AnalyticsLiveResult, evaluatedAt: number): string {
  return hourLabel(evaluatedAt - Math.max(0, live.spark_24h.length - 1) * HOUR);
}

/** When the 24h peak was: "now", or the latest hour that reached it. */
export function peakNote(live: AnalyticsLiveResult, evaluatedAt: number): string {
  if (live.peak_24h === live.active_sessions) return 'right now';
  const i = live.spark_24h.lastIndexOf(live.peak_24h);
  return i < 0 ? 'last 24 h' : `at ${hourLabel(evaluatedAt - (live.spark_24h.length - 1 - i) * HOUR)} UTC`;
}

export interface BreakdownBar {
  /** Unique per card. */
  id: string;
  label: string;
  value: string;
  share: string;
  /** Percent of the longest bar. */
  width: number;
  other: boolean;
}

/** The card's leaderboard: the largest values, then everything else as "Other". */
export function breakdownBars(b: AnalyticsBreakdownResult, format: StatFormat, limit = CARD_ROWS): BreakdownBar[] {
  const top = b.rows.slice(0, limit);
  const folded = b.rows.slice(limit);
  const rows = top.map((r) => ({ id: `${r.kind}:${r.value}`, label: r.value === '' ? '(empty)' : r.value, total: r.value_total, other: false }));
  if (folded.length || b.other_events > 0) {
    rows.push({ id: 'other', label: 'Other', total: folded.reduce((n, r) => n + r.value_total, b.other_total), other: true });
  }
  const max = Math.max(...rows.map((r) => r.total), 0);
  return rows.map(({ total, ...r }) => ({
    ...r,
    value: formatStatNumber(total, format),
    share: `${(ratio(total, b.total) * 100).toFixed(0)}%`,
    width: max > 0 ? Math.max(0, (total / max) * 100) : 0,
  }));
}

export function distFigures(d: AnalyticsDistResult, format: StatFormat): { label: string; value: string }[] {
  const f = (v: number) => formatStatNumber(v, format, 'dist');
  return [
    { label: 'avg', value: f(d.avg) },
    { label: 'p50', value: f(d.p50) },
    { label: 'p90', value: f(d.p90) },
    { label: 'min', value: f(d.min) },
    { label: 'max', value: f(d.max) },
    { label: 'n', value: formatCount(d.count) },
  ];
}

type StatSource = Pick<AnalyticsStat, 'processor' | 'event_name' | 'prop_key' | 'group_by' | 'filters'>;

/** The source pill: "sum · run.summary.points_earned". */
export function sourceLabel(s: Omit<StatSource, 'filters'>): string {
  switch (s.processor) {
    case 'live_sessions':
      return `live · ${LIVE_EVENT}`;
    case 'count':
      return `count · ${s.event_name}`;
    case 'breakdown':
      return `breakdown · ${s.prop_key ? `SUM(${s.prop_key})` : 'COUNT'} by ${s.group_by}`;
    default:
      return `${s.processor} · ${s.event_name}.${s.prop_key}`;
  }
}

export function filterText(f: AnalyticsStatFilter): string {
  return `${f.key} = ${f.value}`;
}

/** Reads the same data in the same way: only title and display differ. */
export function sameSource(a: StatSource, b: StatSource): boolean {
  const filters = (s: StatSource) => JSON.stringify(s.filters.map((f) => [f.key, f.kind, f.value]).sort());
  return a.processor === b.processor && a.event_name === b.event_name && a.prop_key === b.prop_key && a.group_by === b.group_by && filters(a) === filters(b);
}

/** "live + all-time totals": what the board's cards show. */
export function boardKinds(stats: readonly Pick<AnalyticsStat, 'processor'>[]): string {
  const kinds = [
    stats.some((s) => s.processor === 'live_sessions') ? 'live' : null,
    stats.some((s) => PROCESSORS[s.processor].totals) ? 'all-time totals' : null,
  ].filter((k) => k !== null);
  return kinds.join(' + ') || 'range stats';
}

/* ───────── Order ───────── */

/** `ids` with `id` moved one place earlier (-1) or later (1); the same order at either end. */
export function movedIds(ids: readonly string[], id: string, dir: -1 | 1): string[] {
  const out = [...ids];
  const i = out.indexOf(id);
  const j = i + dir;
  if (i < 0 || j < 0 || j >= out.length) return out;
  [out[i], out[j]] = [out[j]!, out[i]!];
  return out;
}

/** The entries in the order of `ids`; entries it doesn't name keep their order at the end. */
export function orderedEntries(entries: readonly AnalyticsBoardEntry[], ids: readonly string[]): AnalyticsBoardEntry[] {
  const at = new Map(ids.map((id, i) => [id, i]));
  const rank = (e: AnalyticsBoardEntry) => at.get(e.stat.id) ?? ids.length;
  return [...entries].sort((a, b) => rank(a) - rank(b));
}

/* ───────── Filters ───────── */

/** The filter as the stats API stores it. */
export function toStatFilter(f: PropFilter): AnalyticsStatFilter {
  return { key: f.key, kind: f.kind, value: propFilterValueText(f) };
}

/** Stored filters as query filters; one this UI can't read is left out. */
export function fromStatFilters(filters: readonly AnalyticsStatFilter[]): PropFilter[] {
  return filters.flatMap((f) => {
    const parsed = parsePropFilter(f.key, f.kind, f.value);
    return parsed.ok ? [parsed.value] : [];
  });
}

/* ───────── Draft ───────── */

/** What the drawer edits. An empty title stands for the suggested one. */
export interface StatDraft {
  processor: StatProcessor;
  eventName: string;
  /** The measured numeric prop; empty for a breakdown that counts. */
  propKey: string;
  groupBy: string;
  filters: readonly PropFilter[];
  title: string;
  unit: string;
  format: StatFormat;
  hero: TotalsHero;
}

/** Where the drawer starts: a template, or a property pinned from the Explorer. */
export interface StatSeed {
  processor: StatProcessor;
  eventName?: string;
  propKey?: string;
  groupBy?: string;
  filters?: readonly PropFilter[];
  /** Explorer filters beyond MAX_STAT_FILTERS, left out of `filters`. */
  skippedFilters?: number;
}

/**
 * The stat "Pin to Board" starts from: a numeric prop is summed, a string or bool prop is counted
 * per value. The grouped prop's own filter is dropped: it would leave a single bar.
 */
export function pinSeed(eventName: string, key: string, kind: PropFilterKind, filters: readonly PropFilter[]): StatSeed {
  const numeric = kind === 'number';
  const usable = numeric ? filters : filters.filter((f) => f.key !== key);
  return {
    processor: numeric ? 'sum' : 'breakdown',
    eventName,
    ...(numeric ? { propKey: key } : { groupBy: key }),
    filters: usable.slice(0, MAX_STAT_FILTERS),
    skippedFilters: Math.max(0, usable.length - MAX_STAT_FILTERS),
  };
}

export function newDraft(seed: StatSeed): StatDraft {
  const propKey = seed.propKey ?? '';
  return {
    processor: seed.processor,
    eventName: seed.eventName ?? '',
    propKey,
    groupBy: seed.groupBy ?? '',
    filters: seed.filters ?? [],
    title: '',
    unit: '',
    format: suggestedFormat(propKey),
    hero: 'all_time',
  };
}

export function draftOf(stat: AnalyticsStat): StatDraft {
  return {
    processor: stat.processor,
    eventName: stat.event_name,
    propKey: stat.prop_key,
    groupBy: stat.group_by,
    filters: fromStatFilters(stat.filters),
    title: stat.title,
    unit: stat.unit,
    format: stat.format,
    hero: stat.hero || 'all_time',
  };
}

/** Milliseconds read as a duration, everything else compact. */
export function suggestedFormat(propKey: string): StatFormat {
  return isMillisKey(propKey) ? 'duration_ms' : 'compact';
}

/** "points_earned" → "Points Earned"; a trailing _ms is only the unit. */
function titleCase(s: string): string {
  return s
    .replace(/_ms$/, '')
    .split(/[._]/)
    .filter(Boolean)
    .map((w) => {
      const [first = '', ...rest] = w;
      return first.toUpperCase() + rest.join('');
    })
    .join(' ');
}

const clip = (s: string, max: number) => ([...s].length > max ? `${[...s].slice(0, max - 1).join('')}…` : s);

/** A title made from the source: "Points Earned", "Level End · Pass", "Price by Item". */
export function suggestTitle(d: Pick<StatDraft, 'processor' | 'eventName' | 'propKey' | 'groupBy' | 'filters'>): string {
  const filterWords = (f: PropFilter) => (f.kind === 'string' ? titleCase(f.value) : `${titleCase(f.key)} ${propFilterValueText(f)}`);
  const text = (): string => {
    switch (d.processor) {
      case 'live_sessions':
        return PROCESSORS.live_sessions.name;
      case 'count': {
        const words = d.filters.map(filterWords).filter(Boolean);
        return words.length ? `${titleCase(d.eventName)} · ${words.join(', ')}` : `${titleCase(d.eventName)} Count`;
      }
      case 'breakdown':
        return `${titleCase(d.propKey || d.eventName)} by ${titleCase(d.groupBy)}`;
      default:
        return titleCase(d.propKey || d.eventName);
    }
  };
  return clip(text().trim() || PROCESSORS[d.processor].name, MAX_STAT_TITLE);
}

/** The request body: only the fields the processor takes, texts trimmed. */
export function draftInput(d: StatDraft): AnalyticsStatInput {
  const p = PROCESSORS[d.processor];
  return {
    title: d.title.trim() || suggestTitle(d),
    processor: d.processor,
    event_name: p.event ? d.eventName : '',
    prop_key: p.prop === 'none' ? '' : d.propKey,
    group_by: p.group ? d.groupBy : '',
    filters: p.event ? d.filters.map(toStatFilter) : [],
    unit: d.unit.trim(),
    format: d.format,
    hero: p.totals ? d.hero : '',
  };
}

/** What the drawer does: add a stat (from a template or a pin), or edit how a saved one is shown. */
export type StatDrawerMode = { kind: 'add'; seed: StatSeed; pinned: boolean } | { kind: 'edit'; entry: AnalyticsBoardEntry };

/** The display fields `input` changes on a saved stat; empty when there is nothing to save. */
export function statPatch(stat: AnalyticsStat, input: AnalyticsStatInput): AnalyticsStatPatch {
  return {
    ...(input.title !== stat.title && { title: input.title }),
    ...(input.unit !== stat.unit && { unit: input.unit }),
    ...(input.format !== stat.format && { format: input.format }),
    ...(input.hero !== stat.hero && { hero: input.hero }),
  };
}

/** A body field the server would refuse, and a sentence for the user. */
export interface StatProblem {
  field: keyof AnalyticsStatInput;
  message: string;
}

/** Why the server would refuse `input`; null if it is fine. */
export function statInputProblem(input: AnalyticsStatInput): StatProblem | null {
  const p = PROCESSORS[input.processor];
  const title = nameFault(input.title, MAX_STAT_TITLE);
  if (title === 'empty') return { field: 'title', message: 'Give the stat a title.' };
  if (title) return { field: 'title', message: title === 'control' ? 'Remove control characters from the title.' : `Use at most ${MAX_STAT_TITLE} characters.` };
  const unit = nameFault(input.unit, MAX_STAT_UNIT);
  if (unit && unit !== 'empty') return { field: 'unit', message: unit === 'control' ? 'Remove control characters from the unit.' : `Use at most ${MAX_STAT_UNIT} characters.` };
  if (p.event && !isValidEventName(input.event_name)) return { field: 'event_name', message: 'Pick an event.' };
  if ((p.prop === 'required' || (p.prop === 'optional' && input.prop_key)) && !isValidPropKey(input.prop_key)) return { field: 'prop_key', message: 'Pick a numeric property.' };
  if (p.group && !isValidPropKey(input.group_by)) return { field: 'group_by', message: 'Pick a property to group by.' };
  if (input.filters.length > MAX_STAT_FILTERS) return { field: 'filters', message: `At most ${MAX_STAT_FILTERS} filters.` };
  if (new Set(input.filters.map((f) => f.key)).size !== input.filters.length) return { field: 'filters', message: 'Each property may be filtered once.' };
  for (const f of input.filters) {
    const parsed = parsePropFilter(f.key, f.kind, f.value);
    if (!parsed.ok) return { field: 'filters', message: parsed.error };
  }
  return null;
}

/** The prop keys a sum or distribution can read. */
export function numericKeys(keys: readonly AnalyticsPropKey[]): AnalyticsPropKey[] {
  return keys.filter((k) => k.numbers > 0);
}

/** The prop keys a breakdown can group by: any with string or bool values. */
export function groupableKeys(keys: readonly AnalyticsPropKey[]): AnalyticsPropKey[] {
  return keys.filter((k) => propKinds(k).some((kind) => kind !== 'number'));
}

/**
 * The draft with a source that exists: once the event's prop keys are known, a prop, group or
 * filter the event doesn't carry is replaced by its first suitable key or dropped.
 */
export function fitDraft(d: StatDraft, keys: readonly AnalyticsPropKey[]): StatDraft {
  const p = PROCESSORS[d.processor];
  const nums = numericKeys(keys).map((k) => k.key);
  const groups = groupableKeys(keys);
  const propKey = p.prop === 'none' || nums.includes(d.propKey) ? d.propKey : p.prop === 'required' ? (nums[0] ?? '') : '';
  // A key that mostly holds numbers only groups its few other values: prefer a real category.
  const group = groups.find((k) => dominantKind(k) !== 'number') ?? groups[0];
  const groupBy = !p.group || groups.some((k) => k.key === d.groupBy) ? d.groupBy : (group?.key ?? '');
  return { ...d, propKey, groupBy, filters: d.filters.filter((f) => keys.some((k) => k.key === f.key)) };
}

/* ───────── Errors ───────── */

export type StatAction = 'create' | 'update' | 'delete' | 'reorder';

const STAT_ACTION_WHAT: Record<StatAction, string> = {
  create: 'add the stat',
  update: 'save the stat',
  delete: 'delete the stat',
  reorder: 'save the new order',
};

/** What went wrong with a board change, in one sentence for the drawer, the dialog or the board. */
export function describeStatError(err: unknown, action: StatAction): string {
  if (!(err instanceof ApiError)) return 'Something went wrong. Try again.';
  const what = STAT_ACTION_WHAT[action];
  if (changeOutcomeUnknown(err)) {
    const why = err.isNetwork ? 'The cloud didn’t answer' : err.status < 300 ? 'The cloud’s answer couldn’t be read' : `The cloud answered ${err.status}`;
    return `${why}, so it is unclear whether it could ${what}. The board is reloaded; check it before trying again.`;
  }
  switch (err.code) {
    case 'conflict':
      return `${err.message.charAt(0).toUpperCase()}${err.message.slice(1).replace(/\.?$/, '.')}`;
    case 'forbidden':
      return 'Only owners and editors can change the board.';
    case 'not_found':
      return action === 'create' ? 'This app no longer exists. It was probably deleted elsewhere.' : 'This stat no longer exists. It was probably deleted elsewhere.';
    case 'invalid_request':
      return action === 'reorder' ? 'The board changed meanwhile, so the new order wasn’t saved. It is reloaded.' : `The cloud refused the stat: ${err.message.replace(/\.?$/, '.')}`;
    case 'rate_limited':
      return 'Too many requests right now. Try again in a minute.';
    default:
      return `Couldn’t ${what} (${err.status}).`;
  }
}
