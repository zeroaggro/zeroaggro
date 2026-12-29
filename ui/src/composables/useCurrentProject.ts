import { computed } from 'vue';
import { useOpenIssues, useProject } from '../queries';
import { worstSeverity } from '../domain/severity';
import { useAppState } from '../state/appState';

/** The selected project plus its open issues and overall health. */
export function useCurrentProject() {
  const { state } = useAppState();
  const projectId = computed(() => state.projectId);
  const project = useProject(projectId);
  const openQuery = useOpenIssues(projectId);
  const open = computed(() => openQuery.value.data ?? []);
  const health = computed(() => worstSeverity(open.value));
  return { projectId, project, openQuery, open, health };
}
