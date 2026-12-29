<script setup lang="ts">
/**
 * "Delete <stat>?" (approved mockup docs/mockups/zeroaggro-analytics-board.html). Same contract as
 * AppConfirmDialog, without its tick: raw events stay, so the stat can be added again.
 */
import { onBeforeUnmount, onMounted, ref, useId, watch } from 'vue';
import type { AnalyticsStat } from '../../api/analyticsWire';
import { useModalFocus } from '../../composables/useModalFocus';
import { PROCESSORS } from '../../domain/analyticsBoard';
import Icon from '../Icon.vue';

const props = defineProps<{ stat: AnalyticsStat; busy: boolean; error: string | null }>();
const emit = defineEmits<{ cancel: []; confirm: [] }>();

const titleId = useId();
const dialog = ref<HTMLElement | null>(null);
const cancelBtn = ref<HTMLButtonElement | null>(null);
const returnFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;

function cancel() {
  if (!props.busy) emit('cancel');
}
useModalFocus(dialog, cancel);
onMounted(() => cancelBtn.value?.focus());
onBeforeUnmount(() => {
  if (returnFocus?.isConnected) returnFocus.focus();
});
watch(
  () => props.busy,
  (busy) => {
    if (busy) dialog.value?.focus();
  },
);
</script>

<template>
  <div class="scrim top" data-testid="stat-delete-dialog" @click.self="cancel">
    <div ref="dialog" class="modal" role="dialog" aria-modal="true" :aria-labelledby="titleId" :aria-busy="busy" tabindex="-1">
      <h2 :id="titleId"><Icon name="trash" />Delete “{{ stat.title }}”?</h2>
      <template v-if="PROCESSORS[stat.processor].totals">
        <p>Its saved all-time and daily rollup totals will be removed; raw events stay untouched.</p>
        <p>If you add the same stat again later, it can only backfill from raw events that are still retained.</p>
      </template>
      <p v-else>The card is removed from the board for everyone in this project. It has no saved totals; raw events stay untouched.</p>
      <p v-if="error" class="ferr" role="alert" data-testid="stat-delete-error"><Icon name="crit" size="sm" />{{ error }}</p>
      <div class="modal-acts">
        <button ref="cancelBtn" type="button" class="btn" :disabled="busy" data-testid="stat-delete-cancel" @click="cancel">Cancel</button>
        <button type="button" class="btn danger-solid" :disabled="busy" data-testid="stat-delete-ok" @click="emit('confirm')">
          <span v-if="busy" class="spin" aria-hidden="true" /><Icon v-else name="trash" />Delete stat
        </button>
      </div>
    </div>
  </div>
</template>
