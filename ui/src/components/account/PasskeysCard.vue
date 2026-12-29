<script setup lang="ts">
/**
 * The Passkeys card of the Account page (#238, approved mockup docs/mockups/zeroaggro-passkeys.html
 * D; cloud with passkeys only). Lists the account's passkeys (icon, name, added and last used,
 * "This session", a possibly-copied warning), renames one in its row, revokes one after a
 * confirm dialog, and adds one after confirming an existing factor (ADR 0016: a session alone
 * never adds a way in): a passkey of the account (a second browser prompt) or the password.
 *
 * Last-factor guard: on a passkey-only account with one passkey, Revoke is shown disabled
 * (aria-disabled, so it stays focusable) and the row says what to add first; the server refuses
 * the same (409), which the dialog shows if it races.
 *
 * Revoking the passkey this session signed in with ends the session (`signed_out`): the app
 * drops to sign-in with a notice. Every change refreshes the account (factors) and the list.
 */
import { computed, nextTick, ref } from 'vue';
import type { Passkey } from '../../api/types';
import Icon from '../Icon.vue';
import QueryError from '../QueryError.vue';
import PasskeyLabelField from '../auth/PasskeyLabelField.vue';
import PasskeyNotice from '../auth/PasskeyNotice.vue';
import ConfirmDialog from './ConfirmDialog.vue';
import PasswordField from './PasswordField.vue';
import { useApiContext } from '../../composables/useApi';
import { useCeremony } from '../../composables/useCeremony';
import {
  confirmMethods,
  isLastPasskey,
  LAST_PASSKEY_GUARD,
  PASSKEYS_UNSUPPORTED,
  passkeyLabelProblem,
  passkeyMeta,
  type ConfirmMethod,
  type PasskeyAction,
} from '../../domain/passkeys';
import { invalidateQueries } from '../../queries/cache';
import { usePasskeys } from '../../queries';

const props = defineProps<{ email: string; hasPassword: boolean }>();

const ctx = useApiContext();
const query = usePasskeys();
const ceremony = useCeremony({ signedIn: true });
const passkeyReady = ctx.passkeys.supported();

const keys = computed(() => query.value.data ?? null);
const factors = computed(() => ({ hasPassword: props.hasPassword, passkeyCount: keys.value?.length ?? 0 }));
const guarded = computed(() => isLastPasskey(factors.value));
/** Where the running or failed step belongs, so its message shows there. */
const lastAction = ref<PasskeyAction | null>(null);
const failureFor = (action: PasskeyAction) => (lastAction.value === action ? ceremony.failure.value : null);

/* ───────── Rename ───────── */

const renameId = ref<string | null>(null);
const renameValue = ref('');
const renameError = ref<string | null>(null);

async function startRename(p: Passkey) {
  if (ceremony.busy.value) return;
  ceremony.clear();
  renameId.value = p.id;
  renameValue.value = p.label;
  renameError.value = null;
  await nextTick();
  document.querySelector<HTMLInputElement>('[data-testid="pk-rename-input"]')?.select();
}

async function cancelRename() {
  const id = renameId.value;
  renameId.value = null;
  renameError.value = null;
  await nextTick();
  if (id) focusRow(id, 'rename');
}

async function saveRename() {
  const id = renameId.value;
  if (!id) return;
  renameError.value = passkeyLabelProblem(renameValue.value, true);
  if (renameError.value) return;
  const label = renameValue.value;
  lastAction.value = 'rename';
  const ok = await ceremony.run('rename', async () => {
    await ctx.passkeys.rename(id, label);
  });
  if (!ok) {
    const f = ceremony.failure.value;
    if (f?.field === 'label') {
      renameError.value = f.message;
      ceremony.clear();
    } else if (f?.stale) {
      renameId.value = null;
      invalidateQueries();
    }
    return;
  }
  invalidateQueries();
  await cancelRename();
}

