<script setup lang="ts">
/**
 * The "Delete your account?" dialog of the Account page (approved mockup D2, cloud only). It reads
 * GET /api/v1/me/deletion when it opens (never cached: it must be current), lists what goes and
 * what stays, and deletes with DELETE /api/v1/me once the email is typed out and the password is
 * given. Shared projects (owned, other members, no other owner) block it until the box is ticked;
 * the DELETE then names exactly the listed ones (delete_shared_project_ids). If the server finds
 * others, it answers 409 and the dialog shows the new list, to be confirmed again.
 *
 * Right before the DELETE it reads the preview again: if the projects it would delete changed
 * meanwhile, nothing is sent and the user checks the new list.
 *
 * Passkeys (#238, mockup D): the account confirms with what it has. Passkey-only accounts type
 * the email and confirm with a passkey prompt (no password field); accounts with both pick one
 * (passkey first); password-only accounts are unchanged. The prompt runs right before the DELETE
 * and its proof is used once; a cancelled prompt deletes nothing and is no error.
 *
 * Modal: focus stays inside while it is open (composables/useModalFocus.ts). Esc and Cancel close
 * it unless a request runs. The parent returns focus to its trigger. On success the session shows
 * sign-in with the "account deleted" notice.
 */
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue';
import { RouterLink } from 'vue-router';
import type { AccountDeletionPreview, SharedProject } from '../../api/types';
import { describeApiError } from '../../api/errors';
import type { PasskeyProof } from '../../api/passkeys';
import Icon from '../Icon.vue';
import FormAlert from './FormAlert.vue';
import PasswordField from './PasswordField.vue';
import { useApiContext } from '../../composables/useApi';
import { useCountdown } from '../../composables/useCountdown';
import { useModalFocus } from '../../composables/useModalFocus';
import { useSessionCall } from '../../composables/useSessionCall';
import {
  confirmEmailMatches,
  deleteButtonLabel,
  describeDeleteError,
  isEmailUnverified,
  joinNames,
  sharedMemberCount,
  type DeleteFailure,
} from '../../domain/account';
import { confirmMethods, PASSKEYS_UNSUPPORTED, type AccountFactors, type ConfirmMethod } from '../../domain/passkeys';

const props = withDefaults(defineProps<{ email: string; factors?: AccountFactors; passkeysOn?: boolean }>(), {
  factors: () => ({ hasPassword: true, passkeyCount: 0 }),
  passkeysOn: false,
});
const emit = defineEmits<{ close: [] }>();

const ctx = useApiContext();
const sessionCall = useSessionCall();
const titleId = useId();
const emailId = useId();
const dialog = ref<HTMLElement | null>(null);

type Phase = 'loading' | 'error' | 'unverified' | 'ready';
const phase = ref<Phase>('loading');
const loadError = ref<unknown>(null);
const preview = ref<AccountDeletionPreview | null>(null);
/** The projects that block the deletion: the preview's, replaced by a 409's. */
const shared = ref<SharedProject[]>([]);
const alsoShared = ref(false);
const typedEmail = ref('');
const password = ref('');
const busy = ref(false);
const failure = ref<DeleteFailure | null>(null);
/** Why the list changed under the user (stale preview, 409); an alert above the form. */
const notice = ref<string | null>(null);
const { seconds: waitSec, start: startWait } = useCountdown(ctx.now);

const passkeyReady = ctx.passkeys.supported();
/** The ways this account can confirm (passkey first); without passkeys on this server, the password. */
const methods = computed<ConfirmMethod[]>(() => {
  const all = props.passkeysOn ? confirmMethods(props.factors) : [];
  return all.length ? all : ['password'];
});
const confirmWith = ref<ConfirmMethod>(methods.value.includes('password') && !passkeyReady ? 'password' : methods.value[0]!);
const withPasskey = computed(() => confirmWith.value === 'passkey');
/** Set while the passkey prompt is open; aborted when the dialog leaves. */
let prompt: AbortController | null = null;
const waitingForPasskey = ref(false);

