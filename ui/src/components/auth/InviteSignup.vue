<script setup lang="ts">
/**
 * Sign-up from an invitation link (#244, ADR 0016 "Invite-token sign-up"), shown by RegisterView
 * for `/#/register?invite=za_i_…`. The token proves the mailbox, so the invited address signs up
 * here and is signed in at once: no second mail, no "check your mail" step.
 *
 *   inspecting ──POST invite/inspect──▶ form | exists | invalid | unreachable (Retry)
 *   form ──passkey (begin → browser prompt → finish) or password──▶ dashboard
 *   form ──409──▶ exists      form ──400 on token──▶ invalid
 *
 * The address is the one the server returns for the token, shown locked: the link signs up no
 * other. The token lives in memory only (the router took it out of the address bar, RegisterView
 * holds the one copy) and is released once it is spent or refused, so a dead link is never offered
 * again. Leaving the screen drops a running request's outcome: a sign-up that completes later
 * still settles the session, but never moves the user off the page they went to. A result notice
 * reached by the user's action takes the focus, so keyboard and screen-reader users land on it.
 * A malformed link (`token` null) is refused without asking the server. Passkey first where the
 * cloud allows passkey-only accounts and the browser can run passkeys, with "Use a password
 * instead" as the way back; a cancelled prompt keeps the invitation usable.
 */
import { computed, onBeforeUnmount, onMounted, ref, useId } from 'vue';
import type { InviteInfo } from '../../api/types';
import { useApiContext } from '../../composables/useApi';
import { useCeremony } from '../../composables/useCeremony';
import { useCountdown } from '../../composables/useCountdown';
import { useSpentLink } from '../../composables/useSpentLink';
import { describeInviteError, inviteDeadEnd, invitePasskeysRefused, type InviteDeadEnd, type InviteFailure } from '../../domain/invite';
import { TERMS_REQUIRED } from '../../domain/legal';
import { passkeyLabelProblem } from '../../domain/passkeys';
import { MIN_PASSWORD_LEN, newPasswordProblem } from '../../domain/password';
import { PUBLIC_ROUTE } from '../../router/publicRoutes';
import type { Welcome } from '../../state/session';
import AuthNotice from '../account/AuthNotice.vue';
import FormAlert from '../account/FormAlert.vue';
import PasswordField from '../account/PasswordField.vue';
import Icon from '../Icon.vue';
import AuthCard from './AuthCard.vue';
import PasskeyLabelField from './PasskeyLabelField.vue';
import PasskeyNotice from './PasskeyNotice.vue';
import TermsConsent from './TermsConsent.vue';

const props = defineProps<{
  /** The link's invite token, or null when the link's `invite` was malformed. */
  token: string | null;
}>();
const emit = defineEmits<{
  /** The token is spent or refused: drop the copy. */
  release: [];
  /** "Create an account" on a dead link: back to the open sign-up form. */
  leave: [];
}>();

type Phase = 'inspecting' | 'unreachable' | 'invalid' | 'exists' | 'form';

const ctx = useApiContext();
const spentLink = useSpentLink();
const emailId = useId();

const phase = ref<Phase>(props.token ? 'inspecting' : 'invalid');
const invite = ref<InviteInfo | null>(null);
const inspectFailure = ref<InviteFailure | null>(null);
const inspectWait = useCountdown(ctx.now);
let inspecting: AbortController | null = null;
let gone = false;
/** The user submitted or retried: a result notice then takes the focus. */
const acted = ref(false);

/** Passkey sign-up is offered: the server allows passkey-only accounts and the browser can. */
const passkeyOffered = ref(ctx.capabilities.passkeys && ctx.capabilities.passwordlessSignup && ctx.passkeys.supported());
/** The server refused the passkey sign-up as configured (403/404): the password form only. */
const passkeysRefused = ref(false);
const method = ref<'passkey' | 'password'>(passkeyOffered.value ? 'passkey' : 'password');
const usesPasskey = computed(() => method.value === 'passkey');

const label = ref('');
const labelError = ref<string | null>(null);
const password = ref('');
const passwordError = ref<string | null>(null);
const termsAccepted = ref(false);
const termsError = ref<string | null>(null);
const busy = ref(false);
const failure = ref<InviteFailure | null>(null);
const wait = useCountdown(ctx.now);
const ceremony = useCeremony();
/** The link was spent and this browser signed in: the form stays disabled from now on. */
const spent = ref(false);

const working = computed(() => busy.value || ceremony.busy.value || spent.value);
const waiting = computed(() => (usesPasskey.value ? ceremony.wait.seconds.value : wait.seconds.value) > 0);

onMounted(() => void inspect());
onBeforeUnmount(() => {
  gone = true;
  inspecting?.abort();
});

