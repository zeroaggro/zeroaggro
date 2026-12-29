<script setup lang="ts">
/**
 * Asks for a new verification link (mockup A4). The server answers the same 202 whether or not
 * the email needs one (ADR 0005), so "sent" never says which.
 */
import { ref } from 'vue';
import AuthCard from '../../components/auth/AuthCard.vue';
import FormAlert from '../../components/account/FormAlert.vue';
import AuthNotice from '../../components/account/AuthNotice.vue';
import Icon from '../../components/Icon.vue';
import { useApiContext } from '../../composables/useApi';
import { useCountdown } from '../../composables/useCountdown';
import { describeAccountError, type AccountFailure } from '../../domain/accountForms';

const ctx = useApiContext();
const wait = useCountdown(ctx.now);

const email = ref('');
const busy = ref(false);
const failure = ref<AccountFailure | null>(null);
const sentTo = ref<string | null>(null);

async function submit() {
  if (busy.value || wait.seconds.value > 0) return;
  busy.value = true;
  failure.value = null;
  try {
    await ctx.auth.resendVerification(email.value.trim());
    sentTo.value = email.value.trim();
  } catch (err) {
    failure.value = describeAccountError(err, 'resend', ctx.now());
    wait.start(failure.value.retryAt);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <AuthCard v-if="sentTo !== null" testid="resend-sent" :form="false">
    <AuthNotice icon="mail" title="Check your mail">
      <p>
        If <b data-testid="resend-sent-to">{{ sentTo }}</b> has an account that still needs confirming, we sent a new link. Links from
        earlier mails stop working.
      </p>
      <template #links><RouterLink to="/">Back to sign in</RouterLink></template>
    </AuthNotice>
  </AuthCard>

  <AuthCard v-else testid="resend" :busy="busy" @submit="submit">
    <h1>Resend confirmation</h1>
    <p class="login-sub"><Icon name="mail" size="sm" /><span>For accounts that are not confirmed yet</span></p>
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
        data-testid="resend-email"
      />
    </label>
    <FormAlert v-if="failure" :message="failure.message" :wait-seconds="wait.seconds.value" testid="resend-error" />
    <button type="submit" class="btn primary login-submit" :disabled="busy || wait.seconds.value > 0" data-testid="resend-submit">
      <span v-if="busy" class="spin" aria-hidden="true" />Send a new link
    </button>
    <div class="login-foot"><span><RouterLink to="/">Back to sign in</RouterLink></span></div>
  </AuthCard>
</template>
