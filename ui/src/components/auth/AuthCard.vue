<script setup lang="ts">
/**
 * The logged-out card of every account screen (sign-in, sign-up, verify, resend, forgot and
 * reset password): the page, the brand, then the screen's content. As a form it submits on
 * Enter and reports `busy` to assistive tech; `novalidate` leaves field checks to the screen.
 * On the cloud the legal links sit below the card (§ 5 DDG); a relay never shows them.
 */
import { computed } from 'vue';
import { useSession } from '../../composables/useApi';
import BrandMark from '../BrandMark.vue';
import LegalLinks from '../LegalLinks.vue';

withDefaults(defineProps<{ testid: string; form?: boolean; busy?: boolean; novalidate?: boolean }>(), {
  form: true,
  busy: false,
  novalidate: false,
});
const emit = defineEmits<{ submit: [] }>();

const session = useSession();
const onCloud = computed(() => session?.state.server?.kind === 'cloud');
</script>

<template>
  <main class="login" :data-testid="testid">
    <form v-if="form" class="login-card" :aria-busy="busy" :novalidate="novalidate" @submit.prevent="emit('submit')">
      <div class="login-brand"><BrandMark /><span class="word"><span>Zero</span>Aggro</span></div>
      <slot />
    </form>
    <div v-else class="login-card">
      <div class="login-brand"><BrandMark /><span class="word"><span>Zero</span>Aggro</span></div>
      <slot />
    </div>
    <LegalLinks v-if="onCloud" class="login-legal" />
  </main>
</template>
