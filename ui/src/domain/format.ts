/** Pure display formatting: time, sizes, metrics, names. */
import type { MetricFormat, SourceInterval } from '../api/types';

const MIN = 60_000;
const HOUR = 60 * MIN;
const DAY = 24 * HOUR;
const WEEKDAYS = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];

const pad = (n: number) => String(n).padStart(2, '0');

/** RFC3339 date-time (ADR 0003): date, `T`, time, optional fraction of any length, `Z` or a numeric offset. */
const RFC3339 = /^(\d{4})-(\d{2})-(\d{2})[Tt](\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?(?:([Zz])|([+-])(\d{2}):(\d{2}))$/;

/**
 * Parses an RFC3339 timestamp to epoch milliseconds, truncating extra fractional digits
 * (Go sends up to 9: `…T14:00:00.123456Z`). Parsed by hand instead of `Date.parse`, whose
 * handling of more than 3 fractional digits is implementation-defined (ECMA-262 only
 * specifies milliseconds), so the result is the same in V8, SpiderMonkey and WebKit.
 * Returns null for empty or non-RFC3339 input.
 */
export function toMs(iso: string | null | undefined): number | null {
  if (!iso) return null;
  const m = RFC3339.exec(iso);
  if (!m) return null;
  const [, y, mo, d, h, mi, s, frac, zulu, sign, oh, om] = m;
  const year = Number(y), month = Number(mo), day = Number(d);
  if (month < 1 || month > 12 || Number(h) > 23 || Number(mi) > 59 || Number(s) > 60 || Number(oh ?? 0) > 23 || Number(om ?? 0) > 59) return null;
  const ms = frac ? Number(frac.slice(0, 3).padEnd(3, '0')) : 0;
  // setUTCFullYear, not Date.UTC: Date.UTC maps years 0–99 to 1900–1999 (Go's zero time is year 1).
  const date = new Date(0);
  date.setUTCFullYear(year, month - 1, day);
  // Reject day overflow (Feb 30 would otherwise roll into March).
  if (date.getUTCDate() !== day) return null;
  date.setUTCHours(Number(h), Number(mi), Number(s), ms);
  const local = date.getTime();
  const offsetMin = zulu ? 0 : (sign === '-' ? -1 : 1) * (Number(oh) * 60 + Number(om));
  return local - offsetMin * 60_000;
}

/** "20:42" in local time. */
export function formatClock(ms: number): string {
  const d = new Date(ms);
  return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/** Whole local-calendar days between two instants (positive when `ms` is after `now`). */
export function dayDiff(ms: number, now: number): number {
  const a = new Date(ms);
  const b = new Date(now);
  const da = Date.UTC(a.getFullYear(), a.getMonth(), a.getDate());
  const db = Date.UTC(b.getFullYear(), b.getMonth(), b.getDate());
  return Math.round((da - db) / DAY);
}

/**
 * Calendar-relative stamp: "today 20:35" (or "20:35" with today:false), "yesterday 22:14",
 * "tomorrow 05:00", "Wed 18:20" within a week, else "1 Dec".
 */
export function formatWhen(ms: number, now: number, opts: { today?: boolean } = {}): string {
  const dd = dayDiff(ms, now);
  const clock = formatClock(ms);
  if (dd === 0) return opts.today === false ? clock : `today ${clock}`;
  if (dd === -1) return `yesterday ${clock}`;
  if (dd === 1) return `tomorrow ${clock}`;
  if (Math.abs(dd) < 7) return `${WEEKDAYS[new Date(ms).getDay()]} ${clock}`;
  return formatDayMonth(ms);
}

/** Compact age of an open issue: "7m", "3h", "2d". */
export function formatAge(fromMs: number, now: number): string {
  const d = Math.max(0, now - fromMs);
  if (d < HOUR) return `${Math.max(1, Math.floor(d / MIN))}m`;
  if (d < DAY) return `${Math.floor(d / HOUR)}h`;
  return `${Math.floor(d / DAY)}d`;
}

/** "8s ago", "2m ago", "3h ago", "just now". */
export function formatAgo(ms: number, now: number): string {
  const d = Math.max(0, now - ms);
  if (d < 1000) return 'just now';
  if (d < MIN) return `${Math.floor(d / 1000)}s ago`;
  if (d < HOUR) return `${Math.floor(d / MIN)}m ago`;
  if (d < DAY) return `${Math.floor(d / HOUR)}h ago`;
  return `${Math.floor(d / DAY)}d ago`;
}

/** A resolve under a minute old is "fresh": highlighted and shown as "just now". */
export function isFresh(ms: number, now: number): boolean {
  return now - ms < MIN;
}

/**
 * When an issue resolved: "just now" while fresh, else a calendar stamp ("today 20:35"),
 * or with `ago` a relative age ("2m ago").
 */
export function formatResolvedAt(ms: number, now: number, opts: { ago?: boolean } = {}): string {
  if (isFresh(ms, now)) return 'just now';
  return opts.ago ? formatAgo(ms, now) : formatWhen(ms, now);
}

/** Duration: "6m", "1h 47m", "3d". */
export function formatDuration(ms: number): string {
  const m = Math.max(0, Math.round(ms / MIN));
  if (m < 60) return `${m}m`;
  if (m < 24 * 60) {
    const h = Math.floor(m / 60);
    const r = m % 60;
    return r ? `${h}h ${r}m` : `${h}h`;
  }
  return `${Math.round(m / (24 * 60))}d`;
}

/** Poll interval: 'push' → "push", 1 → "1s", 60 → "60s", 300 → "5m", 86400 → "24h". */
export function formatInterval(interval: SourceInterval): string {
  if (interval === 'push') return 'push';
  if (interval <= 60) return `${interval}s`;
  if (interval < 3600) return `${Math.round(interval / 60)}m`;
  return `${Math.round(interval / 3600)}h`;
}

/** Telegram message age: "7m" under an hour, else "3.1h". */
export function formatMessageAge(hours: number): string {
  return hours < 1 ? `${Math.round(hours * 60)}m` : `${hours.toFixed(1)}h`;
}

/* ───────── Sizes (decimal units, like disk vendors and the mockup) ───────── */
const UNITS: [number, string][] = [[1e12, 'TB'], [1e9, 'GB'], [1e6, 'MB'], [1e3, 'kB']];

function unitFor(bytes: number): [number, string] {
  const abs = Math.abs(bytes);
  return UNITS.find(([f]) => abs >= f) ?? [1, 'B'];
}
const num3 = (v: number) => String(Number(v.toPrecision(3)));

export function formatBytes(bytes: number): string {
  const [f, u] = unitFor(bytes);
  return `${num3(bytes / f)} ${u}`;
}

/** "6.72 / 8 TB": both numbers in the unit of the total. */
export function formatBytesPair(used: number, total: number): string {
  const [f, u] = unitFor(total);
  return `${num3(used / f)} / ${num3(total / f)} ${u}`;
}

/** "+12 GB", "-3 MB", "±0". */
export function formatDelta(bytes: number): string {
  if (bytes === 0) return '±0';
  return `${bytes > 0 ? '+' : '-'}${formatBytes(Math.abs(bytes))}`;
}

export function percent(part: number, whole: number): number {
  return whole > 0 ? Math.round((part / whole) * 100) : 0;
}

/* ───────── Metrics ───────── */
/** Placeholder for a bucket without samples. */
export const NO_VALUE = '—';

/** "42%", "6.72 GB", "1.5s", "94", "3.14"; "—" for a bucket without samples. */
export function formatMetricValue(value: number | null, format: MetricFormat): string {
  if (value === null) return NO_VALUE;
  switch (format) {
    case 'percent':
      return `${Math.round(value)}%`;
    case 'bytes':
      return formatBytes(value);
    case 'seconds':
      return `${num3(value)}s`;
    case 'count':
      return String(Math.round(value));
    default:
      return num3(value);
  }
}

/** "17 Dec" in local time. */
export function formatDayMonth(ms: number): string {
  const d = new Date(ms);
  return `${d.getDate()} ${MONTHS[d.getMonth()]}`;
}

/** "17 Dec" in UTC. */
export function formatUtcDayMonth(ms: number): string {
  const d = new Date(ms);
  return `${d.getUTCDate()} ${MONTHS[d.getUTCMonth()]}`;
}

/** "3 Mar 2026" in local time. */
export function formatDate(ms: number): string {
  const d = new Date(ms);
  return `${d.getDate()} ${MONTHS[d.getMonth()]} ${d.getFullYear()}`;
}

/* ───────── Names & URLs ───────── */
export function initials(name: string): string {
  const parts = name.trim().split(/\s+/).filter(Boolean);
  if (!parts.length) return '?';
  const first = parts[0]!.charAt(0);
  const last = parts.length > 1 ? parts[parts.length - 1]!.charAt(0) : '';
  return (first + last).toUpperCase();
}

/**
 * Returns `raw` only when it is an absolute http: or https: URL, else null.
 * Use for every data-derived href or navigation: Vue does not sanitize `javascript:` URLs.
 */
export function safeHttpUrl(raw: string | null | undefined): string | null {
  if (!raw) return null;
  let u: URL;
  try {
    u = new URL(raw);
  } catch {
    return null;
  }
  return u.protocol === 'http:' || u.protocol === 'https:' ? raw : null;
}

/** "http://192.168.1.50:8080" → "192.168.1.50". '' unless the input is a safe http(s) URL. */
export function hostOf(url: string | null | undefined): string {
  const safe = safeHttpUrl(url);
  return safe ? new URL(safe).hostname : '';
}

const COUNT = new Intl.NumberFormat('en-US', { maximumFractionDigits: 0 });

/** 12,345 (rounded). */
export function formatCount(n: number): string {
  return COUNT.format(Math.round(n));
}
