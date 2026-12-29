/**
 * A cloud with project "home", two agents and an app whose board changes the way
 * cloud/internal/store changes it (docs/adr/0018-project-board.md), and helpers for the board's
 * view tests.
 */
import { vi } from 'vitest';
import type { ProjectRole } from '../src/api/types';
import { adrError, adrNode, json } from './adrFixtures';
import { wireCounter, wireStat } from './analyticsHarness';
import { noContent } from './authHarness';
import { fakeProject, lifecycleCloud, wireBoard } from './projectHarness';

export const HOME = '/api/v1/projects/home';
export const BOARD = `${HOME}/board`;
const CREATED = '2026-12-01T10:00:00Z';

export const cpu = (over: Record<string, unknown> = {}) => ({ source: 'device', device_id: 'nas-01', source_id: 'nas-01/host', metric: 'cpu_usage_percent', agg: 'avg', ...over });
export const ram = (over: Record<string, unknown> = {}) => cpu({ metric: 'memory_usage_percent', ...over });
export const disks = (over: Record<string, unknown> = {}) => cpu({ metric: 'disk_*_usage_percent', agg: 'latest', ...over });
export const sessions = (over: Record<string, unknown> = {}) => ({ source: 'app', app_id: 'app_1', metric: 'session_count', agg: 'count', ...over });
/** A series as the server returns it. */
export const out = (s: object, unit = 'percent', missing = false) => ({ ...s, unit, missing });

type WireSeries = ReturnType<typeof out> & { source?: string; metric?: string; label?: string; agg?: string };
export interface WireCard {
  id: string;
  position: number;
  title: string;
  kind: string;
  layout: string;
  window: string;
  series: WireSeries[];
  source_missing: boolean;
  created_at: string;
  updated_at: string;
}
/** store.BoardCard. */
export const wireCard = (over: Partial<WireCard> = {}): WireCard => ({
  id: 'c1', position: 0, title: 'CPU', kind: 'chart', layout: 'overlay', window: '24h', series: [out(cpu())], source_missing: false, created_at: CREATED, updated_at: CREATED, ...over,
});
export const FLEET = wireCard({ id: 'fleet', title: 'Fleet Health', kind: 'fleet_health', series: [] });

export const wireDevice = (over: Record<string, unknown> = {}) => ({ id: 'nas-01', name: 'NAS', kind: 'agent', status: 'ok', open_issues: 0, worst_severity: null, ...over });
export const wireFleet = (devices = [wireDevice(), wireDevice({ id: 'pve-01', name: 'PVE' })], over: Record<string, unknown> = {}) => ({
  total_devices: devices.length,
  healthy_devices: devices.filter((d) => d.status === 'ok' || d.status === 'late').length,
  agents: devices.length, relays: 0, open_issues: 0, worst_severity: null, devices, ...over,
});

const metric = (metric_name: string, value: number) => ({ source_id: 'nas-01/host', metric_name, time: '2026-12-11T13:59:30Z', value });
export const wireNodes = () => [
  { ...adrNode(), open_issues: 0, worst_severity: null, latest: [metric('cpu_usage_percent', 12), metric('memory_usage_percent', 40), metric('disk_root_usage_percent', 71), metric('disk_data_usage_percent', 92)] },
  { ...adrNode(), id: 'pve-01', name: 'PVE', open_issues: 0, worst_severity: null, sources: [], latest: [{ ...metric('cpu_usage_percent', 5), source_id: 'pve-01/host' }] },
];

const SPANS: Record<string, number> = { '1h': 1, '24h': 24, '7d': 168, '30d': 720, '90d': 2160, '365d': 8760 };
/** store.BoardCardData: hourly buckets of 20, 30, … per series, over a preset or `from` to `to`. */
export function wireData(card: Pick<WireCard, 'kind' | 'layout' | 'window' | 'series'>, time: { range?: string | null; from?: string | null; to?: string | null } = {}, over: Record<string, unknown> = {}) {
  const hour = 3_600_000;
  const to = Math.ceil((time.to ? Date.parse(time.to) : Date.now()) / hour) * hour;
  const from = Math.floor((time.from ? Date.parse(time.from) : to - SPANS[time.range ?? card.window]! * hour) / hour) * hour;
  return {
    evaluated_at: new Date(to).toISOString(), kind: card.kind, resolution: '1h', bucket_sec: 3600, from: new Date(from).toISOString(), to: new Date(to).toISOString(), layout_hint: card.layout,
    series: card.series.map((s, index) => {
      const value = 20 + index * 10;
      const drawn = !s.missing && card.kind !== 'breakdown';
      return {
        index, label: s.label ?? `Series ${index + 1}`, unit: s.unit ?? 'percent', source: s.source, missing: !!s.missing,
        points: drawn ? Array.from({ length: (to - from) / hour }, (_, i) => ({ ts: new Date(from + i * hour).toISOString(), value, count: 1 })) : [],
        summary: { in_view: drawn ? value : null, latest: drawn ? value + 1 : null },
        ...(card.kind === 'breakdown' ? { breakdown: { rows: [{ label: 'data', value: 92 }, { label: 'root', value: 71 }], total: null, other: null } } : {}),
        ...(card.kind === 'distribution' ? { distribution: { count: 1440, sum: 28_800, min: 1, max: 99, avg: 20, p50: 18, p90: 60, p95: 80 } } : {}),
      };
    }),
    ...over,
  };
}

