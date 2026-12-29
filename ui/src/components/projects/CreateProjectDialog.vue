<script setup lang="ts">
/**
 * The New project dialog (approved mockup docs/mockups/zeroaggro-projects.html, P1; cloud only).
 * It names the project, says what stays separate and how many projects the plan still allows. At
 * the limit it explains that instead and creates nothing. A refused create keeps the typed name.
 *
 * Modal: focus stays inside while it is open (composables/useModalFocus.ts). Esc, Cancel and the
 * scrim close it unless the request runs. App.vue renders it and returns focus to the trigger.
 */
import { computed, nextTick, onMounted, ref, useId, watch } from 'vue';
import { useApiContext } from '../../composables/useApi';
import { useCountdown } from '../../composables/useCountdown';
import { useModalFocus } from '../../composables/useModalFocus';
import { useProjectLifecycle } from '../../composables/useProjectLifecycle';
import { describeProjectError, ownedQuota, projectNameProblem, type ProjectFailure } from '../../domain/projects';
import { useAccount } from '../../queries';
import { invalidateQueries } from '../../queries/cache';
import FormAlert from '../account/FormAlert.vue';
import Icon from '../Icon.vue';

const emit = defineEmits<{ close: [] }>();

const { projects, now } = useApiContext();
const lifecycle = useProjectLifecycle();
const account = useAccount();
const titleId = useId();
const nameId = useId();
const helpId = useId();
const dialog = ref<HTMLElement | null>(null);

const name = ref('');
const busy = ref(false);
const nameError = ref<string | null>(null);
const failure = ref<ProjectFailure | null>(null);
const { seconds: waitSec, start: startWait } = useCountdown(now);

const quota = computed(() => ownedQuota(account.value.data));
/** The server decides; without its counts (still loading, older server) the form stays usable. */
const full = computed(() => !!quota.value?.full);
const blocked = computed(() => busy.value || full.value || waitSec.value > 0);
/** One pip per allowed project; a large plan shows the numbers only. */
const pips = computed(() => (quota.value && quota.value.max <= 10 ? quota.value.max : 0));

watch(name, () => {
  if (nameError.value) nameError.value = projectNameProblem(name.value);
  if (waitSec.value === 0) failure.value = null;
});

const focusName = () => dialog.value?.querySelector<HTMLElement>('input:not(:disabled)')?.focus();

async function submit() {
  if (blocked.value) return;
  nameError.value = projectNameProblem(name.value);
  if (nameError.value) return focusName();
  busy.value = true;
  failure.value = null;
  // The focused control is about to be disabled; keep focus inside the dialog meanwhile.
  dialog.value?.focus();
  let created: Awaited<ReturnType<typeof projects.create>> | null = null;
  try {
    created = await projects.create(name.value.trim());
  } catch (err) {
    const f = describeProjectError(err, 'create', now());
    if (f.field === 'name') nameError.value = f.text;
    else failure.value = f;
    startWait(f.retryAt);
    // The project may exist after all, or the account's counts were old: show what is true now.
    if (f.stale) invalidateQueries();
  } finally {
    if (created) await lifecycle.created(created);
    busy.value = false;
    if (!created) {
      await nextTick();
      focusName();
    }
  }
}

function close() {
  if (!busy.value) emit('close');
}

useModalFocus(dialog, close);
onMounted(() => {
  if (full.value) dialog.value?.focus();
  else focusName();
});
</script>

<template>
  <div class="scrim" data-testid="create-project-scrim" @mousedown.self="close">
    <div
      ref="dialog"
      class="modal calm"
      role="dialog"
      aria-modal="true"
      :aria-labelledby="titleId"
      :aria-busy="busy"
      tabindex="-1"
      data-testid="create-project-dialog"
    >
      <h2 :id="titleId"><Icon name="plus" />New project</h2>
      <form class="del-form" novalidate @submit.prevent="submit">
        <div v-if="quota && full" class="warn-note" role="status" data-testid="create-project-limit">
          <Icon name="warn" size="sm" />
          <span>
            <b>You own {{ quota.owned }} of {{ quota.max }} {{ quota.max === 1 ? 'project' : 'projects' }}{{ quota.plan ? ` on ${quota.plan}` : '' }}.</b>
            To create another one, delete a project you no longer use or move to a larger plan.
          </span>
        </div>
        <label class="login-field" :class="{ bad: !!nameError }" :for="nameId">
          <span>Project name</span>
          <input
            :id="nameId"
            v-model="name"
            type="text"
            placeholder="e.g. Starfall"
            autocomplete="off"
            spellcheck="false"
            :disabled="busy || full"
            :aria-invalid="nameError ? 'true' : undefined"
            :aria-describedby="helpId"
            data-testid="create-project-name"
          />
          <span v-if="nameError" :id="helpId" class="f-err" role="alert" data-testid="create-project-name-error"><Icon name="warn" size="sm" /><span>{{ nameError }}</span></span>
          <span v-else :id="helpId" class="f-help">You can rename it later in Team &amp; Settings.</span>
        </label>
        <div v-if="!full" class="iso" data-testid="create-project-isolation">
          <span>A project is strictly separate from your others. It gets its own:</span>
          <div class="export-what">
            <span><Icon name="server" />Devices: servers and relays</span>
            <span><Icon name="sources" />Sources and their issues</span>
            <span><Icon name="send" />Sinks and routing</span>
            <span><Icon name="users" />Team members</span>
            <span><Icon name="analytics" />Game analytics apps</span>
            <span><Icon name="key" />Ingest tokens</span>
          </div>
        </div>
        <div v-if="quota" class="own" data-testid="create-project-quota">
          <span v-if="pips" class="pips" :class="{ full }" aria-hidden="true"><i v-for="n in pips" :key="n" :class="{ on: n <= quota.owned }" /></span>
          <span v-if="full"><b>{{ quota.owned }} of {{ quota.max }}</b> owned projects used<template v-if="quota.plan"> on <b>{{ quota.plan }}</b></template>.</span>
          <span v-else>Using <b>{{ quota.owned }} of {{ quota.max }}</b> owned projects<template v-if="quota.plan"> on <b>{{ quota.plan }}</b></template>. Projects you only joined don’t count.</span>
        </div>
        <FormAlert v-if="failure && !full" :lead="failure.lead" :message="failure.text" :wait-seconds="waitSec" testid="create-project-error" />
        <div class="modal-acts">
          <button type="button" class="btn" :disabled="busy" data-testid="create-project-cancel" @click="close">{{ full ? 'Close' : 'Cancel' }}</button>
          <button type="submit" class="btn primary" :disabled="blocked" data-testid="create-project-submit">
            <template v-if="busy"><span class="spin" aria-hidden="true" />Creating…</template><template v-else><Icon name="plus" />Create project</template>
          </button>
        </div>
      </form>
    </div>
  </div>
</template>
