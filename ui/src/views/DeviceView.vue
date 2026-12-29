<script setup lang="ts">
/** One device (approved mockup docs/mockups/zeroaggro-project-workspace.html, issue #278): an agent's metrics and sources, or a relay's collectors. */
import { computed, ref } from 'vue';
import { RouterLink, useRouter } from 'vue-router';
import PinDrawer from '../components/board/PinDrawer.vue';
import AgentPanel from '../components/devices/AgentPanel.vue';
import DeviceManager from '../components/devices/DeviceManager.vue';
import ManageDeviceMenu from '../components/devices/ManageDeviceMenu.vue';
import RelayPanel from '../components/devices/RelayPanel.vue';
import Icon from '../components/Icon.vue';
import VersionBadge from '../components/nodes/VersionBadge.vue';
import QueryError from '../components/QueryError.vue';
import { useNow } from '../composables/live';
import { useApiContext } from '../composables/useApi';
import { useCurrentProject } from '../composables/useCurrentProject';
import { useDeviceAccess } from '../composables/useDeviceAccess';
import { useProjectBoardAccess } from '../composables/useProjectBoardAccess';
import { DEVICE_ROLE, deviceLiveness, isRelayLocal, sourcesOfDevice } from '../domain/devices';
import { issuesForNode } from '../domain/issues';
import { plural } from '../domain/project';
import { useNodes, useSources } from '../queries';
import { invalidateQueries } from '../queries/cache';

const props = defineProps<{ deviceId: string }>();

const now = useNow();
const router = useRouter();
const { demo } = useApiContext();
const { projectId, project, open, openQuery } = useCurrentProject();
const { onRelay, canManage } = useDeviceAccess();
const nodesQuery = useNodes(projectId);
const sourcesQuery = useSources(projectId);
const node = computed(() => nodesQuery.value.data?.find((n) => n.id === props.deviceId) ?? null);
const live = computed(() => (node.value ? deviceLiveness(node.value, now.value) : null));
// Until the open issues have loaded, the device's issues are unknown (not none): its version badge claims no state.
const openKnown = computed(() => (openQuery.value.data === undefined ? null : open.value));
const issues = computed(() => (node.value ? issuesForNode(open.value, node.value) : []));
const sources = computed(() => (node.value && sourcesQuery.value.data ? sourcesOfDevice(sourcesQuery.value.data, node.value) : null));
const localSources = computed(() => {
  const n = node.value;
  if (!onRelay.value || !n) return null;
  return (sourcesQuery.value.data ?? []).filter((s) => isRelayLocal(s) && (s.runs_on === n.name || s.runs_on === 'relay'));
});

const { canEdit: canPin } = useProjectBoardAccess();
const panel = ref<InstanceType<typeof AgentPanel> | null>(null);
const pinner = ref<InstanceType<typeof PinDrawer> | null>(null);
const pinSeed = computed(() => panel.value?.pinSeed ?? null);

const manager = ref<InstanceType<typeof DeviceManager> | null>(null);
/** Deleted here: nothing to show until the list opens. */
const gone = ref(false);
function deleted() {
  gone.value = true;
  void router.replace({ name: 'devices', params: { projectId: projectId.value ?? '' } });
}
function simulate() {
  if (!demo || !project.value) return;
  demo.simulateHeartbeat(project.value.id, props.deviceId);
  invalidateQueries();
}
</script>

<template>
  <div class="ws">
    <RouterLink v-if="project" class="back" :to="{ name: 'devices', params: { projectId: project.id } }" data-testid="back-to-devices"><Icon name="left" />Devices</RouterLink>
    <QueryError v-if="nodesQuery.error && !nodesQuery.data" title="Couldn’t load the device" :error="nodesQuery.error" />
    <p v-else-if="!nodesQuery.data || gone" class="dim" role="status">Loading…</p>
    <div v-else-if="!node" class="empty" data-testid="device-missing">
      <div class="empty-ic"><Icon name="server" /></div>
      <h2>This device is not in {{ project?.name }}</h2>
      <p>It may live in another project or endpoint.</p>
      <RouterLink v-if="project" class="btn" :to="{ name: 'devices', params: { projectId: project.id } }">Back to Devices</RouterLink>
    </div>
    <template v-else-if="project && live">
      <div class="dh">
        <span class="dh-ic"><Icon :name="DEVICE_ROLE[node.role].icon" /></span>
        <div class="dh-t">
          <h1 class="mono">
            {{ node.name }}
            <span class="badge" :class="node.role" data-testid="role-badge">{{ DEVICE_ROLE[node.role].label }}</span>
            <VersionBadge :node="node" :open-issues="openKnown && issues" />
          </h1>
          <div class="dh-m">
            <span class="dh-live" data-testid="device-live" :data-tone="live.tone">
              <i class="sdot" :class="live.tone" /><span><b>{{ live.label }}</b><template v-if="live.ago"> · {{ live.tone === 'ok' ? 'heartbeat' : 'last heartbeat' }} {{ live.ago }}</template><template v-if="node.interval_sec !== null && live.tone !== 'pend'"> · every {{ node.interval_sec }} s</template></span>
            </span>
            <span v-if="node.kind">{{ node.kind }}</span>
          </div>
        </div>
        <div v-if="canManage" class="dh-acts">
          <button
            v-if="canPin && node.role === 'agent' && live.tone !== 'pend'"
            type="button"
            class="btn"
            :disabled="!pinSeed"
            :title="pinSeed ? `Takes the ${plural(pinSeed.series?.length ?? 0, 'series', 'series')} the chart shows, its layout and range` : 'There is nothing in the chart yet'"
            data-testid="pin-device"
            @click="pinSeed && pinner?.open(pinSeed)"
          >
            <Icon name="pin" />Pin to Dashboard
          </button>
          <ManageDeviceMenu @rotate="manager?.rotate(node)" @delete="manager?.remove(node)" />
        </div>
      </div>

      <div v-if="live.tone === 'pend'" class="empty" data-testid="device-waiting">
        <div class="empty-ic"><Icon name="pulse" /></div>
        <h2>Waiting for the first heartbeat</h2>
        <p v-if="node.role === 'relay'">Add the <span class="mono">cloud</span> block you copied to <span class="mono">relay.json</span>. The collector counts appear here as soon as <span class="mono">{{ node.name }}</span> reports.</p>
        <p v-else>Install the agent with the config you copied. Charts, disks and sources appear here as soon as <span class="mono">{{ node.name }}</span> reports.</p>
        <button v-if="demo && !onRelay" type="button" class="btn" data-testid="simulate-heartbeat" @click="simulate">Simulate the first heartbeat (demo)</button>
      </div>
      <RelayPanel v-else-if="node.role === 'relay'" :node="node" :open="openKnown" :local-sources="localSources" :now="now" />
      <AgentPanel v-else ref="panel" :project="project" :node="node" :issues="issues" :open="openKnown" :sources="sources" :on-relay="onRelay" :now="now" />
      <QueryError v-if="node.role === 'agent' && sourcesQuery.error && !sourcesQuery.data" class="mt-3" title="Couldn’t load sources" :error="sourcesQuery.error" />
    </template>
    <PinDrawer v-if="project" ref="pinner" :project="project" />
    <DeviceManager v-if="project" ref="manager" :project="project" @deleted="deleted" />
  </div>
</template>