interface Options {
  role?: ProjectRole;
  cards?: WireCard[];
  max?: number;
  allowed?: string[];
  fleet?: ReturnType<typeof wireFleet>;
  nodes?: ReturnType<typeof wireNodes>;
  apps?: number;
  analytics?: boolean;
}

export function boardCloud(opts: Options = {}) {
  const role = opts.role ?? 'owner';
  const nodes = opts.nodes ?? wireNodes();
  const server = lifecycleCloud([fakeProject('home', 'Home', { role, mine: role === 'owner', agents: 2, sources: 0, apps: opts.apps ?? 1 })], { analytics: opts.analytics });
  const state = {
    cards: opts.cards ?? [],
    /** Changes what `…/data` and `…/preview` say; undefined keeps the regular answer. */
    data: null as ((what: { id: string | null; url: string; body: Record<string, unknown> }) => Response | Promise<Response> | undefined) | null,
    /** The next write answers this instead. */
    refuse: null as Response | null,
    issued: 0,
  };
  const max = opts.max ?? 24;
  const list = () => state.cards.map((c, position) => ({ ...c, position }));
  const seriesOut = (series: WireSeries[]) =>
    series.map((s) => {
      // The server refuses unknown fields and its own output fields.
      for (const k of Object.keys(s)) if (!['source', 'device_id', 'source_id', 'app_id', 'metric', 'agg', 'label'].includes(k)) throw new Error(`unknown field ${k}`);
      const known = s.source === 'app' ? (s as { app_id?: string }).app_id === 'app_1' : nodes.some((n) => n.id === (s as { device_id?: string }).device_id);
      return out(s, s.source === 'app' ? 'sessions' : 'percent', !known) as WireSeries;
    });
  const body = (init: RequestInit) => JSON.parse(String(init.body)) as Record<string, unknown>;

  server.state.override[`GET ${HOME}/nodes`] = () => json({ nodes });
  server.state.override[`GET ${HOME}/analytics/apps/app_1/board`] = () => json({ evaluated_at: CREATED, cap: 24, has_level_events: false, stats: [{ stat: wireStat(), counter: wireCounter() }] });
  server.state.handle = (method, path, init, url) => {
    if (path !== BOARD && !path.startsWith(`${BOARD}/`)) return null;
    const rest = path.slice(BOARD.length);
    if (method === 'GET' && !rest) return json(wireBoard({ max_cards: max, ...(opts.allowed ? { allowed_metric_ranges: opts.allowed } : {}), fleet_health: opts.fleet ?? wireFleet(), cards: list() }));
    if (rest === '/preview') {
      const b = body(init);
      const special = state.data?.({ id: null, url, body: b });
      const card = { kind: String(b.kind), layout: String(b.layout ?? 'overlay'), window: '24h', series: seriesOut(b.series as WireSeries[]) };
      return special ?? json(wireData(card, b as { range?: string; from?: string; to?: string }));
    }
    const at = /^\/cards\/([^/]+)(\/data)?$/.exec(rest);
    const i = at ? state.cards.findIndex((c) => c.id === at[1]) : -1;
    if (at && i < 0) return json(adrError('not_found', 'not found'), 404);
    if (at?.[2]) {
      const q = new URL(url, 'http://cloud').searchParams;
      return state.data?.({ id: at[1]!, url, body: {} }) ?? json(wireData(state.cards[i]!, { from: q.get('from'), to: q.get('to') }));
    }
    const refused = state.refuse;
    state.refuse = null;
    if (refused) return refused;
    if (role === 'viewer') return json(adrError('forbidden', 'editor only'), 403);
    if (method === 'POST' && rest === '/cards') {
      if (state.cards.length >= max) return json(adrError('conflict', `a board holds at most ${max} cards`), 409);
      const { position, series, ...b } = body(init) as Record<string, unknown> & { position?: number; series: WireSeries[] };
      const card = wireCard({ ...b, id: `new${++state.issued}`, series: seriesOut(series) });
      const place = position ?? state.cards.length;
      state.cards = [...state.cards.slice(0, place), card, ...state.cards.slice(place)];
      return json({ ...card, position: place }, 201);
    }
    if (method === 'PATCH' && at) {
      const { series, ...b } = body(init) as Record<string, unknown> & { series?: WireSeries[] };
      const next = { ...state.cards[i]!, ...b, ...(series ? { series: seriesOut(series) } : {}), updated_at: new Date().toISOString() };
      next.source_missing = next.series.some((s) => s.missing);
      state.cards = state.cards.map((c, j) => (j === i ? next : c));
      return json({ ...next, position: i });
    }
    if (method === 'DELETE' && at) {
      state.cards = state.cards.filter((c) => c.id !== at[1]);
      return noContent();
    }
    if (method === 'PUT' && rest === '/order') {
      const ids = body(init).card_ids as string[];
      state.cards = ids.map((id) => state.cards.find((c) => c.id === id)!);
      return json({ cards: list() });
    }
    return null;
  };
  /** Every request to the board as "METHOD /rest". */
  const boardCalls = () =>
    server.fetch.mock.calls
      .filter((c) => String(c[0]).includes('/board') && !String(c[0]).includes('/analytics/'))
      .map((c) => `${(c[1] as RequestInit | undefined)?.method ?? 'GET'} ${String(c[0]).split('/board')[1]!}`);
  return Object.assign(server, { board: state, boardCalls });
}

/** Waits for something that takes timers, such as the debounced preview. */
export const until = <T>(f: () => T) =>
  vi.waitFor(() => {
    const v = f();
    if (!v) throw new Error('not yet');
    return v;
  });
