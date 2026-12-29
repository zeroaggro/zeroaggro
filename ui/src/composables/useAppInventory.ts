import { computed, ref } from 'vue';
import type { AnalyticsApp } from '../api/analyticsWire';
import { useAnalyticsApps } from '../queries/analytics';
import { useApiContext } from './useApi';
import { useConnection } from './useConnection';
import { useCurrentProject } from './useCurrentProject';

/** The current project's apps, and who may change them. Shared by the Apps list and an app's page. */
export function useAppInventory() {
  const { capabilities } = useApiContext();
  const { projectId, project } = useCurrentProject();
  const { status } = useConnection();
  /** The demo's LAN mode stands in for the relay: analytics lives only in Cloud. */
  const relayDemo = computed(() => status.value?.mode === 'relay');
  // With a connection endpoint (the demo), wait for its answer before asking for analytics.
  const connectionKnown = computed(() => !capabilities.connectionEndpoint || status.value !== null);
  const canEdit = computed(() => !!project.value && project.value.role !== 'viewer');
  const appsQ = useAnalyticsApps(() => (connectionKnown.value && !relayDemo.value ? projectId.value : null));
  // Apps created here stay listed even when the list's reload fails: their key is shown only once.
  const created = ref<AnalyticsApp[]>([]);
  const apps = computed<AnalyticsApp[]>(() => {
    const list = appsQ.value.data ?? [];
    return [...list, ...created.value.filter((c) => !list.some((a) => a.id === c.id))];
  });
  return {
    projectId,
    project,
    relayDemo,
    canEdit,
    appsQ,
    apps,
    add: (app: AnalyticsApp) => (created.value = [...created.value, app]),
    remove: (appId: string) => (created.value = created.value.filter((a) => a.id !== appId)),
  };
}
