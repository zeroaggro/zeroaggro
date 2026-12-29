import { computed, toValue, type ComputedRef, type MaybeRefOrGetter } from 'vue';
import { useNodes } from '../queries';
import { useAnalyticsApps } from '../queries/analytics';
import { useApiContext } from './useApi';
import { useDeviceAccess } from './useDeviceAccess';

/**
 * Whether nothing reports to the project yet: no device and no app. False until both have loaded,
 * so a filled project never looks empty for a moment, and always false on a relay (its devices are
 * declared in relay.json). The apps are only asked for once there is no device.
 */
export function useEmptyProject(projectId: MaybeRefOrGetter<string | null>): ComputedRef<boolean> {
  const { capabilities, demo } = useApiContext();
  const { onRelay } = useDeviceAccess();
  const nodes = useNodes(projectId);
  const bare = computed(() => (capabilities.account || !!demo) && !onRelay.value && nodes.value.data?.length === 0);
  const apps = useAnalyticsApps(() => (bare.value ? toValue(projectId) : null));
  return computed(() => bare.value && (!capabilities.analytics || apps.value.data?.length === 0));
}
