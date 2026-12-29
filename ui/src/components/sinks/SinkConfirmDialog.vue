<script setup lang="ts">
/**
 * "Delete <sink>?" and "Rotate the signing secret?" (approved mockup docs/mockups/zeroaggro-sinks.html).
 * Same contract as RemoveMemberDialog: Cancel gets focus, focus stays inside, Esc / Cancel / the
 * scrim close it unless the request runs. The parent sends the request; `error` is its refusal.
 */
import { computed, onMounted, ref, useId, watch } from 'vue';
import type { Issue, Sink } from '../../api/types';
import { useModalFocus } from '../../composables/useModalFocus';
import { keepsMessages, orphanedTags, sinkDisplayName, sinkMessages } from '../../domain/sinks';
import Icon from '../Icon.vue';

const props = defineProps<{ kind: 'delete' | 'rotate'; sink: Sink; sinks: readonly Sink[]; open: readonly Issue[]; busy: boolean; error: string | null }>();
const emit = defineEmits<{ cancel: []; confirm: [] }>();

const titleId = useId();
const dialog = ref<HTMLElement | null>(null);
const cancelBtn = ref<HTMLButtonElement | null>(null);
const name = computed(() => sinkDisplayName(props.sink));
const posted = computed(() => (keepsMessages(props.sink.type) && props.sink.enabled ? sinkMessages(props.sink, props.open).length : 0));
const orphaned = computed(() => orphanedTags(props.sink, props.sinks));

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
  <div class="scrim top" :data-testid="`sink-${kind}-dialog`" @click.self="cancel">
    <div ref="dialog" class="modal" :class="{ neutral: kind === 'rotate' }" role="dialog" aria-modal="true" :aria-labelledby="titleId" :aria-busy="busy" tabindex="-1">
      <template v-if="kind === 'delete'">
        <h2 :id="titleId"><Icon name="trash" />Delete “{{ name }}”?</h2>
        <p>
          ZeroAggro stops sending to it right away.
          <template v-if="posted">
            The <b>{{ posted }} message{{ posted === 1 ? '' : 's' }}</b> it posted {{ posted === 1 ? 'stays where it is' : 'stay where they are' }}; nothing
            edits or removes {{ posted === 1 ? 'it' : 'them' }} any more.
          </template>
        </p>
        <p v-if="orphaned.length">
          <b>No other sink gets <span class="mono">{{ orphaned.join(', ') }}</span>.</b> Those issues will only show in the dashboard.
        </p>
      </template>
      <template v-else>
        <h2 :id="titleId"><Icon name="rotate" />Rotate the signing secret?</h2>
        <p>
          A new secret signs every delivery of <b>{{ name }}</b> from now on; there is no grace window. Until your receiver has it, its signature check fails and
          deliveries count as refused.
        </p>
      </template>
      <p v-if="error" class="ferr" role="alert"><Icon name="crit" size="sm" />{{ error }}</p>
      <div class="modal-acts">
        <button ref="cancelBtn" type="button" class="btn" :disabled="busy" data-testid="confirm-cancel" @click="cancel">Cancel</button>
        <button
          type="button"
          class="btn"
          :class="kind === 'delete' ? 'danger-solid' : 'primary'"
          :disabled="busy"
          data-testid="confirm-ok"
          @click="emit('confirm')"
        >
          <span v-if="busy" class="spin" aria-hidden="true" /><Icon v-else :name="kind === 'delete' ? 'trash' : 'rotate'" />{{ kind === 'delete' ? 'Delete sink' : 'Rotate now' }}
        </button>
      </div>
    </div>
  </div>
</template>
