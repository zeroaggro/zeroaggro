<script setup lang="ts">
/**
 * The Password card of the Account page (mockup C3, cloud only): change the password while
 * signed in. The server ends every other session and gives this browser a new session cookie, so
 * the user stays signed in here; the session starts a new generation, so a request still in
 * flight with the old cookie cannot drop to sign-in. Both passwords live only in this
 * component's state and are cleared once the change succeeds or the form closes.
 *
 * With passkeys (#238, mockup D) the card adapts to the account's factors
 * (domain/passkeys.ts passwordCardMode):
 * - `none` (passkey-only): "Not set" and "Add a password", confirmed with a passkey prompt;
 * - `hybrid`: change, plus "Remove password" (confirmed with a passkey) where the server allows
 *   passkey-only accounts;
 * - `only`: change; "Remove password" shows disabled with why, where removing exists at all.
 * Adding or removing the password replaces this browser's session cookie like a change does.
 *
 * "Forgot it?" opens the forgot-password route. A 401 (the session ended meanwhile) is reported
 * to the session, which shows sign-in.
 */
import { computed, nextTick, ref } from 'vue';
import { useRouter } from 'vue-router';
import Icon from '../Icon.vue';
import ConfirmDialog from './ConfirmDialog.vue';
import FormAlert from './FormAlert.vue';
import PasswordField from './PasswordField.vue';
import PasskeyNotice from '../auth/PasskeyNotice.vue';
import { useApiContext } from '../../composables/useApi';
import { useCeremony } from '../../composables/useCeremony';
import { PUBLIC_ROUTE } from '../../router/publicRoutes';
import { useCountdown } from '../../composables/useCountdown';
import { useSessionCall } from '../../composables/useSessionCall';
import { MIN_PASSWORD_LEN, PASSWORD_HELP, describePasswordError, newPasswordProblem, type PasswordFailure } from '../../domain/password';
import { ONLY_PASSWORD_GUARD, passwordCardMode, type AccountFactors } from '../../domain/passkeys';
import { invalidateQueries } from '../../queries/cache';

const props = withDefaults(
  defineProps<{
    /** The account's ways to sign in (GET /me); only read where the server has passkeys. */
    factors?: AccountFactors;
    passkeysOn?: boolean;
    /** The server allows passkey-only accounts, so the password can be removed. */
    passwordlessSignup?: boolean;
    email?: string;
  }>(),
  { factors: () => ({ hasPassword: true, passkeyCount: 0 }), passkeysOn: false, passwordlessSignup: false, email: '' },
);

const ctx = useApiContext();
const router = useRouter();
const sessionCall = useSessionCall();

const mode = computed(() => (props.passkeysOn ? passwordCardMode(props.factors) : 'only'));
/** "Remove password" exists here: passkeys on and passkey-only accounts allowed. */
const removable = computed(() => props.passkeysOn && props.passwordlessSignup);

type Phase = 'closed' | 'form' | 'saved' | 'add';
const phase = ref<Phase>('closed');
/** What the last passkey-confirmed change did, shown above the card's text. */
const note = ref<'added' | 'removed' | null>(null);
const current = ref('');
const next = ref('');
const busy = ref(false);
const failure = ref<PasswordFailure | null>(null);
const { seconds: waitSec, start: startWait } = useCountdown(ctx.now);
const ceremony = useCeremony({ signedIn: true });
const addError = ref<string | null>(null);
const removeOpen = ref(false);
const removeTrigger = ref<HTMLButtonElement | null>(null);
const noteEl = ref<HTMLElement | null>(null);

const fieldError = (field: 'current_password' | 'new_password') =>
  computed(() => (failure.value?.kind === 'field' && failure.value.field === field ? failure.value.message : null));
const currentError = fieldError('current_password');
const nextError = fieldError('new_password');
const formError = computed(() => (failure.value?.kind === 'form' ? failure.value.message : null));
const blocked = computed(() => busy.value || waitSec.value > 0);
const addFieldError = computed(() => addError.value ?? (ceremony.failure.value?.field === 'new_password' ? ceremony.failure.value.message : null));
const ceremonyNotice = computed(() => (ceremony.failure.value && ceremony.failure.value.field !== 'new_password' ? ceremony.failure.value : null));

function clear() {
  current.value = '';
  next.value = '';
  failure.value = null;
  addError.value = null;
  ceremony.clear();
}
function open() {
  clear();
  note.value = null;
  phase.value = 'form';
}
function openAdd() {
  clear();
  note.value = null;
  phase.value = 'add';
}
function cancel() {
  if (ceremony.busy.value) return;
  clear();
  phase.value = 'closed';
}

function forgot() {
  void router.push({ name: PUBLIC_ROUTE.forgotPassword });
}

