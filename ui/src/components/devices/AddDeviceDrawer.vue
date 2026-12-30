<script setup lang="ts">
/** "+ Add device": what it is (host agent or home relay) and its name. Creating it answers its token once. */
import { computed, nextTick, ref, useId } from 'vue';
import type { AgentWithToken, DeviceRole, Project } from '../../api/types';
import { useApiContext } from '../../composables/useApi';
import { changeOutcomeUnknown } from '../../api/errors';
import { describeDeviceError, deviceNameProblem } from '../../domain/devices';
import { MAX_NAME } from '../../domain/names';
import { invalidateQueries } from '../../queries/cache';
import StarterCardOption from '../board/StarterCardOption.vue';
import type { IconName } from '../icons';
import Icon from '../Icon.vue';
import SideDrawer from '../SideDrawer.vue';

const props = defineProps<{ project: Project; role: DeviceRole; /** "3 of 5 devices on Free", when known. */ planLine: string | null }>();
const emit = defineEmits<{ close: []; created: [res: AgentWithToken] }>();

const KINDS: readonly { id: DeviceRole; icon: IconName; title: string; text: string }[] = [
  { id: 'agent', icon: 'server', title: 'Server / Host Agent', text: 'A server or VPS runs zeroaggro-agent and reports CPU, RAM, disks, folders and local JSON.' },
  { id: 'relay', icon: 'lan', title: 'Home Relay', text: 'A relay on your LAN sends its heartbeat and collector counts. IMAP and Home Assistant stay local.' },
];

const { agents } = useApiContext();
const nameId = useId();
const errorId = useId();
const hintId = useId();
const kind = ref<DeviceRole>(props.role);
const starter = ref<InstanceType<typeof StarterCardOption> | null>(null);
const name = ref('');
/** What is wrong with the name; `failure` is a refused or failed request. */
const problem = ref<string | null>(null);
const failure = ref<string | null>(null);
const busy = ref(false);
const sub = computed(() => [props.project.name, props.planLine].filter(Boolean).join(' · '));

const radios = ref<HTMLElement | null>(null);
/** Arrow keys move the choice, as in any radio group. */
function step(dir: 1 | -1) {
  const i = KINDS.findIndex((k) => k.id === kind.value);
  kind.value = KINDS[(i + dir + KINDS.length) % KINDS.length]!.id;
  void nextTick(() => radios.value?.querySelector<HTMLElement>('[aria-checked="true"]')?.focus());
}

async function submit() {
  if (busy.value) return;
  failure.value = null;
  problem.value = deviceNameProblem(name.value);
  if (problem.value) {
    document.getElementById(nameId)?.focus();
    return;
  }
  busy.value = true;
  try {
    const res = await agents.createAgent(props.project.id, { name: name.value.trim(), kind: kind.value, ...starter.value?.input() });
    emit('created', res);
    invalidateQueries();
  } catch (err) {
    failure.value = describeDeviceError(err, 'create');
    if (changeOutcomeUnknown(err)) invalidateQueries();
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <SideDrawer icon="server" title="Add device" :sub="sub" :busy="busy" data-testid="add-device-drawer" @close="emit('close')">
    <form :id="`${nameId}-form`" class="contents" novalidate @submit.prevent="submit">
      <div class="step">
        <div class="step-h"><i>1</i>What are you adding?</div>
        <div ref="radios" class="kinds-r" role="radiogroup" aria-label="Device kind" @keydown.down.prevent="step(1)" @keydown.right.prevent="step(1)" @keydown.up.prevent="step(-1)" @keydown.left.prevent="step(-1)">
          <button
            v-for="k in KINDS"
            :key="k.id"
            type="button"
            class="kind"
            role="radio"
            :aria-checked="kind === k.id"
            :tabindex="kind === k.id ? 0 : -1"
            :disabled="busy"
            :data-testid="`kind-${k.id}`"
            @click="kind = k.id"
          >
            <span class="kind-ic"><Icon :name="k.icon" /></span><b>{{ k.title }}</b><span class="d">{{ k.text }}</span><i class="rd" />
          </button>
        </div>
      </div>
      <div class="step">
        <div class="step-h"><i>2</i>Name</div>
        <div class="fl">
          <label :for="nameId">Device name</label>
          <input
            :id="nameId"
            v-model="name"
            class="in mono"
            :class="{ err: problem }"
            :maxlength="MAX_NAME"
            autocomplete="off"
            autocapitalize="none"
            spellcheck="false"
            :placeholder="kind === 'relay' ? 'home-relay-01' : 'vps-prod-01'"
            :disabled="busy"
            :aria-invalid="problem ? true : undefined"
            :aria-describedby="problem ? errorId : hintId"
            data-autofocus
            data-testid="device-name"
          />
          <p v-if="problem" :id="errorId" class="ferr" role="alert" data-testid="device-name-error"><Icon name="warn" size="sm" />{{ problem }}</p>
          <p :id="hintId" class="hint">Usually the hostname; the {{ kind === 'relay' ? 'relay' : 'agent' }} reports under this name.</p>
        </div>
      </div>
      <StarterCardOption ref="starter" :kind="kind" :busy="busy" />
      <p v-if="failure" class="ferr" role="alert" data-testid="add-device-error"><Icon name="crit" size="sm" />{{ failure }}</p>
      <div class="note">
        <Icon name="key" />
        <span><b>Next: a one-time token.</b> After you create the device you get its ingest token and a ready
          <template v-if="kind === 'relay'"><span class="mono">relay.json</span> block</template><span v-else class="mono">agent.yaml</span> to copy.</span>
      </div>
    </form>
    <template #footer>
      <span class="hint">A relay counts as one device.</span>
      <button type="button" class="btn" :disabled="busy" @click="emit('close')">Cancel</button>
      <button type="submit" :form="`${nameId}-form`" class="btn primary" :disabled="busy" data-testid="create-device"><span v-if="busy" class="spin" aria-hidden="true" />Create device</button>
    </template>
  </SideDrawer>
</template>
