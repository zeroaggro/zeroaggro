<script setup lang="ts">
/**
 * An app that has received nothing yet: where to send events, its masked key (shown in full only
 * once, in Apps & Keys) and the integration snippet. While it shows, it asks for the first event
 * every 5 s in a visible tab (`check`), and at once with "Check now"; the parent swaps it for the
 * charts when one arrived.
 */
import { computed, ref } from 'vue';
import type { AnalyticsApp } from '../../api/analyticsWire';
import { MASKED_KEY } from '../../domain/analytics';
import { INGEST_URL, type SnippetLang } from '../../domain/analyticsSnippet';
import { formatDate, toMs } from '../../domain/format';
import { useApiContext } from '../../composables/useApi';
import { FIRST_EVENT_POLL_MS, useNow, usePolling } from '../../composables/live';
import Icon from '../Icon.vue';
import CopyButton from './CopyButton.vue';
import IntegrationSnippet from './IntegrationSnippet.vue';

const props = defineProps<{ app: AnalyticsApp; /** Asks the cloud whether an event arrived. */ check: () => Promise<void> }>();
const emit = defineEmits<{ keys: [] }>();
const lang = ref<SnippetLang>('csharp');
const created = computed(() => {
  const ms = toMs(props.app.created_at);
  return ms === null ? '' : ` on ${formatDate(ms)}`;
});
const endpoint = ref<HTMLElement | null>(null);

const live = useApiContext().mode === 'http';
const now = useNow();
const { lastCheck, failed, checking, checkNow } = usePolling(() => props.check(), FIRST_EVENT_POLL_MS);
const ago = computed(() => Math.max(0, Math.floor((now.value - lastCheck.value) / 1000)));
</script>

<template>
  <div class="card wait" data-testid="waiting">
    <div class="wait-l">
      <h2><span class="listen" />Waiting for the first event</h2>
      <p>
        <b style="color: var(--fg); font-weight: 600">{{ app.name }}</b> was created{{ created }} and has received nothing yet. Send one batch with the key and
        this page fills in within a few seconds.
      </p>
      <!-- No live region on the counter: it would be read out every second. -->
      <div class="poll" data-testid="waiting-poll">
        <span v-if="checking" class="state-line" role="status" data-testid="waiting-checking"><span class="spin" aria-hidden="true" />Checking now…</span>
        <span v-else>
          <template v-if="live">Checking every <b>{{ FIRST_EVENT_POLL_MS / 1000 }}s</b> · </template>
          <template v-if="failed">the last check failed</template><template v-else>last check <b>{{ ago < 1 ? 'just now' : ago < 120 ? `${ago}s ago` : `${Math.floor(ago / 60)} min ago` }}</b></template>
        </span>
        <button type="button" class="btn sm" :disabled="checking" data-testid="waiting-check" @click="checkNow"><Icon name="rotate" size="sm" />Check now</button>
      </div>
      <span class="lbl-s">Ingest endpoint</span>
      <div class="sec" data-testid="waiting-endpoint">
        <span class="sec-v"><Icon name="http" /><span ref="endpoint" class="mono endpoint">{{ INGEST_URL }}</span></span>
        <CopyButton :text="INGEST_URL" :select="endpoint" />
      </div>
      <span class="lbl-s">Public key</span>
      <div class="sec">
        <span class="sec-v"><Icon name="key" /><span class="mono" data-testid="waiting-key">{{ MASKED_KEY }}</span></span>
        <button type="button" class="btn sm" data-testid="waiting-keys" @click="emit('keys')"><Icon name="key" size="sm" />Apps &amp; Keys</button>
      </div>
      <p class="hint">ZeroAggro keeps only a hash of the key. If you lost it, rotate it in Apps &amp; Keys.</p>
    </div>
    <div class="wait-r"><IntegrationSnippet v-model:lang="lang" :fresh-key="null" /></div>
  </div>
</template>

<style scoped>
.endpoint { min-width: 0; overflow-wrap: anywhere; }
</style>
