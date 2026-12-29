<script setup lang="ts">
/**
 * Cloud sign-up (mockup A2). The server answers the same 202 whether or not the email has an
 * account (ADR 0005), and with sign-up closed whether or not it has a pending invitation (#108):
 * "sent" never says which, the mail does; the cloud no longer refuses sign-up outright (403).
 * An older invitation mail links here with `?email=` only (in the URL fragment, never sent to a
 * server), which prefills the address. The password stays in this component's memory, never in storage,
 * and is cleared once the form is done. The Terms must be accepted explicitly (§ 305 Abs. 2 BGB):
 * an unticked box blocks the request and says why.
 *
 * Passkey sign-up (#238, mockup A2): where the cloud allows passkey-only accounts and the browser
 * can run passkeys, the form leads with "Continue with passkey" (email only; the passkey is
 * created after the mailed link is opened, A3), with "Use a password instead" as the way back.
 *
 * Invite-link sign-up (#244): an invitation mail now links here with `?invite=za_i_…` too. The
 * router took the token out of the address bar before this view mounted (router/linkSecrets.ts);
 * this view holds it, and InviteSignup signs the invited address up straight away (no second
 * mail), releasing the token once it is spent or refused. Without `invite` this view is the open
 * sign-up above, also for an older `?email=`-only invitation link. "Create an account" on a dead
 * invitation opens that form empty: the link's `email` is not the server's word.
 */
import { computed, ref } from 'vue';
import { useRoute } from 'vue-router';
import AuthCard from '../../components/auth/AuthCard.vue';
import PasswordField from '../../components/account/PasswordField.vue';
import FormAlert from '../../components/account/FormAlert.vue';
import AuthNotice from '../../components/account/AuthNotice.vue';
import Icon from '../../components/Icon.vue';
import InviteSignup from '../../components/auth/InviteSignup.vue';
import SignupSteps from '../../components/auth/SignupSteps.vue';
import TermsConsent from '../../components/auth/TermsConsent.vue';
import { useApiContext } from '../../composables/useApi';
import { useCountdown } from '../../composables/useCountdown';
import { useLinkSecret } from '../../composables/useLinkToken';
import { describeAccountError, findInviteToken, type AccountFailure } from '../../domain/accountForms';
import { MIN_PASSWORD_LEN, newPasswordProblem } from '../../domain/password';
import { TERMS_REQUIRED } from '../../domain/legal';
import { PUBLIC_ROUTE } from '../../router/publicRoutes';

const ctx = useApiContext();
const wait = useCountdown(ctx.now);

const route = useRoute();
const invitation = useLinkSecret();
/** The link carried `?invite=` (well-formed or not): the invite sign-up shows instead of the form. */
const inviteLink = ref(invitation !== null);
/** The one copy of the invite token (null when malformed), released once spent or refused. */
const inviteToken = ref(invitation ? findInviteToken(invitation.raw) : null);

const prefill = invitation === null ? route.query.email : undefined;
const email = ref(typeof prefill === 'string' ? prefill.trim() : '');
/** Came from an invitation mail: the address must stay the invited one. */
const invited = email.value !== '';
/** Passkey sign-up is offered: the server allows passkey-only accounts and the browser can. */
const passkeyOffered = ctx.capabilities.passkeys && ctx.capabilities.passwordlessSignup && ctx.passkeys.supported();
const method = ref<'passkey' | 'password'>(passkeyOffered ? 'passkey' : 'password');
const sentMethod = ref<'passkey' | 'password'>('password');
const usesPasskey = computed(() => method.value === 'passkey');
const password = ref('');
const passwordError = ref<string | null>(null);
const termsAccepted = ref(false);
const termsError = ref<string | null>(null);
const busy = ref(false);
const failure = ref<AccountFailure | null>(null);
const state = ref<'form' | 'sent'>('form');
const sentTo = ref('');

async function submit() {
  if (busy.value || wait.seconds.value > 0) return;
  passwordError.value = usesPasskey.value ? null : newPasswordProblem(password.value);
  termsError.value = termsAccepted.value ? null : TERMS_REQUIRED;
  if (passwordError.value || termsError.value) return;
  busy.value = true;
  failure.value = null;
  // What was sent, not what the fields hold once the answer arrives (they stay editable).
  const to = email.value.trim();
  const how = method.value;
  try {
    if (how === 'passkey') await ctx.auth.registerWithPasskey(to);
    else await ctx.auth.register(to, password.value);
    sentMethod.value = how;
    sentTo.value = to;
    password.value = '';
    state.value = 'sent';
  } catch (err) {
    failure.value = describeAccountError(err, 'register', ctx.now());
    wait.start(failure.value.retryAt);
  } finally {
    busy.value = false;
  }
}