async function submit() {
  if (blocked.value) return;
  if (!current.value) {
    // An empty current password would only spend the account's login budget.
    failure.value = { kind: 'field', field: 'current_password', message: 'Enter your current password.' };
    return;
  }
  const problem = newPasswordProblem(next.value);
  if (problem) {
    failure.value = { kind: 'field', field: 'new_password', message: problem };
    return;
  }
  busy.value = true;
  failure.value = null;
  try {
    await sessionCall(() => ctx.auth.changePassword(current.value, next.value));
    ctx.session?.credentialsRotated();
    clear();
    phase.value = 'saved';
  } catch (err) {
    const f = describePasswordError('change', err, ctx.now());
    failure.value = f;
    startWait(f.kind === 'form' ? f.retryAt : null);
  } finally {
    busy.value = false;
  }
}

/** Passkey-only account: sets a first password, confirmed with a passkey prompt. */
async function addPassword() {
  addError.value = newPasswordProblem(next.value);
  if (addError.value) return;
  const pw = next.value;
  const ok = await ceremony.run('set_password', (signal) => ctx.passkeys.setPassword(pw, signal));
  if (!ok) return;
  ctx.session?.credentialsRotated();
  clear();
  phase.value = 'closed';
  await showNote('added');
}

function openRemove() {
  if (mode.value !== 'hybrid') return;
  ceremony.clear();
  removeOpen.value = true;
}

async function closeRemove() {
  if (ceremony.busy.value) return;
  removeOpen.value = false;
  ceremony.clear();
  await nextTick();
  removeTrigger.value?.focus();
}

async function removePassword() {
  const ok = await ceremony.run('remove_password', (signal) => ctx.passkeys.removePassword(signal));
  if (!ok) return;
  ctx.session?.credentialsRotated();
  removeOpen.value = false;
  phase.value = 'closed';
  await showNote('removed');
}

/** Shows the outcome, refreshes the account (factors) and moves focus to the note. */
async function showNote(n: 'added' | 'removed') {
  note.value = n;
  invalidateQueries();
  await nextTick();
  noteEl.value?.focus();
}
</script>

