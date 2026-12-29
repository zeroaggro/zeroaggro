import { computed } from 'vue';
import { useApiContext } from './useApi';
import { useConnection } from './useConnection';
import { useCurrentProject } from './useCurrentProject';
import { useDeviceAccess } from './useDeviceAccess';

/**
 * Where the project board exists and who may arrange it. It is a cloud feature: on a relay
 * `boardProject` stays null, so nothing ever asks for `/board`. The demo first says which of the
 * two it shows.
 */
export function useProjectBoardAccess() {
  const { capabilities, demo } = useApiContext();
  const { projectId } = useCurrentProject();
  const { status } = useConnection();
  const { onRelay, canManage } = useDeviceAccess();
  const known = computed(() => !capabilities.connectionEndpoint || status.value !== null);
  const boardProject = computed(() => ((capabilities.account || !!demo) && known.value && !onRelay.value ? projectId.value : null));
  return { onRelay, boardProject, canEdit: computed(() => boardProject.value !== null && canManage.value) };
}
