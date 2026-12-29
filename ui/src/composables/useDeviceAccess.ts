import { computed } from 'vue';
import { useApiContext } from './useApi';
import { useConnection } from './useConnection';
import { useCurrentProject } from './useCurrentProject';

/**
 * Who may change the project's devices, and where they are declared. A relay lists the devices of
 * its relay.json, so nothing is added there; on the cloud owners and editors add, rotate and delete.
 */
export function useDeviceAccess() {
  const { capabilities, demo } = useApiContext();
  const { project } = useCurrentProject();
  const { status } = useConnection();
  /** A relay serves this dashboard (or the demo shows one). */
  const onRelay = computed(() => capabilities.relaySinks || status.value?.mode === 'relay');
  const canManage = computed(() => (capabilities.account || !!demo) && !onRelay.value && !!project.value && project.value.role !== 'viewer');
  return { onRelay, canManage };
}
