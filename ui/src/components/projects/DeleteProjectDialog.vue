<script setup lang="ts">
/**
 * The "Delete <project>?" dialog (approved mockup docs/mockups/zeroaggro-projects.html, P3; owners,
 * cloud only). It reads what would go when it opens (never cached) and deletes once the project's
 * name is typed out. A project with other members also needs the box ticked (delete_shared).
 *
 * Right before the DELETE it reads the members again: if they changed since the user agreed,
 * nothing is sent and the user decides again. A 409 or a renamed project does the same.
 *
 * Modal: focus stays inside while it is open (composables/useModalFocus.ts). Esc and Cancel close
 * it unless a request runs; the parent returns focus to its trigger.
 */
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue';
import type { ProjectDeletionPreview } from '../../api/types';
import { describeApiError } from '../../api/errors';
import { useApiContext } from '../../composables/useApi';
import { useCountdown } from '../../composables/useCountdown';
import { useModalFocus } from '../../composables/useModalFocus';
import { useProjectLifecycle } from '../../composables/useProjectLifecycle';
import { confirmNameMatches, deletionRows, describeProjectError, everyMember, sameMembers, type ProjectFailure } from '../../domain/projects';
import { invalidateQueries } from '../../queries/cache';
import FormAlert from '../account/FormAlert.vue';
import Icon from '../Icon.vue';

const props = defineProps<{ projectId: string; projectName: string }>();
const emit = defineEmits<{ close: [] }>();

const { projects, now } = useApiContext();
const lifecycle = useProjectLifecycle();
const titleId = useId();
const nameId = useId();
const dialog = ref<HTMLElement | null>(null);

type Phase = 'loading' | 'error' | 'blocked' | 'ready';
const phase = ref<Phase>('loading');
const loadError = ref<unknown>(null);
/** Why the project can't be deleted from here: unconfirmed email, no longer an owner, gone. */
const blockedText = ref('');
const preview = ref<ProjectDeletionPreview | null>(null);
/** The members who would lose the project: the preview's, replaced by a 409's. */
const others = ref<readonly string[]>([]);
const alsoShared = ref(false);
const typed = ref('');
const busy = ref(false);
const failure = ref<ProjectFailure | null>(null);
/** Why the dialog changed under the user (new members, a new name); an alert above the form. */
const notice = ref<string | null>(null);
const { seconds: waitSec, start: startWait } = useCountdown(now);

const name = computed(() => preview.value?.project.name ?? props.projectName);
const rows = computed(() => (preview.value ? deletionRows(preview.value) : []));
const shared = computed(() => others.value.length > 0);
const canDelete = computed(
  () => phase.value === 'ready' && !busy.value && waitSec.value === 0 && confirmNameMatches(typed.value, name.value) && (!shared.value || alsoShared.value),
);
const nameError = computed(() => (failure.value?.field === 'confirm_name' ? failure.value.text : null));

watch(typed, () => {
  if (nameError.value) failure.value = null;
});

function apply(p: ProjectDeletionPreview) {
  preview.value = p;
  others.value = p.other_members;
  alsoShared.value = false;
}

/** Set once the dialog leaves the page (navigation, Back): a submit under way stops before DELETE. */
let gone = false;

async function load() {
  phase.value = 'loading';
  loadError.value = null;
  notice.value = null;
  try {
    apply(await projects.deletionPreview(props.projectId));
    phase.value = 'ready';
  } catch (err) {
    const f = describeProjectError(err, 'preview', now());
    loadError.value = err;
    blockedText.value = f.text;
    phase.value = f.kind === 'other' ? 'error' : 'blocked';
    if (f.stale) invalidateQueries();
  }
  await nextTick();
  if (!gone) focusFirst();
}

/** The current preview after a refusal, or null when even that can't be read. */
async function reload(): Promise<boolean> {
  try {
    apply(await projects.deletionPreview(props.projectId));
    return true;
  } catch {
    return false;
  }
}

