/**
 * The demo's analytics: an in-memory engine that answers the dashboard queries over the synthetic
 * sessions of analyticsSessions.ts with the cloud's semantics (ADR 0015):
 * sessions count by their first event, facets ignore their own filter, top events skip
 * heartbeats, the trend holds closed UTC days only, prop filters match type and value.
 *
 * The apps table and its custom boards are per fixture instance, so the demo's edits never leak
 * into another fixture or test.
 */
import type {
  AnalyticsApp,
  AnalyticsAppWithKey,
  AnalyticsEventStat,
  AnalyticsEvents,
  AnalyticsFacet,
  AnalyticsLevel,
  AnalyticsOverview,
  AnalyticsPropBreakdown,
  AnalyticsPropKey,
  AnalyticsStat,
  AnalyticsTrendDay,
} from '../analyticsWire';
import type { AnalyticsAppPatch, AnalyticsClient } from '../analytics';
import type { FixtureBoard } from './board';
import { ApiError } from '../errors';
import {
  analyticsQueryProblem,
  type AnalyticsEventQuery,
  type AnalyticsQuery,
} from '../../domain/analyticsQuery';
import { appNameProblem, DAY_MS, utcDayKey, utcDayStart } from '../../domain/analytics';
import { evaluateBoard, evaluateLive, FixtureStats, STARFALL_STATS } from './analyticsBoard';
import { evaluateSeries } from './analyticsSeries';
import {
  asc,
  eventsIn,
  facetMatch,
  inWindow,
  numericSummary,
  OLDER_DAYS,
  percentileCont,
  propMatches,
  sessionsAt,
  sessionsIn,
  type FxEvent,
  type FxSession,
} from './analyticsSessions';

export { percentileCont };

/* ───────── Query engine ───────── */

function eventStats(rows: readonly { s: FxSession; e: FxEvent }[], limit: number): AnalyticsEventStat[] {
  const by = new Map<string, { events: number; sessions: Set<number> }>();
  for (const { s, e } of rows) {
    const a = by.get(e.name) ?? { events: 0, sessions: new Set<number>() };
    a.events++;
    a.sessions.add(s.id);
    by.set(e.name, a);
  }
  return [...by]
    .map(([name, a]) => ({ name, events: a.events, sessions: a.sessions.size }))
    .sort((a, b) => b.events - a.events || (a.name < b.name ? -1 : 1))
    .slice(0, limit);
}

function facet(rows: readonly FxSession[], value: (s: FxSession) => string): AnalyticsFacet[] {
  const by = new Map<string, number>();
  for (const s of rows) by.set(value(s), (by.get(value(s)) ?? 0) + 1);
  return [...by]
    .map(([v, sessions]) => ({ value: v, sessions }))
    .sort((a, b) => b.sessions - a.sessions || (a.value < b.value ? -1 : 1))
    .slice(0, 20);
}

function overview(all: readonly FxSession[], q: AnalyticsQuery, now: number, quota: number): AnalyticsOverview {
  const sess = sessionsIn(all, q);
  const durations = sess.map((s) => s.durationMs).sort(asc);
  const span = q.window.to - q.window.from;
  const prev = sessionsIn(all, { ...q, window: { from: q.window.from - span, to: q.window.from } });
  const events = eventsIn(all, q);
  const today = utcDayStart(now);
  const storedToday = eventsIn(all, { window: { from: today, to: now + 1 }, versions: [], osFamilies: [] }).length;
  const daily = [];
  for (let d = utcDayStart(q.window.from); d < q.window.to; d += DAY_MS) {
    const key = utcDayKey(d);
    daily.push({ day: key, count: sess.filter((s) => utcDayKey(s.start) === key).length });
  }
  const days = Math.max(1, Math.round(span / DAY_MS));
  return {
    sessions: sess.length,
    prev_sessions: prev.length,
    duration_p50_ms: percentileCont(durations, 0.5),
    duration_p90_ms: percentileCont(durations, 0.9),
    ended: sess.filter((s) => s.ended).length,
    unfinished: sess.filter((s) => !s.ended && s.hasGameplay).length,
    heartbeat_only: sess.filter((s) => !s.ended && !s.hasGameplay).length,
    events: events.length,
    stored_today: storedToday,
    daily_quota: quota,
    drops: { deduped: 3 * days, dropped_session_cap: 0, dropped_name_cap: 0, dropped_prop_keys: days > 7 ? 2 : 0 },
    daily,
    versions: facet(sessionsIn(all, q, 'version'), (s) => s.version),
    os_families: facet(sessionsIn(all, q, 'os'), (s) => s.os),
    top_events: eventStats(
      events.filter((x) => x.e.name !== 'session.heartbeat'),
      10,
    ),
  };
}

