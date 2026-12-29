<script setup lang="ts">
/** "Manage token": rotate a device's token or delete the device. The parent asks and runs them. */
import { nextTick, onBeforeUnmount, ref, watch } from 'vue';
import Icon from '../Icon.vue';

const emit = defineEmits<{ rotate: []; delete: [] }>();
const open = ref(false);
const root = ref<HTMLElement | null>(null);
const btn = ref<HTMLButtonElement | null>(null);
const items = () => [...(root.value?.querySelectorAll<HTMLElement>('[role="menuitem"]') ?? [])];

function close(refocus = false) {
  open.value = false;
  if (refocus) btn.value?.focus();
}
function pick(what: 'rotate' | 'delete') {
  // Focus first: the dialog that opens gives it back to the button.
  close(true);
  if (what === 'rotate') emit('rotate');
  else emit('delete');
}
function onPointer(e: PointerEvent) {
  if (e.target instanceof Node && !root.value?.contains(e.target)) close();
}
function onKey(e: KeyboardEvent) {
  if (e.key === 'Tab') return close();
  if (e.key === 'Escape') {
    e.preventDefault();
    e.stopPropagation();
    return close(true);
  }
  const list = items();
  const i = list.indexOf(document.activeElement as HTMLElement);
  const to = { ArrowDown: (i + 1) % list.length, ArrowUp: (i - 1 + list.length) % list.length, Home: 0, End: list.length - 1 }[e.key];
  if (to === undefined) return;
  e.preventDefault();
  list[to]?.focus();
}
const stop = () => {
  document.removeEventListener('pointerdown', onPointer, true);
  window.removeEventListener('keydown', onKey, true);
};
watch(open, (o) => {
  stop();
  if (!o) return;
  document.addEventListener('pointerdown', onPointer, true);
  window.addEventListener('keydown', onKey, true);
  void nextTick(() => items()[0]?.focus());
});
onBeforeUnmount(stop);
</script>

<template>
  <div ref="root" class="mn-w">
    <button ref="btn" type="button" class="btn" aria-haspopup="menu" :aria-expanded="open" data-testid="manage-device" @click="open = !open"><Icon name="key" />Manage token<Icon name="down" size="sm" /></button>
    <div v-if="open" class="mn" role="menu" aria-label="Manage device" data-testid="manage-menu">
      <button type="button" class="menu-i" role="menuitem" data-testid="menu-rotate" @click="pick('rotate')"><Icon name="rotate" /><span>Rotate token<small>New token now, the old one stops working</small></span></button>
      <button type="button" class="menu-i danger" role="menuitem" data-testid="menu-delete" @click="pick('delete')"><Icon name="trash" /><span>Delete device<small>Removes its history and sources</small></span></button>
    </div>
  </div>
</template>
