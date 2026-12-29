<script setup lang="ts">
/**
 * A write-only secret (Telegram bot token, SMTP password). Stored: masked, with Replace. Replacing
 * or new: a password input; Keep current goes back to the stored one. The value is sent only when
 * the user typed one (domain/sinkForm.ts toPatch).
 */
import { useId } from 'vue';
import Icon from '../Icon.vue';

defineProps<{
  label: string;
  mode: 'set' | 'replacing' | 'new';
  /** What the stored secret shows as, e.g. "••••AbCd". */
  masked: string;
  error?: string;
  readonly: boolean;
  optional?: boolean;
  placeholder?: string;
  hint?: string;
  testid: string;
  /** An optional stored secret (ntfy's token) can also be removed. */
  removable?: boolean;
}>();
const model = defineModel<string>({ required: true });
const emit = defineEmits<{ replace: []; keep: []; remove: [] }>();
const id = useId();
</script>

<template>
  <div v-if="mode === 'set'" class="fl">
    <span class="lb">{{ label }}</span>
    <div class="sec">
      <span class="sec-v"><Icon name="lock" />set<template v-if="masked"> · <span class="mono">{{ masked }}</span></template></span>
      <button v-if="!readonly" type="button" class="btn sm" :data-testid="`${testid}-replace`" @click="emit('replace')"><Icon name="rotate" size="sm" />Replace</button>
      <button v-if="removable && !readonly" type="button" class="btn sm ghost" :data-testid="`${testid}-remove`" @click="emit('remove')"><Icon name="trash" size="sm" />Remove</button>
    </div>
    <p v-if="error" :id="`${id}-e`" class="ferr"><Icon name="crit" size="sm" />{{ error }}</p>
    <p class="hint">{{ hint ? `Write-only. Nobody can read it back, owners included. ${hint}` : 'Write-only. Nobody can read it back, owners included.' }}</p>
  </div>
  <div v-else class="fl">
    <label :for="id">{{ label }}<i v-if="optional">optional</i><i v-if="mode === 'replacing'">replacing</i></label>
    <div class="in-row">
      <input
        :id="id"
        v-model="model"
        class="in mono"
        :class="{ err: !!error }"
        type="password"
        :placeholder="placeholder"
        autocomplete="off"
        data-1p-ignore
        data-lpignore="true"
        spellcheck="false"
        :disabled="readonly"
        :aria-invalid="error ? true : undefined"
        :aria-describedby="error ? `${id}-e` : undefined"
        :data-testid="testid"
      />
      <button v-if="mode === 'replacing'" type="button" class="btn sm ghost" :data-testid="`${testid}-keep`" @click="emit('keep')">Keep current</button>
    </div>
    <p v-if="error" :id="`${id}-e`" class="ferr"><Icon name="crit" size="sm" />{{ error }}</p>
    <p class="hint">{{ hint ? `${hint} Write-only: once saved it is never shown again.` : 'Write-only: once saved it is never shown again.' }}</p>
  </div>
</template>
