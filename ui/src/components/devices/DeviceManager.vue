<script setup lang="ts">
/**
 * Adding, rotating and deleting a project's devices, with every drawer and dialog that takes. A
 * screen mounts one and calls `add`, `rotate` or `remove`; it needs no state of its own. The token
 * of a create or a rotation stays in this component until its drawer closes, and nowhere else.
 */
import { nextTick, ref } from 'vue';
import { useRouter } from 'vue-router';
import { changeOutcomeUnknown } from '../../api/errors';
import type { AgentWithToken, DeviceRole, Node, Project } from '../../api/types';
import { useApiContext } from '../../composables/useApi';
import { describeDeviceError } from '../../domain/devices';
import { useDevicePlan } from '../../composables/useDevicePlan';
import { dropNode } from '../../queries';
import { invalidateQueries } from '../../queries/cache';
import { DEVICE_ROUTE } from '../../router/views';
import { useAppState } from '../../state/appState';
import AddDeviceDrawer from './AddDeviceDrawer.vue';
import DeviceConfirmDialog from './DeviceConfirmDialog.vue';
import DeviceTokenDrawer from './DeviceTokenDrawer.vue';

type Device = Pick<Node, 'id' | 'name' | 'role'>;

const props = defineProps<{ project: Project }>();
const emit = defineEmits<{ deleted: [deviceId: string] }>();

const { agents } = useApiContext();
const router = useRouter();
const { actions } = useAppState();
const { planLine } = useDevicePlan(() => props.project.id);

const adding = ref<DeviceRole | null>(null);
const secret = ref<{ device: Device; token: string; rotated: boolean } | null>(null);
const confirm = ref<{ kind: 'rotate' | 'delete'; device: Device } | null>(null);
const busy = ref(false);
const error = ref<string | null>(null);

function ask(kind: 'rotate' | 'delete', device: Device) {
  error.value = null;
  confirm.value = { kind, device };
}
function created({ agent, token }: AgentWithToken) {
  adding.value = null;
  secret.value = { device: { id: agent.id, name: agent.name, role: agent.kind }, token, rotated: false };
}
/** The button that opened a drawer may be gone by now (an empty state after the first device). */
async function refocus() {
  await nextTick();
  if (document.activeElement === document.body) document.querySelector<HTMLElement>('[data-testid="add-device"]')?.focus();
}
function closeSecret() {
  secret.value = null;
  void refocus();
}
function open(deviceId: string) {
  secret.value = null;
  void router.push({ name: DEVICE_ROUTE, params: { projectId: props.project.id, deviceId } });
}

async function run() {
  const c = confirm.value;
  if (!c || busy.value) return;
  busy.value = true;
  error.value = null;
  try {
    if (c.kind === 'rotate') {
      const token = await agents.rotateAgentToken(props.project.id, c.device.id);
      confirm.value = null;
      secret.value = { device: c.device, token, rotated: true };
      invalidateQueries();
    } else {
      await agents.deleteAgent(props.project.id, c.device.id);
      confirm.value = null;
      actions.showToast({ before: '', name: c.device.name, after: ' was deleted.' });
      emit('deleted', c.device.id);
      dropNode(props.project.id, c.device.id);
      void refocus();
    }
  } catch (err) {
    error.value = describeDeviceError(err, c.kind);
    if (changeOutcomeUnknown(err)) invalidateQueries();
  } finally {
    busy.value = false;
  }
}

defineExpose({
  add: (role: DeviceRole = 'agent') => (adding.value = role),
  rotate: (device: Device) => ask('rotate', device),
  remove: (device: Device) => ask('delete', device),
});
</script>

<template>
  <AddDeviceDrawer v-if="adding" :project="project" :role="adding" :plan-line="planLine" @close="adding = null" @created="created" />
  <DeviceTokenDrawer
    v-if="secret"
    :key="secret.token"
    :project-id="project.id"
    :device-id="secret.device.id"
    :name="secret.device.name"
    :role="secret.device.role"
    :token="secret.token"
    :rotated="secret.rotated"
    @close="closeSecret"
    @open="open"
  />
  <DeviceConfirmDialog v-if="confirm" :kind="confirm.kind" :name="confirm.device.name" :busy="busy" :error="error" @cancel="confirm = null" @confirm="run" />
</template>
