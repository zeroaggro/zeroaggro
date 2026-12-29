<script setup lang="ts">
/** "Anonymous · no user IDs, no stored IPs" and what ZeroAggro stores, on click. */
import { onBeforeUnmount, onMounted, ref } from 'vue';
import Icon from '../Icon.vue';

const open = ref(false);
const root = ref<HTMLElement | null>(null);
const onDoc = (e: MouseEvent) => {
  if (open.value && root.value && !root.value.contains(e.target as Node)) open.value = false;
};
const onKey = (e: KeyboardEvent) => {
  if (open.value && e.key === 'Escape') open.value = false;
};
onMounted(() => {
  document.addEventListener('click', onDoc);
  window.addEventListener('keydown', onKey);
});
onBeforeUnmount(() => {
  document.removeEventListener('click', onDoc);
  window.removeEventListener('keydown', onKey);
});
</script>

<template>
  <div ref="root" class="priv-w">
    <button type="button" class="priv" :aria-expanded="open" title="What ZeroAggro stores" data-testid="privacy-pill" @click="open = !open">
      <Icon name="shield" />Anonymous · no user IDs, no stored IPs
    </button>
    <div v-if="open" class="pop" role="dialog" aria-label="What ZeroAggro stores">
      <h3>Anonymous by construction</h3>
      <ul>
        <li><Icon name="check" /><span><b>No user, device or install ID.</b> A game makes a random session ID per launch, keeps it in memory and throws it away on exit.</span></li>
        <li><Icon name="check" /><span><b>No stored IP addresses.</b> The IP is used in memory for rate limiting only. It is never written to the database or to logs.</span></li>
        <li><Icon name="check" /><span><b>No request headers.</b> Only the game version and a coarse OS family from the payload are kept.</span></li>
        <li><Icon name="check" /><span><b>Opt-in in the game.</b> Official SDKs send nothing until the player accepts.</span></li>
        <li><Icon name="check" /><span><b>Board stats are aggregates.</b> Saved totals and daily rollups hold numbers only, never single events.</span></li>
      </ul>
    </div>
  </div>
</template>
