/**
 * The demo's synthetic analytics history: seeded sessions of one game ("Starfall") and the event
 * selection both query engines share (analytics.ts answers the dashboard queries, analyticsBoard.ts
 * the custom board). The sessions are generated once per module; they never change.
 */
import { DAY_MS, utcDayStart } from '../../domain/analytics';
import type { AnalyticsQuery, OsFamily, PropFilter } from '../../domain/analyticsQuery';

type PropValue = string | number | boolean;

export interface FxEvent {
  name: string;
  /** Receive time (ms). */
  at: number;
  elapsed: number;
  props: Readonly<Record<string, PropValue>>;
}

export interface FxSession {
  id: number;
  start: number;
  version: string;
  os: OsFamily;
  ended: boolean;
  hasGameplay: boolean;
  durationMs: number;
  events: readonly FxEvent[];
}

/* ───────── Seeded generator ───────── */

function rng(seed: number): () => number {
  return () => {
    seed = (seed + 0x6d2b79f5) | 0;
    let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function pick<T>(r: () => number, list: readonly (readonly [T, number])[]): T {
  let x = r() * list.reduce((a, [, w]) => a + w, 0);
  for (const [v, w] of list) if ((x -= w) < 0) return v;
  return list[list.length - 1]![0];
}

const gauss = (r: () => number) => Math.sqrt(-2 * Math.log(1 - r())) * Math.cos(2 * Math.PI * r());
const logn = (r: () => number, median: number, sigma: number) => median * Math.exp(sigma * gauss(r));

/** Days of history: covers a 90-day range and the 90 days before it (the delta). */
export const HISTORY_DAYS = 185;

const LEVELS: readonly { id: string; pass: number; median: number }[] = [
  { id: '1-1', pass: 0.93, median: 55_000 },
  { id: '1-2', pass: 0.86, median: 70_000 },
  { id: '1-3', pass: 0.78, median: 82_000 },
  { id: '1-10', pass: 0.62, median: 120_000 },
  { id: '2-1', pass: 0.74, median: 95_000 },
  { id: '2-2', pass: 0.58, median: 110_000 },
  { id: '2-3', pass: 0.52, median: 130_000 },
  { id: 'boss-1', pass: 0.31, median: 190_000 },
];

const OS_WEIGHTS: readonly (readonly [OsFamily, number])[] = [
  ['windows', 58],
  ['linux', 9],
  ['macos', 12],
  ['android', 12],
  ['ios', 6],
  ['web', 3],
];

const ITEMS: readonly (readonly [string, number])[] = [
  ['potion', 40],
  ['shield', 18],
  ['sword', 14],
  ['bow', 9],
  ['armor', 7],
  ['skin.neon', 4],
  ['skin.gold', 2],
];
const PRICES: Readonly<Record<string, number>> = { potion: 25, shield: 120, sword: 180, bow: 150, armor: 300, 'skin.neon': 499, 'skin.gold': 999 };

/** Game version by release: 0.4.2 ten days ago, 0.4.1 five weeks ago, 0.4.0 before. */
function versionFor(r: () => number, daysAgo: number): string {
  if (r() < 0.025) return '';
  const a = daysAgo <= 10 ? 0.88 * (1 - Math.exp(-(10 - daysAgo + 1) / 2.6)) : 0;
  const b = daysAgo <= 36 ? (1 - a) * 0.8 * (1 - Math.exp(-(36 - daysAgo + 1) / 3.2)) : 0;
  const x = r();
  if (x < a) return '0.4.2';
  if (x < a + b) return '0.4.1';
  return daysAgo > 120 && x > 0.6 ? '0.3.9' : '0.4.0';
}

/** Session start weight per UTC hour: evenings are busy. */
const HOURS = [1.5, 1.1, 0.8, 0.6, 0.5, 0.6, 0.9, 1.4, 2.1, 2.8, 3.4, 3.9, 4.3, 4.6, 4.9, 5.3, 5.9, 6.6, 7.4, 8, 8.2, 7.6, 5.8, 3.4];

/** Sessions started in the last ten minutes; most of them still run. */
const PLAYING_NOW = 9;

function generateSessions(now: number): FxSession[] {
  const r = rng(220);
  const sessions: FxSession[] = [];
  const today = utcDayStart(now);
  let id = 0;
  for (let d = HISTORY_DAYS - 1; d >= 0; d--) {
    const day = today - d * DAY_MS;
    const weekend = [0, 6].includes(new Date(day).getUTCDay());
    const growth = 1 + (HISTORY_DAYS - d) / HISTORY_DAYS;
    const launch = d <= 10 ? 1.35 : 1;
    const n = Math.round((14 + r() * 8) * growth * launch * (weekend ? 1.3 : 1));
    for (let i = 0; i < n; i++) {
      const hour = pick(r, HOURS.map((w, h) => [h, w] as const));
      const start = day + hour * 3_600_000 + Math.floor(r() * 3_600_000);
      if (start >= now) continue;
      sessions.push(playSession(r, ++id, start, now, d));
    }
  }
  // A few players who just started, so Live Online has someone to show.
  for (let i = 0; i < PLAYING_NOW; i++) sessions.push(playSession(r, ++id, now - Math.floor((1 + r() * 9) * 60_000), now, 0));
  return sessions.sort((a, b) => a.start - b.start);
}

function playSession(r: () => number, id: number, start: number, now: number, daysAgo: number): FxSession {
  const events: FxEvent[] = [];
  let elapsed = 0;
  const push = (name: string, props: Record<string, PropValue> = {}) => {
    events.push({ name, at: start + elapsed, elapsed, props });
  };
  const live = now - start;
  const kind = r();
  const heartbeatOnly = kind < 0.05;
  const crashes = !heartbeatOnly && kind < 0.2;
  const budget = Math.min(logn(r, 14 * 60_000, 0.7), 3 * 3_600_000);
  push('session.start');
  if (r() < 0.12) push('settings.change', { setting: pick(r, [['music', 3], ['vsync', 2], ['language', 1]] as const), enabled: r() < 0.5 });
  if (!heartbeatOnly) {
    let level = Math.min(LEVELS.length - 1, Math.floor(r() * r() * 5));
    let attempt = 1;
    while (elapsed < budget && level < LEVELS.length) {
      const L = LEVELS[level]!;
      push('level.start', { level: L.id, attempt });
      const dur = Math.round(logn(r, L.median, 0.45) / 100) * 100;
      elapsed += dur;
      if (crashes && elapsed > budget * 0.8) break; // the crash leaves this start without an end
      const x = r();
      const outcome = x < L.pass ? 'pass' : x < L.pass + (1 - L.pass) * 0.82 ? 'fail' : 'abandon';
      push('level.end', { level: L.id, outcome, duration_ms: dur, attempt });
      elapsed += 2_000 + Math.floor(r() * 8_000);
      if (outcome === 'pass') {
        if (r() < 0.3) {
          const item = pick(r, ITEMS);
          push('shop.buy', { item, price: PRICES[item] ?? 50, count: item === 'potion' ? 1 + Math.floor(r() * 5) : 1, premium: item.startsWith('skin.') });
        }
        if (r() < 0.12) push('ad.watch', { placement: 'level_end', reward: true });
        if (L.id === 'boss-1') push('achievement.unlock', { id: 'first_boss' });
        level++;
        attempt = 1;
      } else if (outcome === 'fail') {
        if (r() < 0.1) push('ad.watch', { placement: 'revive', reward: r() < 0.9 });
        attempt++;
        if (attempt > 4 && r() < 0.6) break;
      } else {
        break;
      }
    }
  } else {
    elapsed = Math.round(logn(r, 3 * 60_000, 0.6));
  }
  // Heartbeats every minute while the session ran (only the count matters for the demo).
  const maxElapsed = Math.min(elapsed, Math.max(0, live));
  for (let hb = 60_000; hb <= maxElapsed; hb += 60_000) events.push({ name: 'session.heartbeat', at: start + hb, elapsed: hb, props: {} });
  const finished = elapsed <= live;
  const ended = finished && !heartbeatOnly && !crashes;
  if (ended) push('session.end', { duration_ms: elapsed });
  events.sort((a, b) => a.at - b.at);
  const visible = events.filter((e) => e.at < now);
  return {
    id,
    start,
    version: versionFor(r, daysAgo),
    os: pick(r, OS_WEIGHTS),
    ended,
    hasGameplay: visible.some((e) => e.name !== 'session.start' && e.name !== 'session.heartbeat'),
    durationMs: Math.max(...visible.map((e) => e.elapsed)),
    events: visible,
  };
}

let cached: { now: number; sessions: FxSession[] } | null = null;
export function sessionsAt(now: number): FxSession[] {
  if (!cached || cached.now !== now) cached = { now, sessions: generateSessions(now) };
  return cached.sessions;
}

/** Days before the real history that only the series know, so a year can be zoomed. */
export const OLDER_DAYS = 366;

/** What a series needs to know of a session. */
export type FxSessionStart = Pick<FxSession, 'start' | 'version' | 'os' | 'durationMs'>;

let older: { now: number; sessions: FxSessionStart[] } | null = null;
/** The sessions of the days before `sessionsAt`, back to a year ago: a small game that slowly grows. */
export function olderSessionsAt(now: number): FxSessionStart[] {
  if (older?.now !== now) {
    const r = rng(278);
    const sessions: FxSessionStart[] = [];
    for (let d = OLDER_DAYS; d >= HISTORY_DAYS; d--) {
      const day = utcDayStart(now) - d * DAY_MS;
      const weekend = [0, 6].includes(new Date(day).getUTCDay());
      const n = Math.round((3 + (15 * (OLDER_DAYS - d)) / (OLDER_DAYS - HISTORY_DAYS) + r() * 6) * (weekend ? 1.3 : 1));
      for (let i = 0; i < n; i++) {
        const hour = pick(r, HOURS.map((w, h) => [h, w] as const));
        sessions.push({
          start: day + hour * 3_600_000 + Math.floor(r() * 3_600_000),
          version: r() < 0.025 ? '' : d > 250 ? '0.3.8' : '0.3.9',
          os: pick(r, OS_WEIGHTS),
          durationMs: Math.round(Math.min(logn(r, 11 * 60_000, 0.7), 3 * 3_600_000)),
        });
      }
    }
    older = { now, sessions };
  }
  return older.sessions;
}

/* ───────── Selection ───────── */

/** percentile_cont: linear interpolation over the sorted values; null when empty. */
export function percentileCont(sorted: readonly number[], q: number): number | null {
  if (!sorted.length) return null;
  const h = q * (sorted.length - 1);
  const lo = Math.floor(h);
  const hi = Math.ceil(h);
  return sorted[lo]! * (1 - (h - lo)) + sorted[hi]! * (h - lo);
}

export const asc = (a: number, b: number) => a - b;

export function facetMatch(s: Pick<FxSession, 'version' | 'os'>, q: AnalyticsQuery, ignore?: 'version' | 'os'): boolean {
  if (ignore !== 'version' && q.versions.length && !q.versions.includes(s.version)) return false;
  if (ignore !== 'os' && q.osFamilies.length && !q.osFamilies.includes(s.os)) return false;
  return true;
}

export const inWindow = (t: number, q: AnalyticsQuery) => t >= q.window.from && t < q.window.to;

/** Sessions whose first event lies in the range. */
export function sessionsIn(all: readonly FxSession[], q: AnalyticsQuery, ignore?: 'version' | 'os'): FxSession[] {
  return all.filter((s) => inWindow(s.start, q) && facetMatch(s, q, ignore));
}

/** Events received in the range, of sessions matching the facets. */
export function eventsIn(all: readonly FxSession[], q: AnalyticsQuery): { s: FxSession; e: FxEvent }[] {
  const out: { s: FxSession; e: FxEvent }[] = [];
  for (const s of all) {
    // A session runs at most a few hours: skip the ones that can't reach the range.
    if (s.start >= q.window.to || s.start < q.window.from - 4 * 3_600_000 || !facetMatch(s, q)) continue;
    for (const e of s.events) if (inWindow(e.at, q)) out.push({ s, e });
  }
  return out;
}

export function propMatches(e: FxEvent, filters: readonly PropFilter[]): boolean {
  return filters.every((f) => {
    const v = e.props[f.key];
    if (f.kind === 'string') return typeof v === 'string' && v === f.value;
    if (f.kind === 'number') return typeof v === 'number' && v === f.value;
    return typeof v === 'boolean' && v === f.value;
  });
}

/** A numeric prop's figures over `nums`; null without values. */
export function numericSummary(nums: readonly number[]) {
  if (!nums.length) return null;
  const sorted = [...nums].sort(asc);
  const sum = sorted.reduce((a, b) => a + b, 0);
  return {
    count: sorted.length,
    sum,
    min: sorted[0]!,
    max: sorted[sorted.length - 1]!,
    avg: sum / sorted.length,
    p50: percentileCont(sorted, 0.5)!,
    p90: percentileCont(sorted, 0.9)!,
    p95: percentileCont(sorted, 0.95)!,
  };
}
