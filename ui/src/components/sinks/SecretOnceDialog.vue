<script setup lang="ts">
/**
 * A webhook signing secret, shown this once after create or rotate (approved mockup "once").
 * Copy gets focus. Done unlocks once the user confirms they stored it; Esc and the scrim do
 * nothing, so the secret can't be dismissed by accident.
 */
import { onMounted, ref, useId } from 'vue';
import { useModalFocus } from '../../composables/useModalFocus';
import Icon from '../Icon.vue';

defineProps<{ sinkName: string; secret: string }>();
const emit = defineEmits<{ done: [] }>();

const titleId = useId();
const dialog = ref<HTMLElement | null>(null);
const copyBtn = ref<HTMLButtonElement | null>(null);
const code = ref<HTMLElement | null>(null);
const ack = ref(false);
const copied = ref<'yes' | 'no' | null>(null);

useModalFocus(dialog, () => {});
onMounted(() => copyBtn.value?.focus());

async function copy(secret: string) {
  try {
    await navigator.clipboard.writeText(secret);
    copied.value = 'yes';
  } catch {
    // No clipboard (insecure origin, denied): select the text so Ctrl+C works.
    const sel = window.getSelection();
    if (sel && code.value) {
      sel.selectAllChildren(code.value);
    }
    copied.value = 'no';
  }
}
</script>

<template>
  <div class="scrim top" data-testid="secret-once-dialog">
    <div ref="dialog" class="modal neutral" role="alertdialog" aria-modal="true" :aria-labelledby="titleId" tabindex="-1">
      <h2 :id="titleId"><Icon name="key" />Copy the signing secret now</h2>
      <p>
        This is the only time <b>{{ sinkName }}</b>’s signing secret is shown. ZeroAggro keeps it encrypted and can’t show it again; if you lose it,
        rotate.
      </p>
      <div class="once">
        <code ref="code" data-testid="secret-value">{{ secret }}</code>
        <button ref="copyBtn" type="button" class="btn sm" @click="copy(secret)"><Icon :name="copied === 'yes' ? 'check' : 'copy'" size="sm" />{{ copied === 'yes' ? 'Copied' : 'Copy' }}</button>
      </div>
      <p v-if="copied === 'no'" class="hint" role="status">The browser blocked the clipboard. The secret is selected: press Ctrl+C (⌘C).</p>
      <button type="button" class="ack" role="checkbox" :aria-checked="ack" data-testid="secret-ack" @click="ack = !ack">
        <span class="cbx"><Icon v-if="ack" name="check" /></span>I stored it somewhere safe
      </button>
      <div class="modal-acts">
        <button type="button" class="btn primary" :disabled="!ack" data-testid="secret-done" @click="emit('done')">Done</button>
      </div>
    </div>
  </div>
</template>