/** Asks the server what the token signs up (on mount, and on Retry). */
async function inspect() {
  const token = props.token;
  if (!token || inspectWait.seconds.value > 0) return;
  inspecting?.abort();
  const ctrl = new AbortController();
  inspecting = ctrl;
  phase.value = 'inspecting';
  inspectFailure.value = null;
  try {
    const info = await ctx.auth.inspectInvite(token, ctrl.signal);
    if (gone || inspecting !== ctrl) return;
    invite.value = info;
    if (info.existingAccount) deadEnd('exists');
    else phase.value = 'form';
  } catch (err) {
    if (gone || inspecting !== ctrl) return;
    const out = describeInviteError(err, 'inspect', ctx.now());
    if (typeof out === 'string') return deadEnd(out);
    inspectFailure.value = out;
    inspectWait.start(out.retryAt);
    phase.value = 'unreachable';
  } finally {
    if (inspecting === ctrl) inspecting = null;
  }
}

/** Ends the sign-up for good: the link is dead, or the address has an account. */
function deadEnd(end: InviteDeadEnd) {
  emit('release');
  password.value = '';
  phase.value = end;
}

function retry() {
  acted.value = true;
  void inspect();
}

function switchMethod() {
  if (working.value) return;
  method.value = usesPasskey.value ? 'password' : 'passkey';
  password.value = '';
  passwordError.value = null;
  labelError.value = null;
  failure.value = null;
  ceremony.clear();
}

async function submit() {
  const token = props.token;
  if (working.value || waiting.value || !token) return;
  acted.value = true;
  termsError.value = termsAccepted.value ? null : TERMS_REQUIRED;
  if (usesPasskey.value) labelError.value = passkeyLabelProblem(label.value, false);
  else passwordError.value = newPasswordProblem(password.value);
  if (termsError.value || (usesPasskey.value ? labelError.value : passwordError.value)) return;
  if (usesPasskey.value) await signUpWithPasskey(token);
  else await signUpWithPassword(token);
}

async function signUpWithPasskey(t: string) {
  // How the step failed, beyond what the ceremony shows (useCeremony keeps only its message).
  const seen: { end: InviteDeadEnd | null; refused: boolean } = { end: null, refused: false };
  const ok = await ceremony.run(
    'invite',
    async (signal) => {
      try {
        await ctx.passkeys.signUpWithInvite(t, label.value, signal);
      } catch (err) {
        seen.end = inviteDeadEnd(err);
        seen.refused = invitePasskeysRefused(err);
        throw err;
      }
    },
    // A sign-up that finished after the screen was left still settles the session.
    { evenIfLeft: true },
  );
  if (ok) return enter('invite_joined_passkey');
  if (gone) return;
  if (seen.end) {
    ceremony.clear();
    deadEnd(seen.end);
  } else if (seen.refused) {
    // This server takes no passkey sign-up now; the same link still works with a password.
    ceremony.clear();
    passkeysRefused.value = true;
    passkeyOffered.value = false;
    method.value = 'password';
  }
}

async function signUpWithPassword(t: string) {
  busy.value = true;
  failure.value = null;
  try {
    await ctx.auth.signUpWithInvite(t, password.value);
  } catch (err) {
    busy.value = false;
    if (gone) return;
    const out = describeInviteError(err, 'password', ctx.now());
    if (typeof out === 'string') return deadEnd(out);
    if (out.field === 'password') passwordError.value = out.message;
    else {
      failure.value = out;
      wait.start(out.retryAt);
    }
    return;
  }
  password.value = '';
  busy.value = false;
  await enter('invite_joined');
}

/**
 * The token is spent and the server signed this browser in: on to the dashboard, never back to
 * the form. A late answer after the user left settles the session quietly (useSpentLink).
 */
async function enter(welcome: Welcome) {
  emit('release');
  spent.value = true;
  await spentLink.enter(welcome);
}
</script>

