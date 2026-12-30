/**
 * The cloud's analytics dashboard API (ADR 0015): a project's analytics apps and their public
 * ingest keys, and the read queries over one app's events. Cloud only (ApiCapabilities.analytics);
 * the relay has no such endpoint and the UI never calls one there.
 *
 * Reads need a viewer; app changes need an editor (403 otherwise). Every request belongs to the
 * signed-in session, so a 401 ends it like any other read.
 */
import {
  encodeAnalyticsQuery,
  encodeAppSeriesQuery,
  encodeFacets,
  type AnalyticsEventQuery,
  type AnalyticsQuery,
  type AppSeriesQuery,
} from '../domain/analyticsQuery';
import {
  isAnalyticsApp,
  isAnalyticsAppWithKey,
  parseAnalyticsAppList,
  parseAnalyticsBoard,
  parseAnalyticsEvents,
  parseAnalyticsLevels,
  parseAnalyticsLive,
  parseAnalyticsOverview,
  parseAnalyticsPropBreakdown,
  parseAnalyticsSeries,
  parseAnalyticsStat,
  parseAnalyticsStatList,
  parseAnalyticsTrend,
  type AnalyticsApp,
  type AnalyticsAppWithKey,
  type AnalyticsBoard,
  type AnalyticsEvents,
  type AnalyticsLevel,
  type AnalyticsLiveResponse,
  type AnalyticsOverview,
  type AnalyticsPropBreakdown,
  type AnalyticsSeries,
  type AnalyticsStat,
  type AnalyticsTrendDay,
} from './analyticsWire';
import { endpoints } from './endpoints';
import { checkedBody, createSessionCaller, parsedBody, type HttpClientOptions } from './http';

export interface NewAppInput {
  name: string;
  add_starter_card?: boolean;
}

/** PATCH input: omitted fields stay. */
export interface AnalyticsAppPatch {
  name?: string;
  disabled?: boolean;
}

/** POST …/stats: a new stat. Fields its post-processor doesn't take are '' or []. */
export type AnalyticsStatInput = Omit<AnalyticsStat, 'id' | 'position' | 'created_at' | 'updated_at'>;

/** PATCH …/stats/{id}: only how the stat is shown can change; omitted fields stay. */
export type AnalyticsStatPatch = Partial<Pick<AnalyticsStat, 'title' | 'unit' | 'format' | 'hero'>>;

/** The prop breakdown's query: it always names one event. */
export type AnalyticsPropQuery = AnalyticsEventQuery & { readonly name: string };

export interface AnalyticsClient {
  listApps(projectId: string): Promise<AnalyticsApp[]>;
  getApp(projectId: string, appId: string): Promise<AnalyticsApp>;
  /**
   * 201 with the app and its public key, readable this once. ApiError `plan_limit_exceeded`
   * (403) when the plan's app limit is reached, `invalid_json` for a bad name.
   */
  createApp(projectId: string, input: NewAppInput): Promise<AnalyticsAppWithKey>;
  updateApp(projectId: string, appId: string, patch: AnalyticsAppPatch): Promise<AnalyticsApp>;
  /** A new key, readable this once; the old key gets 401 at the ingest at once. */
  rotateKey(projectId: string, appId: string): Promise<AnalyticsAppWithKey>;
  /** Deletes the app and every event of it. */
  deleteApp(projectId: string, appId: string): Promise<void>;
  overview(projectId: string, appId: string, query: AnalyticsQuery): Promise<AnalyticsOverview>;
  /** Rolled-up closed UTC days of the range (never today), oldest first. */
  trend(projectId: string, appId: string, query: AnalyticsQuery): Promise<AnalyticsTrendDay[]>;
  /**
   * One metric in buckets that fit the window, with its exact totals. ApiError
   * `plan_limit_exceeded` (403) for a window older than the plan keeps, 404 for an unknown stat.
   */
  getAppSeries(projectId: string, appId: string, query: AppSeriesQuery): Promise<AnalyticsSeries>;
  levels(projectId: string, appId: string, query: AnalyticsQuery): Promise<AnalyticsLevel[]>;
  events(projectId: string, appId: string, query: AnalyticsEventQuery): Promise<AnalyticsEvents>;
  prop(projectId: string, appId: string, propKey: string, query: AnalyticsPropQuery): Promise<AnalyticsPropBreakdown>;
  /** The custom board: every stat of the app with its values. */
  board(projectId: string, appId: string, query: AnalyticsQuery): Promise<AnalyticsBoard>;
  /** Active sessions right now, for the query's version and OS filters (its range doesn't matter). */
  boardLive(projectId: string, appId: string, query: AnalyticsQuery): Promise<AnalyticsLiveResponse>;
  /**
   * Adds a stat at the end of the board (editors). ApiError `invalid_request` with the refused
   * `field`, `conflict` (409) when the board is full or already has a live_sessions stat.
   */
  createStat(projectId: string, appId: string, input: AnalyticsStatInput): Promise<AnalyticsStat>;
  updateStat(projectId: string, appId: string, statId: string, patch: AnalyticsStatPatch): Promise<AnalyticsStat>;
  /** The board's order: every stat's ID exactly once, else ApiError `invalid_request`. */
  reorderStats(projectId: string, appId: string, statIds: readonly string[]): Promise<AnalyticsStat[]>;
  /** Deletes the stat with its saved totals; raw events stay. */
  deleteStat(projectId: string, appId: string, statId: string): Promise<void>;
}

