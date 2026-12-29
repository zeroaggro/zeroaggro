<script setup lang="ts">
/**
 * Copies `text` to the clipboard. Without a clipboard (insecure origin, denied) it selects
 * `select` (the element showing the text) so Ctrl+C works, and says so.
 */
import { ref } from 'vue';
import Icon from '../Icon.vue';

const props = withDefaults(defineProps<{ text: string; select?: HTMLElement | null; label?: string }>(), { select: null, label: 'Copy' });
const state = ref<'idle' | 'yes' | 'no'>('idle');

async function copy() {
  try {
    await navigator.clipboard.writeText(props.text);
    state.value = 'yes';
  } catch {
    const sel = window.getSelection();
    if (sel && props.select) sel.selectAllChildren(props.select);
    state.value = 'no';
  }
}
</script>

<template>
  <button type="button" class="btn sm" :title="state === 'no' ? 'The browser blocked the clipboard: press Ctrl+C (⌘C)' : undefined" @click="copy">
    <Icon :name="state === 'yes' ? 'check' : 'copy'" size="sm" />{{ state === 'yes' ? 'Copied' : state === 'no' ? 'Press Ctrl+C' : label }}
  </button>
</template>
