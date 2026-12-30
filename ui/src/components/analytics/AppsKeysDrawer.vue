<script setup lang="ts">
/**
 * Apps & Keys (approved mockup docs/mockups/zeroaggro-analytics.html, the drawer): one card per
 * app with its key (in full only right after create or rotate, until the drawer closes; masked
 * afterwards: the cloud keeps a hash), the accept switch, the integration snippet, rename and delete; and the create form.
 * After create or rotate the snippet opens by itself with the new key. Viewers read everything and
 * change nothing.
 *
 * Create, rename and the switch run here. Rotate and delete are confirmed by the parent, whose
 * dialog sits above this drawer (`paused`).
 */
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue';
import type { AnalyticsApp, AnalyticsAppWithKey } from '../../api/analyticsWire';
import { useApiContext } from '../../composables/useApi';
import { useModalFocus } from '../../composables/useModalFocus';
import { appInitials, appNameProblem, changeOutcomeUnknown, describeAppError, formatCount, MASKED_KEY } from '../../domain/analytics';
import { MAX_NAME } from '../../domain/names';
import { formatDate, toMs } from '../../domain/format';
import type { SnippetLang } from '../../domain/analyticsSnippet';
import { analyticsPlanLine } from '../../domain/projects';
import { useProjectDetails } from '../../queries';
import { invalidateQueries } from '../../queries/cache';
import StarterCardOption from '../board/StarterCardOption.vue';
import Icon from '../Icon.vue';
import OneTimeKey from './OneTimeKey.vue';
import IntegrationSnippet from './IntegrationSnippet.vue';

const props = defineProps<{
  projectId: string;
  projectName: string;
  apps: readonly AnalyticsApp[];
  currentId: string | null;
  canEdit: boolean;
  /** Keys shown once, by app ID (after create or rotate, until the view goes). */
  fresh: Readonly<Record<string, string>>;
  /** The plan's daily event quota per app, when an overview told it. */
  quota: number | null;
  /** Open the create form right away. */
  create: boolean;
  /** A dialog above the drawer holds focus. */
  paused: boolean;
}>();
const emit = defineEmits<{
  close: [];
  created: [res: AnalyticsAppWithKey];
  rotate: [app: AnalyticsApp];
  delete: [app: AnalyticsApp];
  toast: [msg: string];
}>();

const { analytics } = useApiContext();
const titleId = useId();
const nameId = useId();
const panel = ref<HTMLElement | null>(null);
const busy = ref<string | null>(null);
const cardError = ref<{ id: string; text: string } | null>(null);
const snipFor = ref<string | null>(null);
const lang = ref<SnippetLang>('csharp');
// A key just created or rotated: its app's snippet opens with the key filled in.
watch(
  () => props.fresh,
  async (keys, before) => {
    const id = Object.keys(keys).find((k) => keys[k] !== before[k]);
    if (!id) return;
    snipFor.value = id;
    await nextTick();
    panel.value?.querySelector(`[data-testid="app-card-${CSS.escape(id)}"]`)?.scrollIntoView?.({ block: 'nearest' });
  },
);

/* ── What the plan allows ── */
const details = useProjectDetails(() => props.projectId);
const planLine = computed(() => (details.value.data ? analyticsPlanLine(props.apps.length, details.value.data.limits) : null));

/* ── Create ── */
const creating = ref(props.create && props.canEdit);
const starter = ref<InstanceType<typeof StarterCardOption> | null>(null);
const newName = ref('');
const createError = ref<string | null>(null);
function openCreate() {
  creating.value = true;
  newName.value = '';
  createError.value = null;
  void nextTick(() => document.getElementById(nameId)?.focus());
}
async function submitCreate() {
  const problem = appNameProblem(newName.value);
  if (problem) {
    createError.value = problem;
    return;
  }
  busy.value = 'create';
  createError.value = null;
  try {
    const res = await analytics.createApp(props.projectId, { name: newName.value.trim(), ...starter.value?.input() });
    creating.value = false;
    emit('created', res);
    invalidateQueries();
  } catch (err) {
    createError.value = describeAppError(err, 'create');
    if (changeOutcomeUnknown(err)) invalidateQueries();
  } finally {
    busy.value = null;
  }
}