function trend(all: readonly FxSession[], q: AnalyticsQuery, now: number): AnalyticsTrendDay[] {
  const today = utcDayStart(now);
  const out: AnalyticsTrendDay[] = [];
  for (let d = utcDayStart(q.window.from); d < q.window.to && d < today; d += DAY_MS) {
    const dayQ = { ...q, window: { from: d, to: d + DAY_MS } };
    const sess = sessionsIn(all, dayQ);
    if (!sess.length) continue;
    const durations = sess.map((s) => s.durationMs).sort(asc);
    out.push({
      day: utcDayKey(d),
      sessions: sess.length,
      ended: sess.filter((s) => s.ended).length,
      events: eventsIn(all, dayQ).filter((x) => x.e.name !== 'session.heartbeat').length,
      duration_p50_ms: percentileCont(durations, 0.5),
      duration_p90_ms: percentileCont(durations, 0.9),
    });
  }
  return out;
}

function levels(all: readonly FxSession[], q: AnalyticsQuery): AnalyticsLevel[] {
  interface Agg {
    starts: number;
    sessions: Set<number>;
    passes: number;
    fails: number;
    abandons: number;
    passTimes: number[];
    unfinished: number;
    ttp: number[];
    elapsedAtPass: number[];
    tries: [number, number, number];
  }
  const by = new Map<string, Agg>();
  const at = (level: string) => {
    let a = by.get(level);
    if (!a) by.set(level, (a = { starts: 0, sessions: new Set(), passes: 0, fails: 0, abandons: 0, passTimes: [], unfinished: 0, ttp: [], elapsedAtPass: [], tries: [0, 0, 0] }));
    return a;
  };
  for (const s of all) {
    if (s.start >= q.window.to || s.start < q.window.from - 4 * 3_600_000 || !facetMatch(s, q)) continue;
    const perLevel = new Map<string, { open: number; spent: number; ends: number; passed: boolean }>();
    for (const e of s.events) {
      if (e.name !== 'level.start' && e.name !== 'level.end') continue;
      const level = e.props.level;
      if (typeof level !== 'string' || !inWindow(e.at, q)) continue;
      const a = at(level);
      a.sessions.add(s.id);
      const st = perLevel.get(level) ?? { open: 0, spent: 0, ends: 0, passed: false };
      perLevel.set(level, st);
      if (e.name === 'level.start') {
        a.starts++;
        st.open++;
        continue;
      }
      st.open = Math.max(0, st.open - 1);
      const dur = typeof e.props.duration_ms === 'number' ? e.props.duration_ms : 0;
      const outcome = e.props.outcome;
      if (outcome === 'pass') a.passes++;
      else if (outcome === 'fail') a.fails++;
      else if (outcome === 'abandon') a.abandons++;
      if (outcome === 'pass') a.passTimes.push(dur);
      if (st.passed) continue;
      st.spent += dur;
      st.ends++;
      if (outcome === 'pass') {
        st.passed = true;
        a.ttp.push(st.spent);
        a.elapsedAtPass.push(e.elapsed);
        const attempt = typeof e.props.attempt === 'number' ? e.props.attempt : st.ends;
        a.tries[attempt < 2 ? 0 : attempt === 2 ? 1 : 2]++;
      }
    }
    for (const [level, st] of perLevel) at(level).unfinished += st.open;
  }
  return [...by]
    .map(([level, a]): AnalyticsLevel => {
      const ends = a.passes + a.fails + a.abandons;
      const pt = a.passTimes.sort(asc);
      const ttp = a.ttp.sort(asc);
      const el = a.elapsedAtPass.sort(asc);
      return {
        level,
        starts: a.starts,
        sessions: a.sessions.size,
        passes: a.passes,
        fails: a.fails,
        abandons: a.abandons,
        pass_rate: ends ? a.passes / ends : 0,
        fail_rate: ends ? a.fails / ends : 0,
        abandon_rate: ends ? a.abandons / ends : 0,
        unfinished: a.unfinished,
        pass_time_p50_ms: percentileCont(pt, 0.5),
        pass_time_p90_ms: percentileCont(pt, 0.9),
        sessions_passed: ttp.length,
        time_to_pass_p50_ms: percentileCont(ttp, 0.5),
        time_to_pass_p90_ms: percentileCont(ttp, 0.9),
        elapsed_at_pass_p50_ms: percentileCont(el, 0.5),
        elapsed_at_pass_p90_ms: percentileCont(el, 0.9),
        passed_first_attempt: a.tries[0],
        passed_second_attempt: a.tries[1],
        passed_later_attempt: a.tries[2],
      };
    })
    .sort((a, b) => b.sessions - a.sessions || (a.level < b.level ? -1 : 1));
}

