<script setup lang="ts">
/**
 * A key shown in full once, right after create or rotate, with Copy. Without a clipboard the
 * Copy button selects the key so Ctrl+C works.
 */
import { ref } from 'vue';
import CopyButton from './CopyButton.vue';

defineProps<{ value: string }>();
const code = ref<HTMLElement | null>(null);
</script>

<template>
  <div class="once" data-testid="fresh-key">
    <code ref="code">{{ value }}</code><CopyButton :text="value" :select="code" label="Copy key" />
  </div>
</template>
