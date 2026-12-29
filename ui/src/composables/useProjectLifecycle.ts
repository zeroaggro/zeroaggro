import { nextTick } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import { BASE_METRIC_RANGES, type AccountMembership, type Project } from '../api/types';
import { updateProjects, useProjects } from '../queries';
import { useAppState } from '../state/appState';

/**
 * What the dashboard does once the cloud created, renamed or deleted a project: the switcher shows
 * it at once, the route follows and a short confirmation shows. The dialogs only send the request.
 */
export function useProjectLifecycle() {
  const router = useRouter();
  const route = useRoute();
  const projects = useProjects();
  const { actions } = useAppState();

  /** Opens the new project's Dashboard. */
  async function created({ project, role }: AccountMembership): Promise<void> {
    // The refetch right after brings the ranges the project's plan allows.
    const entry: Project = {
      id: project.id, name: project.name, role, members: null, node_count: null, source_count: null, relay_url: null, metric_ranges: BASE_METRIC_RANGES,
    };
    updateProjects((list) => (list.some((p) => p.id === entry.id) ? list : [...list, entry]));
    actions.closeCreateProject();
    try {
      await router.push({ name: 'dashboard', params: { projectId: project.id } });
    } catch {
      // The project was already created on the server; keep the updated list and confirmation toast.
    }
    actions.showToast({ before: 'Project ', name: project.name, after: ' created.' });
  }

  function renamed(id: string, name: string): void {
    updateProjects((list) => list.map((p) => (p.id === id ? { ...p, name } : p)));
  }

  /**
   * Leaves the deleted project for the next remaining one before it goes from the list, so nothing
   * asks for it any more. After the last one App.vue shows the "No projects yet" state.
   */
  async function deleted(id: string, name: string): Promise<void> {
    const next = projects.value.data?.find((p) => p.id !== id);
    if (next && route.params.projectId === id) {
      try {
        await router.replace({ name: 'dashboard', params: { projectId: next.id } });
        await nextTick();
      } catch {
        // The project is already deleted on the server; drop it from the list and confirm anyway.
      }
    }
    updateProjects((list) => list.filter((p) => p.id !== id));
    actions.showToast({ before: '', name, after: ' was deleted.' });
  }

  return { created, renamed, deleted };
}