function events(all: readonly FxSession[], q: AnalyticsEventQuery): AnalyticsEvents {
  const rows = eventsIn(all, q);
  const sessions = new Set(rows.map((x) => x.s.id)).size;
  const matching = rows.filter((x) => (q.name === undefined || x.e.name === q.name) && propMatches(x.e, q.props));
  const list = eventStats(matching, 256).map((e) => ({ ...e, session_share: sessions ? e.sessions / sessions : 0 }));
  const propKeys: AnalyticsPropKey[] = [];
  if (q.name !== undefined) {
    const by = new Map<string, AnalyticsPropKey>();
    for (const { e } of matching) {
      for (const [key, v] of Object.entries(e.props)) {
        const k = by.get(key) ?? { key, events: 0, strings: 0, numbers: 0, bools: 0 };
        k.events++;
        if (typeof v === 'string') k.strings++;
        else if (typeof v === 'number') k.numbers++;
        else k.bools++;
        by.set(key, k);
      }
    }
    propKeys.push(...[...by.values()].sort((a, b) => b.events - a.events || (a.key < b.key ? -1 : 1)));
  }
  return { sessions, events: list, prop_keys: propKeys };
}

function propBreakdown(all: readonly FxSession[], key: string, q: AnalyticsEventQuery): AnalyticsPropBreakdown {
  const rows = eventsIn(all, q).filter((x) => x.e.name === q.name && propMatches(x.e, q.props));
  const values = new Map<string, { value: string; kind: 'string' | 'bool'; events: number; sessions: Set<number> }>();
  const nums: number[] = [];
  let missing = 0;
  for (const { s, e } of rows) {
    const v = e.props[key];
    if (v === undefined) {
      missing++;
      continue;
    }
    if (typeof v === 'number') {
      nums.push(v);
      continue;
    }
    const kind = typeof v === 'boolean' ? 'bool' : 'string';
    const id = `${kind}:${String(v)}`;
    const a = values.get(id) ?? { value: String(v), kind, events: 0, sessions: new Set<number>() };
    a.events++;
    a.sessions.add(s.id);
    values.set(id, a);
  }
  const all20 = [...values.values()].sort((a, b) => b.events - a.events || (a.value < b.value ? -1 : 1));
  const top = all20.slice(0, 20);
  const listed = top.reduce((n, x) => n + x.events, 0);
  const total = all20.reduce((n, x) => n + x.events, 0);
  let numeric: AnalyticsPropBreakdown['numeric'] = null;
  const summary = numericSummary(nums);
  if (summary) {
    const { min, max } = summary;
    const bins = min === max ? 1 : 10;
    const counts = new Array<number>(bins).fill(0);
    for (const x of nums) counts[bins === 1 ? 0 : Math.min(bins - 1, Math.floor(((x - min) / (max - min)) * bins))]!++;
    const edge = (i: number) => (i === bins ? max : min + ((max - min) * i) / bins);
    numeric = { ...summary, histogram: counts.map((count, i) => ({ from: edge(i), to: edge(i + 1), count })) };
  }
  return {
    events: rows.length,
    missing,
    values: top.map((x) => ({ value: x.value, kind: x.kind, events: x.events, sessions: x.sessions.size })),
    other_events: total - listed,
    numeric,
  };
}

