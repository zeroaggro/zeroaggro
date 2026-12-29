import { computed, onBeforeUnmount, reactive, toValue, watch, type ComputedRef, type MaybeRefOrGetter } from 'vue';
import type { AnalyticsStat } from '../api/analyticsWire';
import { catalogDevices, type BoardCatalog } from '../domain/projectBoard';
import { useNodes } from '../queries';
import { useAnalyticsApps } from '../queries/analytics';
import { useApiContext } from './useApi';

/**
 * What a dashboard card can show: the project's devices with the metrics they reported last, and
 * its apps with their stats. An app's stats are asked for once, when it is `needed`: the API only
 * lists them together with their values, which is more than a refresh every 20 s should cost.
 */
export function useBoardCatalog(projectId: MaybeRefOrGetter<string>, needed: () => readonly string[]): { catalog: ComputedRef<BoardCatalog>; ready: ComputedRef<boolean> } {
  const { analytics, capabilities, now } = useApiContext();
  const nodes = useNodes(projectId);
  const apps = useAnalyticsApps(projectId);
  const stats = reactive(new Map<string, readonly AnalyticsStat[]>());
  const asked = new Set<string>();
  let gone = false;

  async function load(appId: string) {
    asked.add(appId);
    const to = now();
    try {
      const board = await analytics.board(toValue(projectId), appId, { window: { from: to - 3_600_000, to }, versions: [], osFamilies: [] });
      if (!gone) stats.set(appId, board.stats.map((e) => e.stat));
    } catch {
      // The session metrics need no list. Choosing the app again asks again.
      asked.delete(appId);
      if (!gone) stats.set(appId, []);
    }
  }
  watch(
    () => needed().filter((id) => apps.value.data?.some((a) => a.id === id)),
    (ids) => {
      for (const id of ids) if (!asked.has(id)) void load(id);
    },
    { immediate: true },
  );
  onBeforeUnmount(() => (gone = true));

  return {
    catalog: computed(() => ({
      devices: catalogDevices(nodes.value.data ?? []),
      apps: capabilities.analytics ? (apps.value.data ?? []).map((a) => ({ id: a.id, name: a.name, stats: stats.get(a.id) ?? null })) : [],
    })),
    /** Both lists answered, or failed: what is there can be chosen from. */
    ready: computed(() => !nodes.value.loading && (!capabilities.analytics || !apps.value.loading)),
  };
}