const MEMBERS_CHANGED = 'The project’s members changed while this was open. Check who would lose it.';

async function submit() {
  if (!canDelete.value) return;
  busy.value = true;
  failure.value = null;
  notice.value = null;
  // The focused control is about to be disabled; keep focus inside the dialog meanwhile.
  dialog.value?.focus();
  let focusAfter: 'shared' | 'name' | 'dialog' | null = 'dialog';
  /** Whether the DELETE went out: before it, a failure can't have deleted anything. */
  let sent = false;
  let completed = false;
  const targetName = name.value;
  try {
    const deleteShared = shared.value && alsoShared.value;
    if (deleteShared) {
      // The box covers the people it named. The server deletes for whoever is a member then.
      const fresh = await projects.deletionPreview(props.projectId);
      if (gone) return;
      if (!sameMembers(fresh.other_members, others.value)) {
        apply(fresh);
        notice.value = MEMBERS_CHANGED;
        focusAfter = shared.value ? 'shared' : 'name';
        return;
      }
    }
    sent = true;
    await projects.delete(props.projectId, typed.value.trim(), deleteShared);
    completed = true;
    focusAfter = null;
  } catch (err) {
    const f = describeProjectError(err, sent ? 'delete' : 'preview', now());
    if (!sent && f.kind === 'other') f.lead = 'Nothing was deleted.';
    if (f.kind === 'conflict') {
      if (!(await reload())) {
        others.value = f.otherMembers;
        alsoShared.value = false;
      }
      notice.value = shared.value ? 'Other people use this project too. Nothing was deleted; check who would lose it.' : MEMBERS_CHANGED;
      focusAfter = shared.value ? 'shared' : 'name';
    } else if (f.field === 'confirm_name') {
      const before = name.value;
      await reload();
      if (name.value !== before) notice.value = `The project was renamed to “${name.value}” while this was open. Nothing was deleted.`;
      failure.value = f;
      focusAfter = 'name';
    } else {
      failure.value = f;
      startWait(f.retryAt);
    }
    if (f.stale) invalidateQueries();
  } finally {
    if (completed) {
      await lifecycle.deleted(props.projectId, targetName);
      if (!gone) emit('close');
    }
    busy.value = false;
    if (focusAfter && !gone) {
      await nextTick();
      focusOn(focusAfter);
    }
  }
}

function close() {
  if (!busy.value) emit('close');
}

/* ───────── Focus ───────── */

useModalFocus(dialog, close);

/** The name when the form shows, else the dialog itself (so screen readers read it). */
function focusFirst() {
  focusOn(phase.value === 'ready' ? (shared.value ? 'shared' : 'name') : 'dialog');
}

function focusOn(target: 'shared' | 'name' | 'dialog') {
  const testid = target === 'shared' ? 'delp-also-shared' : target === 'name' ? 'delp-name' : null;
  const el = testid ? dialog.value?.querySelector<HTMLElement>(`[data-testid="${testid}"]`) : null;
  (el ?? dialog.value)?.focus();
}

onMounted(() => {
  dialog.value?.focus();
  void load();
});
onBeforeUnmount(() => {
  gone = true;
});
</script>

