/**
 * Live data: a reactive wall clock for relative times and periodic refetching of every mounted
 * query, both mounted once in App.vue; and polling for one awaited thing. The fixture's clock is
 * pinned, so none of them runs a timer in fixture mode.
 */
import { inject, onBeforeUnmount, onMounted, provide, readonly, ref, type InjectionKey, type Ref } from 'vue';
import { invalidateQueries, isFetching } from '../queries/cache';
import { useApiContext } from './useApi';

/** Refetch period of useAutoRefresh. */
export const AUTO_REFRESH_MS = 20_000;
/** How often an analytics app without events asks for its first one. */
export const FIRST_EVENT_POLL_MS = 5_000;
/** Tick period of the reactive clock. */
export const CLOCK_TICK_MS = 1_000;

const NOW_KEY: InjectionKey<Readonly<Ref<number>>> = Symbol('zeroaggro-now');

/** The tab is on screen (always, outside a browser). */
export const isVisible = () => typeof document === 'undefined' || document.visibilityState !== 'hidden';

/** A setInterval that only runs while the tab is visible; `restart()` resets its phase. */
export function visibleInterval(fn: () => void, ms: number) {
  let timer: ReturnType<typeof setInterval> | null = null;
  const stop = () => {
    if (timer !== null) clearInterval(timer);
    timer = null;
  };
  const restart = () => {
    stop();
    if (isVisible()) timer = setInterval(fn, ms);
  };
  return { stop, restart };
}

/**
 * Provides the reactive clock to the component tree (call once, in App.vue). It ticks about
 * every second while the tab is visible and catches up immediately when it becomes visible.
 */
export function provideNow(): Readonly<Ref<number>> {
  const ctx = useApiContext();
  const now = ref(ctx.now());
  provide(NOW_KEY, readonly(now));
  if (ctx.mode === 'fixture') return readonly(now);

  const tick = () => {
    now.value = ctx.now();
  };
  const interval = visibleInterval(tick, CLOCK_TICK_MS);
  const onVisibility = () => {
    if (isVisible()) tick();
    interval.restart();
  };
  onMounted(() => {
    document.addEventListener('visibilitychange', onVisibility);
    tick();
    interval.restart();
  });
  onBeforeUnmount(() => {
    interval.stop();
    document.removeEventListener('visibilitychange', onVisibility);
  });
  return readonly(now);
}

/** The reactive "now" in epoch ms. Outside App (isolated component tests) it is a fixed snapshot. */
export function useNow(): Readonly<Ref<number>> {
  return inject(NOW_KEY, null) ?? ref(useApiContext().now());
}

/**
 * http mode only: refetch every mounted query every 20 s while the tab is visible (skipping a
 * tick while the previous refetch is still in flight), and at once
 * when it becomes visible again or the browser comes back online (which restarts the period).
 * Stale data stays on screen while a refetch is in flight (queries/cache.ts).
 */
export function useAutoRefresh(): void {
  const ctx = useApiContext();
  if (ctx.mode !== 'http') return;

  // A periodic tick never stacks on a refetch that is still running (slow server); requests time
  // out (http.ts REQUEST_TIMEOUT_MS), so a hung one cannot stall refreshing for good.
  const interval = visibleInterval(() => {
    if (!isFetching()) invalidateQueries();
  }, AUTO_REFRESH_MS);
  const refreshNow = () => {
    invalidateQueries();
    interval.restart();
  };
  const onVisibility = () => {
    if (isVisible()) refreshNow();
    else interval.stop();
  };
  onMounted(() => {
    document.addEventListener('visibilitychange', onVisibility);
    window.addEventListener('online', refreshNow);
    interval.restart();
  });
  onBeforeUnmount(() => {
    interval.stop();
    document.removeEventListener('visibilitychange', onVisibility);
    window.removeEventListener('online', refreshNow);
  });
}

/**
 * Runs `check` every `ms` while the calling component is mounted and the tab is visible, and at
 * once when the tab becomes visible again. A check never starts while the previous one or any
 * query refetch is still in flight. `checkNow` is the user's own check: it runs at once (or joins
 * the one that is running) and restarts the period. Fixture mode runs no timer; `checkNow` works.
 */
export function usePolling(check: () => Promise<void>, ms: number) {
  const ctx = useApiContext();
  /** Epoch ms of the last answered check; the caller has just loaded its data. */
  const lastCheck = ref(ctx.now());
  const failed = ref(false);
  /** Set while the user's own check runs. */
  const checking = ref(false);
  let running: Promise<void> | null = null;

  function run(): Promise<void> {
    running ??= check()
      .then(
        () => {
          lastCheck.value = ctx.now();
          failed.value = false;
        },
        () => {
          failed.value = true;
        },
      )
      .finally(() => {
        running = null;
      });
    return running;
  }
  const tick = () => {
    if (!running && !isFetching()) void run();
  };
  const interval = visibleInterval(tick, ms);
  async function checkNow() {
    if (checking.value) return;
    checking.value = true;
    if (ctx.mode === 'http') interval.restart();
    await run();
    checking.value = false;
  }

  if (ctx.mode === 'http') {
    const onVisibility = () => {
      if (isVisible()) tick();
      interval.restart();
    };
    onMounted(() => {
      document.addEventListener('visibilitychange', onVisibility);
      interval.restart();
    });
    onBeforeUnmount(() => {
      interval.stop();
      document.removeEventListener('visibilitychange', onVisibility);
    });
  }
  return { lastCheck: readonly(lastCheck), failed: readonly(failed), checking: readonly(checking), checkNow };
}
