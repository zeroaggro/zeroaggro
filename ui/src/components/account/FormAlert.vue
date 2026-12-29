<script setup lang="ts">
/**
 * The red line under a form: a failure, plus the Retry-After countdown while one runs. The
 * default slot adds a follow-up after both (e.g. a link to get a new mail). `lead` is an
 * emphasized first sentence.
 */
import { computed } from 'vue';
import { waitParts } from '../../domain/password';
import Icon from '../Icon.vue';

const props = defineProps<{ message: string; waitSeconds: number; testid: string; lead?: string }>();
const wait = computed(() => waitParts(props.waitSeconds));
</script>

<template>
  <div class="login-error">
    <Icon name="warn" size="sm" />
    <span>
      <span role="alert" :data-testid="testid"><template v-if="lead"><b>{{ lead }}</b>{{ ' ' }}</template>{{ message }}</span>
      <!-- Outside the alert: a ticking counter would be re-announced every second. -->
      <span v-if="waitSeconds > 0" :data-testid="`${testid}-wait`"> Try again in <b>{{ wait.n }}</b> {{ wait.unit }}.</span>
      <slot />
    </span>
  </div>
</template>
