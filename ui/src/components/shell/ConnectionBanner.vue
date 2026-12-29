<script setup lang="ts">
import { computed } from 'vue';
import { useConnection } from '../../composables/useConnection';
import { useCurrentProject } from '../../composables/useCurrentProject';
import { formatClock, toMs } from '../../domain/format';
import Icon from '../Icon.vue';

const conn = useConnection();
const { project } = useCurrentProject();
const d = conn.display;
const cachedAt = computed(() => {
  const ms = toMs(conn.status.value?.cached_at);
  return ms === null ? null : formatClock(ms);
});
const relayUrl = computed(() => conn.status.value?.relay_url ?? '');
</script>

<template>
  <div role="status">
    <div v-if="d.mode === 'cloud_offline'" class="banner offline">
      <Icon name="cloud-off" />
      <div class="banner-txt">
        <b>Can’t reach ZeroAggro Cloud.</b>
        <template v-if="cachedAt"> Showing cached data from {{ cachedAt }}.</template>
        <template v-if="d.relayHost"> Your Local Relay is answering on this network.</template>
      </div>
      <div class="banner-acts">
        <button v-if="d.relayHost" type="button" class="btn primary" @click="conn.switchToRelay()"><Icon name="lan" />Switch to Local Relay ({{ d.relayHost }})</button>
        <button type="button" class="btn ghost" @click="conn.retryCloud()">Retry Cloud</button>
      </div>
    </div>
    <div v-else-if="d.mode === 'relay'" class="banner relay">
      <Icon name="lan" />
      <div class="banner-txt">
        <b>LAN Mode</b> · served by <span class="mono">zeroaggro-relay</span><template v-if="relayUrl"> at <span class="mono">{{ relayUrl }}</span></template>.
        <template v-if="project?.relay_url && project.node_count !== null"> <b>{{ project.node_count }} agents failed over</b> to the relay — data here is live.</template>
        <template v-else-if="project && cachedAt"> This project’s agents report to <b>Cloud</b>, not to your home relay — showing the last synced state from {{ cachedAt }}.</template>
      </div>
      <div class="banner-acts"><button type="button" class="btn" @click="conn.backToCloud()"><Icon name="cloud" />Back to Cloud</button></div>
    </div>
  </div>
</template>