/* ── Rename ── */
const renaming = ref<string | null>(null);
const renameValue = ref('');
const renameError = ref<string | null>(null);
function startRename(a: AnalyticsApp) {
  renaming.value = a.id;
  renameValue.value = a.name;
  renameError.value = null;
  void nextTick(() => panel.value?.querySelector<HTMLInputElement>('[data-testid="rename-input"]')?.select());
}
async function submitRename(a: AnalyticsApp) {
  const name = renameValue.value.trim();
  if (name === a.name) {
    renaming.value = null;
    return;
  }
  const problem = appNameProblem(name);
  if (problem) {
    renameError.value = problem;
    return;
  }
  busy.value = `rename:${a.id}`;
  try {
    await analytics.updateApp(props.projectId, a.id, { name });
    renaming.value = null;
    emit('toast', `Renamed to ${name}`);
    invalidateQueries();
  } catch (err) {
    renameError.value = describeAppError(err, 'rename');
    if (changeOutcomeUnknown(err)) invalidateQueries();
  } finally {
    busy.value = null;
  }
}

/* ── Accept switch ── */
async function toggle(a: AnalyticsApp) {
  if (!props.canEdit || busy.value) return;
  busy.value = `toggle:${a.id}`;
  cardError.value = null;
  try {
    await analytics.updateApp(props.projectId, a.id, { disabled: !a.disabled });
    emit('toast', a.disabled ? `${a.name} accepts events again` : `${a.name} is disabled`);
    invalidateQueries();
  } catch (err) {
    cardError.value = { id: a.id, text: describeAppError(err, 'toggle') };
    if (changeOutcomeUnknown(err)) invalidateQueries();
  } finally {
    busy.value = null;
  }
}

function when(iso: string): string {
  const ms = toMs(iso);
  return ms === null ? '–' : formatDate(ms);
}

const sub = computed(() => `${props.projectName} · ${props.apps.length ? `${props.apps.length} app${props.apps.length === 1 ? '' : 's'}` : 'no apps yet'}`);

/* ── Drawer chrome ── */
function close() {
  if (!busy.value) emit('close');
}
useModalFocus(panel, close, () => !props.paused);
let lastFocus: HTMLElement | null = null;
onMounted(() => {
  lastFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
  document.body.style.overflow = 'hidden';
  if (creating.value) document.getElementById(nameId)?.focus();
  else panel.value?.querySelector<HTMLElement>('[data-testid="drawer-close"]')?.focus();
});
onBeforeUnmount(() => {
  document.body.style.overflow = '';
  lastFocus?.focus();
});
</script>

