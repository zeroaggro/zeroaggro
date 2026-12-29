<script setup lang="ts">
import { computed } from 'vue';
import type { Issue } from '../../api/types';
import { useNow } from '../../composables/live';
import { homepageSummary } from '../../domain/issues';
import type { HealthState } from '../../domain/severity';
import { stateKey } from '../../domain/severity';
import BrandMark from '../BrandMark.vue';
import Icon from '../Icon.vue';

/**
 * The relay's GET /api/v1/homepage body (ADR 0003 shape, api.BuildHomepage) and the widget it
 * drives, computed locally from the current open issues; nothing is fetched.
 */
const props = defineProps<{ open: Issue[]; health: HealthState; projectName: string | null }>();
const now = useNow();
const summary = computed(() => homepageSummary(props.open, now.value));
const json = computed(() => JSON.stringify(summary.value, null, 2));
</script>

<template>
  <div class="chan-h"><Icon name="braces" size="sm" /><b>Response</b> right now</div>
  <pre class="code" data-testid="homepage-json">{{ json }}</pre>
  <div class="widget" :data-state="stateKey(health)" aria-label="Homepage widget preview">
    <div class="widget-h"><BrandMark />ZeroAggro <span class="dim font-[450]">· {{ projectName }}</span></div>
    <div class="widget-g">
      <div><b>{{ summary.open }}</b><span>Open</span></div>
      <div><b>{{ summary.critical }}</b><span>Critical</span></div>
      <div><b>{{ summary.warn }}</b><span>Warn</span></div>
      <div><b>{{ summary.info }}</b><span>Info</span></div>
    </div>
  </div>
</template>
