<script setup lang="ts">
/**
 * Confirms a sign-up (mockup A3), then signs in; Root shows the dashboard with the welcome. The
 * mail links here (`/#/verify`, alias `/#/verify-email`) with `?token=`; the view takes the token
 * into memory and drops it from the address bar. Without a usable token it asks for one to be
 * pasted (the mail has it, and a pasted link works too).
 *
 * Two ways to confirm, as the sign-up chose (#238): `password` with the email and password chosen
 * at sign-up (ADR 0005), or `passkey` (the link says `mode=passkey`), which creates the account's
 * first passkey. A pasted link switches to the mode it names; with a bare token the user picks.
 * Passkey mode exists only where the cloud has passkeys.
 */
import { computed, ref } from 'vue';
import { useRoute } from 'vue-router';
import AuthCard from '../../components/auth/AuthCard.vue';
import PasskeyLabelField from '../../components/auth/PasskeyLabelField.vue';
import PasskeyNotice from '../../components/auth/PasskeyNotice.vue';
import SignupSteps from '../../components/auth/SignupSteps.vue';
import PasswordField from '../../components/account/PasswordField.vue';
import FormAlert from '../../components/account/FormAlert.vue';
import Icon from '../../components/Icon.vue';
import { useApiContext, useSession } from '../../composables/useApi';
import { useCeremony } from '../../composables/useCeremony';
import { useCountdown } from '../../composables/useCountdown';
import { useLinkToken } from '../../composables/useLinkToken';
import { useSpentLink } from '../../composables/useSpentLink';
import { describeAccountError, findVerifyToken, maskToken, type AccountFailure } from '../../domain/accountForms';
import { passkeyLabelProblem, pastedVerifyMode, PASSKEYS_UNSUPPORTED, verifyModeOf, type VerifyMode } from '../../domain/passkeys';
import { PUBLIC_ROUTE } from '../../router/publicRoutes';

const BAD_TOKEN = 'That isn’t a verification token. Copy it from the mail; it starts with za_v_.';

const ctx = useApiContext();
const session = useSession();
const wait = useCountdown(ctx.now);
const ceremony = useCeremony();
const spentLink = useSpentLink();

const passkeysOn = ctx.capabilities.passkeys;
const passkeyReady = ctx.passkeys.supported();
const mode = ref<VerifyMode>(passkeysOn ? verifyModeOf(useRoute().query.mode) : 'password');
const usesPasskey = computed(() => mode.value === 'passkey');

// Read once, then dropped from the address bar and the history entry.
const linkToken = useLinkToken(findVerifyToken);
const pasted = ref('');
const tokenError = ref<string | null>(null);
const email = ref('');
const password = ref('');
const label = ref('');
const labelError = ref<string | null>(null);
const busy = ref(false);
const failure = ref<AccountFailure | null>(null);
/** The passkey finish succeeded: the link is used up, so the form stays disabled. */
const spent = ref(false);

const token = computed(() => linkToken ?? findVerifyToken(pasted.value));
const working = computed(() => busy.value || ceremony.busy.value || spent.value);

function onPaste() {
  tokenError.value = null;
  const named = pastedVerifyMode(pasted.value);
  if (named && passkeysOn) mode.value = named;
}

function switchMode(to: VerifyMode) {
  mode.value = to;
  failure.value = null;
  ceremony.clear();
}

async function submit() {
  if (working.value || !session) return;
  if (!token.value) {
    tokenError.value = BAD_TOKEN;
    return;
  }
  if (usesPasskey.value) await createPasskey(token.value);
  else await confirmWithPassword(token.value);
}

async function createPasskey(t: string) {
  labelError.value = passkeyLabelProblem(label.value, false);
  if (labelError.value || !passkeyReady) return;
  const ok = await ceremony.run('verify', (signal) => ctx.passkeys.verifySignup(t, label.value, signal), { evenIfLeft: true });
  if (!ok || !session) return;
  // The link is spent and this browser signed in: never back to its form, even if /me fails now.
  spent.value = true;
  await spentLink.enter('passkey_verified');
}

