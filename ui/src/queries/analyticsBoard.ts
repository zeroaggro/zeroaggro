/**
 * The custom board of one analytics app (issue #258): its cards with their values, its own refresh
 * periods, and every change to it.
 *
 * It keeps its state outside the shared query cache on purpose: useAutoRefresh refetches that cache
 * every 20 s, while the board is one expensive read that refreshes every 60 s, and its live card
 * every 15 s through a small endpoint of its own. Both only run while the board is on screen.
 *
 * Cards never disappear while a refresh runs or fails. Another app's cards never show, and an
 * answer that was on its way before a change can't undo it.
 */
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, toValue, watch, type ComputedRef, type MaybeRefOrGetter, type Ref } from 'vue';
import type { AnalyticsStatInput, AnalyticsStatPatch } from '../api/analytics';
import type { AnalyticsBoard, AnalyticsBoardEntry, AnalyticsStat } from '../api/analyticsWire';
import { ApiError, changeOutcomeUnknown } from '../api/errors';
import { isVisible, visibleInterval } from '../composables/live';
import { useApiContext } from '../composables/useApi';
import { movedIds, orderedEntries } from '../domain/analyticsBoard';
import type { AnalyticsQuery } from '../domain/analyticsQuery';
import { encodedQuery } from './analytics';

/** Refresh period of the whole board. */
export const BOARD_REFRESH_MS = 60_000;
/** Refresh period of the Live Online card. */
export const LIVE_REFRESH_MS = 15_000;

export interface BoardState {
  /** The board to show; null until it has loaded once. */
  board: AnalyticsBoard | null;
  /** Why there is no board to show for the current app and filters. */
  error: unknown;
  /** The latest refresh failed; `board` holds the last good values. */
  refreshError: unknown;
  /** `board` still answers the previous range or filter. */
  stale: boolean;
}

export interface AnalyticsBoardOptions {
  projectId: MaybeRefOrGetter<string | null | undefined>;
  appId: MaybeRefOrGetter<string | null | undefined>;
  query: MaybeRefOrGetter<AnalyticsQuery>;
  /** Whether anything needs the board; nothing is requested before that. */
  wanted: () => boolean;
  /** The Board tab is open: refresh on time. */
  onScreen: () => boolean;
}

export interface AnalyticsBoardHandle {
  state: ComputedRef<BoardState>;
  /** Stats just added whose values are not here yet. */
  computing: Readonly<Ref<ReadonlySet<string>>>;
  reload(): Promise<void>;
  /** The changes below show at once when they succeed, and reject with the ApiError otherwise. */
  create(input: AnalyticsStatInput): Promise<AnalyticsStat>;
  update(statId: string, patch: AnalyticsStatPatch): Promise<AnalyticsStat>;
  /** `from` names the app when it may no longer be the one on screen. */
  remove(statId: string, from?: Pick<Target, 'projectId' | 'appId'>): Promise<void>;
  /** Moves the card right away; an order the server refused is replaced by the saved one. */
  move(statId: string, dir: -1 | 1): Promise<void>;
}

interface Target {
  projectId: string;
  appId: string;
  query: AnalyticsQuery;
  /** The app; a change to it applies to every query of the scope. */
  scope: string;
  /** The app and the query. */
  key: string;
}