/* ───────── The demo client ───────── */

interface FxApp extends AnalyticsApp {
  projectId: string;
  /** Whether the app has the demo's event history. */
  data: boolean;
  /** Its custom board. */
  stats: FixtureStats;
}

/** The demo's daily event quota per app (a plan limit). */
export const FIXTURE_ANALYTICS_QUOTA = 100_000;
/** The demo plan's app limit per project. */
export const FIXTURE_MAX_APPS = 5;

function randomHex(n: number): string {
  const bytes = new Uint8Array(n / 2);
  globalThis.crypto.getRandomValues(bytes);
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
}

function invalid(path: string, message: string, field?: string): ApiError {
  return new ApiError(400, path, message, field ? 'invalid_request' : 'invalid_query', field);
}

/** An app of the demo as the project board reads it. */
export interface FixtureApp {
  id: string;
  name: string;
  sessions: readonly FxSession[];
  stats: readonly AnalyticsStat[];
}
export interface FixtureAnalytics extends AnalyticsClient {
  boardApps(projectId: string): FixtureApp[];
}

/**
 * The analytics API of the demo: project "game" has Starfall with ~6 months of sessions and a
 * fresh app without events; project "home" has none.
 */
export function createFixtureAnalyticsClient(
  knownProject: (projectId: string, path: string) => void,
  now: () => number,
  addStarterCard: FixtureBoard['addStarterCard'],
): FixtureAnalytics {
  const t0 = now();
  const iso = (ms: number) => new Date(ms).toISOString();
  const board = (initial?: typeof STARFALL_STATS) => new FixtureStats(now, () => `stat_${randomHex(16)}`, initial);
  const apps: FxApp[] = [
    { projectId: 'game', id: 'app_starfall', name: 'Starfall Demo', disabled: false, created_at: iso(utcDayStart(t0) - OLDER_DAYS * DAY_MS), rotated_at: null, data: true, stats: board(STARFALL_STATS) },
    { projectId: 'game', id: 'app_demo', name: 'Demo App', disabled: false, created_at: iso(t0 - 11 * 60_000), rotated_at: null, data: false, stats: board() },
  ];
  const view = (a: FxApp): AnalyticsApp => ({ id: a.id, name: a.name, disabled: a.disabled, created_at: a.created_at, rotated_at: a.rotated_at });
  const find = (projectId: string, appId: string, path: string): FxApp => {
    knownProject(projectId, path);
    const a = apps.find((x) => x.projectId === projectId && x.id === appId);
    if (!a) throw new ApiError(404, path, 'not found', 'not_found');
    return a;
  };
  const checked = <Q extends AnalyticsQuery>(q: Q, path: string): Q => {
    const problem = analyticsQueryProblem(q);
    if (problem) throw invalid(path, `${problem.param} ${problem.reason}`);
    return q;
  };
  const data = (a: FxApp) => (a.data ? sessionsAt(now()) : []);
  const withKey = (a: FxApp): AnalyticsAppWithKey => ({ app: view(a), key: `za_pub_${randomHex(32)}` });

  return {
    boardApps: (projectId) => apps.filter((a) => a.projectId === projectId).map((a) => ({ id: a.id, name: a.name, sessions: data(a), stats: a.stats.list() })),
    async listApps(projectId) {
      knownProject(projectId, `fixture:analytics/${projectId}`);
      return apps.filter((a) => a.projectId === projectId).map(view);
    },
    async getApp(projectId, appId) {
      return view(find(projectId, appId, `fixture:analytics/${projectId}/${appId}`));
    },
    async createApp(projectId, { name, add_starter_card }) {
      const path = `fixture:analytics/${projectId}`;
      knownProject(projectId, path);
      const problem = appNameProblem(name);
      if (problem) throw invalid(path, problem, 'name');
      if (apps.filter((a) => a.projectId === projectId).length >= FIXTURE_MAX_APPS) {
        throw new ApiError(403, path, `Your plan allows ${FIXTURE_MAX_APPS} analytics apps per project.`, 'plan_limit_exceeded');
      }
      const a: FxApp = { projectId, id: `app_${randomHex(16)}`, name: name.trim(), disabled: false, created_at: iso(now()), rotated_at: null, data: false, stats: board() };
      apps.push(a);
      if (add_starter_card) addStarterCard(projectId, { kind: 'app', id: a.id, name: a.name });
      return withKey(a);
    },
    async updateApp(projectId, appId, patch: AnalyticsAppPatch) {
      const path = `fixture:analytics/${projectId}/${appId}`;
      const a = find(projectId, appId, path);
      if (patch.name !== undefined) {
        const problem = appNameProblem(patch.name);
        if (problem) throw invalid(path, problem, 'name');
        a.name = patch.name.trim();
      }
      if (patch.disabled !== undefined) a.disabled = patch.disabled;
      return view(a);
    },
    async rotateKey(projectId, appId) {
      const a = find(projectId, appId, `fixture:analytics/${projectId}/${appId}/rotate-key`);
      a.rotated_at = iso(now());
      return withKey(a);
    },
    async deleteApp(projectId, appId) {
      const a = find(projectId, appId, `fixture:analytics/${projectId}/${appId}`);
      apps.splice(apps.indexOf(a), 1);
    },
    async overview(projectId, appId, q) {
      const path = `fixture:analytics/${projectId}/${appId}/overview`;
      return overview(data(find(projectId, appId, path)), checked(q, path), now(), FIXTURE_ANALYTICS_QUOTA);
    },
    async getAppSeries(projectId, appId, q) {
      const path = `fixture:analytics/${projectId}/${appId}/series`;
      const a = find(projectId, appId, path);
      const statId = q.metric.startsWith('stat:') ? q.metric.slice('stat:'.length) : null;
      const stat = statId === null ? null : (a.stats.list().find((s) => s.id === statId) ?? null);
      if (statId !== null && !stat) throw new ApiError(404, path, 'not found', 'not_found');
      if (stat && stat.processor !== 'sum' && stat.processor !== 'count') throw invalid(path, `a ${stat.processor} stat has no time series`, 'metric');
      return evaluateSeries(data(a), q, stat, now());
    },
    async trend(projectId, appId, q) {
      const path = `fixture:analytics/${projectId}/${appId}/trend`;
      return trend(data(find(projectId, appId, path)), checked(q, path), now());
    },
    async levels(projectId, appId, q) {
      const path = `fixture:analytics/${projectId}/${appId}/levels`;
      return levels(data(find(projectId, appId, path)), checked(q, path));
    },
    async events(projectId, appId, q) {
      const path = `fixture:analytics/${projectId}/${appId}/events`;
      return events(data(find(projectId, appId, path)), checked(q, path));
    },
    async prop(projectId, appId, key, q) {
      const path = `fixture:analytics/${projectId}/${appId}/props/${key}`;
      return propBreakdown(data(find(projectId, appId, path)), key, checked(q, path));
    },
    async board(projectId, appId, q) {
      const path = `fixture:analytics/${projectId}/${appId}/board`;
      const a = find(projectId, appId, path);
      return evaluateBoard(data(a), a.stats.list(), checked(q, path), now());
    },
    async boardLive(projectId, appId, q) {
      const path = `fixture:analytics/${projectId}/${appId}/board/live`;
      return evaluateLive(data(find(projectId, appId, path)), checked(q, path), now());
    },
    async createStat(projectId, appId, input) {
      const path = `fixture:analytics/${projectId}/${appId}/stats`;
      return find(projectId, appId, path).stats.create(input, path);
    },
    async updateStat(projectId, appId, statId, patch) {
      const path = `fixture:analytics/${projectId}/${appId}/stats/${statId}`;
      return find(projectId, appId, path).stats.update(statId, patch, path);
    },
    async reorderStats(projectId, appId, statIds) {
      const path = `fixture:analytics/${projectId}/${appId}/stats/order`;
      return find(projectId, appId, path).stats.reorder(statIds, path);
    },
    async deleteStat(projectId, appId, statId) {
      const path = `fixture:analytics/${projectId}/${appId}/stats/${statId}`;
      find(projectId, appId, path).stats.remove(statId, path);
    },
  };
}