async function confirmWithPassword(t: string) {
  if (wait.seconds.value > 0) return;
  busy.value = true;
  failure.value = null;
  try {
    await session!.verifyEmail({ email: email.value.trim(), password: password.value, token: t });
    password.value = '';
  } catch (err) {
    failure.value = describeAccountError(err, 'verify', ctx.now());
    wait.start(failure.value.retryAt);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <AuthCard testid="verify" :busy="working" @submit="submit">
    <h1>Confirm your email</h1>
    <p class="login-sub"><Icon name="cloud" size="sm" /><span>ZeroAggro Cloud</span></p>
    <div v-if="linkToken" class="tok" data-testid="verify-link-token">
      <Icon name="check" size="sm" /><span>Token from your link <code>{{ maskToken(linkToken) }}</code></span>
    </div>
    <label v-else class="login-field" :class="{ bad: !!tokenError }">
      <span>Verification token</span>
      <input
        v-model="pasted"
        type="text"
        name="token"
        class="mono"
        placeholder="za_v_…"
        autocomplete="off"
        spellcheck="false"
        autocapitalize="off"
        required
        :disabled="ceremony.busy.value"
        data-testid="verify-token"
        @input="onPaste"
      />
      <span v-if="tokenError" class="f-err" data-testid="verify-token-error"><Icon name="warn" size="sm" /><span>{{ tokenError }}</span></span>
      <span v-else class="f-help">Paste the token from the mail, or open the mail’s link again.</span>
    </label>

    <template v-if="usesPasskey">
      <SignupSteps :on="2" />
      <p class="f-help verify-lead">Your link confirms the address. Create your passkey to finish: from now on it is how you sign in.</p>
      <div v-if="!passkeyReady" class="neutral-note" data-testid="verify-passkey-unsupported">
        <Icon name="info" size="sm" /><span>{{ PASSKEYS_UNSUPPORTED }}</span>
      </div>
      <PasskeyLabelField v-model="label" testid="verify-label" :error="labelError" :disabled="ceremony.busy.value" @edit="labelError = null" />
      <PasskeyNotice v-if="ceremony.failure.value" :failure="ceremony.failure.value" :wait-seconds="ceremony.wait.seconds.value" testid="verify-error" />
      <button
        type="submit"
        class="btn primary login-submit"
        :disabled="ceremony.busy.value || spent || ceremony.wait.seconds.value > 0 || !passkeyReady"
        data-testid="verify-submit"
      >
        <template v-if="ceremony.busy.value"><span class="spin" aria-hidden="true"></span>Waiting for your passkey…</template>
        <template v-else><Icon name="passkey" />Create passkey &amp; sign in</template>
      </button>
      <span v-if="ceremony.busy.value" class="f-help" data-testid="verify-waiting">
        Your browser asks where to save it: this device, a password manager, or a security key.
      </span>
    </template>

    <template v-else>
      <label class="login-field">
        <span>Email</span>
        <input
          v-model="email"
          type="email"
          name="email"
          autocomplete="username"
          placeholder="The address you signed up with"
          required
          data-testid="verify-email"
        />
      </label>
      <PasswordField
        v-model="password"
        label="Password"
        autocomplete="current-password"
        testid="verify-password"
        help="The password you chose at sign-up."
      />
      <FormAlert v-if="failure" :message="failure.message" :wait-seconds="wait.seconds.value" testid="verify-error">
        <template v-if="failure.offerNewLink">
          {{ ' ' }}<RouterLink :to="{ name: PUBLIC_ROUTE.resendVerification }">Get a new link</RouterLink>
        </template>
      </FormAlert>
      <button type="submit" class="btn primary login-submit" :disabled="busy || wait.seconds.value > 0" data-testid="verify-submit">
        <span v-if="busy" class="spin" aria-hidden="true" />{{ busy ? 'Confirming…' : 'Confirm and sign in' }}
      </button>
    </template>

    <div class="login-foot">
      <span>Link expired? <RouterLink :to="{ name: PUBLIC_ROUTE.resendVerification }">Send a new one</RouterLink></span>
      <span v-if="passkeysOn && !linkToken && usesPasskey">
        Signed up with a password?
        <button type="button" class="pk-link" data-testid="verify-use-password" @click="switchMode('password')">Confirm with your password</button>
      </span>
      <span v-else-if="passkeysOn && !linkToken">
        Signed up with a passkey?
        <button type="button" class="pk-link" data-testid="verify-use-passkey" @click="switchMode('passkey')">Create your passkey instead</button>
      </span>
    </div>
  </AuthCard>
</template>

<style scoped>
.verify-lead { font-size: 12.5px; color: var(--fg-2); }
</style>
