<script setup lang="ts">
/**
 * "Rotate the key for <app>?" and "Delete <app>?" (approved mockup docs/mockups/zeroaggro-analytics.html).
 * Both need the explicit tick before the action unlocks: a rotated key is refused (401) at once,
 * and a deleted app takes its data with it. Same contract as SinkConfirmDialog otherwise: Cancel
 * gets focus, focus stays inside, Esc / Cancel / the scrim close it unless the request runs.
 */
import { onMounted, ref, useId, watch } from 'vue';
import type { AnalyticsApp } from '../../api/analyticsWire';
import { useModalFocus } from '../../composables/useModalFocus';
import { MASKED_KEY } from '../../domain/analytics';
import Icon from '../Icon.vue';

const props = defineProps<{ kind: 'rotate' | 'delete'; app: AnalyticsApp; busy: boolean; error: string | null }>();
const emit = defineEmits<{ cancel: []; confirm: [] }>();

const titleId = useId();
const dialog = ref<HTMLElement | null>(null);
const cancelBtn = ref<HTMLButtonElement | null>(null);
const ack = ref(false);

function cancel() {
  if (!props.busy) emit('cancel');
}
function confirm() {
  if (ack.value && !props.busy) emit('confirm');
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
  <div class="scrim top" :data-testid="`app-${kind}-dialog`" @click.self="cancel">
    <div ref="dialog" class="modal" :class="{ neutral: kind === 'rotate' }" role="dialog" aria-modal="true" :aria-labelledby="titleId" :aria-busy="busy" tabindex="-1">
      <template v-if="kind === 'rotate'">
        <h2 :id="titleId"><Icon name="rotate" />Rotate the key for {{ app.name }}?</h2>
        <p>The current key <span class="mono">{{ MASKED_KEY }}</span> stops working <b>right away</b>; there is no grace window.</p>
        <p>
          Every build that already ships with it gets <span class="mono">401</span> and stops sending for its session. Those builds report again only after
          players update to a build with the new key.
        </p>
      </template>
      <template v-else>
        <h2 :id="titleId"><Icon name="trash" />Delete {{ app.name }}?</h2>
        <p>This deletes the app, its key and <b>all of its analytics data</b>. Games that ship with the key get <span class="mono">401</span>.</p>
        <p>It can’t be undone. To pause collection and keep the data, disable the app instead.</p>
      </template>
      <button type="button" class="ack" role="checkbox" :aria-checked="ack" :disabled="busy" data-testid="confirm-ack" @click="ack = !ack">
        <span class="cbx"><Icon v-if="ack" name="check" /></span>
        <span>{{ kind === 'rotate' ? 'I understand that released builds stop reporting until they are updated.' : 'Delete the app and all of its data for good.' }}</span>
      </button>
      <p v-if="error" class="ferr" role="alert"><Icon name="crit" size="sm" />{{ error }}</p>
      <div class="modal-acts">
        <button ref="cancelBtn" type="button" class="btn" :disabled="busy" data-testid="confirm-cancel" @click="cancel">Cancel</button>
        <button
          type="button"
          class="btn"
          :class="kind === 'delete' ? 'danger-solid' : 'primary'"
          :disabled="busy || !ack"
          data-testid="confirm-ok"
          @click="confirm"
        >
          <span v-if="busy" class="spin" aria-hidden="true" /><Icon v-else :name="kind === 'delete' ? 'trash' : 'rotate'" />{{
            kind === 'delete' ? 'Delete app' : 'Rotate key'
          }}
        </button>
      </div>
    </div>
  </div>
</template>
