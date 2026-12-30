<script setup lang="ts">
/**
 * What a card with series shows: a chart, a number, bars or percentiles, and the calm states around
 * them. It only draws: the board's cards and the drawer's preview load the data.
 *
 * A chart's Overlay ↔ Stacked and legend are this viewer's own view. The editor binds
 * `v-model:layout`, so there they are the draft.
 */
import { computed, ref, watch } from 'vue';
import type { BoardCardData, BoardKind, BoardLayout, BoardSeriesInput, BoardWindow } from '../../api/boardWire';
import type { TimeWindow } from '../../domain/analyticsQuery';
import {
  breakdownRows,
  breakdownTotal,
  cardPresets,
  chartSeries,
  CORE_FAMILY,
  describeBoardError,
  distributionFigures,
  metricName,
  planCeiling,
  windowAllowed,
  windowLabel,
  windowWords,
  type BoardCatalog,
} from '../../domain/projectBoard';
import type { PresetId } from '../../domain/zoomChart';
import ZoomableChart from '../charts/ZoomableChart.vue';
import Icon from '../Icon.vue';
import KpiBody from './KpiBody.vue';

const props = withDefaults(
  defineProps<{
    label: string;
    kind: Exclude<BoardKind, 'fleet_health'>;
    window: BoardWindow;
    series: readonly BoardSeriesInput[];
    /** allowed_metric_ranges of the project's plan. */
    allowed: readonly string[];
    catalog: BoardCatalog;
    now: number;
    data: BoardCardData | null;
    error: unknown;
    loading: boolean;
    action?: 'load' | 'preview';
    /** The layout is part of a draft: the parent follows every change. */
    layout: BoardLayout;
  }>(),
  { action: 'load' },
);
const emit = defineEmits<{ show: [w: TimeWindow]; preset: [id: PresetId]; 'update:layout': [l: BoardLayout]; retry: [] }>();

const presets = computed(() => cardPresets(props.series, props.allowed));
const beyondPlan = computed(() => !windowAllowed(props.window, props.series, props.allowed));
const preset = computed<PresetId>(() => (beyondPlan.value ? (planCeiling(props.allowed) ?? '24h') : props.window));
/** The user's view of the chart; the card's own layout until they change it. */
const view = ref<BoardLayout>(props.layout);
watch(() => props.layout, (l) => (view.value = l));
function setLayout(l: BoardLayout) {
  view.value = l;
  emit('update:layout', l);
}
const hidden = ref<readonly string[]>([]);
// The chips of another set of series start switched on.
watch(() => props.series.length, () => (hidden.value = []));

const lines = computed(() => (props.data ? chartSeries(props.data, props.series) : []));
const first = computed(() => props.data?.series.find((s) => s.index === 0 && !s.missing) ?? null);
const spec = computed(() => props.series[0] ?? null);
const what = computed(() => (spec.value ? spec.value.label || metricName(spec.value, props.kind, props.catalog, first.value?.label) : ''));
const rows = computed(() => (first.value?.breakdown && spec.value ? breakdownRows(first.value.breakdown, first.value.unit, spec.value) : []));
const total = computed(() => (first.value?.breakdown && spec.value ? breakdownTotal(first.value.breakdown, first.value.unit, spec.value) : null));
const figures = computed(() => (first.value && spec.value ? distributionFigures(first.value, spec.value) : []));
const problem = computed(() => (props.error ? describeBoardError(props.error, props.action) : null));
/** Newest values are not about a window. */
const when = computed(() => (spec.value?.agg === 'latest' ? 'newest sample' : windowWords(props.window)));
</script>

<template>
  <p v-if="problem" class="sc-err" :class="{ stale: !!data }" role="status" data-testid="card-error">
    <Icon name="info" size="sm" /><span>{{ problem }}<template v-if="data"> Showing the last values.</template></span>
    <button type="button" class="linkish" data-testid="card-retry" @click="emit('retry')">Try again</button>
  </p>
  <div v-if="kind === 'chart'" class="sc-body">
    <ZoomableChart
      :label="label"
      :series="lines"
      :presets="presets"
      :preset="preset"
      :now="now"
      :resolution="data?.resolution ?? null"
      :loading="loading"
      :layout="view"
      :hidden-series="hidden"
      wheel-mode="modifier"
      compact
      :empty-text="problem ? '' : 'No data in this window.'"
      @window="emit('show', $event)"
      @update:preset="emit('preset', $event)"
      @update:layout="setLayout"
      @update:hidden-series="hidden = $event"
    />
    <p v-if="beyondPlan" class="sc-sub" data-testid="card-plan-note">Saved for {{ windowLabel(window) }}. Your plan keeps up to {{ windowLabel(planCeiling(allowed) ?? '24h') }}.</p>
  </div>
  <template v-else-if="!data">
    <div v-if="!problem" class="sc-body" aria-busy="true" data-testid="card-loading"><span class="skel" style="width: 46%; height: 30px" /><span class="skel" style="height: 72px" /></div>
  </template>
  <p v-else-if="!first || !spec" class="sc-sub sc-none" data-testid="card-empty">Nothing to show.</p>
  <KpiBody v-else-if="kind === 'kpi'" :data="data" :series="first" :spec="spec" :window="window" />
  <template v-else-if="kind === 'breakdown'">
    <p class="sc-sub sc-lead">{{ what }} · {{ when }}<template v-if="spec?.metric === CORE_FAMILY && rows.length === 10"> · Top 10 cores</template><template v-if="total"> · <b data-testid="breakdown-total">{{ total }}</b> in total</template></p>
    <div class="sc-body">
      <ul v-if="rows.length" class="bd" data-testid="breakdown-rows">
        <li v-for="r in rows" :key="r.id" class="bd-row" :class="{ 'bd-other': r.other, plain: !r.share }">
          <span class="bd-l" :class="{ mono: !r.other }" :title="r.label">{{ r.label }}</span>
          <span class="bd-bar" aria-hidden="true"><i :class="{ mute: r.other, warn: r.warn }" :style="{ width: `${r.width.toFixed(1)}%` }" /></span>
          <span class="bd-n">{{ r.value }}</span><span v-if="r.share" class="bd-p">{{ r.share }}</span>
        </li>
      </ul>
      <p v-else class="hint" data-testid="card-empty">No values in this window.</p>
    </div>
  </template>
  <template v-else>
    <p class="sc-sub sc-lead">{{ what }} · {{ windowWords(window) }}</p>
    <div class="sc-body">
      <div v-if="figures.length" class="stats" data-testid="distribution">
        <div v-for="f in figures" :key="f.label" class="stat" :data-figure="f.label"><span>{{ f.label }}</span><b class="num" :title="f.value">{{ f.value }}</b></div>
      </div>
      <p v-else class="hint" data-testid="card-empty">No values in this window.</p>
    </div>
  </template>
</template>
