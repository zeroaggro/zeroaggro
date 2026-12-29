/**
 * What the analytics view tests share (analyticsView, analyticsBoard): DOM helpers, the cloud's
 * wire bodies for one app, and a fake cloud with the view mounted on it.
 */
import type { VueWrapper } from '@vue/test-utils';
import { expect } from 'vitest';
import { buildApi } from '../src/api';
import type { FetchLike } from '../src/api/http';
import { adrCloudMe, fakeServer, json, signedIn } from './adrFixtures';
import { mountRoot, settle, type Mounted } from './helpers';

export const CLOUD = 'https://cloud.zeroaggro.example';

let mounted: VueWrapper | null = null;
/** Remembers what is mounted, for unmountView. */
export function track(m: Mounted): Mounted {
  mounted = m.wrapper;
  return m;
}
export function unmountView(): void {
  mounted?.unmount();
  mounted = null;
  document.body.innerHTML = '';
}

export const $ = (sel: string) => document.body.querySelector<HTMLElement>(sel);
export const $$ = (sel: string) => Array.from(document.body.querySelectorAll<HTMLElement>(sel));
export const tid = (id: string) => $(`[data-testid="${id}"]`);
export async function click(el: HTMLElement | null) {
  expect(el, 'element to click').not.toBeNull();
  el!.click();
  await settle();
}
export async function input(el: HTMLElement | null, value: string) {
  expect(el).not.toBeNull();
  const i = el as HTMLInputElement;
  i.value = value;
  i.dispatchEvent(new Event('input'));
  i.dispatchEvent(new Event('change'));
  await settle();
}

/* ───────── Cloud wire bodies ───────── */

export const wireApp = (over: Record<string, unknown> = {}) => ({
  id: 'app_s1',
  name: 'Starfall',
  disabled: false,
  created_at: '2026-11-01T10:00:00Z',
  rotated_at: null,
  ...over,
});

export const wireOverview = (over: Record<string, unknown> = {}) => ({
  sessions: 120,
  prev_sessions: 100,
  duration_p50_ms: 185_000,
  duration_p90_ms: 900_000,
  ended: 100,
  unfinished: 15,
  heartbeat_only: 5,
  events: 4_200,
  stored_today: 300,
  daily_quota: 100_000,
  drops: { deduped: 0, dropped_session_cap: 0, dropped_name_cap: 0, dropped_prop_keys: 0 },
  daily: [{ day: '2026-12-13', count: 120 }],
  versions: [
    { value: '0.4.2', sessions: 80 },
    { value: '', sessions: 40 },
  ],
  os_families: [{ value: 'windows', sessions: 120 }],
  top_events: [{ name: 'level.start', events: 900, sessions: 100 }],
  ...over,
});

export const EMPTY_OVERVIEW = wireOverview({
  sessions: 0,
  prev_sessions: 0,
  duration_p50_ms: null,
  duration_p90_ms: null,
  ended: 0,
  unfinished: 0,
  heartbeat_only: 0,
  events: 0,
  stored_today: 0,
  daily: null,
  versions: null,
  os_families: null,
  top_events: null,
});

/** The body of GET …/series for the window `url` asks for: daily or hourly buckets of 5 sessions, 10 minutes each. */
export function wireSeries(url: string, over: Record<string, unknown> = {}) {
  const q = new URL(url, CLOUD).searchParams;
  const metric = q.get('metric')!;
  const [from, to] = [Date.parse(q.get('from')!), Date.parse(q.get('to')!)];
  const step = to - from > 7 * 86_400_000 ? 86_400_000 : 3_600_000;
  const [start, end] = [Math.floor(from / step) * step, Math.ceil(to / step) * step];
  const value = metric === 'session_count' ? 5 : metric === 'session_length_avg' ? 600 : 3_000;
  const n = (end - start) / step;
  const total = metric === 'session_length_avg' ? value : value * n;
  return {
    metric, unit: metric === 'session_count' ? 'sessions' : 'sec', resolution: step === 3_600_000 ? '1h' : '1d',
    from: new Date(start).toISOString(), to: new Date(end).toISOString(), step_sec: step / 1000,
    points: Array.from({ length: n }, (_, i) => ({ ts: new Date(start + i * step).toISOString(), value: i === 1 ? null : value, count: 5 })),
    summary: { in_view: total, today: value, yesterday: value, all_time: q.has('game_version') || q.has('os_family') ? null : 9_000 },
    ...over,
  };
}

