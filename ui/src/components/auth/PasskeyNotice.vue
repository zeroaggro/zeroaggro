<script setup lang="ts">
/**
 * What a failed passkey step tells the user (domain/passkeys.ts PasskeyFailure): a calm note
 * when the browser prompt was cancelled or timed out ("Cancelled is not an error", mockup), the
 * red line otherwise, with its follow-up link and the Retry-After countdown.
 */
import { PUBLIC_ROUTE } from '../../router/publicRoutes';
import type { PasskeyFailure } from '../../domain/passkeys';
import FormAlert from '../account/FormAlert.vue';
import Icon from '../Icon.vue';

defineProps<{ failure: PasskeyFailure; waitSeconds: number; testid: string }>();

const LINKS = {
  recover: { to: PUBLIC_ROUTE.forgotPassword, text: 'Recover your account' },
  new_verify_link: { to: PUBLIC_ROUTE.resendVerification, text: 'Get a new link' },
  new_reset_link: { to: PUBLIC_ROUTE.forgotPassword, text: 'Ask for a new link' },
} as const;
</script>

<template>
  <div v-if="failure.tone === 'neutral'" class="neutral-note" role="status" :data-testid="`${testid}-cancelled`">
    <Icon name="info" size="sm" />
    <span><b>{{ failure.lead }}</b><template v-if="failure.message">{{ ' ' }}{{ failure.message }}</template></span>
  </div>
  <FormAlert v-else :message="failure.message" :wait-seconds="waitSeconds" :testid="testid">
    <template v-if="failure.link">
      {{ ' ' }}<RouterLink :to="{ name: LINKS[failure.link].to }" :data-testid="`${testid}-link`">{{ LINKS[failure.link].text }}</RouterLink>
    </template>
  </FormAlert>
</template>