const emailMatches = computed(() => confirmEmailMatches(typedEmail.value, props.email));
const canDelete = computed(
  () =>
    phase.value === 'ready' &&
    !busy.value &&
    waitSec.value === 0 &&
    emailMatches.value &&
    (withPasskey.value ? passkeyReady : password.value !== '') &&
    (shared.value.length === 0 || alsoShared.value),
);
const buttonLabel = computed(() => deleteButtonLabel(shared.value, alsoShared.value));
const sharedNames = computed(() => joinNames(shared.value.map((p) => p.name)));
const sharedOne = computed(() => shared.value.length === 1);

const fieldError = (field: 'confirm_email' | 'current_password') =>
  computed(() => (failure.value?.kind === 'field' && failure.value.field === field ? failure.value.message : null));
const emailError = fieldError('confirm_email');
const passwordError = fieldError('current_password');
const formError = computed(() => (failure.value?.kind === 'form' ? failure.value.message : null));
const cancelled = computed(() => (failure.value?.kind === 'cancelled' ? failure.value.message : null));

function chooseConfirm(m: ConfirmMethod) {
  if (busy.value) return;
  confirmWith.value = m;
  password.value = '';
  failure.value = null;
}

// A field's error goes once the user edits that field.
watch(typedEmail, () => {
  if (emailError.value) failure.value = null;
});
watch(password, () => {
  if (passwordError.value && password.value !== '') failure.value = null;
});

function applyPreview(p: AccountDeletionPreview) {
  preview.value = p;
  shared.value = p.shared_projects;
  alsoShared.value = false;
}

const idsOf = (items: readonly { id: string }[]) => items.map((x) => x.id).sort().join('\n');

/** Whether `fresh` would delete other projects than the list the user confirmed. */
function deletesOtherProjects(fresh: AccountDeletionPreview): boolean {
  return (
    idsOf(fresh.shared_projects) !== idsOf(shared.value) ||
    idsOf(fresh.deleted_projects) !== idsOf(preview.value?.deleted_projects ?? [])
  );
}

async function load() {
  phase.value = 'loading';
  loadError.value = null;
  notice.value = null;
  try {
    applyPreview(await sessionCall(() => ctx.auth.deletionPreview()));
    phase.value = 'ready';
  } catch (err) {
    loadError.value = err;
    phase.value = isEmailUnverified(err) ? 'unverified' : 'error';
  }
  await nextTick();
  focusFirst();
}

type FocusTarget = 'password' | 'shared' | 'dialog' | null;

/** Set once the dialog leaves the page (navigation, Back): a submit under way stops before DELETE. */
let gone = false;

