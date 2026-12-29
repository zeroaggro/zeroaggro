<script setup lang="ts">
/**
 * "Rotate the token of <device>?" and "Delete <device>?". Same contract as SinkConfirmDialog: Cancel
 * gets focus, focus stays inside, Esc / Cancel / the scrim close it unless the request runs. The
 * parent sends the request; `error` is its refusal.
 */
import { onBeforeUnmount, onMounted, ref, useId, watch } from 'vue';
import { useModalFocus } from '../../composables/useModalFocus';
import Icon from '../Icon.vue';

const props = defineProps<{ kind: 'rotate' | 'delete'; name: string; busy: boolean; error: string | null }>();
const emit = defineEmits<{ cancel: []; confirm: [] }>();

const titleId = useId();
const dialog = ref<HTMLElement | null>(null);
const cancelBtn = ref<HTMLButtonElement | null>(null);
function cancel() {
  if (!props.busy) emit('cancel');
}
useModalFocus(dialog, cancel);
let lastFocus: HTMLElement | null = null;
onMounted(() => {
  lastFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
  cancelBtn.value?.focus();
});
onBeforeUnmount(() => {
  if (lastFocus?.isConnected) lastFocus.focus();
});
watch(
  () => props.busy,
  (busy) => {
    if (busy) dialog.value?.focus();
  },
);
</script>

<template>
  <div class="scrim top" :data-testid="`device-${kind}-dialog`" @click.self="cancel">
    <div ref="dialog" class="modal" :class="{ neutral: kind === 'rotate' }" role="dialog" aria-modal="true" :aria-labelledby="titleId" :aria-busy="busy" tabindex="-1">
      <template v-if="kind === 'rotate'">
        <h2 :id="titleId"><Icon name="rotate" />Rotate the token of {{ name }}?</h2>
        <p>A new token is created and shown once. <b>The current token stops working right away</b>; the device reports again after the new token is in its config.</p>
      </template>
      <template v-else>
        <h2 :id="titleId"><Icon name="trash" />Delete {{ name }}?</h2>
        <p>Its token is revoked and its metric history, sources and open issues are removed.</p>
        <p><b>This cannot be undone.</b></p>
      </template>
      <p v-if="error" class="ferr" role="alert"><Icon name="crit" size="sm" />{{ error }}</p>
      <div class="modal-acts">
        <button ref="cancelBtn" type="button" class="btn" :disabled="busy" data-testid="confirm-cancel" @click="cancel">Cancel</button>
        <button type="button" class="btn" :class="kind === 'delete' ? 'danger-solid' : 'primary'" :disabled="busy" data-testid="confirm-ok" @click="emit('confirm')">
          <span v-if="busy" class="spin" aria-hidden="true" /><Icon v-else :name="kind === 'delete' ? 'trash' : 'rotate'" />{{ kind === 'delete' ? 'Delete device' : 'Rotate token' }}
        </button>
      </div>
    </div>
  </div>
</template>
