/**
 * Minimal shared query cache: one in-flight request per key, shared by every component
 * that asks for the same data, refreshed by `invalidateQueries()`. Keeps the last good data
 * visible while a refresh is in flight and when a refresh fails: `error` is set only when there
 * is no data to show, a failed refresh of loaded data is `refreshError` instead.
 */
import { computed, onScopeDispose, reactive, ref, watch, type ComputedRef } from 'vue';

export interface QuerySpec<T> {
  key: string;
  fetch: () => Promise<T>;
  /**
   * One of many windows on the same data (a zoomed chart): only the KEEP_TRANSIENT latest ones
   * stay cached once no component uses them. Everything else stays until the session ends.
   */
  transient?: boolean;
}

export interface QueryResult<T> {
  data: T | undefined;
  /** The failure of the first load: no data to show. Null once data has loaded. */
  error: unknown;
  /** The failure of the latest refresh while the last good `data` stays on screen. */
  refreshError: unknown;
  loading: boolean;
}

interface Entry {
  data: unknown;
  error: unknown;
  loading: boolean;
  generation: number;
}

const store = reactive(new Map<string, Entry>());
const generation = ref(0);

const KEEP_TRANSIENT = 30;
/** Users per transient key, in the order of last use. */
const transientUsers = new Map<string, number>();

function useTransient(key: string): void {
  const users = transientUsers.get(key) ?? 0;
  transientUsers.delete(key);
  transientUsers.set(key, users + 1);
}

function leaveTransient(key: string): void {
  const users = transientUsers.get(key);
  if (users === undefined) return;
  transientUsers.set(key, users - 1);
  const idle = [...transientUsers].filter(([, n]) => n <= 0);
  for (const [k] of idle.slice(0, -KEEP_TRANSIENT)) {
    transientUsers.delete(k);
    store.delete(k);
  }
}

function ensure<T>(spec: QuerySpec<T>): void {
  let entry = store.get(spec.key);
  if (entry && entry.generation === generation.value) return;
  if (!entry) {
    store.set(spec.key, { data: undefined, error: null, loading: true, generation: generation.value });
    entry = store.get(spec.key)!;
  }
  const gen = generation.value;
  entry.generation = gen;
  entry.loading = true;
  const e = entry;
  spec.fetch().then(
    (data) => {
      if (e.generation !== gen) return;
      e.data = data;
      e.error = null;
      e.loading = false;
    },
    (err: unknown) => {
      if (e.generation !== gen) return;
      e.error = err;
      e.loading = false;
    },
  );
}

export function useQuery<T>(spec: () => QuerySpec<T> | null): ComputedRef<QueryResult<T>> {
  const key = computed(() => spec()?.key ?? null);
  let transient: string | null = null;
  const holdTransient = (next: string | null) => {
    if (next === transient) return;
    if (next !== null) useTransient(next);
    if (transient !== null) leaveTransient(transient);
    transient = next;
  };
  onScopeDispose(() => holdTransient(null), true);
  watch(
    [key, generation],
    () => {
      const s = spec();
      holdTransient(s?.transient ? s.key : null);
      if (s) ensure(s);
    },
    { immediate: true },
  );
  return computed(() => {
    const k = key.value;
    const e = k ? store.get(k) : undefined;
    const hasData = e !== undefined && e.data !== undefined;
    const error = e?.error ?? null;
    return { data: e?.data as T | undefined, error: hasData ? null : error, refreshError: hasData ? error : null, loading: !e || e.loading };
  });
}

/**
 * The failure of the current refresh round, if any query that has data failed to refresh in it
 * (queries of the current generation only, so unmounted views don't keep the hint alive). A
 * retry in flight keeps the previous error, so the hint stays up until a refresh succeeds.
 */
export const currentRefreshError = computed<unknown>(() => {
  for (const e of store.values()) {
    if (e.generation === generation.value && e.data !== undefined && e.error) return e.error;
  }
  return null;
});

/** True while any query has a request in flight. */
export function isFetching(): boolean {
  for (const e of store.values()) if (e.loading) return true;
  return false;
}

/** Marks every cached query stale; mounted queries refetch. */
export function invalidateQueries(): void {
  generation.value++;
}

/**
 * Shows the result of a change at once: replaces the data cached under `key`, when there is any,
 * and refetches everything. An answer already on its way from before the change is dropped, so it
 * can't undo it.
 */
export function applyAndInvalidate<T>(key: string, change: (data: T) => T): void {
  const e = store.get(key);
  if (e && e.data !== undefined) {
    e.data = change(e.data as T);
    e.generation = -1;
    e.loading = false;
  }
  invalidateQueries();
}

/**
 * Drops every cached query and its data. The session (state/session.ts) calls it on every login
 * and every drop to the login view, so one session's data never shows in the next; tests too.
 */
export function resetQueryCache(): void {
  store.clear();
  transientUsers.clear();
  generation.value = 0;
}
