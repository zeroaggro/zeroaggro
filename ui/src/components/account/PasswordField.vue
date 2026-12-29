<script setup lang="ts">
/**
 * One password input with a show-password toggle (instead of a repeat field, so typos are
 * visible). The value lives only in the parent's component state; it is never stored.
 */
import { ref, useId } from 'vue';
import Icon from '../Icon.vue';

defineProps<{
  label: string;
  autocomplete: 'current-password' | 'new-password';
  /** Shown under the input in red; replaces `help`. */
  error?: string | null;
  help?: string;
  testid?: string;
  disabled?: boolean;
}>();
const value = defineModel<string>({ required: true });

const shown = ref(false);
const id = useId();
</script>

<template>
  <div class="login-field" :class="{ bad: !!error }">
    <span class="f-row"><label :for="id">{{ label }}</label><slot name="aside" /></span>
    <span class="pw">
      <input
        :id="id"
        v-model="value"
        :type="shown ? 'text' : 'password'"
        :autocomplete="autocomplete"
        :aria-invalid="error ? 'true' : undefined"
        :aria-describedby="error || help ? `${id}-hint` : undefined"
        spellcheck="false"
        autocapitalize="off"
        required
        :disabled="disabled"
        :data-testid="testid"
      />
      <button
        type="button"
        class="icon-btn"
        :aria-label="shown ? 'Hide password' : 'Show password'"
        :title="shown ? 'Hide password' : 'Show password'"
        :aria-pressed="shown"
        :data-testid="testid ? `${testid}-toggle` : undefined"
        @click="shown = !shown"
      >
        <Icon :name="shown ? 'eyeOff' : 'eye'" />
      </button>
    </span>
    <span v-if="error" :id="`${id}-hint`" class="f-err" :data-testid="testid ? `${testid}-error` : undefined">
      <Icon name="warn" size="sm" /><span>{{ error }}</span>
    </span>
    <span v-else-if="help" :id="`${id}-hint`" class="f-help">{{ help }}</span>
  </div>
</template>

<style scoped>
.f-row { display: flex; align-items: baseline; justify-content: space-between; gap: 8px; }
.f-row :slotted(a) { font-size: 12px; }
.pw { position: relative; display: flex; }
.pw input { flex: 1; min-width: 0; padding-right: 38px; }
.pw input[type="text"] { font-family: var(--mono); }
.pw .icon-btn { position: absolute; right: 3px; top: 3px; }
</style>