<template>
  <section class="card" data-testid="password-card">
    <div class="card-h">
      <Icon name="key" /><h3>Password</h3>
      <span v-if="mode === 'none'" class="badge ml-auto" data-testid="pw-not-set">Not set</span>
    </div>
    <div class="card-b">
      <form v-if="phase === 'form'" class="pwform" :aria-busy="busy" novalidate @submit.prevent="submit">
        <PasswordField
          v-model="current"
          label="Current password"
          autocomplete="current-password"
          :error="currentError"
          testid="pw-current"
        />
        <PasswordField
          v-model="next"
          label="New password"
          autocomplete="new-password"
          :error="nextError"
          :help="PASSWORD_HELP"
          testid="pw-new"
        />
        <FormAlert v-if="formError" :message="formError" :wait-seconds="waitSec" testid="pw-error" />
        <div class="set-acts">
          <button type="submit" class="btn primary" :disabled="blocked" data-testid="pw-submit">
            {{ busy ? 'Changing…' : 'Change password' }}
          </button>
          <button type="button" class="btn ghost" :disabled="busy" data-testid="pw-cancel" @click="cancel">Cancel</button>
        </div>
        <p class="f-help">Changing it signs out every other device. This one stays signed in.</p>
      </form>

      <form v-else-if="phase === 'add'" class="pwform" :aria-busy="ceremony.busy.value" novalidate @submit.prevent="addPassword">
        <PasswordField
          v-model="next"
          label="New password"
          autocomplete="new-password"
          :error="addFieldError"
          :help="PASSWORD_HELP"
          :disabled="ceremony.busy.value"
          testid="pw-add-new"
          @update:model-value="addError = null"
        />
        <PasskeyNotice v-if="ceremonyNotice" :failure="ceremonyNotice" :wait-seconds="ceremony.wait.seconds.value" testid="pw-add-error" />
        <div class="set-acts">
          <button type="submit" class="btn primary" :disabled="ceremony.busy.value || ceremony.wait.seconds.value > 0" data-testid="pw-add-submit">
            <template v-if="ceremony.busy.value"><span class="spin" aria-hidden="true"></span>Waiting for your passkey…</template>
            <template v-else><Icon name="passkey" />Add password</template>
          </button>
          <button type="button" class="btn ghost" :disabled="ceremony.busy.value" data-testid="pw-add-cancel" @click="cancel">Cancel</button>
        </div>
        <p class="f-help">Your browser asks for a passkey to confirm it’s you. Your passkeys keep working. Saving it signs out every other device; this one stays signed in.</p>
      </form>

      <template v-else-if="mode === 'none'">
        <div v-if="note === 'removed'" ref="noteEl" class="ok-note" role="status" tabindex="-1" data-testid="pw-removed">
          <Icon name="check" size="sm" />
          <span><b>Password removed.</b> You now sign in with your passkeys only. Other devices were signed out.<template v-if="email"> We mailed a security notice to {{ email }}.</template></span>
        </div>
        <p :class="{ 'after-note': note }"><b>No password set.</b> You sign in with a passkey. A password is optional: add one if you want a second way in.</p>
        <div class="set-acts">
          <button type="button" class="btn" data-testid="pw-add-open" @click="openAdd"><Icon name="plus" />Add a password</button>
        </div>
        <p class="guard-line"><Icon name="passkey" size="sm" /><span>You’ll confirm with a passkey before it is saved.</span></p>
      </template>

      <template v-else>
        <div v-if="phase === 'saved'" class="ok-note" role="status" data-testid="pw-saved">
          <Icon name="check" size="sm" /><span><b>Password changed.</b> Other devices were signed out; this one stays signed in.</span>
        </div>
        <div v-else-if="note === 'added'" ref="noteEl" class="ok-note" role="status" tabindex="-1" data-testid="pw-added">
          <Icon name="check" size="sm" />
          <span>
            <b>Password added.</b> You can now sign in with a passkey or with email and password. Other devices were signed out.<template v-if="email"> We mailed a security notice to {{ email }}.</template>
          </span>
        </div>
        <p v-else>Use at least {{ MIN_PASSWORD_LEN }} characters. Changing it signs out your other devices.</p>
        <div class="set-acts">
          <button type="button" class="btn" data-testid="pw-open" @click="open"><Icon name="key" />Change password</button>
          <button
            v-if="removable"
            ref="removeTrigger"
            type="button"
            class="btn ghost danger"
            :aria-disabled="mode === 'only' ? 'true' : undefined"
            :aria-describedby="mode === 'only' ? 'pw-guard' : undefined"
            aria-haspopup="dialog"
            data-testid="pw-remove"
            @click="openRemove"
          >
            Remove password
          </button>
          <button type="button" class="link" data-testid="pw-forgot" @click="forgot">Forgot it?</button>
        </div>
        <p v-if="removable && mode === 'only'" id="pw-guard" class="guard-line" data-testid="pw-guard">
          <Icon name="lock" size="sm" /><span>{{ ONLY_PASSWORD_GUARD }}</span>
        </p>
        <p v-else-if="passkeysOn && mode === 'hybrid'" class="guard-line"><Icon name="passkey" size="sm" /><span>With a passkey enrolled, the password is optional.</span></p>
      </template>
    </div>

    <ConfirmDialog v-if="removeOpen" title="Remove your password?" :busy="ceremony.busy.value" testid="pw-remove-dialog" @close="closeRemove">
      <p>
        Signing in with email and password stops working<template v-if="email"> for <b>{{ email }}</b></template>. You keep signing in with
        your <b>{{ factors.passkeyCount }} {{ factors.passkeyCount === 1 ? 'passkey' : 'passkeys' }}</b>, and you can add a password again at
        any time. Every other device is signed out; this one stays signed in.
      </p>
      <p class="guard-line">
        <Icon name="passkey" size="sm" />
        <span v-if="ceremony.busy.value">Confirm in the prompt of your browser or password manager, or touch your security key.</span>
        <span v-else>Your browser asks for a passkey to confirm it’s you.</span>
      </p>
      <PasskeyNotice v-if="ceremony.failure.value" :failure="ceremony.failure.value" :wait-seconds="ceremony.wait.seconds.value" testid="pw-remove-error" />
      <template #actions="{ close }">
        <button type="button" class="btn" :disabled="ceremony.busy.value" data-testid="pw-remove-cancel" @click="close">Cancel</button>
        <button
          type="button"
          class="btn danger-solid"
          :disabled="ceremony.busy.value || ceremony.wait.seconds.value > 0"
          data-testid="pw-remove-confirm"
          @click="removePassword"
        >
          <template v-if="ceremony.busy.value"><span class="spin" aria-hidden="true"></span>Waiting for your passkey…</template>
          <template v-else><Icon name="passkey" />Remove password</template>
        </button>
      </template>
    </ConfirmDialog>
  </section>
</template>

<style scoped>
.pwform { display: grid; gap: 12px; max-width: 360px; }
.pwform .set-acts { margin-top: 0; }
.set-acts { align-items: center; }
.link { font-size: 12.5px; color: var(--fg-3); text-decoration: underline; text-underline-offset: 2px; }
.link:hover { color: var(--fg); }
.after-note { margin-top: 12px; }
.card-b p b { color: var(--fg); font-weight: 600; }
</style>
