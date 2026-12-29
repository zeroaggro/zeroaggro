<script setup lang="ts">
import { computed } from 'vue';
import { FALLBACK_ICON, ICONS, type IconName } from './icons';

const props = defineProps<{ name: IconName; size?: 'sm' | 'lg' }>();
// Unknown names (e.g. an unexpected enum value from the API) fall back to a neutral icon.
const icon = computed(() => ICONS[props.name] ?? ICONS[FALLBACK_ICON]);
</script>

<template>
  <!-- eslint-disable-next-line vue/no-v-html -- static, bundled icon markup only -->
  <svg
    class="ic"
    :class="size ? `ic-${size}` : undefined"
    :viewBox="icon[0]"
    aria-hidden="true"
    focusable="false"
    v-html="icon[1]"
  />
</template>