/* ── Custom board (#258) ── */

export const wireStat = (over: Record<string, unknown> = {}) => ({
  id: 'st_sum',
  position: 0,
  title: 'Points Earned',
  processor: 'sum',
  event_name: 'run.summary',
  prop_key: 'points_earned',
  group_by: '',
  filters: [] as unknown[] | null,
  unit: 'pts',
  format: 'compact',
  hero: 'all_time',
  created_at: '2026-12-01T10:00:00Z',
  updated_at: '2026-12-01T10:00:00Z',
  ...over,
});

export const wireCounter = (over: Record<string, unknown> = {}) => ({
  today: 4_321,
  rate_per_min: 4.2,
  this_year: 1_100_000,
  all_time: 1_234_567,
  range_total: 55_000,
  daily_7d: Array.from({ length: 7 }, (_, i) => ({ day: `2026-12-${String(7 + i).padStart(2, '0')}`, value: 1_000 * (i + 1) })),
  ...over,
});

/** The body of GET …/board/live; its `live` is also the result of a live_sessions stat. */
export const wireLive = (over: Record<string, unknown> = {}) => ({
  evaluated_at: '2026-12-13T12:00:00Z',
  has_level_events: true,
  live: { active_sessions: 12, peak_24h: 31, active_runs: 3, spark_24h: Array.from({ length: 24 }, (_, i) => (i === 10 ? 31 : 5)), ...over },
});

export const wireBoard = (stats: readonly unknown[], over: Record<string, unknown> = {}) => ({
  evaluated_at: '2026-12-13T12:00:00Z',
  cap: 24,
  has_level_events: true,
  stats,
  ...over,
});

export type Route = unknown | ((url: string, init?: RequestInit) => Response | Promise<Response>);

export function cloudServer(opts: { role?: 'owner' | 'editor' | 'viewer'; analytics?: boolean; apps?: unknown[]; routes?: Record<string, Route> } = {}) {
  const base = signedIn('cloud');
  const me = adrCloudMe();
  me.projects[0]!.role = opts.role ?? 'owner';
  const app = '/api/v1/projects/home/analytics/apps/app_s1';
  return fakeServer({
    ...base,
    '/api/v1/server': { ...(base['/api/v1/server'] as object), ...(opts.analytics === false ? {} : { analytics: true }) },
    '/api/v1/me': me,
    '/api/v1/projects': { projects: [{ id: 'home', name: 'Home', role: opts.role ?? 'owner' }] },
    '/api/v1/projects/home/issues': { issues: [] },
    '/api/v1/projects/home/analytics/apps': opts.apps ?? [wireApp()],
    [`${app}/overview`]: wireOverview(),
    [`${app}/trend`]: { days: [] },
    [`${app}/series`]: (url: string) => json(wireSeries(url)),
    [`${app}/levels`]: { levels: [] },
    [`${app}/events`]: { sessions: 120, events: [{ name: 'level.start', events: 900, sessions: 100, session_share: 0.83 }], prop_keys: null },
    ...opts.routes,
  });
}

export async function mountCloud(fetch: FetchLike, path = '/home/apps/app_s1') {
  const ctx = await buildApi({ mode: 'http', fetch, cloudUrl: CLOUD });
  const m = track(await mountRoot(path, ctx));
  await settle();
  return m;
}
