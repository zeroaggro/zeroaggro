<script setup lang="ts">
/**
 * The one time a device's ingest token is shown: right after a create, with the ready config and the
 * install commands, or after a rotation, with what to replace and how to restart. While it is open it asks every 5 s whether the device has
 * reported and turns to "Connected". The token lives in this component's props only.
 */
import { computed, onMounted, ref } from 'vue';
import type { DeviceRole } from '../../api/types';
import { FIRST_EVENT_POLL_MS, usePolling } from '../../composables/live';
import { useApiContext } from '../../composables/useApi';
import { SETUP_DOCS, setupTabs, type SetupTab } from '../../domain/deviceSetup';
import { DEVICE_ROLE, MISSED_HEARTBEATS } from '../../domain/devices';
import { toMs } from '../../domain/format';
import { invalidateQueries } from '../../queries/cache';
import CopyButton from '../analytics/CopyButton.vue';
import Icon from '../Icon.vue';
import SideDrawer from '../SideDrawer.vue';

const props = defineProps<{ projectId: string; deviceId: string; name: string; role: DeviceRole; token: string; /** An existing device's new token. */ rotated: boolean }>();
const emit = defineEmits<{ close: []; open: [deviceId: string] }>();

const { client, demo } = useApiContext();
const tabs = computed(() => setupTabs(props));
const tab = ref<SetupTab['id']>('config');
const shown = computed(() => tabs.value.find((t) => t.id === tab.value) ?? tabs.value[0]!);
const tokenEl = ref<HTMLElement | null>(null);
const codeEl = ref<HTMLElement | null>(null);

const connected = ref(false);
/**
 * After a rotation: the last heartbeat the old token could still send, read once the old token was
 * dead. Only a later one proves that the new token works. undefined: not read yet.
 */
let baseline: number | null | undefined = props.rotated ? undefined : null;
async function check() {
  if (connected.value) return;
  const node = (await client.listNodes(props.projectId)).find((n) => n.id === props.deviceId);
  const seen = toMs(node?.last_seen_at);
  if (baseline === undefined) {
    baseline = seen;
    return;
  }
  if (seen === null || (baseline !== null && seen <= baseline)) return;
  connected.value = true;
  invalidateQueries();
}
const { checkNow } = usePolling(check, FIRST_EVENT_POLL_MS);
onMounted(() => {
  if (props.rotated) void checkNow();
});
function simulate() {
  demo?.simulateHeartbeat(props.projectId, props.deviceId);
  void checkNow();
}
</script>

<template>
  <SideDrawer
    icon="key"
    :title="rotated ? 'Token rotated' : `${name} created`"
    :sub="`${rotated ? `${name} · ` : ''}${DEVICE_ROLE[role].label} · token shown once`"
    keep
    data-testid="token-drawer"
    @close="emit('close')"
  >
    <div class="iwarn">
      <Icon name="warn" />
      <span><b>Shown once.</b> Copy the token now. ZeroAggro stores only a hash, so it cannot be shown again; if it gets lost, rotate it from the device page.</span>
    </div>
    <div class="fl">
      <span class="lab">{{ role === 'relay' ? 'Relay' : 'Ingest' }} token for <span class="mono">{{ name }}</span></span>
      <div class="tkn"><code ref="tokenEl" data-testid="device-token">{{ token }}</code><CopyButton :text="token" :select="tokenEl" data-autofocus data-testid="copy-token" /></div>
    </div>
    <div class="fl">
      <span class="lab">{{ rotated ? 'Replace the token and restart' : role === 'relay' ? 'Config for the relay' : 'Config and first-time install' }}</span>
      <div class="cfg">
        <div class="cfg-h">
          <div role="tablist" aria-label="Setup" class="flex">
            <button v-for="t in tabs" :key="t.id" type="button" class="ctab" :class="{ on: t.id === shown.id }" role="tab" :aria-selected="t.id === shown.id" :data-testid="`setup-${t.id}`" @click="tab = t.id">{{ t.label }}</button>
          </div>
          <CopyButton :key="shown.id" class="ghost" :text="shown.code" :select="codeEl" data-testid="copy-setup" />
        </div>
        <pre tabindex="0" :aria-label="shown.label"><code ref="codeEl" data-testid="setup-code">{{ shown.code }}</code></pre>
      </div>
      <p class="hint">
        <template v-if="rotated && role === 'relay' && shown.id === 'config'">The new content of the file that <span class="mono">cloud.token_file</span> names. <span class="mono">relay.json</span> itself stays as it is.</template>
        <template v-else-if="rotated && shown.id === 'config'">Replace only this line in the device’s <span class="mono">agent.yaml</span> and keep the rest. If ZeroAggro Cloud is its fallback, change <span class="mono">fallback_token</span> instead.</template>
        <template v-else-if="role === 'relay' && shown.id === 'config'">Add this block to <span class="mono">relay.json</span>. The token itself goes into the file named by <span class="mono">token_file</span>; an inline token is refused.</template>
        <template v-else-if="role === 'relay'">The relay log shows <span class="mono">cloud_heartbeat=true</span> once it reports.</template>
        <template v-else-if="shown.id === 'config'">Save this as <span class="mono">agent.yaml</span> on the device, then run the commands of the Linux or Windows tab. Add <span class="mono">folders:</span> and <span class="mono">local_json:</span> later.</template>
        <template v-else>The agent sends to <span class="mono">in.zeroaggro.com</span> over HTTPS only; no inbound port is opened.</template>
        <template v-if="!rotated"> {{ role === 'relay' ? 'No relay yet?' : 'Every step and setting:' }} <a class="linkish" :href="SETUP_DOCS[role]" target="_blank" rel="noopener noreferrer" data-testid="setup-guide">Setup guide</a>.</template>
      </p>
    </div>
    <div class="hbw" :class="{ ok: connected }" role="status" data-testid="heartbeat-wait">
      <template v-if="connected">
        <span class="badge on"><Icon name="check" />Connected</span>
        <div><b>{{ rotated ? 'New heartbeat received.' : 'First heartbeat received.' }}</b> {{ name }} is reporting.</div>
        <button v-if="!rotated" type="button" class="linkish" data-testid="open-device" @click="emit('open', deviceId)">Open device</button>
      </template>
      <template v-else-if="rotated">
        <i class="listen" />
        <div><b>The old token no longer works.</b> {{ name }} reports again once it has the new token and was restarted.</div>
      </template>
      <template v-else>
        <i class="listen" />
        <div><b>Waiting for first heartbeat…</b> This panel can stay open or be closed; the device appears in the list either way.</div>
        <button v-if="demo" type="button" class="linkish" data-testid="simulate-heartbeat" @click="simulate">Simulate it (demo)</button>
      </template>
    </div>
    <template #footer>
      <span class="hint">{{ rotated ? 'Only the token changes; every other setting stays.' : role === 'relay' ? `A relay pages after ${MISSED_HEARTBEATS} missed heartbeats.` : 'This config sends a heartbeat every 30 s.' }}</span>
      <button type="button" class="btn primary" data-testid="token-done" @click="emit('close')">Done</button>
    </template>
  </SideDrawer>
</template>
