<script setup lang="ts">
/**
 * Forgot password (mockup C1, cloud only). Every accepted request is the same 202, so the result
 * is always one neutral "Check your mail" notice that echoes only what the user typed. Routed at
 * `/forgot-password` (router/publicRoutes.ts), also while signed in; the back link goes to `/`,
 * which is the sign-in view, or the dashboard for a signed-in browser (and says so).
 */
import { computed, ref } from 'vue';
import { useRouter } from 'vue-router';
import AuthCard from '../components/auth/AuthCard.vue';
import Icon from '../components/Icon.vue';
import AuthNotice from '../components/account/AuthNotice.vue';
import FormAlert from '../components/account/FormAlert.vue';
import { useApiContext, useSession } from '../composables/useApi';
import { useCountdown } from '../composables/useCountdown';
import { backLabel, describePasswordError, type PasswordFailure } from '../domain/password';

const ctx = useApiContext();
const router = useRouter();
const session = useSession();
const backText = computed(() => backLabel(session?.state.phase === 'ready'));
/** With passkeys (#238, mockup A4) the same link also recovers a lost passkey: "Recover your account". */
const recovers = ctx.capabilities.passkeys;

const email = ref('');
const sentTo = ref<string | null>(null);
const busy = ref(false);
const failure = ref<PasswordFailure | null>(null);
const { seconds: waitSec, start: startWait } = useCountdown(ctx.now);

const emailError = computed(() => (failure.value?.kind === 'field' ? failure.value.message : null));
const formError = computed(() => (failure.value?.kind === 'form' ? failure.value.message : null));
const blocked = computed(() => busy.value || waitSec.value > 0);

function back() {
  void router.push('/');
}

async function submit() {
  if (blocked.value) return;
  const address = email.value.trim();
  busy.value = true;
  failure.value = null;
  try {
    await ctx.auth.forgotPassword(address);
    sentTo.value = address;
  } catch (err) {
    const f = describePasswordError('forgot', err, ctx.now());
    failure.value = f;
    startWait(f.kind === 'form' ? f.retryAt : null);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <AuthCard v-if="sentTo !== null" testid="forgot-password" :form="false">
    <AuthNotice icon="mail" title="Check your mail" data-testid="forgot-sent">
      <p v-if="recovers">
        If an account uses <b data-testid="forgot-sent-email">{{ sentTo }}</b>, we sent a recovery link. It lets you create a new passkey or
        set a new password, works once and expires within an hour.
      </p>
      <p v-else>
        If an account uses <b data-testid="forgot-sent-email">{{ sentTo }}</b>, we sent a link to set a new password. It works once and
        expires within an hour.
      </p>
      <template #links>
        <button type="button" data-testid="forgot-back" @click="back">{{ backText }}</button>
      </template>
    </AuthNotice>
  </AuthCard>

  <AuthCard v-else testid="forgot-password" :busy="busy" novalidate @submit="submit">
    <template v-if="recovers">
      <h1>Recover your account</h1>
      <p class="login-sub"><Icon name="cloud" size="sm" /><span>ZeroAggro Cloud</span></p>
      <p class="f-lead" data-testid="forgot-lead">
        <b>Forgot your password or lost your passkey?</b> Enter your account’s email. We’ll mail you a link to create a new passkey or set a
        new password.
      </p>
    </template>
    <template v-else>
      <h1>Forgot your password?</h1>
      <p class="login-sub"><Icon name="cloud" size="sm" /><span>ZeroAggro Cloud</span></p>
      <p class="f-lead">Enter your account’s email. We’ll mail you a link to set a new password.</p>
    </template>

    <label class="login-field" :class="{ bad: !!emailError }">
      <span>Email</span>
      <input
        v-model="email"
        type="email"
        name="email"
        autocomplete="username"
        placeholder="you@example.com"
        required
        autofocus
        :aria-invalid="emailError ? 'true' : undefined"
        data-testid="forgot-email"
      />
      <span v-if="emailError" class="f-err" data-testid="forgot-email-error"><Icon name="warn" size="sm" /><span>{{ emailError }}</span></span>
    </label>

    <FormAlert v-if="formError" :message="formError" :wait-seconds="waitSec" testid="forgot-error" />

    <button type="submit" class="btn primary login-submit" :disabled="blocked" data-testid="forgot-submit">
      {{ busy ? 'Sending…' : recovers ? 'Send recovery link' : 'Send reset link' }}
    </button>
    <div class="login-foot">
      <button type="button" class="link" data-testid="forgot-back" @click="back">{{ backText }}</button>
    </div>
  </AuthCard>
</template>

<style scoped>
.f-lead { font-size: 12.5px; color: var(--fg-2); line-height: 1.5; }
.f-lead b { color: var(--fg); font-weight: 600; }
.login-foot { font-size: 12.5px; }
.link { color: var(--fg-2); text-decoration: underline; text-underline-offset: 2px; }
.link:hover { color: var(--fg); }
</style>
