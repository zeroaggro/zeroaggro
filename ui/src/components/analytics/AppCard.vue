<script setup lang="ts">
/** One app in the Apps list: who plays right now, its sessions of the last 30 days, and its (masked) key. */
import { computed } from 'vue';
import { RouterLink } from 'vue-router';
import type { AnalyticsApp } from '../../api/analyticsWire';
import { appInitials, formatCount, MASKED_KEY, sessionBuckets, sparkPaths } from '../../domain/analytics';
import { rangeWindow, type AnalyticsQuery } from '../../domain/analyticsQuery';
import { formatDate, toMs } from '../../domain/format';
import { useAnalyticsLive, useAnalyticsOverview, useAnalyticsTrend } from '../../queries/analytics';
import { APP_ROUTE } from '../../router/views';
import Icon from '../Icon.vue';

const props = defineProps<{ projectId: string; app: AnalyticsApp; now: number }>();

const query = computed<AnalyticsQuery>(() => ({ window: rangeWindow('30d', props.now), versions: [], osFamilies: [] }));
const ids = [() => props.projectId, () => props.app.id] as const;
const overview = useAnalyticsOverview(...ids, query);
const trend = useAnalyticsTrend(...ids, query);
const live = useAnalyticsLive(...ids, query);

// Raw events may be kept shorter than 30 days: closed days come from the rollups, as on the app's page.
const buckets = computed(() => (overview.value.data && trend.value.data ? sessionBuckets(overview.value.data.daily, trend.value.data, query.value.window, props.now) : null));
const sessions = computed(() => buckets.value?.reduce((n, b) => n + b.sessions, 0) ?? null);
const spark = computed(() => (sessions.value ? sparkPaths(buckets.value!.filter((b) => !b.partial).map((b) => b.sessions)) : null));
const liveNow = computed(() => live.value.data?.live?.active_sessions ?? null);
/** Nothing in 30 days: a new app still waits for its first event, an old one is only quiet. */
const quiet = computed(() => {
  if (sessions.value !== 0 || overview.value.data?.events || trend.value.data?.some((d) => d.events > 0)) return null;
  const created = toMs(props.app.created_at);
  return created !== null && created >= query.value.window.from ? 'Waiting for the first event…' : 'No events in the last 30 days';
});
const since = computed(() => {
  const ms = toMs(props.app.created_at);
  return ms === null ? null : formatDate(ms);
});
const failed = computed(() => !!(overview.value.error || trend.value.error));
</script>

<template>
  <RouterLink class="card ap" :to="{ name: APP_ROUTE, params: { projectId, appId: app.id } }" :data-testid="`app-${app.id}`">
    <span class="ap-h">
      <span class="app-av" aria-hidden="true">{{ appInitials(app.name) }}</span>
      <span class="ap-t"><b>{{ app.name }}</b><span v-if="since">since {{ since }}</span></span>
      <Icon name="chev" />
    </span>
    <span class="ap-k">
      <span><i>Live sessions</i><b data-testid="app-live"><i v-if="liveNow" class="live-dot" />{{ liveNow === null ? '—' : formatCount(liveNow) }}</b></span>
      <span><i>Sessions · 30 d</i><b data-testid="app-sessions">{{ sessions === null ? '—' : formatCount(sessions) }}</b></span>
    </span>
    <svg v-if="spark" class="spk ap-spark" viewBox="0 0 100 30" preserveAspectRatio="none" aria-hidden="true"><path class="spk-a" :d="spark.area" /><path class="spk-l" :d="spark.line" vector-effect="non-scaling-stroke" /></svg>
    <span v-else-if="quiet" class="ap-wait" data-testid="app-quiet">{{ quiet }}</span>
    <span v-else-if="failed" class="ap-wait">Couldn’t load its numbers</span>
    <span class="ap-f">
      <span class="tag" title="Public write-only key; the full key is shown once, on create or rotate">{{ MASKED_KEY }}</span>
      <span class="badge"><Icon name="shield" />Anonymous</span>
      <span v-if="app.disabled" class="badge"><Icon name="x" />Disabled</span>
    </span>
  </RouterLink>
</template>
