<script setup lang="ts">
/**
 * Devices (approved mockup docs/mockups/zeroaggro-project-workspace.html, issue #278): every agent
 * and relay of the project. Below it the sources no device collects, so nothing that can open an
 * issue is out of sight.
 */
import { computed, ref } from 'vue';
import DeviceManager from '../components/devices/DeviceManager.vue';
import DeviceRow from '../components/devices/DeviceRow.vue';
import SourceList from '../components/devices/SourceList.vue';
import Icon from '../components/Icon.vue';
import QueryError from '../components/QueryError.vue';
import { useNow } from '../composables/live';
import { useCurrentProject } from '../composables/useCurrentProject';
import { useDeviceAccess } from '../composables/useDeviceAccess';
import { useDevicePlan } from '../composables/useDevicePlan';
import { isRelayLocal, MISSED_HEARTBEATS, projectSources } from '../domain/devices';
import { issuesForNode } from '../domain/issues';
import { useNodes, useSources } from '../queries';

const now = useNow();
const { projectId, project, open, openQuery } = useCurrentProject();
const { onRelay, canManage } = useDeviceAccess();
const { planLine } = useDevicePlan(projectId);
const nodesQuery = useNodes(projectId);
const sourcesQuery = useSources(projectId);
const nodes = computed(() => nodesQuery.value.data ?? []);
// Until the open issues have loaded, a device's issues are unknown (not none).
const openKnown = computed(() => (openQuery.value.data === undefined ? null : open.value));
const hasHistory = computed(() => nodes.value.some((n) => n.heartbeats.some((h) => h.history)));
const unbound = computed(() => (nodesQuery.value.data && sourcesQuery.value.data ? projectSources(sourcesQuery.value.data, nodes.value) : []));
const local = computed(() => (onRelay.value ? (sourcesQuery.value.data ?? []).filter(isRelayLocal) : []));

const manager = ref<InstanceType<typeof DeviceManager> | null>(null);
</script>

<template>
  <div class="ws">
    <div class="vh">
      <div class="vh-t">
        <h1>Devices</h1>
        <p>
          <template v-if="onRelay">Everything that reports to this relay on your LAN.</template>
          <template v-else>Servers, VPSs and relays that report to this project.</template>
          <template v-if="planLine">{{ ' ' }}<span data-testid="device-count">{{ planLine }}</span>.</template>
        </p>
      </div>
      <div v-if="canManage && nodes.length" class="vh-acts"><button type="button" class="btn primary" data-testid="add-device" @click="manager?.add()"><Icon name="plus" />Add device</button></div>
    </div>

    <QueryError v-if="nodesQuery.error && !nodesQuery.data" title="Couldn’t load devices" :error="nodesQuery.error" />
    <p v-else-if="!nodesQuery.data" class="dim" role="status">Loading…</p>
    <div v-else-if="!nodes.length" class="empty" data-testid="no-devices">
      <div class="empty-ic"><Icon name="server" /></div>
      <h2>No devices yet</h2>
      <p v-if="onRelay">Declare a device under <span class="mono">agents</span> in <span class="mono">relay.json</span>; it shows up here with its first heartbeat.</p>
      <p v-else-if="canManage">Add a server, a VPS or a home relay. You get a one-time token and a ready config file; the device shows up here with its first heartbeat.</p>
      <p v-else>Ask an owner or editor of this project to add a server, a VPS or a home relay.</p>
      <button v-if="canManage" type="button" class="btn primary" data-testid="add-device" @click="manager?.add()"><Icon name="plus" />Add device</button>
    </div>
    <template v-else>
      <div class="dv-list" data-testid="device-list">
        <div class="dv-h" aria-hidden="true"><span>Device</span><span>Heartbeat</span><span>CPU</span><span>RAM</span><span>Disk</span><span /></div>
        <ul>
          <li v-for="n in nodes" :key="n.id"><DeviceRow :node="n" :open-issues="openKnown && issuesForNode(openKnown, n)" :now="now" /></li>
        </ul>
      </div>
      <p class="cap-line">
        <span v-if="hasHistory">Heartbeat column: last 24 intervals, a red tick is a missed one.</span>
        <span>A device pages after <b>{{ MISSED_HEARTBEATS }} missed heartbeats</b>.</span>
      </p>
    </template>
    <div v-if="onRelay && nodesQuery.data" class="note" data-testid="relay-devices-note">
      <Icon name="lan" />
      <span><b>Devices of a relay are declared on the relay.</b> Add an entry under <span class="mono">agents</span> in <span class="mono">relay.json</span> and restart it; there is no token dialog in Local Relay mode.</span>
    </div>

    <QueryError v-if="sourcesQuery.error && !sourcesQuery.data" class="mt-3" title="Couldn’t load sources" :error="sourcesQuery.error" />
    <template v-if="local.length">
      <div class="sec-t"><h2>Local-only sources</h2><span>run inside <span class="mono">zeroaggro-relay</span>, never sent to the Cloud</span></div>
      <SourceList :sources="local" :open="openKnown" local data-testid="local-sources" />
    </template>
    <template v-if="unbound.length">
      <div class="sec-t"><h2>Project sources</h2><span>not collected by a device: public checks, mirrors and job heartbeats</span></div>
      <SourceList :sources="unbound" :open="openKnown" data-testid="project-sources" />
    </template>

    <DeviceManager v-if="project" ref="manager" :project="project" />
  </div>
</template>
