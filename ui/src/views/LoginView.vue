<script setup lang="ts">
/**
 * Sign-in for http mode. The form follows GET /api/v1/server `login`: the relay's admin token or
 * the cloud's email + password. Credentials live only in this component's memory until the one
 * login request; they are cleared on success and never written to any browser storage. On the
 * cloud it links to sign-up, resending the confirmation, and (once #81's route exists) the
 * password reset. A cloud with passkeys (#238, mockup A1) leads with "Sign in with a passkey"
 * (discoverable: no email) above the password form; the relay's form never changes.
 */
import { computed, ref } from 'vue';
import { useRouter } from 'vue-router';
import type { Credentials } from '../api/auth';
import AuthCard from '../components/auth/AuthCard.vue';
import PasswordField from '../components/account/PasswordField.vue';
import FormAlert from '../components/account/FormAlert.vue';
import Icon from '../components/Icon.vue';
import PasskeyNotice from '../components/auth/PasskeyNotice.vue';
import { useApiContext } from '../composables/useApi';
import { useCeremony } from '../composables/useCeremony';
import { useCountdown } from '../composables/useCountdown';
import { describeLoginError, loginNoticeText, type LoginFailure } from '../domain/login';
import { PUBLIC_ROUTE } from '../router/publicRoutes';
import type { Session } from '../state/session';

const props = defineProps<{ session: Session }>();
const ctx = useApiContext();
const router = useRouter();

const server = computed(() => props.session.state.server);
const method = computed(() => server.value?.login ?? 'password');
const isRelay = computed(() => server.value?.kind === 'relay');
const isCloud = computed(() => server.value?.kind === 'cloud');
const canResetPassword = computed(() => isCloud.value && router.hasRoute(PUBLIC_ROUTE.forgotPassword));
const offersPasskey = computed(() => isCloud.value && method.value === 'password' && server.value?.passkeys === true);
const passkeyReady = ctx.passkeys.supported();

const email = ref('');
const password = ref('');
const adminToken = ref('');
const busy = ref(false);
const failure = ref<LoginFailure | null>(null);
const wait = useCountdown(ctx.now);

const notice = computed(() => loginNoticeText(props.session.state.notice));
const passkey = useCeremony();

async function passkeySignIn() {
  if (busy.value) return;
  failure.value = null;
  await passkey.run('sign_in', async (signal) => {
    await ctx.passkeys.signIn(signal);
    await props.session.completeSignIn('passkey_signed_in');
  });
}

function credentials(): Credentials {
  return method.value === 'admin_token'
    ? { method: 'admin_token', adminToken: adminToken.value }
    : { method: 'password', email: email.value.trim(), password: password.value };
}

async function submit() {
  if (busy.value || passkey.busy.value || wait.seconds.value > 0) return;
  busy.value = true;
  failure.value = null;
  passkey.clear();
  try {
    await props.session.login(credentials());
    email.value = '';
    password.value = '';
    adminToken.value = '';
  } catch (err) {
    failure.value = describeLoginError(err, method.value, ctx.now());
    wait.start(failure.value.retryAt);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <AuthCard testid="login" :busy="busy" @submit="submit">
    <h1>Sign in</h1>
    <p class="login-sub">
      <Icon :name="isRelay ? 'lan' : 'cloud'" size="sm" />
      <span v-if="isRelay">Local Relay · use the relay’s admin token</span>
      <span v-else>ZeroAggro Cloud</span>
    </p>
    <p v-if="notice" class="login-note" role="status" data-testid="login-notice"><template v-if="notice.lead"><b>{{ notice.lead }}</b>{{ ' ' }}</template>{{ notice.text }}</p>

    <template v-if="offersPasskey">
      <div v-if="!passkeyReady" class="neutral-note" data-testid="login-passkey-unsupported">
        <Icon name="info" size="sm" />
        <span>This browser can’t use passkeys. Sign in with your email and password, or open ZeroAggro in a current browser.</span>
      </div>
      <template v-else>
        <div class="pk-cta">
          <button
            type="button"
            class="btn primary login-submit"
            :disabled="passkey.busy.value || busy || passkey.wait.seconds.value > 0"
            data-testid="login-passkey"
            @click="passkeySignIn"
          >
            <template v-if="passkey.busy.value"><span class="spin" aria-hidden="true"></span>Waiting for your passkey…</template>
            <template v-else><Icon name="passkey" />Sign in with a passkey</template>
          </button>
          <span v-if="passkey.busy.value" class="f-help" data-testid="login-passkey-waiting">
            Confirm in the prompt of your browser or password manager, or touch your security key.
          </span>
          <span v-else class="f-help">
            No email needed.
            <RouterLink v-if="canResetPassword" :to="{ name: PUBLIC_ROUTE.forgotPassword }" data-testid="login-passkey-lost">Lost your passkey?</RouterLink>
          </span>
        </div>
        <PasskeyNotice v-if="passkey.failure.value" :failure="passkey.failure.value" :wait-seconds="passkey.wait.seconds.value" testid="login-passkey-error" />
      </template>
      <div class="or" role="separator"><span>or with your password</span></div>
    </template>

    <fieldset v-if="method === 'password'" class="pk-fs" :disabled="passkey.busy.value">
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
          data-testid="login-email"
        />
      </label>
      <PasswordField v-model="password" label="Password" autocomplete="current-password" testid="login-password">
        <template v-if="canResetPassword" #aside>
          <RouterLink :to="{ name: PUBLIC_ROUTE.forgotPassword }" data-testid="login-forgot">Forgot password?</RouterLink>
        </template>
      </PasswordField>
      <FormAlert v-if="failure" :message="failure.message" :wait-seconds="wait.seconds.value" testid="login-error" />
      <button
        type="submit"
        :class="['btn', 'login-submit', { primary: !offersPasskey || !passkeyReady }]"
        :disabled="busy || wait.seconds.value > 0"
        data-testid="login-submit"
      >
        {{ busy ? 'Signing in…' : 'Sign in' }}
      </button>
    </fieldset>
    <template v-else>
    <label class="login-field">
      <span>Admin token</span>
      <input
        v-model="adminToken"
        type="password"
        name="admin_token"
        autocomplete="current-password"
        spellcheck="false"
        autocapitalize="off"
        required
        autofocus
        data-testid="login-token"
      />
    </label>

    <FormAlert v-if="failure" :message="failure.message" :wait-seconds="wait.seconds.value" testid="login-error" />

    <button type="submit" class="btn primary login-submit" :disabled="busy || wait.seconds.value > 0" data-testid="login-submit">
      {{ busy ? 'Signing in…' : 'Sign in' }}
    </button>
    </template>

    <div v-if="isCloud && method === 'password'" class="login-foot" data-testid="login-foot">
      <span>New to ZeroAggro? <RouterLink :to="{ name: PUBLIC_ROUTE.register }" data-testid="login-register">Create an account</RouterLink></span>
      <span class="hint">
        <Icon name="mail" size="sm" />
        <span>
          Just signed up? Confirm your address with the link in the mail first.
          <RouterLink :to="{ name: PUBLIC_ROUTE.resendVerification }" data-testid="login-resend">Resend it</RouterLink>
        </span>
      </span>
    </div>
  </AuthCard>
</template>
