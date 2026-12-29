import { computed, type MaybeRefOrGetter } from 'vue';
import { plural } from '../domain/project';
import { planName } from '../domain/projects';
import { useNodes, useProjectDetails } from '../queries';

/** How many devices the project has of how many its plan allows: "3 of 5 devices on Free"; null until known. */
export function useDevicePlan(projectId: MaybeRefOrGetter<string | null>) {
  const nodes = useNodes(projectId);
  const details = useProjectDetails(projectId);
  const planLine = computed(() => {
    const n = nodes.value.data?.length;
    if (n === undefined) return null;
    const d = details.value.data;
    return d ? `${n} of ${plural(d.limits.max_agents, 'device', 'devices')} on ${planName(d.project.plan_tier)}` : plural(n, 'device', 'devices');
  });
  return { planLine };
}
