<script setup lang="ts">
/**
 * A logged-out result screen inside the login card: icon, title, text and follow-up links.
 * `focus`: the screen replaced what the user just acted on (a submit or retry button), so its
 * title takes the focus on mount; keyboard and screen-reader users land on the result.
 */
import { onMounted, ref } from 'vue';
import type { IconName } from '../icons';
import Icon from '../Icon.vue';

const props = defineProps<{ icon: IconName; title: string; tone?: 'crit'; focus?: boolean }>();
const heading = ref<HTMLElement | null>(null);
onMounted(() => {
  if (props.focus) heading.value?.focus();
});
</script>

<template>
  <div class="sent" role="status">
    <span class="sent-ic" :class="tone"><Icon :name="icon" /></span>
    <h1 ref="heading" tabindex="-1">{{ title }}</h1>
    <slot />
    <div v-if="$slots.links" class="links"><slot name="links" /></div>
  </div>
</template>

<style scoped>
.sent { display: flex; flex-direction: column; gap: 10px; }
.sent-ic { width: 44px; height: 44px; border-radius: 12px; display: grid; place-items: center; background: var(--surface-3); color: var(--fg); }
.sent h1:focus { outline: none; }
.sent-ic.crit { background: color-mix(in srgb, var(--crit) 14%, transparent); color: var(--crit); }
.sent-ic :deep(.ic) { width: 22px; height: 22px; }
.sent :slotted(p) { color: var(--fg-2); font-size: 13px; line-height: 1.55; }
.sent :slotted(p b) { color: var(--fg); font-weight: 600; }
.links :slotted(button) { color: var(--fg-2); text-decoration: underline; text-underline-offset: 2px; }
.links :slotted(button:hover) { color: var(--fg); }
</style>