/**
 * Only the range and facets: overview, trend, levels and the board refuse `name` and `prop` (400 invalid_query), so
 * an event query handed to them by mistake must not leak its event parameters.
 */
function facetsOnly(q: AnalyticsQuery): AnalyticsQuery {
  return { window: q.window, versions: q.versions, osFamilies: q.osFamilies };
}

export function createAnalyticsClient(options: HttpClientOptions = {}): AnalyticsClient {
  const call = createSessionCaller(options);
  const get = async <T>(path: string, parse: (body: unknown) => T | undefined): Promise<T> => parsedBody(await call(path), path, parse);
  return {
    listApps: (projectId) => get(endpoints.analyticsApps(projectId), parseAnalyticsAppList),
    async getApp(projectId, appId) {
      const path = endpoints.analyticsApp(projectId, appId);
      return checkedBody(await call(path), path, isAnalyticsApp);
    },
    async createApp(projectId, input) {
      const path = endpoints.analyticsApps(projectId);
      const json: NewAppInput = { name: input.name };
      if (input.add_starter_card) json.add_starter_card = true;
      return checkedBody(await call(path, { method: 'POST', json }), path, isAnalyticsAppWithKey);
    },
    async updateApp(projectId, appId, patch) {
      const path = endpoints.analyticsApp(projectId, appId);
      const json: AnalyticsAppPatch = {};
      if (patch.name !== undefined) json.name = patch.name;
      if (patch.disabled !== undefined) json.disabled = patch.disabled;
      return checkedBody(await call(path, { method: 'PATCH', json }), path, isAnalyticsApp);
    },
    async rotateKey(projectId, appId) {
      const path = endpoints.analyticsRotateKey(projectId, appId);
      return checkedBody(await call(path, { method: 'POST' }), path, isAnalyticsAppWithKey);
    },
    async deleteApp(projectId, appId) {
      await call(endpoints.analyticsApp(projectId, appId), { method: 'DELETE' });
    },
    // async: an invalid query (AnalyticsQueryError) rejects like any other failure.
    overview: async (projectId, appId, q) =>
      get(endpoints.analyticsOverview(projectId, appId, encodeAnalyticsQuery(facetsOnly(q))), parseAnalyticsOverview),
    trend: async (projectId, appId, q) => get(endpoints.analyticsTrend(projectId, appId, encodeAnalyticsQuery(facetsOnly(q))), parseAnalyticsTrend),
    getAppSeries: async (projectId, appId, q) => get(endpoints.analyticsSeries(projectId, appId, encodeAppSeriesQuery(q)), parseAnalyticsSeries),
    levels: async (projectId, appId, q) => get(endpoints.analyticsLevels(projectId, appId, encodeAnalyticsQuery(facetsOnly(q))), parseAnalyticsLevels),
    events: async (projectId, appId, q) => get(endpoints.analyticsEvents(projectId, appId, encodeAnalyticsQuery(q)), parseAnalyticsEvents),
    prop: async (projectId, appId, propKey, q) =>
      get(endpoints.analyticsProp(projectId, appId, propKey, encodeAnalyticsQuery(q)), parseAnalyticsPropBreakdown),
    board: async (projectId, appId, q) => get(endpoints.analyticsBoard(projectId, appId, encodeAnalyticsQuery(facetsOnly(q))), parseAnalyticsBoard),
    boardLive: async (projectId, appId, q) => get(endpoints.analyticsBoardLive(projectId, appId, encodeFacets(q)), parseAnalyticsLive),
    async createStat(projectId, appId, input) {
      const path = endpoints.analyticsStats(projectId, appId);
      return parsedBody(await call(path, { method: 'POST', json: input }), path, parseAnalyticsStat);
    },
    async updateStat(projectId, appId, statId, patch) {
      const path = endpoints.analyticsStat(projectId, appId, statId);
      return parsedBody(await call(path, { method: 'PATCH', json: patch }), path, parseAnalyticsStat);
    },
    async reorderStats(projectId, appId, statIds) {
      const path = endpoints.analyticsStatsOrder(projectId, appId);
      return parsedBody(await call(path, { method: 'PUT', json: { stat_ids: statIds } }), path, parseAnalyticsStatList);
    },
    async deleteStat(projectId, appId, statId) {
      await call(endpoints.analyticsStat(projectId, appId, statId), { method: 'DELETE' });
    },
  };
}
