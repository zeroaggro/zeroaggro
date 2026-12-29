<script setup lang="ts">
/** An empty project's Dashboard: add a device, an app, or both. Gone once either exists. */
import { RouterLink } from 'vue-router';
import type { DeviceRole, Project } from '../../api/types';
import { useApiContext } from '../../composables/useApi';
import { SETUP_QUERY } from '../../router/views';
import Icon from '../Icon.vue';

defineProps<{ project: Project }>();
const emit = defineEmits<{ device: [role: DeviceRole] }>();
const { capabilities } = useApiContext();

const DEVICE = ['CPU, RAM, disks and folder sizes out of the box', 'Custom numbers from any local JSON endpoint on 127.0.0.1', 'One token, one config file, no inbound ports'];
const APP = ['No user IDs and no stored IP addresses', 'SDKs for C# and C, or plain HTTP', 'One public write-only key per app'];
</script>

<template>
  <section class="ws onboard" :class="{ one: !capabilities.analytics }" aria-label="Get started" data-testid="onboarding">
    <div class="card ob-c">
      <span class="empty-ic"><Icon name="server" /></span>
      <h2>Add a device</h2>
      <p>Servers, VPSs and home relays. A device sends a heartbeat and its metrics; when it stops, you hear about it.</p>
      <ul class="ob-l"><li v-for="t in DEVICE" :key="t"><Icon name="check" />{{ t }}</li></ul>
      <div class="ob-f">
        <button type="button" class="btn primary" data-testid="add-device" @click="emit('device', 'agent')"><Icon name="plus" />Add device</button>
        <button type="button" class="linkish" data-testid="add-relay" @click="emit('device', 'relay')">or add a Home Relay</button>
      </div>
    </div>
    <div v-if="capabilities.analytics" class="card ob-c">
      <span class="empty-ic"><Icon name="gamepad" /></span>
      <h2>Add an app</h2>
      <p>Anonymous usage stats for a game or tool: sessions, session length, levels and your own events.</p>
      <ul class="ob-l"><li v-for="t in APP" :key="t"><Icon name="check" />{{ t }}</li></ul>
      <div class="ob-f">
        <RouterLink class="btn primary" :to="{ name: 'apps', params: { projectId: project.id }, query: { [SETUP_QUERY]: 'app' } }" data-testid="onboard-app"><Icon name="plus" />Add app</RouterLink>
      </div>
    </div>
  </section>
</template>
