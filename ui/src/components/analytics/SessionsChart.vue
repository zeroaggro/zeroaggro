<script setup lang="ts">
/**
 * An app's sessions over time (issue #278): their number, average and total length on one zoomable
 * time axis, with exact totals from the server. It keeps to the version and OS filters.
 */
import { computed, ref, watch } from 'vue';
import { DAY_MS } from '../../domain/analytics';
import type { AnalyticsSeries } from '../../api/analyticsWire';
import type { AnalyticsRange, OsFamily, TimeWindow } from '../../domain/analyticsQuery';
import { toMs } from '../../domain/format';
import { chartSeed, windowOfPreset, windowOfView, type CardSeed } from '../../domain/projectBoard';
import { appPresets, type ChartLayout } from '../../domain/zoomChart';
import { appValueText, sessionMetricLabel, sessionSeries, type SessionMetric } from '../../domain/zoomSeries';
import { keepPrevious, useAppSeries } from '../../queries/analytics';
import ZoomableChart from '../charts/ZoomableChart.vue';
import Icon from '../Icon.vue';
import QueryError from '../QueryError.vue';
import SegButton from '../SegButton.vue';

const props = defineProps<{
  projectId: string;
  appId: string;
  version: string | null;
  os: OsFamily | null;
  /** The page's range: choosing another one shows it here too. */
  range: AnalyticsRange;
  now: number;
  /** The project's dashboard can take this chart as a card. */
  canPin?: boolean;
}>();
const emit = defineEmits<{ pin: [seed: CardSeed] }>();

const METRICS: readonly SessionMetric[] = ['session_count', 'session_length_avg', 'session_length_total'];
const MIN_SPAN_MS = 30 * 60_000;
const presets = appPresets();
const view = ref<'chart' | 'table'>('chart');
/** The window the chart asks for; null until it is there. */
const asked = ref<TimeWindow | null>(null);

const answers = METRICS.map((metric) => ({
  metric,
  q: keepPrevious(
    useAppSeries(
      () => props.projectId,
      () => props.appId,
      () => asked.value && { metric, ...asked.value, versions: props.version === null ? [] : [props.version], osFamilies: props.os === null ? [] : [props.os] },
    ),
    () => `${props.projectId}:${props.appId}`,
  ),
}));
const error = computed(() => answers.map(({ q }) => q.value.error).find(Boolean) ?? null);
const loading = computed(() => answers.some(({ q }) => q.value.loading));
/** The latest window all three metrics have answered, so they change together; nothing once one of them failed. */
const current = ref<{ metric: SessionMetric; data: AnalyticsSeries }[]>([]);
watch(
  () => `${props.projectId}:${props.appId}`,
  () => (current.value = []),
);
watch(
  () => answers.map(({ metric, q }) => ({ metric, data: q.value.stale ? undefined : q.value.data })),
  (all) => {
    const done = all.flatMap(({ metric, data }) => (data ? [{ metric, data }] : []));
    if (done.length === METRICS.length) current.value = done;
    else if (error.value) current.value = [];
  },
  { immediate: true },
);
const series = computed(() => current.value.map(({ metric, data }) => sessionSeries(metric, data)));

/* ───────── Pin to Dashboard: the visible series, the layout and the window ───────── */
const AGG = { session_count: 'count', session_length_avg: 'avg', session_length_total: 'total' } as const;
const layout = ref<ChartLayout>('stacked');
const hidden = ref<readonly string[]>([]);
const filtered = computed(() => props.version !== null || props.os !== null);
function pin() {
  const shown = METRICS.map((metric) => ({ id: metric, spec: { source: 'app' as const, app_id: props.appId, metric, agg: AGG[metric] } }));
  const seed = chartSeed(shown, hidden.value, layout.value, asked.value ? windowOfView(asked.value, props.now, presets) : windowOfPreset(props.range));
  if (seed) emit('pin', seed);
}

/** How many days the buckets with a known value cover, up to now. */
function knownDays({ points, step_sec }: AnalyticsSeries): number {
  const covered = points.map((p) => (p.value === null ? 0 : Math.min(step_sec * 1000, Math.max(0, props.now - (toMs(p.ts) ?? props.now)))));
  return covered.reduce((sum, ms) => sum + ms, 0) / DAY_MS;
}

const tiles = computed(() =>
  METRICS.map((metric) => {
    const data = current.value.find((a) => a.metric === metric)?.data;
    const s = data?.summary;
    const text = (v: number | null | undefined) => appValueText(metric, v ?? null);
    const days = data ? knownDays(data) : 0;
    // Less than a day of data makes no daily average.
    const perDay = metric !== 'session_length_avg' && days >= 1 && s && s.in_view !== null ? s.in_view / days : null;
    return {
      metric,
      label: sessionMetricLabel(metric),
      inView: text(s?.in_view),
      rows: [
        ...(metric === 'session_length_avg' ? [] : [['Daily avg', text(perDay)] as const]),
        ['Today', text(s?.today)] as const,
        ['Yesterday', text(s?.yesterday)] as const,
        ['All time', text(s?.all_time)] as const,
      ],
    };
  }),
);
</script>

<template>
  <div class="card" data-testid="sessions-chart">
    <div class="chart-h">
      <div>
        <h3>Sessions over time</h3>
        <p>Number and length of sessions by their start · click a series to show or hide it</p>
        <slot name="hint" />
      </div>
      <span class="spacer" />
      <button
        v-if="canPin"
        type="button"
        class="btn sm"
        :title="filtered ? 'Add the visible series to the dashboard. A card covers all versions and systems.' : 'Add the visible series, the layout and the range to the dashboard'"
        data-testid="pin-sessions"
        @click="pin"
      >
        <Icon name="pin" />Pin to Dashboard
      </button>
      <div class="seg icons" role="group" aria-label="Chart or table">
        <SegButton :on="view === 'chart'" title="Chart" aria-label="Chart view" @click="view = 'chart'"><Icon name="chart" /></SegButton>
        <SegButton :on="view === 'table'" title="Table" aria-label="Table view" data-testid="chart-table" @click="view = 'table'"><Icon name="table" /></SegButton>
      </div>
    </div>
    <div class="skp">
      <div v-for="t in tiles" :key="t.metric" :data-testid="`total-${t.metric}`">
        <span>{{ t.label }}</span>
        <b>{{ t.inView }}<small>in view</small></b>
        <dl>
          <div v-for="[name, value] in t.rows" :key="name"><dt>{{ name }}</dt><dd>{{ value }}</dd></div>
        </dl>
      </div>
    </div>
    <QueryError v-if="error" title="Couldn’t load the sessions" :error="error" :framed="false" />
    <div class="zc-pad">
      <ZoomableChart
        :key="appId"
        v-model:layout="layout"
        v-model:hidden-series="hidden"
        label="Sessions over time"
        :series="series"
        :presets="presets"
        :preset="range"
        :now="now"
        :min-span-ms="MIN_SPAN_MS"
        :resolution="current[0]?.data.resolution ?? null"
        :loading="loading"
        :view="view"
        :empty-text="error ? '' : undefined"
        @window="asked = $event"
      />
    </div>
  </div>
</template>