function onRenameKey(e: KeyboardEvent) {
  if (e.key === 'Enter') {
    e.preventDefault();
    void saveRename();
  } else if (e.key === 'Escape') {
    e.preventDefault();
    void cancelRename();
  }
}

/* ───────── Revoke ───────── */

const revokeTarget = ref<Passkey | null>(null);
const revokeTriggerId = ref<string | null>(null);
const othersLeft = computed(() => (keys.value?.length ?? 1) - 1);

function askRevoke(p: Passkey) {
  if (guarded.value || ceremony.busy.value) return;
  ceremony.clear();
  lastAction.value = 'revoke';
  revokeTarget.value = p;
  revokeTriggerId.value = p.id;
}

async function closeRevoke() {
  if (ceremony.busy.value) return;
  revokeTarget.value = null;
  ceremony.clear();
  await nextTick();
  if (revokeTriggerId.value) focusRow(revokeTriggerId.value, 'revoke');
}

async function revoke() {
  const target = revokeTarget.value;
  if (!target) return;
  lastAction.value = 'revoke';
  let signedOut = false;
  const ok = await ceremony.run('revoke', async () => {
    signedOut = (await ctx.passkeys.remove(target.id)).signedOut;
  });
  if (!ok) {
    // A passkey revoked elsewhere meanwhile: refresh the list behind the dialog.
    if (ceremony.failure.value?.stale) invalidateQueries();
    return;
  }
  if (signedOut) {
    // This browser's session signed in with it and ended on the server.
    ctx.session?.showSignIn('passkey_revoked');
    return;
  }
  revokeTarget.value = null;
  invalidateQueries();
  await nextTick();
  heading.value?.focus();
}

/* ───────── Add ───────── */

const addOpen = ref(false);
const addLabel = ref('');
const addLabelError = ref<string | null>(null);
const addMethods = computed<ConfirmMethod[]>(() => {
  const m = confirmMethods(factors.value);
  return passkeyReady ? m : m.filter((x) => x === 'password');
});
const addWith = ref<ConfirmMethod>('passkey');
const addPassword = ref('');
/** Submitted with the password factor but no password typed. */
const pwMissing = ref(false);
const added = ref<Passkey | null>(null);
const addedNote = ref<HTMLElement | null>(null);
const addTrigger = ref<HTMLButtonElement | null>(null);
const heading = ref<HTMLElement | null>(null);

const addFailure = computed(() => failureFor('add'));
const addPasswordError = computed(() => (addFailure.value?.field === 'current_password' ? addFailure.value.message : null));
const addNotice = computed(() => (addFailure.value && addFailure.value.field !== 'current_password' && addFailure.value.field !== 'label' ? addFailure.value : null));
const addLabelShownError = computed(() => addLabelError.value ?? (addFailure.value?.field === 'label' ? addFailure.value.message : null));

async function openAdd() {
  if (ceremony.busy.value) return;
  ceremony.clear();
  lastAction.value = 'add';
  added.value = null;
  addLabel.value = '';
  addLabelError.value = null;
  addPassword.value = '';
  addWith.value = addMethods.value[0] ?? 'password';
  addOpen.value = true;
  await nextTick();
  document.querySelector<HTMLInputElement>('[data-testid="pk-add-label"]')?.focus();
}

async function cancelAdd() {
  if (ceremony.busy.value) return;
  addOpen.value = false;
  addPassword.value = '';
  ceremony.clear();
  await nextTick();
  addTrigger.value?.focus();
}

