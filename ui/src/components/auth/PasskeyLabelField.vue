<script setup lang="ts">
/** The optional name of a new passkey (mockup A3/A4/D): blank lets the server name it. */
import { useId } from 'vue';
import { PASSKEY_LABEL_PLACEHOLDER } from '../../domain/passkeys';
import Icon from '../Icon.vue';

const model = defineModel<string>({ required: true });
defineProps<{ testid: string; error?: string | null; disabled?: boolean }>();
const emit = defineEmits<{ edit: [] }>();
const id = useId();
</script>

<template>
  <label class="login-field" :class="{ bad: !!error }">
    <span>Passkey name <span class="dim">(optional)</span></span>
    <input
      v-model="model"
      type="text"
      name="passkey_label"
      autocomplete="off"
      :placeholder="PASSKEY_LABEL_PLACEHOLDER"
      :disabled="disabled"
      :aria-invalid="error ? 'true' : undefined"
      :aria-describedby="`${id}-hint`"
      :data-testid="testid"
      @input="emit('edit')"
    />
    <span v-if="error" :id="`${id}-hint`" class="f-err" :data-testid="`${testid}-error`"><Icon name="warn" size="sm" /><span>{{ error }}</span></span>
    <span v-else :id="`${id}-hint`" class="f-help">Helps you tell your passkeys apart. Left blank, we name it for you (“Passkey 1”).</span>
  </label>
</template>
