<script setup lang="ts">
/** The project's devices and their ingest tokens on Team & Settings: add, rotate and delete. */
import { ref } from 'vue';
import type { Project } from '../../api/types';
import { useApiContext } from '../../composables/useApi';
import { useDeviceAccess } from '../../composables/useDeviceAccess';
import { DEVICE_ROLE } from '../../domain/devices';
import { useNodes } from '../../queries';
import DeviceManager from '../devices/DeviceManager.vue';
import Icon from '../Icon.vue';

const props = defineProps<{ project: Project }>();
const { capabilities } = useApiContext();
const { canManage } = useDeviceAccess();
const nodes = useNodes(() => props.project.id);
const manager = ref<InstanceType<typeof DeviceManager> | null>(null);
</script>

<template>
  <section class="card" data-testid="agent-tokens">
    <div class="card-h">
      <Icon name="key" /><h3>Agent ingest tokens</h3>
      <button v-if="canManage" type="button" class="btn sm ml-auto" data-testid="add-device" @click="manager?.add()"><Icon name="plus" size="sm" />Add device</button>
    </div>
    <div class="card-b ws">
      <p v-if="capabilities.account && nodes.data?.length === 0" data-testid="no-tokens">No devices yet. A token is created with each device.</p>
      <ul v-else class="rows">
        <li v-for="n in nodes.data ?? []" :key="n.id" :data-testid="`token-${n.id}`">
          <div class="row-top"><b class="mono">{{ n.name }}</b><span v-if="n.token_hint" class="r mono">za_ag_••••{{ n.token_hint }}</span></div>
          <div class="row-sub">{{ DEVICE_ROLE[n.role].label }} · can only write to {{ project.name }}</div>
          <div v-if="canManage" class="tok-acts">
            <button type="button" class="btn sm" :aria-label="`Rotate the token of ${n.name}`" :data-testid="`rotate-${n.id}`" @click="manager?.rotate(n)"><Icon name="rotate" size="sm" />Rotate token</button>
            <button type="button" class="btn sm ghost danger" :aria-label="`Delete ${n.name}`" :data-testid="`delete-${n.id}`" @click="manager?.remove(n)"><Icon name="trash" size="sm" />Delete device</button>
          </div>
        </li>
      </ul>
      <p class="mt-3">Ingest tokens are scoped to a single project. A token from this project can never touch another one.</p>
    </div>
    <DeviceManager ref="manager" :project="project" />
  </section>
</template>