export function useAnalyticsBoard(options: AnalyticsBoardOptions): AnalyticsBoardHandle {
  const { analytics, capabilities, mode, now } = useApiContext();

  const target = computed<Target | null>(() => {
    const projectId = toValue(options.projectId);
    const appId = toValue(options.appId);
    const query = toValue(options.query);
    const qs = encodedQuery(query);
    if (!projectId || !appId || qs === null || !capabilities.analytics) return null;
    const scope = `${projectId}:${appId}`;
    return { projectId, appId, query, scope, key: `${scope}:${qs}` };
  });
  const shown = shallowRef<{ scope: string; key: string; at: number; board: AnalyticsBoard } | null>(null);
  const failure = shallowRef<{ key: string; error: unknown } | null>(null);
  const computing = ref<ReadonlySet<string>>(new Set());

  const state = computed<BoardState>(() => {
    const t = target.value;
    const s = shown.value && shown.value.scope === t?.scope ? shown.value : null;
    const error = failure.value && failure.value.key === t?.key ? failure.value.error : null;
    const current = s !== null && s.key === t?.key;
    // Values of another filter are only shown until the answer for this one is known.
    if (!s || (!current && error)) return { board: null, error, refreshError: null, stale: false };
    return { board: s.board, error: null, refreshError: error, stale: !current };
  });

  /* ── Loading ── */
  /** Counts loads and changes: an answer from before the latest one is dropped. */
  let version = 0;
  /** The key being loaded. */
  let loading: string | null = null;

  async function load(): Promise<void> {
    const t = target.value;
    if (!t) return;
    const v = ++version;
    loading = t.key;
    try {
      const board = await analytics.board(t.projectId, t.appId, t.query);
      if (v !== version || target.value?.key !== t.key) return;
      shown.value = { scope: t.scope, key: t.key, at: now(), board };
      failure.value = null;
      computing.value = new Set();
    } catch (error) {
      if (v === version) failure.value = { key: t.key, error };
    } finally {
      if (v === version) loading = null;
    }
  }

  let liveBusy = false;
  async function refreshLive(): Promise<void> {
    const t = target.value;
    if (!t || loading || liveBusy || shown.value?.key !== t.key || !shown.value.board.stats.some((e) => e.stat.processor === 'live_sessions')) return;
    liveBusy = true;
    const v = version;
    try {
      const r = await analytics.boardLive(t.projectId, t.appId, t.query);
      const s = shown.value;
      if (v !== version || s?.key !== t.key) return;
      const stats = s.board.stats.map((e) => (e.stat.processor === 'live_sessions' ? { ...e, live: r.live } : e));
      // Only move evaluated_at forward when every card on screen was refreshed; otherwise a later
      // failed full refresh would claim the non-live cards are newer than they are.
      const onlyLive = stats.every((e) => e.stat.processor === 'live_sessions');
      shown.value = {
        ...s,
        board: { ...s.board, evaluated_at: onlyLive ? r.evaluated_at : s.board.evaluated_at, has_level_events: r.has_level_events, stats },
      };
    } catch {
      // The card keeps its last values; the next full refresh reports a lasting failure.
    } finally {
      liveBusy = false;
    }
  }

  watch(
    [() => target.value?.key ?? null, options.wanted, options.onScreen],
    () => {
      const t = target.value;
      if (shown.value && shown.value.scope !== t?.scope) {
        shown.value = null;
        computing.value = new Set();
      }
      if (!t || !options.wanted() || loading === t.key) return;
      const age = shown.value?.key === t.key ? now() - shown.value.at : null;
      if (age === null || (options.onScreen() && age >= BOARD_REFRESH_MS)) void load();
      else if (options.onScreen() && age >= LIVE_REFRESH_MS) void refreshLive();
    },
    { immediate: true },
  );

  /* ── Refresh periods: never in the demo, whose clock is pinned ── */
  if (mode === 'http') {
    const timers = [
      visibleInterval(() => {
        // Never stack on a slow answer; requests time out, so a hung one can't stop this for good.
        if (!loading) void load();
      }, BOARD_REFRESH_MS),
      visibleInterval(() => void refreshLive(), LIVE_REFRESH_MS),
    ];
    const restart = () => {
      for (const t of timers) {
        if (options.onScreen()) t.restart();
        else t.stop();
      }
    };
    const onVisibility = () => {
      if (isVisible() && options.onScreen() && !loading) void load();
      restart();
    };
    watch(options.onScreen, restart);
    onMounted(() => {
      document.addEventListener('visibilitychange', onVisibility);
      restart();
    });
    onBeforeUnmount(() => {
      for (const t of timers) t.stop();
      document.removeEventListener('visibilitychange', onVisibility);
    });
  }

  /* ── Changes ── */
  function need(): Target {
    if (!target.value) throw new Error('analytics board: no app');
    return target.value;
  }

  /** Changes the cards on screen and drops a load on its way; true when there was one to repeat. */
  function apply(scope: string, change: (stats: AnalyticsBoardEntry[]) => AnalyticsBoardEntry[]): boolean {
    const s = shown.value;
    if (s?.scope === scope) shown.value = { ...s, board: { ...s.board, stats: change(s.board.stats) } };
    if (target.value?.scope !== scope) return false;
    const dropped = loading !== null;
    version++;
    loading = null;
    return dropped;
  }
  const reloadScope = (scope: string) => {
    if (target.value?.scope === scope && options.wanted()) void load();
  };

  /** Runs a request; after a failure that means the board here is outdated, or may be, reloads it. */
  async function send<T>(scope: string, run: () => Promise<T>): Promise<T> {
    try {
      return await run();
    } catch (err) {
      const outdated = err instanceof ApiError && ['not_found', 'conflict'].includes(err.code);
      if (outdated || changeOutcomeUnknown(err)) reloadScope(scope);
      throw err;
    }
  }

  async function create(input: AnalyticsStatInput): Promise<AnalyticsStat> {
    const t = need();
    const stat = await send(t.scope, () => analytics.createStat(t.projectId, t.appId, input));
    apply(t.scope, (stats) => [...stats, { stat }]);
    if (target.value?.scope === t.scope) computing.value = new Set([...computing.value, stat.id]);
    reloadScope(t.scope);
    return stat;
  }

  async function update(statId: string, patch: AnalyticsStatPatch): Promise<AnalyticsStat> {
    const t = need();
    const stat = await send(t.scope, () => analytics.updateStat(t.projectId, t.appId, statId, patch));
    if (apply(t.scope, (stats) => stats.map((e) => (e.stat.id === statId ? { ...e, stat } : e)))) reloadScope(t.scope);
    return stat;
  }

  async function remove(statId: string, from: Pick<Target, 'projectId' | 'appId'> = need()): Promise<void> {
    const { projectId, appId } = from;
    const scope = `${projectId}:${appId}`;
    await send(scope, () => analytics.deleteStat(projectId, appId, statId));
    if (apply(scope, (stats) => stats.filter((e) => e.stat.id !== statId))) reloadScope(scope);
  }

  // Quick moves in a row send one order at a time per app, and the last one always goes out.
  interface OrderQueue {
    promise: Promise<void>;
    changed: boolean;
    repeatLoad: boolean;
    ids: string[];
  }
  const orderQueues = new Map<string, OrderQueue>();
  function move(statId: string, dir: -1 | 1): Promise<void> {
    const t = need();
    const ids = (shown.value?.scope === t.scope ? shown.value.board.stats : []).map((e) => e.stat.id);
    const nextIds = movedIds(ids, statId, dir);
    const dropped = apply(t.scope, (stats) => orderedEntries(stats, nextIds));
    let q = orderQueues.get(t.scope);
    if (q) {
      q.ids = nextIds;
      q.changed = true;
      q.repeatLoad = q.repeatLoad || dropped;
      return q.promise;
    }
    const entry: OrderQueue = { promise: Promise.resolve(), changed: true, repeatLoad: dropped, ids: nextIds };
    entry.promise = saveOrder(t, entry).finally(() => {
      if (orderQueues.get(t.scope) === entry) orderQueues.delete(t.scope);
    });
    orderQueues.set(t.scope, entry);
    return entry.promise;
  }
  async function saveOrder(t: Target, q: OrderQueue): Promise<void> {
    try {
      while (q.changed) {
        q.changed = false;
        const saved = await analytics.reorderStats(t.projectId, t.appId, q.ids);
        // A move made meanwhile is newer than this answer; it is sent next.
        if (!q.changed) q.repeatLoad = apply(t.scope, (stats) => orderedEntries(stats, saved.map((s) => s.id))) || q.repeatLoad;
      }
      if (q.repeatLoad) reloadScope(t.scope);
    } catch (err) {
      q.changed = false;
      reloadScope(t.scope);
      throw err;
    }
  }

  return { state, computing, reload: load, create, update, remove, move };
}
