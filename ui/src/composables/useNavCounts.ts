import { computed, type ComputedRef } from 'vue';
import { plural } from '../domain/project';
import { useNodes } from '../queries';
import type { ViewId } from '../router/views';
import { useAppInventory } from './useAppInventory';
import { useCurrentProject } from './useCurrentProject';

export interface NavCount {
  n: number;
  /** What it counts, for the tooltip. */
  label: string;
  /** An inventory count: not coloured by the project's health like the open issues. */
  plain: boolean;
}

/** The badges of the nav: open issues (only while there are some), devices and apps. */
export function useNavCounts(): ComputedRef<Partial<Record<ViewId, NavCount>>> {
  const { projectId, open } = useCurrentProject();
  const nodes = useNodes(projectId);
  const { appsQ } = useAppInventory();
  return computed(() => {
    const counts: Partial<Record<ViewId, NavCount>> = {};
    if (open.value.length) counts.dashboard = { n: open.value.length, label: plural(open.value.length, 'open issue', 'open issues'), plain: false };
    const devices = nodes.value.data?.length;
    if (devices !== undefined) counts.devices = { n: devices, label: plural(devices, 'device', 'devices'), plain: true };
    const n = appsQ.value.data?.length;
    if (n !== undefined) counts.apps = { n, label: plural(n, 'app', 'apps'), plain: true };
    return counts;
  });
}
