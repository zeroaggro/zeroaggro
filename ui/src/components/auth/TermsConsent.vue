<script setup lang="ts">
/**
 * The Terms box of every sign-up form: the Terms of Service must be accepted explicitly (§ 305
 * Abs. 2 BGB), so the form refuses to submit while it is unticked and shows `error` (domain/legal.ts
 * TERMS_REQUIRED) below it. Ticking or unticking emits `edit`, so the form can clear the error.
 * Test IDs: `<testid>-terms`, `-terms-link`, `-privacy-link`, `-terms-error`.
 */
import { LEGAL, LEGAL_REL } from '../../domain/legal';
import Icon from '../Icon.vue';

const accepted = defineModel<boolean>({ required: true });
const props = defineProps<{ testid: string; error?: string | null; disabled?: boolean }>();
const emit = defineEmits<{ edit: [] }>();
const errorId = `${props.testid}-terms-error`;
</script>

<template>
  <div class="terms">
    <label class="chk">
      <input
        v-model="accepted"
        type="checkbox"
        name="terms"
        aria-required="true"
        :disabled="disabled"
        :aria-invalid="error ? 'true' : undefined"
        :aria-describedby="error ? errorId : undefined"
        :data-testid="`${testid}-terms`"
        @change="emit('edit')"
      />
      <span>
        I accept the
        <a :href="LEGAL.terms.href" target="_blank" :rel="LEGAL_REL" :data-testid="`${testid}-terms-link`">Terms of Service</a>
        and have read the
        <a :href="LEGAL.privacy.href" target="_blank" :rel="LEGAL_REL" :data-testid="`${testid}-privacy-link`">Privacy Policy</a>.
      </span>
    </label>
    <span v-if="error" :id="errorId" class="f-err" role="alert" :data-testid="`${testid}-terms-error`">
      <Icon name="warn" size="sm" /><span>{{ error }}</span>
    </span>
  </div>
</template>

<style scoped>
.terms .chk a { text-decoration: underline; text-underline-offset: 2px; }
</style>