async function submit() {
  if (!canDelete.value) return;
  busy.value = true;
  failure.value = null;
  notice.value = null;
  // The focused control is about to be disabled; keep focus inside the dialog meanwhile.
  dialog.value?.focus();
  let focusAfter: FocusTarget = 'dialog';
  try {
    // The passkey prompt can stay open for minutes, so it runs before the fresh check of the
    // projects: the DELETE then follows the check at once. A proof from a plan that changed is
    // dropped unused (it expires on the server).
    const proof = withPasskey.value ? await confirmWithPasskey() : null;
    const fresh = gone ? null : await sessionCall(() => ctx.auth.deletionPreview());
    if (gone || !fresh) {
      focusAfter = null;
      return;
    }
    if (deletesOtherProjects(fresh)) {
      applyPreview(fresh);
      notice.value = 'The projects changed while this was open. Check the list again.';
      focusAfter = shared.value.length ? 'shared' : 'dialog';
      return;
    }
    const confirmEmail = typedEmail.value;
    // canDelete: every listed shared project was confirmed with the box.
    const confirmedSharedIds = shared.value.map((p) => p.id);
    if (proof) {
      await sessionCall(() => ctx.auth.deleteAccount({ passkey: proof, confirmEmail, confirmedSharedIds }));
    } else {
      await sessionCall(() => ctx.auth.deleteAccount({ currentPassword: password.value, confirmEmail, confirmedSharedIds }));
    }
    password.value = '';
    focusAfter = null;
    ctx.session?.showSignIn('account_deleted');
  } catch (err) {
    const f = describeDeleteError(err, ctx.now());
    if (f.kind === 'conflict') {
      // Reload the whole preview so every list matches; the 409's list if that fails.
      try {
        applyPreview(await sessionCall(() => ctx.auth.deletionPreview()));
      } catch {
        const nowShared = new Set(f.shared.map((p) => p.id));
        if (preview.value) {
          const deleted = preview.value.deleted_projects.filter((p) => !nowShared.has(p.id));
          preview.value = { ...preview.value, deleted_projects: deleted };
        }
        shared.value = f.shared;
        alsoShared.value = false;
      }
      notice.value = shared.value.length
        ? 'Your shared projects changed while this was open. Nothing was deleted. Check the list and confirm again.'
        : 'Your projects changed while this was open. Nothing was deleted. Check the list again.';
      focusAfter = shared.value.length ? 'shared' : 'dialog';
    } else {
      failure.value = f;
      if (f.kind === 'field' && f.field === 'current_password') {
        password.value = '';
        focusAfter = 'password';
      }
      startWait(f.kind === 'form' ? f.retryAt : null);
    }
  } finally {
    busy.value = false;
    if (focusAfter && !gone) {
      await nextTick();
      focusOn(focusAfter);
    }
  }
}

/** The passkey prompt that confirms the deletion (a fresh, single-use proof). */
async function confirmWithPasskey(): Promise<PasskeyProof> {
  const ctrl = new AbortController();
  prompt = ctrl;
  waitingForPasskey.value = true;
  try {
    return await sessionCall(() => ctx.passkeys.confirm(ctrl.signal));
  } finally {
    waitingForPasskey.value = false;
    if (prompt === ctrl) prompt = null;
  }
}

function close() {
  if (!busy.value) emit('close');
}

/* ───────── Focus ───────── */

useModalFocus(dialog, close);

/** The first input when the form shows, else the dialog itself (so screen readers read it). */
function focusFirst() {
  const input = dialog.value?.querySelector<HTMLElement>('input:not(:disabled)');
  (input ?? dialog.value)?.focus();
}

function focusOn(target: Exclude<FocusTarget, null>) {
  const testid = target === 'password' ? 'del-password' : target === 'shared' ? 'del-also-shared' : null;
  const el = testid ? dialog.value?.querySelector<HTMLElement>(`[data-testid="${testid}"]`) : null;
  (el ?? dialog.value)?.focus();
}

onMounted(() => {
  dialog.value?.focus();
  void load();
});
onBeforeUnmount(() => {
  gone = true;
  prompt?.abort();
});
</script>

