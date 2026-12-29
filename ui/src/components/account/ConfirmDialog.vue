<script setup lang="ts">
/**
 * A small confirm dialog of the Account page (revoke a passkey, remove the password; mockup D).
 * Modal: focus stays inside while it is open (composables/useModalFocus.ts) and starts on the
 * dialog, so screen readers read the question first. Esc closes it unless `busy`; the parent
 * returns focus to its trigger. The body and the actions are slots.
 */
import { onMounted, ref, useId } from 'vue';
import Icon from '../Icon.vue';
import { useModalFocus } from '../../composables/useModalFocus';

const props = defineProps<{ title: string; busy: boolean; testid: string }>();
const emit = defineEmits<{ close: [] }>();

const titleId = useId();
const dialog = ref<HTMLElement | null>(null);

function close() {
  if (!props.busy) emit('close');
}

useModalFocus(dialog, close);
onMounted(() => dialog.value?.focus());
</script>

<template>
  <div class="scrim" :data-testid="`${testid}-scrim`">
    <div ref="dialog" class="modal" role="dialog" aria-modal="true" :aria-labelledby="titleId" :aria-busy="busy" tabindex="-1" :data-testid="testid">
      <h2 :id="titleId"><Icon name="trash" />{{ title }}</h2>
      <div class="confirm-b"><slot /></div>
      <div class="modal-acts"><slot name="actions" :close="close" /></div>
    </div>
  </div>
</template>

<style scoped>
.confirm-b { display: flex; flex-direction: column; gap: 12px; color: var(--fg-2); font-size: 12.5px; line-height: 1.55; }
.confirm-b :deep(b) { color: var(--fg); font-weight: 600; }
</style>
