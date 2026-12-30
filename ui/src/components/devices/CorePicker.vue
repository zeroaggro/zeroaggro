<script setup lang="ts">
import { nextTick, onBeforeUnmount, ref, watch } from 'vue';
import { MAX_ZOOM_SERIES } from '../../domain/zoomChart';
import Icon from '../Icon.vue';

defineProps<{ cores: readonly { id: string; label: string; number: number }[]; full: boolean }>();
const picked = defineModel<string[]>({ required: true });
const open = ref(false);
const root = ref<HTMLElement | null>(null);
const button = ref<HTMLButtonElement | null>(null);
const panel = ref<HTMLElement | null>(null);

function toggle(id: string) {
  picked.value = picked.value.includes(id) ? picked.value.filter((k) => k !== id) : [...picked.value, id];
}
function close(refocus = false) {
  open.value = false;
  if (refocus) button.value?.focus();
}
function escape(e: KeyboardEvent) {
  if (e.key !== 'Escape') return;
  e.preventDefault();
  e.stopPropagation();
  close(true);
}
function focusFirst() {
  panel.value?.querySelector<HTMLButtonElement>('[aria-pressed]:not(:disabled)')?.focus();
}
function clear() {
  picked.value = [];
  // The Clear button becomes disabled. Keep keyboard focus in the grid.
  void nextTick(focusFirst);
}
function outside(e: PointerEvent) {
  if (e.target instanceof Node && !root.value?.contains(e.target)) close();
}
function leave(e: FocusEvent) {
  if (e.relatedTarget instanceof Node && !root.value?.contains(e.relatedTarget)) open.value = false;
}
// A wrapped row can put the trigger at either edge of the page.
function place() {
  if (!panel.value || !button.value) return;
  const { right } = button.value.getBoundingClientRect();
  panel.value.style.right = `${Math.min(0, right - panel.value.offsetWidth - 12)}px`;
}
function stop() {
  document.removeEventListener('pointerdown', outside, true);
  window.removeEventListener('keydown', escape, true);
  window.removeEventListener('resize', place);
}
watch(open, async (show) => {
  stop();
  if (!show) return;
  document.addEventListener('pointerdown', outside, true);
  window.addEventListener('keydown', escape, true);
  window.addEventListener('resize', place);
  await nextTick();
  place();
  focusFirst();
});
onBeforeUnmount(stop);
</script>

<template>
  <div ref="root" class="core-picker" @focusout="leave">
    <button ref="button" type="button" class="btn" :aria-expanded="open" data-testid="core-picker" @click="open = !open">
      CPU cores ({{ picked.length }})<Icon name="down" size="sm" />
    </button>
    <div v-if="open" ref="panel" class="core-panel" role="group" aria-label="CPU cores">
      <div class="core-head">
        <span role="status">Chart holds {{ MAX_ZOOM_SERIES }} series</span>
        <button type="button" class="linkish" :disabled="!picked.length" @click="clear">Clear cores</button>
      </div>
      <div class="core-grid">
        <button
          v-for="core in cores"
          :key="core.id"
          type="button"
          class="btn mono"
          :aria-label="core.label"
          :aria-pressed="picked.includes(core.id)"
          :disabled="full && !picked.includes(core.id)"
          @click="toggle(core.id)"
        >{{ core.number }}</button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.core-picker { position: relative; }
.core-picker > .btn { height: 28px; font-size: 12px; }
.core-panel {
  position: absolute; z-index: 15; top: calc(100% + 8px); right: 0; width: min(250px, 100vw - 24px);
  padding: 10px; background: var(--surface); border: 1px solid var(--line-strong); border-radius: var(--r); box-shadow: var(--shadow);
}
.core-head { display: flex; justify-content: space-between; align-items: center; gap: 6px; margin-bottom: 8px; font-size: 12px; color: var(--fg-2); }
.core-head button:disabled { opacity: .55; cursor: default; }
.core-grid { display: grid; grid-template-columns: repeat(4, 1fr); gap: 5px; max-height: min(320px, 45vh); overflow-y: auto; overscroll-behavior: contain; padding: 3px; }
.core-grid .btn { justify-content: center; padding: 0; height: 34px; }
.core-grid .btn[aria-pressed="true"] { background: var(--fg); color: var(--bg); }
</style>