<template>
  <div class="scrim" data-testid="delete-project-scrim">
    <div
      ref="dialog"
      class="modal"
      role="dialog"
      aria-modal="true"
      :aria-labelledby="titleId"
      :aria-busy="phase === 'loading' || busy"
      tabindex="-1"
      data-testid="delete-project-dialog"
    >
      <h2 :id="titleId"><Icon name="trash" />Delete {{ name }}?</h2>

      <p v-if="phase === 'loading'" class="state-line" role="status" data-testid="delp-loading">
        <span class="spin" aria-hidden="true"></span>Checking what would be deleted…
      </p>

      <template v-else-if="phase === 'error'">
        <div class="login-error" role="alert" data-testid="delp-load-error">
          <Icon name="warn" size="sm" /><span>Couldn’t load what would be deleted. {{ describeApiError(loadError) }}</span>
        </div>
        <div class="modal-acts">
          <button type="button" class="btn" data-testid="delp-cancel" @click="close">Cancel</button>
          <button type="button" class="btn primary" data-testid="delp-retry" @click="load"><Icon name="rotate" />Try again</button>
        </div>
      </template>

      <template v-else-if="phase === 'blocked'">
        <p role="alert" data-testid="delp-blocked">{{ blockedText }}</p>
        <div class="modal-acts"><button type="button" class="btn" data-testid="delp-cancel" @click="close">Close</button></div>
      </template>

      <form v-else class="del-form" :aria-busy="busy" novalidate @submit.prevent="submit">
        <div v-if="notice" class="login-error" role="alert" data-testid="delp-notice"><Icon name="warn" size="sm" /><span>{{ notice }}</span></div>
        <p>This deletes the project <b>{{ name }}</b> and can’t be undone:</p>
        <ul class="del-list" data-testid="delp-list">
          <li v-for="r in rows" :key="r.id" :data-testid="`delp-row-${r.id}`">
            <span class="proj-av sm"><Icon :name="r.icon" /></span>
            <span><b>{{ r.what }}</b><template v-if="r.detail"> · {{ r.detail }}</template></span>
            <span class="r gone">{{ r.outcome }}</span>
          </li>
          <li data-testid="delp-row-stays">
            <span class="proj-av sm"><Icon name="user" /></span>
            <span>Your account and your other projects</span>
            <span class="r keep">stay</span>
          </li>
        </ul>

        <div v-if="shared" class="conflict" data-testid="delp-conflict">
          <div class="conflict-h">
            <Icon name="warn" /><span>{{ others.length === 1 ? 'One other person uses' : `${others.length} other people use` }} this project</span>
          </div>
          <div class="proj">
            <span class="proj-av sm shared"><Icon name="users" /></span>
            <span class="proj-t" data-testid="delp-others">{{ others.join(', ') }}</span>
          </div>
          <span>They lose access as soon as it is deleted. Tell them first if they still need something from it.</span>
          <label class="chk">
            <input v-model="alsoShared" type="checkbox" :disabled="busy" data-testid="delp-also-shared" />
            <span>Also delete <b>{{ name }}</b> <b>for {{ everyMember(others) }}</b></span>
          </label>
        </div>

        <fieldset class="del-inputs" :disabled="busy">
          <label class="login-field" :class="{ bad: !!nameError }" :for="nameId">
            <span>Type <b class="confirm-word">{{ name }}</b> to confirm</span>
            <input
              :id="nameId"
              v-model="typed"
              type="text"
              :placeholder="name"
              autocomplete="off"
              spellcheck="false"
              autocapitalize="off"
              :aria-invalid="nameError ? 'true' : undefined"
              data-testid="delp-name"
            />
            <span v-if="nameError" class="f-err" role="alert" data-testid="delp-name-error"><Icon name="warn" size="sm" /><span>{{ nameError }}</span></span>
          </label>
        </fieldset>
        <FormAlert v-if="failure && !nameError" :lead="failure.lead" :message="failure.text" :wait-seconds="waitSec" testid="delp-error" />

        <div class="modal-acts">
          <button type="button" class="btn" :disabled="busy" data-testid="delp-cancel" @click="close">Cancel</button>
          <button type="submit" class="btn danger-solid" :disabled="!canDelete" data-testid="delp-submit">
            <template v-if="busy"><span class="spin" aria-hidden="true"></span>Deleting…</template>
            <template v-else><Icon name="trash" />{{ shared && alsoShared ? `Delete for ${everyMember(others)}` : 'Delete project' }}</template>
          </button>
        </div>
      </form>
    </div>
  </div>
</template>