async function add() {
  addLabelError.value = passkeyLabelProblem(addLabel.value, false);
  if (addLabelError.value || !passkeyReady) return;
  if (addWith.value === 'password' && !addPassword.value) {
    lastAction.value = 'add';
    addLabelError.value = null;
    ceremony.clear();
    pwMissing.value = true;
    return;
  }
  pwMissing.value = false;
  const factor = addWith.value === 'password' ? { kind: 'password' as const, password: addPassword.value } : { kind: 'passkey' as const };
  const label = addLabel.value;
  lastAction.value = 'add';
  let created: Passkey | null = null;
  const ok = await ceremony.run('add', async (signal) => {
    created = await ctx.passkeys.add(factor, label, signal);
  });
  if (addPasswordError.value) addPassword.value = '';
  if (!ok || !created) return;
  added.value = created;
  addOpen.value = false;
  addPassword.value = '';
  invalidateQueries();
  await nextTick();
  addedNote.value?.focus();
}

/* ───────── Focus ───────── */

function focusRow(id: string, what: 'rename' | 'revoke') {
  document.querySelector<HTMLElement>(`[data-pk="${CSS.escape(id)}"][data-pk-act="${what}"]`)?.focus();
}
</script>

<template>
  <section class="card" data-testid="passkeys-card">
    <div class="card-h">
      <Icon name="passkey" /><h3 ref="heading" tabindex="-1">Passkeys</h3>
      <span v-if="keys?.length" class="n ml-auto" data-testid="pk-count">{{ keys.length }} enrolled</span>
    </div>
    <div class="card-b">
      <QueryError v-if="query.error && !keys" title="Couldn’t load your passkeys" :error="query.error" />
      <p v-else-if="!keys" class="dim" role="status" data-testid="pk-loading">Loading…</p>

      <div v-else-if="!keys.length && !addOpen" class="pk-empty" data-testid="pk-empty">
        <span class="proj-av"><Icon name="passkey" /></span>
        <div>
          <b>No passkeys yet</b>
          <p>
            A passkey signs you in with your fingerprint, face or screen lock, a password manager, or a security key. Nothing to type, nothing
            to phish. Your password keeps working.
          </p>
          <div v-if="added === null" class="set-acts">
            <button ref="addTrigger" type="button" class="btn primary" :disabled="!passkeyReady" data-testid="pk-add-open" @click="openAdd">
              <Icon name="plus" />Add a passkey
            </button>
          </div>
          <p v-if="!passkeyReady" class="guard-line" data-testid="pk-unsupported"><Icon name="info" size="sm" /><span>{{ PASSKEYS_UNSUPPORTED }}</span></p>
        </div>
      </div>

      <template v-else>
        <p>
          Sign in without a password: with your fingerprint, face or screen lock, a password manager, or a security key. A passkey stays valid
          until you revoke it.
        </p>
        <ul v-if="keys.length" class="pk" data-testid="pk-list">
          <li
            v-for="p in keys"
            :key="p.id"
            class="pk-row"
            :class="{ hl: added?.id === p.id }"
            data-testid="pk-row"
            :data-pk-id="p.id"
          >
            <span class="proj-av" :title="p.icon === 'key' ? 'Security key' : 'Device or password manager'">
              <Icon :name="p.icon === 'key' ? 'key' : 'device'" />
            </span>
            <template v-if="renameId === p.id">
              <div class="pk-t">
                <input
                  v-model="renameValue"
                  class="inp"
                  aria-label="Passkey name"
                  :aria-invalid="renameError ? 'true' : undefined"
                  :aria-describedby="renameError ? 'pk-rename-error' : undefined"
                  :disabled="ceremony.busy.value"
                  data-testid="pk-rename-input"
                  @input="renameError = null"
                  @keydown="onRenameKey"
                />
                <span v-if="renameError" id="pk-rename-error" class="f-err" data-testid="pk-rename-error"><Icon name="warn" size="sm" /><span>{{ renameError }}</span></span>
              </div>
              <div class="pk-a">
                <button type="button" class="btn primary" :disabled="ceremony.busy.value" data-testid="pk-rename-save" @click="saveRename">
                  {{ ceremony.busy.value ? 'Saving…' : 'Save' }}
                </button>
                <button type="button" class="btn ghost" :disabled="ceremony.busy.value" data-testid="pk-rename-cancel" @click="cancelRename">Cancel</button>
              </div>
            </template>
            <template v-else>
              <div class="pk-t">
                <div class="pk-n">
                  <b data-testid="pk-label">{{ p.label }}</b>
                  <span v-if="p.current" class="badge on" data-testid="pk-current"><Icon name="check" />This session</span>
                  <span v-if="p.clone_warning" class="badge warn" data-testid="pk-clone" title="Sign-in refused: this passkey may have been copied. Revoke it if you don’t recognize this.">
                    <Icon name="warn" />May be copied
                  </span>
                </div>
                <span class="pk-m" data-testid="pk-meta">{{ passkeyMeta(p, ctx.now()) }}</span>
              </div>
              <div class="pk-a">
                <button
                  type="button"
                  class="btn ghost"
                  :data-pk="p.id"
                  data-pk-act="rename"
                  :aria-label="`Rename ${p.label}`"
                  data-testid="pk-rename"
                  @click="startRename(p)"
                >
                  <Icon name="edit" size="sm" />Rename
                </button>
                <button
                  type="button"
                  class="btn ghost danger"
                  :data-pk="p.id"
                  data-pk-act="revoke"
                  :aria-label="`Revoke ${p.label}`"
                  :aria-disabled="guarded ? 'true' : undefined"
                  :aria-describedby="guarded ? 'pk-guard' : undefined"
                  aria-haspopup="dialog"
                  data-testid="pk-revoke"
                  @click="askRevoke(p)"
                >
                  Revoke
                </button>
              </div>
              <p v-if="guarded" id="pk-guard" class="pk-guard" data-testid="pk-guard">
                <Icon name="lock" size="sm" />
                <span><b>This is your only way to sign in.</b> {{ LAST_PASSKEY_GUARD }}</span>
              </p>
            </template>
          </li>
        </ul>
        <PasskeyNotice
          v-if="failureFor('rename') && !renameError"
          :failure="failureFor('rename')!"
          :wait-seconds="ceremony.wait.seconds.value"
          testid="pk-rename-failure"
        />

        <form v-if="addOpen" class="addbox" :aria-busy="ceremony.busy.value" novalidate data-testid="pk-addbox" @submit.prevent="add">
          <PasskeyLabelField v-model="addLabel" testid="pk-add-label" :error="addLabelShownError" :disabled="ceremony.busy.value" @edit="addLabelError = null" />
          <div v-if="addMethods.length > 1" class="confirm-with">
            <span id="pk-add-with">Confirm it’s you with</span>
            <div class="seg full" role="radiogroup" aria-labelledby="pk-add-with">
              <button
                v-for="m in addMethods"
                :key="m"
                type="button"
                role="radio"
                :aria-checked="addWith === m"
                :class="{ on: addWith === m }"
                :disabled="ceremony.busy.value"
                :data-testid="`pk-add-with-${m}`"
                @click="addWith = m; ceremony.clear(); pwMissing = false"
              >
                <Icon :name="m === 'passkey' ? 'passkey' : 'key'" size="sm" />{{ m === 'passkey' ? 'Passkey' : 'Password' }}
              </button>
            </div>
          </div>
          <PasswordField
            v-if="addWith === 'password'"
            v-model="addPassword"
            label="Your password"
            autocomplete="current-password"
            :error="addPasswordError ?? (pwMissing ? 'Enter your password.' : null)"
            :disabled="ceremony.busy.value"
            testid="pk-add-password"
            @update:model-value="pwMissing = false"
          />
          <span class="f-help" data-testid="pk-add-help">
            <template v-if="addWith === 'passkey'">
              Your browser asks twice: first for a passkey you already have, to confirm it’s you, then where to save the new one.
            </template>
            <template v-else>Next, your browser asks where to save it: this device, a password manager, or a security key.</template>
          </span>
          <PasskeyNotice v-if="addNotice" :failure="addNotice" :wait-seconds="ceremony.wait.seconds.value" testid="pk-add-error" />
          <div class="set-acts">
            <button type="submit" class="btn primary" :disabled="ceremony.busy.value || ceremony.wait.seconds.value > 0" data-testid="pk-add-submit">
              <template v-if="ceremony.busy.value"><span class="spin" aria-hidden="true"></span>Waiting for your passkey…</template>
              <template v-else><Icon name="passkey" />Continue</template>
            </button>
            <button type="button" class="btn ghost" :disabled="ceremony.busy.value" data-testid="pk-add-cancel" @click="cancelAdd">Cancel</button>
          </div>
        </form>
        <template v-else>
          <div v-if="added" ref="addedNote" class="ok-note" role="status" tabindex="-1" data-testid="pk-added">
            <Icon name="check" size="sm" />
            <span><b>Passkey added.</b> “{{ added.label }}” can sign in right away. We mailed a security notice to {{ email }}.</span>
          </div>
          <div class="set-acts">
            <button ref="addTrigger" type="button" class="btn" :disabled="!passkeyReady" data-testid="pk-add-open" @click="openAdd">
              <Icon name="plus" />Add a passkey
            </button>
          </div>
          <p v-if="!passkeyReady" class="guard-line" data-testid="pk-unsupported"><Icon name="info" size="sm" /><span>{{ PASSKEYS_UNSUPPORTED }}</span></p>
        </template>
      </template>
    </div>

    <ConfirmDialog
      v-if="revokeTarget"
      :title="`Revoke “${revokeTarget.label}”?`"
      :busy="ceremony.busy.value"
      testid="pk-revoke-dialog"
      @close="closeRevoke"
    >
      <div v-if="revokeTarget.current" class="warn-note" data-testid="pk-revoke-current">
        <Icon name="warn" size="sm" />
        <span>
          <b>You signed in with this passkey.</b> Revoking it signs this browser out. Sign in again with
          {{ hasPassword ? 'another passkey or your password' : 'another passkey' }}.
        </span>
      </div>
      <p>
        It can no longer sign in to <b>{{ email }}</b><template v-if="!revokeTarget.current">, and sessions started with it are signed out</template>.
        You keep <b>{{ othersLeft }} other {{ othersLeft === 1 ? 'passkey' : 'passkeys' }}</b><template v-if="hasPassword"> and your password</template>.
      </p>
      <p>Revoking here doesn’t delete the passkey from your device, security key or password manager. Remove it there too.</p>
      <PasskeyNotice v-if="failureFor('revoke')" :failure="failureFor('revoke')!" :wait-seconds="ceremony.wait.seconds.value" testid="pk-revoke-error" />
      <template #actions="{ close }">
        <button type="button" class="btn" :disabled="ceremony.busy.value" data-testid="pk-revoke-cancel" @click="close">Cancel</button>
        <button type="button" class="btn danger-solid" :disabled="ceremony.busy.value || ceremony.wait.seconds.value > 0" data-testid="pk-revoke-confirm" @click="revoke">
          <template v-if="ceremony.busy.value"><span class="spin" aria-hidden="true"></span>Revoking…</template>
          <template v-else>{{ revokeTarget.current ? 'Revoke and sign out' : 'Revoke passkey' }}</template>
        </button>
      </template>
    </ConfirmDialog>
  </section>
</template>

<style scoped>
.card-h h3:focus { outline: none; }
.card-h h3:focus-visible { outline: 2px solid var(--info); outline-offset: 2px; border-radius: 4px; }
.confirm-with { display: grid; gap: 6px; font-size: 12px; color: var(--fg-2); }
.pk-guard b { color: var(--fg); font-weight: 600; }
.pk-t .f-err { margin-top: 4px; }
.card-b > p:first-child { color: var(--fg-2); }
</style>