function switchMethod() {
  method.value = usesPasskey.value ? 'password' : 'passkey';
  password.value = '';
  passwordError.value = null;
  failure.value = null;
}
</script>

<template>
  <InviteSignup v-if="inviteLink" :token="inviteToken" @release="inviteToken = null" @leave="inviteLink = false" />

  <AuthCard v-else-if="state === 'sent'" testid="register-sent" :form="false">
    <AuthNotice icon="mail" title="Check your mail">
      <p v-if="sentMethod === 'passkey'" data-testid="register-sent-text">
        If <b data-testid="register-sent-to">{{ sentTo }}</b> can be used for a ZeroAggro account, we sent a mail there. Open its link
        to <b>create your passkey</b> and sign in.
      </p>
      <p v-else data-testid="register-sent-text">
        If <b data-testid="register-sent-to">{{ sentTo }}</b> can be used for a ZeroAggro account, we sent a mail there. Open its link
        and confirm with the password you just chose.
      </p>
      <SignupSteps v-if="sentMethod === 'passkey'" :on="1" />
      <p class="login-note">
        The link works for <b>24 hours</b>.<template v-if="sentMethod === 'passkey'"> Open it on the device that should hold your passkey.</template> Nothing arrived? Check spam, then ask for a new one. If the address already has an account, or
        this server takes sign-ups by invitation only and the address has none, the mail says so.
      </p>
      <template #links>
        <RouterLink :to="{ name: PUBLIC_ROUTE.resendVerification }">Send a new link</RouterLink>
        <RouterLink to="/">Back to sign in</RouterLink>
      </template>
    </AuthNotice>
  </AuthCard>

  <AuthCard v-else testid="register" :busy="busy" @submit="submit">
    <h1>Create account</h1>
    <p class="login-sub"><Icon name="cloud" size="sm" /><span>ZeroAggro Cloud · free for private projects</span></p>
    <div v-if="invited" class="inv-note" data-testid="register-invite-note">
      <Icon name="users" size="sm" />
      <span>
        <b>Invited to a project?</b> This address comes from your invitation link. Keep it: the invitation waits for exactly this address
        and shows up after you sign in.
      </span>
    </div>
    <label class="login-field">
      <span>Email</span>
      <input
        v-model="email"
        type="email"
        name="email"
        autocomplete="username"
        placeholder="you@example.com"
        required
        autofocus
        data-testid="register-email"
        :aria-describedby="usesPasskey ? 'register-email-help' : undefined"
      />
      <span v-if="usesPasskey" id="register-email-help" class="f-help">We mail you a link first. You create your passkey after opening it.</span>
    </label>
    <PasswordField
      v-if="!usesPasskey"
      v-model="password"
      label="Password"
      autocomplete="new-password"
      testid="register-password"
      :help="`At least ${MIN_PASSWORD_LEN} characters. You need it again to confirm your address.`"
      :error="passwordError"
      @update:model-value="passwordError = null"
    />
    <TermsConsent v-model="termsAccepted" testid="register" :error="termsError" @edit="termsError = null" />
    <FormAlert v-if="failure" :message="failure.message" :wait-seconds="wait.seconds.value" testid="register-error" />
    <button type="submit" class="btn primary login-submit" :disabled="busy || wait.seconds.value > 0" data-testid="register-submit">
      <span v-if="busy" class="spin" aria-hidden="true" />
      <template v-if="usesPasskey"><Icon v-if="!busy" name="passkey" />{{ busy ? 'Sending the link…' : 'Continue with passkey' }}</template>
      <template v-else>{{ busy ? 'Creating account…' : 'Create account' }}</template>
    </button>
    <template v-if="usesPasskey">
      <SignupSteps :on="1" />
      <span class="f-help">
        No password to remember: you sign in with your fingerprint, face or screen lock, a password manager, or a security key.
      </span>
    </template>
    <button v-if="passkeyOffered" type="button" class="switch-link" data-testid="register-switch" @click="switchMethod">
      {{ usesPasskey ? 'Use a password instead' : 'Use a passkey instead' }}
    </button>
    <p v-if="!invited" class="login-note" data-testid="register-invite-hint">Invited to a project? Use the address the invitation was sent to.</p>
    <div class="login-foot"><span>Already have an account? <RouterLink to="/">Sign in</RouterLink></span></div>
  </AuthCard>
</template>