<template>
  <div class="dr-scrim" @click="close" />
  <aside ref="panel" class="drawer" role="dialog" aria-modal="true" :aria-labelledby="titleId" tabindex="-1" data-testid="keys-drawer">
    <div class="dr-h">
      <span class="s-ic"><Icon name="key" /></span>
      <div class="dr-t"><b :id="titleId">Apps &amp; Keys</b><span>{{ sub }}</span></div>
      <button type="button" class="icon-btn" title="Close (Esc)" aria-label="Close" data-testid="drawer-close" @click="close"><Icon name="x" /></button>
    </div>

    <div class="dr-b">
      <div v-if="!canEdit" class="note" data-testid="keys-read-only">
        <Icon name="eye" />
        <div>
          You’re a <b>viewer</b> in {{ projectName }}. You can read every chart and copy the integration snippet. Owners and editors create apps, rotate keys,
          and disable or delete apps.
        </div>
      </div>

      <form v-if="creating" class="newapp" novalidate data-testid="create-form" @submit.prevent="submitCreate">
        <div class="fl">
          <label :for="nameId">App name</label>
          <input
            :id="nameId"
            v-model="newName"
            class="in"
            :class="{ err: createError }"
            placeholder="e.g. Starfall (Steam demo)"
            :maxlength="MAX_NAME"
            autocomplete="off"
            :disabled="busy === 'create'"
            data-testid="create-name"
          />
          <span v-if="createError" class="ferr" role="alert" data-testid="create-error"><Icon name="crit" size="sm" />{{ createError }}</span>
          <span v-else class="hint">Shown in the app switcher. Use one app per game or build flavour, so a demo build doesn’t mix into the full game’s numbers.</span>
        </div>
        <StarterCardOption ref="starter" kind="app" :busy="busy !== null" />
        <div class="appc-acts">
          <button type="submit" class="btn primary" :disabled="busy === 'create'" data-testid="create-submit">
            <span v-if="busy === 'create'" class="spin" aria-hidden="true" /><Icon v-else name="plus" />Create app
          </button>
          <button type="button" class="btn ghost" :disabled="busy === 'create'" @click="creating = false">Cancel</button>
        </div>
      </form>

      <div v-for="a in apps" :key="a.id" class="appc" :class="{ cur: a.id === currentId }" :data-testid="`app-card-${a.id}`">
        <div class="appc-h">
          <span class="app-av lg">{{ appInitials(a.name) }}</span>
          <form v-if="renaming === a.id" class="appc-t" novalidate @submit.prevent="submitRename(a)">
            <input
              v-model="renameValue"
              class="in"
              :class="{ err: renameError }"
              :maxlength="MAX_NAME"
              aria-label="App name"
              autocomplete="off"
              :disabled="busy === `rename:${a.id}`"
              data-testid="rename-input"
              @keydown.esc.stop.prevent="renaming = null"
            />
            <span v-if="renameError" class="ferr" role="alert" data-testid="rename-error"><Icon name="crit" size="sm" />{{ renameError }}</span>
            <div class="appc-acts" style="margin-top: 6px">
              <button type="submit" class="btn sm primary" :disabled="busy === `rename:${a.id}`" data-testid="rename-save">Save</button>
              <button type="button" class="btn sm ghost" @click="renaming = null">Cancel</button>
            </div>
          </form>
          <div v-else class="appc-t">
            <b>{{ a.name }}</b><span>Created {{ when(a.created_at) }}<template v-if="a.rotated_at"> · key rotated {{ when(a.rotated_at) }}</template></span>
          </div>
          <button
            v-if="canEdit && renaming !== a.id"
            type="button"
            class="icon-btn"
            :title="`Rename ${a.name}`"
            :aria-label="`Rename ${a.name}`"
            :data-testid="`rename-${a.id}`"
            @click="startRename(a)"
          >
            <Icon name="edit" />
          </button>
          <span class="badge" :class="{ on: !a.disabled }">
            <template v-if="a.disabled"><Icon name="x" />Disabled</template><template v-else><Icon name="check" />Enabled</template>
          </span>
        </div>

        <template v-if="fresh[a.id]">
          <OneTimeKey :value="fresh[a.id]!" />
          <p class="hint">
            <b>Copy the key now.</b> ZeroAggro keeps only a hash of it and can’t show it again. It is public and write-only, so it is safe to ship inside your
            game.
          </p>
        </template>
        <template v-else>
          <div class="sec">
            <span class="sec-v"><Icon name="key" /><span class="mono" data-testid="masked-key">{{ MASKED_KEY }}</span></span>
            <button v-if="canEdit" type="button" class="btn sm" :data-testid="`rotate-${a.id}`" @click="emit('rotate', a)"><Icon name="rotate" size="sm" />Rotate key</button>
          </div>
          <p class="hint">Public write-only key: it can send events to this app and nothing else. It can’t read data, agents or sinks.</p>
        </template>

        <div class="appc-acts">
          <button
            type="button"
            class="tsw"
            role="switch"
            :aria-checked="!a.disabled"
            :aria-disabled="!canEdit || undefined"
            :title="canEdit ? undefined : 'Viewers can’t change apps'"
            :data-testid="`toggle-${a.id}`"
            @click="toggle(a)"
          >
            <span v-if="busy === `toggle:${a.id}`" class="spin" aria-hidden="true" /><span v-else class="sw" />{{ a.disabled ? 'Disabled' : 'Accepting events' }}
          </button>
          <span class="spacer" />
          <button
            type="button"
            class="btn sm"
            :class="{ ghost: snipFor !== a.id }"
            :aria-expanded="snipFor === a.id"
            :data-testid="`snippet-${a.id}`"
            @click="snipFor = snipFor === a.id ? null : a.id"
          >
            <Icon name="code" size="sm" />Integration
          </button>
          <button v-if="canEdit" type="button" class="btn sm ghost danger" :data-testid="`delete-${a.id}`" @click="emit('delete', a)"><Icon name="trash" size="sm" />Delete</button>
        </div>
        <p v-if="cardError?.id === a.id" class="ferr" role="alert"><Icon name="crit" size="sm" />{{ cardError.text }}</p>
        <IntegrationSnippet v-if="snipFor === a.id" v-model:lang="lang" :fresh-key="fresh[a.id] ?? null" />
      </div>

      <div v-if="!apps.length && !creating" class="note">
        <Icon name="info" />
        <div><b>No apps yet.</b> {{ canEdit ? 'Create one to get a public write-only key.' : 'Ask an owner or editor to create one.' }}</div>
      </div>
    </div>

    <div class="dr-f">
      <div class="dr-f-row">
        <span v-if="planLine" class="hint" title="Analytics apps in this project · events per app and UTC day · how long single events are kept" data-testid="drawer-plan">{{ planLine }}</span>
        <span v-else class="hint" data-testid="drawer-plan"
          >Daily quota: <b>{{ quota === null ? 'per plan' : `${formatCount(quota)} events` }}</b> per app · resets 00:00 UTC</span
        >
        <span class="spacer" />
        <button v-if="canEdit && !creating" type="button" class="btn primary" data-testid="create-open" @click="openCreate"><Icon name="plus" />Create app</button>
      </div>
    </div>
  </aside>
</template>
