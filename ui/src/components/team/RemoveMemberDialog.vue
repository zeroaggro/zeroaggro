<script setup lang="ts">
/**
 * "Remove <email>?" for an owner on the members card (approved mockup B2). Cancel gets focus when
 * it opens, and focus stays inside while it is open (composables/useModalFocus.ts). While the
 * removal runs, both buttons are disabled and focus moves to the dialog itself, so it doesn't drop
 * to the page. Esc, Cancel and a click on the scrim close it unless the removal runs. The parent
 * sends the request and returns focus afterwards.
 */
import { onMounted, ref, useId, watch } from 'vue';
import type { TeamMember } from '../../api/types';
import { useModalFocus } from '../../composables/useModalFocus';
import Icon from '../Icon.vue';

const props = defineProps<{ member: TeamMember; projectName: string; busy: boolean }>();
const emit = defineEmits<{ cancel: []; confirm: [] }>();

const titleId = useId();
const dialog = ref<HTMLElement | null>(null);
const cancelBtn = ref<HTMLButtonElement | null>(null);

function cancel() {
  if (!props.busy) emit('cancel');
}

useModalFocus(dialog, cancel);
onMounted(() => cancelBtn.value?.focus());
watch(
  () => props.busy,
  (busy) => {
    if (busy) dialog.value?.focus();
  },
);
</script>

<template>
  <div class="scrim" data-testid="remove-dialog" @click.self="cancel">
    <div ref="dialog" class="modal" role="dialog" aria-modal="true" :aria-labelledby="titleId" :aria-busy="busy" tabindex="-1">
      <h2 :id="titleId"><Icon name="trash" />Remove {{ member.email }}?</h2>
      <p>
        They lose access to <b>{{ projectName }}</b> right away: its nodes, sources, sinks and standing issues. Invitations they sent for
        this project are revoked. Their account and other projects stay.
      </p>
      <div class="modal-acts">
        <button ref="cancelBtn" type="button" class="btn" :disabled="busy" data-testid="remove-cancel" @click="cancel">Cancel</button>
        <button type="button" class="btn danger-solid" :disabled="busy" data-testid="remove-confirm" @click="emit('confirm')">
          <span v-if="busy" class="spin" aria-hidden="true" /><Icon v-else name="trash" />Remove member
        </button>
      </div>
    </div>
  </div>
</template>
