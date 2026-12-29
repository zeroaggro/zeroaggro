<script setup lang="ts">
/**
 * The slide-over shell: scrim, heading, scrolling body and footer, focus kept inside, Esc and the
 * scrim close it, and focus goes back to where it was. `busy` blocks closing while a request runs;
 * `keep` ignores a click on the scrim, for content that can't be shown again.
 */
import { onBeforeUnmount, onMounted, ref, useId } from 'vue';
import { useModalFocus } from '../composables/useModalFocus';
import Icon from './Icon.vue';
import type { IconName } from './icons';

defineOptions({ inheritAttrs: false });

const props = withDefaults(defineProps<{ icon: IconName; title: string; sub: string; busy?: boolean; keep?: boolean }>(), { busy: false, keep: false });
const emit = defineEmits<{ close: [] }>();

const titleId = useId();
const panel = ref<HTMLElement | null>(null);
function close() {
  if (!props.busy) emit('close');
}
useModalFocus(panel, close);

let lastFocus: HTMLElement | null = null;
onMounted(() => {
  lastFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
  document.body.style.overflow = 'hidden';
  (panel.value?.querySelector<HTMLElement>('[data-autofocus]') ?? panel.value)?.focus();
});
onBeforeUnmount(() => {
  document.body.style.overflow = '';
  if (lastFocus?.isConnected) lastFocus.focus();
});
</script>

<template>
  <div class="dr-scrim" data-testid="drawer-scrim" @click="keep || close()" />
  <aside v-bind="$attrs" ref="panel" class="drawer ws" role="dialog" aria-modal="true" :aria-labelledby="titleId" :aria-busy="busy" tabindex="-1">
    <div class="dr-h">
      <span class="s-ic"><Icon :name="icon" /></span>
      <div class="dr-t"><b :id="titleId">{{ title }}</b><span>{{ sub }}</span></div>
      <button type="button" class="icon-btn" title="Close (Esc)" aria-label="Close" data-testid="drawer-close" @click="close"><Icon name="x" /></button>
    </div>
    <div class="dr-b"><slot /></div>
    <div class="dr-f"><div class="dr-f-row"><slot name="footer" /></div></div>
  </aside>
</template>