<template>
  <AuthCard v-if="phase === 'inspecting'" testid="invite-inspecting" :form="false">
    <p class="invite-checking" role="status"><span class="spin" aria-hidden="true" />Checking your invitation…</p>
  </AuthCard>

  <AuthCard v-else-if="phase === 'unreachable'" testid="invite-unreachable" :form="false">
    <AuthNotice icon="warn" title="Couldn’t check your invitation" :focus="acted">
      <FormAlert v-if="inspectFailure" :message="inspectFailure.message" :wait-seconds="inspectWait.seconds.value" testid="invite-inspect-error" />
      <button
        type="button"
        class="btn primary login-submit"
        :disabled="inspectWait.seconds.value > 0"
        data-testid="invite-retry"
        @click="retry"
      >
        Try again
      </button>
      <template #links>
        <RouterLink to="/">Back to sign in</RouterLink>
      </template>
    </AuthNotice>
  </AuthCard>

  <AuthCard v-else-if="phase === 'invalid'" testid="invite-invalid" :form="false">
    <AuthNotice icon="warn" tone="crit" title="This invitation link doesn’t work" :focus="acted">
      <p>
        It may have expired or was already used, or a newer invitation replaced it. Ask whoever invited you to send the invitation
        again.
      </p>
      <p>Already have an account? Sign in. Pending project invitations show up after you sign in.</p>
      <template #links>
        <RouterLink to="/" data-testid="invite-invalid-sign-in">Sign in</RouterLink>
        <button type="button" data-testid="invite-invalid-register" @click="emit('leave')">Create an account</button>
      </template>
    </AuthNotice>
  </AuthCard>

  <AuthCard v-else-if="phase === 'exists'" testid="invite-exists" :form="false">
    <AuthNotice icon="users" title="You already have an account" :focus="acted">
      <p data-testid="invite-exists-text">
        You already have a ZeroAggro account for <b data-testid="invite-exists-email">{{ invite?.email }}</b>.
        <template v-if="invite?.kind === 'project'">Sign in to accept your invitation: it waits in the project switcher.</template>
        <template v-else>Sign in with it to continue.</template>
      </p>
      <RouterLink to="/" class="btn primary login-submit" data-testid="invite-exists-sign-in">Sign in</RouterLink>
      <template #links>
        <RouterLink :to="{ name: PUBLIC_ROUTE.forgotPassword }">Forgot your password or lost your passkey?</RouterLink>
      </template>
    </AuthNotice>
  </AuthCard>

  <AuthCard v-else testid="invite" :busy="working" novalidate @submit="submit">
    <h1>Create your account</h1>
    <p class="login-sub"><Icon name="mail" size="sm" /><span>Invitation to ZeroAggro Cloud</span></p>
    <div class="inv-note" data-testid="invite-note">
      <Icon name="users" size="sm" />
      <span v-if="invite?.kind === 'project'">
        <b>You’re invited to a project.</b> Create your account and you’re signed in right away. Then accept the invitation in the
        project switcher.
      </span>
      <span v-else><b>You’re invited to ZeroAggro Cloud.</b> Create your account and you’re signed in right away: no confirmation mail.</span>
    </div>

    <div class="login-field">
      <label :for="emailId">Email</label>
      <span class="locked">
        <input
          :id="emailId"
          :value="invite?.email"
          :title="invite?.email"
          type="email"
          name="email"
          autocomplete="username"
          readonly
          aria-readonly="true"
          :aria-describedby="`${emailId}-help`"
          data-testid="invite-email"
        />
        <Icon name="lock" size="sm" />
      </span>
      <span :id="`${emailId}-help`" class="f-help">From your invitation — can’t be changed here.</span>
    </div>

    <div v-if="passkeysRefused" class="neutral-note" role="status" data-testid="invite-passkeys-refused">
      <Icon name="info" size="sm" /><span>This server doesn’t take passkey sign-ups right now. Choose a password instead.</span>
    </div>

    <PasskeyLabelField
      v-if="usesPasskey"
      v-model="label"
      testid="invite-label"
      :error="labelError"
      :disabled="working"
      @edit="labelError = null"
    />
    <PasswordField
      v-else
      v-model="password"
      label="Password"
      autocomplete="new-password"
      testid="invite-password"
      :help="`At least ${MIN_PASSWORD_LEN} characters. Creating the account signs you in right away.`"
      :error="passwordError"
      :disabled="working"
      @update:model-value="passwordError = null"
    />

    <TermsConsent v-model="termsAccepted" testid="invite" :error="termsError" :disabled="working" @edit="termsError = null" />

    <template v-if="usesPasskey">
      <PasskeyNotice v-if="ceremony.failure.value" :failure="ceremony.failure.value" :wait-seconds="ceremony.wait.seconds.value" testid="invite-error" />
    </template>
    <FormAlert v-else-if="failure" :message="failure.message" :wait-seconds="wait.seconds.value" testid="invite-error" />

    <button type="submit" class="btn primary login-submit" :disabled="working || waiting" data-testid="invite-submit">
      <template v-if="usesPasskey">
        <template v-if="ceremony.busy.value || spent"><span class="spin" aria-hidden="true" />Waiting for your passkey…</template>
        <template v-else><Icon name="passkey" />Create passkey &amp; join</template>
      </template>
      <template v-else>
        <template v-if="busy || spent"><span class="spin" aria-hidden="true" />Creating account…</template>
        <template v-else>Create account &amp; join</template>
      </template>
    </button>
    <span v-if="usesPasskey && ceremony.busy.value" class="f-help" data-testid="invite-waiting">
      Your browser asks where to save it: this device, a password manager, or a security key.
    </span>
    <span v-else-if="usesPasskey" class="f-help">
      No password to remember: you sign in with your fingerprint, face or screen lock, a password manager, or a security key.
    </span>
    <button v-if="passkeyOffered" type="button" class="switch-link" :disabled="working" data-testid="invite-switch" @click="switchMethod">
      {{ usesPasskey ? 'Use a password instead' : 'Use a passkey instead' }}
    </button>
    <div class="login-foot"><span>Already have an account? <RouterLink to="/">Sign in</RouterLink></span></div>
  </AuthCard>
</template>

<style scoped>
.invite-checking { display: flex; align-items: center; gap: 9px; color: var(--fg-2); font-size: 13px; }
.locked { position: relative; display: flex; }
.locked input { flex: 1; min-width: 0; padding-right: 34px; background: var(--surface-2); color: var(--fg); cursor: default; }
.locked .ic { position: absolute; right: 11px; top: 50%; transform: translateY(-50%); color: var(--fg-3); pointer-events: none; }
.sent .btn.primary { text-decoration: none; }
</style>