<template>
  <div class="scrim" data-testid="delete-scrim">
    <div
      ref="dialog"
      class="modal"
      role="dialog"
      aria-modal="true"
      :aria-labelledby="titleId"
      :aria-busy="phase === 'loading' || busy"
      tabindex="-1"
      data-testid="delete-dialog"
    >
      <h2 :id="titleId"><Icon name="trash" />Delete your account?</h2>

      <p v-if="phase === 'loading'" class="state-line" role="status" data-testid="del-loading">
        <span class="spin" aria-hidden="true"></span>Checking what would be deleted…
      </p>

      <template v-else-if="phase === 'error'">
        <div class="login-error" role="alert" data-testid="del-load-error">
          <Icon name="warn" size="sm" /><span>Couldn’t load what would be deleted. {{ describeApiError(loadError) }}</span>
        </div>
        <div class="modal-acts">
          <button type="button" class="btn" data-testid="del-cancel" @click="close">Cancel</button>
          <button type="button" class="btn primary" data-testid="del-retry" @click="load"><Icon name="rotate" />Try again</button>
        </div>
      </template>

      <template v-else-if="phase === 'unverified'">
        <p data-testid="del-unverified">
          Confirm your email address first. Deleting an account needs a confirmed address: open the link in the
          confirmation mail we sent to <b>{{ email }}</b>, then come back here.
        </p>
        <div class="modal-acts">
          <button type="button" class="btn" data-testid="del-cancel" @click="close">Close</button>
        </div>
      </template>

      <form v-else-if="preview" class="del-form" :aria-busy="busy" novalidate @submit.prevent="submit">
        <div v-if="notice" class="login-error" role="alert" data-testid="del-notice"><Icon name="warn" size="sm" /><span>{{ notice }}</span></div>
        <p>This deletes <b>{{ email }}</b> and can’t be undone:</p>
        <ul class="del-list" data-testid="del-list">
          <li v-for="p in preview.deleted_projects" :key="`d-${p.id}`" data-testid="del-deleted">
            <span class="proj-av sm"><Icon name="server" /></span>
            <span><b>{{ p.name }}</b> · with everything in it</span>
            <span class="r gone">deleted</span>
          </li>
          <li v-for="p in shared" :key="`s-${p.id}`" data-testid="del-shared">
            <span class="proj-av sm shared"><Icon name="users" /></span>
            <span><b>{{ p.name }}</b> · you own it, {{ p.other_members.length }} other {{ p.other_members.length === 1 ? 'member' : 'members' }}</span>
            <span class="r" :class="alsoShared ? 'gone' : 'decide'">{{ alsoShared ? 'deleted for all' : 'needs a decision' }}</span>
          </li>
          <li v-for="p in preview.transferred_projects" :key="`t-${p.id}`" data-testid="del-transferred">
            <span class="proj-av sm shared"><Icon name="users" /></span>
            <span><b>{{ p.name }}</b> · another owner keeps it</span>
            <span class="r keep">stays · {{ p.new_owner_email ?? 'another owner' }} becomes owner</span>
          </li>
          <li v-for="m in preview.left_memberships" :key="`l-${m.project_id}`" data-testid="del-left">
            <span class="proj-av sm"><Icon name="users" /></span>
            <span>
              Your membership in <b>{{ m.project_name }}</b>
              <template v-if="m.owner_email"> · {{ m.owner_email }} becomes owner again</template>
            </span>
            <span class="r keep">you leave · project stays</span>
          </li>
          <li data-testid="del-sessions">
            <span class="proj-av sm"><Icon name="lock" /></span>
            <span>{{ passkeysOn ? 'All your sessions, passkeys and remembered devices' : 'All your sessions and remembered devices' }}</span>
            <span class="r gone">ended</span>
          </li>
        </ul>

        <div v-if="shared.length" class="conflict" data-testid="del-conflict">
          <div class="conflict-h"><Icon name="warn" /><span>You own {{ sharedOne ? 'a project' : 'projects' }} other people use</span></div>
          <div v-for="p in shared" :key="p.id" class="proj" data-testid="del-conflict-project">
            <span class="proj-av sm shared"><Icon name="users" /></span>
            <span class="proj-t"><b>{{ p.name }}</b> · {{ p.other_members.join(', ') }}</span>
            <span v-if="busy" class="proj-link" aria-disabled="true" data-testid="del-team-link">Team &amp; Settings</span>
            <RouterLink v-else :to="`/${encodeURIComponent(p.id)}/team`" class="proj-link" data-testid="del-team-link">Team &amp; Settings</RouterLink>
          </div>
          <span>
            To keep {{ sharedOne ? 'it' : 'them' }} for the others, make one of them owner first in Team &amp; Settings, then come back.
            Or delete {{ sharedOne ? 'it' : 'them' }} with your account:
          </span>
          <label class="chk">
            <input v-model="alsoShared" type="checkbox" :disabled="busy" data-testid="del-also-shared" />
            <span>Also delete <b>{{ sharedNames }}</b> and everything in {{ sharedOne ? 'it' : 'them' }}, <b>for all {{ sharedMemberCount(shared) }} members</b></span>
          </label>
        </div>

        <fieldset class="del-inputs" :disabled="busy">
          <label class="login-field" :class="{ bad: !!emailError }" :for="emailId">
            <span>Type <b class="confirm-word">{{ email }}</b> to confirm</span>
            <input
              :id="emailId"
              v-model="typedEmail"
              type="text"
              inputmode="email"
              class="mono"
              :placeholder="email"
              autocomplete="off"
              spellcheck="false"
              autocapitalize="off"
              :aria-invalid="emailError ? 'true' : undefined"
              data-testid="del-email"
            />
            <span v-if="emailError" class="f-err" data-testid="del-email-error"><Icon name="warn" size="sm" /><span>{{ emailError }}</span></span>
          </label>
          <div v-if="methods.length > 1" class="confirm-with">
            <span :id="`${titleId}-with`">Confirm it’s you with</span>
            <div class="seg full" role="radiogroup" :aria-labelledby="`${titleId}-with`">
              <button
                v-for="m in methods"
                :key="m"
                type="button"
                role="radio"
                :aria-checked="confirmWith === m"
                :class="{ on: confirmWith === m }"
                :data-testid="`del-with-${m}`"
                @click="chooseConfirm(m)"
              >
                <Icon :name="m === 'passkey' ? 'passkey' : 'key'" size="sm" />{{ m === 'passkey' ? 'Passkey' : 'Password' }}
              </button>
            </div>
          </div>
          <template v-if="withPasskey">
            <div v-if="!passkeyReady" class="neutral-note" data-testid="del-passkey-unsupported">
              <Icon name="info" size="sm" /><span>{{ PASSKEYS_UNSUPPORTED }}</span>
            </div>
            <p v-else class="guard-line" data-testid="del-passkey-help">
              <Icon name="passkey" size="sm" />
              <span v-if="waitingForPasskey">Confirm in the prompt of your browser or password manager, or touch your security key.</span>
              <span v-else>Your browser asks for a passkey. The account is deleted as soon as you confirm there.</span>
            </p>
          </template>
          <PasswordField
            v-else
            v-model="password"
            label="Your password"
            autocomplete="current-password"
            :error="passwordError"
            testid="del-password"
          />
        </fieldset>
        <div v-if="cancelled" class="neutral-note" role="status" data-testid="del-cancelled">
          <Icon name="info" size="sm" /><span><b>Nothing was deleted.</b> {{ cancelled }}</span>
        </div>
        <FormAlert v-if="formError" :message="formError" :wait-seconds="waitSec" testid="del-error" />

        <div class="modal-acts">
          <button type="button" class="btn" :disabled="busy" data-testid="del-cancel" @click="close">Cancel</button>
          <button type="submit" class="btn danger-solid" :disabled="!canDelete" data-testid="del-submit">
            <template v-if="waitingForPasskey"><span class="spin" aria-hidden="true"></span>Waiting for your passkey…</template>
            <template v-else-if="busy"><span class="spin" aria-hidden="true"></span>Deleting…</template>
            <template v-else-if="withPasskey"><Icon name="passkey" />{{ shared.length && alsoShared ? buttonLabel : 'Confirm with passkey' }}</template>
            <template v-else><Icon name="trash" />{{ buttonLabel }}</template>
          </button>
        </div>
      </form>
    </div>
  </div>
</template>

<style scoped>
.proj-link { font-size: 12px; color: var(--fg-2); text-decoration: underline; text-underline-offset: 2px; white-space: nowrap; }
.proj-link:hover { color: var(--fg); }
.confirm-with { display: grid; gap: 6px; font-size: 12px; color: var(--fg-2); }
.guard-line { margin-top: 0; }
.f-err { display: flex; gap: 5px; align-items: flex-start; font-size: 11.5px; color: var(--crit-text); line-height: 1.45; }
.f-err .ic { margin-top: 2px; flex: none; }
</style>
