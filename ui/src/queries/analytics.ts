/**
 * Analytics data hooks over the shared query cache. Every hook is gated on
 * `capabilities.analytics`: without it (the relay) no /analytics/ request is ever made.
 *
 * Each query's cache key holds the project, the app and the encoded query, so a late answer
 * for a previous app, range or filter lands in its own entry and never shows for the current
 * one. `keepPrevious` keeps the last answer of the same app on screen while a new filter loads.
 */
import { computed, ref, toValue, watch, type ComputedRef, type MaybeRefOrGetter } from 'vue';
import type { AnalyticsPropQuery } from '../api/analytics';
import type {
  AnalyticsApp,
  AnalyticsEvents,
  AnalyticsLevel,
  AnalyticsLiveResponse,
  AnalyticsOverview,
  AnalyticsPropBreakdown,
  AnalyticsSeries,
  AnalyticsTrendDay,
} from '../api/analyticsWire';
import { useApiContext } from '../composables/useApi';
import { encodeAnalyticsQuery, encodeAppSeriesQuery, type AnalyticsEventQuery, type AnalyticsQuery, type AppSeriesQuery } from '../domain/analyticsQuery';
import { applyAndInvalidate, useQuery, type QueryResult } from './cache';

type Id = MaybeRefOrGetter<string | null | undefined>;

/** The query string of `q`, or null for a query the server would refuse (no request then). */
export function encodedQuery(q: AnalyticsQuery | AnalyticsEventQuery | null): string | null {
  if (!q) return null;
  try {
    return encodeAnalyticsQuery(q);
  } catch {
    return null;
  }
}

/** The project's analytics apps. */
export function useAnalyticsApps(projectId: Id): ComputedRef<QueryResult<AnalyticsApp[]>> {
  const { analytics, capabilities } = useApiContext();
  return useQuery(() => {
    const id = toValue(projectId);
    return id && capabilities.analytics ? { key: `analytics-apps:${id}`, fetch: () => analytics.listApps(id) } : null;
  });
}

/** A deleted app leaves the list at once, so nothing on screen asks for its numbers again. */
export function dropApp(projectId: string, appId: string): void {
  applyAndInvalidate<AnalyticsApp[]>(`analytics-apps:${projectId}`, (list) => list.filter((a) => a.id !== appId));
}

function useAppQuery<Q extends AnalyticsQuery, T>(
  kind: string | (() => string | null),
  projectId: Id,
  appId: Id,
  query: MaybeRefOrGetter<Q | null>,
  run: (projectId: string, appId: string, q: Q) => Promise<T>,
): ComputedRef<QueryResult<T>> {
  const { capabilities } = useApiContext();
  return useQuery(() => {
    const p = toValue(projectId);
    const a = toValue(appId);
    const q = toValue(query);
    const qs = encodedQuery(q);
    const k = typeof kind === 'string' ? kind : kind();
    if (!p || !a || !q || !k || qs === null || !capabilities.analytics) return null;
    return { key: `analytics-${k}:${p}:${a}:${qs}`, fetch: () => run(p, a, q) };
  });
}

export function useAnalyticsOverview(projectId: Id, appId: Id, query: MaybeRefOrGetter<AnalyticsQuery | null>) {
  const { analytics } = useApiContext();
  return useAppQuery<AnalyticsQuery, AnalyticsOverview>('overview', projectId, appId, query, (p, a, q) => analytics.overview(p, a, q));
}

export function useAnalyticsTrend(projectId: Id, appId: Id, query: MaybeRefOrGetter<AnalyticsQuery | null>) {
  const { analytics } = useApiContext();
  return useAppQuery<AnalyticsQuery, AnalyticsTrendDay[]>('trend', projectId, appId, query, (p, a, q) => analytics.trend(p, a, q));
}

/** One metric of an app over a window; null waits. Dropped once nothing shows it, like useNodeMetrics. */
export function useAppSeries(projectId: Id, appId: Id, query: MaybeRefOrGetter<AppSeriesQuery | null>): ComputedRef<QueryResult<AnalyticsSeries>> {
  const { analytics, capabilities } = useApiContext();
  return useQuery(() => {
    const p = toValue(projectId);
    const a = toValue(appId);
    const q = toValue(query);
    if (!p || !a || !q || !capabilities.analytics) return null;
    return { key: `analytics-series:${p}:${a}:${encodeAppSeriesQuery(q)}`, transient: true, fetch: () => analytics.getAppSeries(p, a, q) };
  });
}

/** Who plays right now, and the last 24 hours; the query's range doesn't matter. */
export function useAnalyticsLive(projectId: Id, appId: Id, query: MaybeRefOrGetter<AnalyticsQuery | null>) {
  const { analytics } = useApiContext();
  return useAppQuery<AnalyticsQuery, AnalyticsLiveResponse>('live', projectId, appId, query, (p, a, q) => analytics.boardLive(p, a, q));
}

export function useAnalyticsLevels(projectId: Id, appId: Id, query: MaybeRefOrGetter<AnalyticsQuery | null>) {
  const { analytics } = useApiContext();
  return useAppQuery<AnalyticsQuery, AnalyticsLevel[]>('levels', projectId, appId, query, (p, a, q) => analytics.levels(p, a, q));
}

export function useAnalyticsEvents(projectId: Id, appId: Id, query: MaybeRefOrGetter<AnalyticsEventQuery | null>) {
  const { analytics } = useApiContext();
  return useAppQuery<AnalyticsEventQuery, AnalyticsEvents>('events', projectId, appId, query, (p, a, q) => analytics.events(p, a, q));
}

export function useAnalyticsProp(projectId: Id, appId: Id, propKey: Id, query: MaybeRefOrGetter<AnalyticsPropQuery | null>) {
  const { analytics } = useApiContext();
  return useAppQuery<AnalyticsPropQuery, AnalyticsPropBreakdown>(
    () => {
      const k = toValue(propKey);
      return k ? `prop:${encodeURIComponent(k)}` : null;
    },
    projectId,
    appId,
    query,
    (p, a, q) => analytics.prop(p, a, toValue(propKey)!, q),
  );
}

/** A query result that may show the previous answer of the same scope while a new one loads. */
export interface KeptResult<T> extends QueryResult<T> {
  /** `data` is the previous answer: the current one is still loading. */
  stale: boolean;
}

/**
 * Keeps the last answer on screen while the next key loads, but only within one `scope` (the
 * project and app): another app's numbers never show, not even for a moment.
 */
export function keepPrevious<T>(result: ComputedRef<QueryResult<T>>, scope: MaybeRefOrGetter<string>): ComputedRef<KeptResult<T>> {
  const last = ref<{ scope: string; data: T } | null>(null);
  watch(
    () => [result.value.data, toValue(scope)] as const,
    ([data, s]) => {
      if (data !== undefined) last.value = { scope: s, data };
      else if (last.value && last.value.scope !== s) last.value = null;
    },
    { immediate: true },
  );
  return computed(() => {
    const r = result.value;
    if (r.data !== undefined || !r.loading || !last.value || last.value.scope !== toValue(scope)) return { ...r, stale: false };
    return { ...r, data: last.value.data as T, stale: true };
  });
}
