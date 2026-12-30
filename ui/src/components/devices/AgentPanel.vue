<script setup lang="ts">
/** A host agent's page: its correlated metrics, disks, folder sizes, heartbeats and the sources it collects. */
import { computed, ref, watch } from 'vue';
import { coreNumber } from '../../api/map';
import { BASE_METRIC_RANGES, type Issue, type Node, type Project, type Source } from '../../api/types';
import { useNodeMetrics } from '../../queries';
import { keepPrevious } from '../../queries/analytics';
import type { TimeWindow } from '../../domain/analyticsQuery';
import { breachWindowStart } from '../../domain/chart';
import { formatBytes, formatBytesPair, formatDelta } from '../../domain/format';
import { diskPercent, diskWarning, folderShares, heartbeatLast, heartbeatNext, heartbeatStateClass, missedBeats } from '../../domain/nodes';
import { plural } from '../../domain/project';
import { chartSeed, windowOfPreset, windowOfView } from '../../domain/projectBoard';
import { devicePresets, MAX_ZOOM_SERIES, type ChartLayout, type PresetId } from '../../domain/zoomChart';
import { chartedMetrics, deviceSeries } from '../../domain/zoomSeries';
import { useAppState } from '../../state/appState';
import Icon from '../Icon.vue';
import QueryError from '../QueryError.vue';
import SegButton from '../SegButton.vue';
import ZoomableChart from '../charts/ZoomableChart.vue';
import CorePicker from './CorePicker.vue';
import SourceList from './SourceList.vue';

const props = defineProps<{
  project: Project;
  node: Node;
  /** The device's open issues. */
  issues: Issue[];
  /** The project's open issues; null while unknown. */
  open: Issue[] | null;
  /** The sources of this device; null while unknown. */
  sources: Source[] | null;
  /** A relay serves the dashboard: its config file declares the agents. */
  onRelay: boolean;
  now: number;
}>();

const { state, actions } = useAppState();
/** The window the chart asks for; null until it is there. */
const asked = ref<TimeWindow | null>(null);
const extra = ref('');
const pickedCores = ref<string[]>([]);
const coresFill = computed(() => pickedCores.value.length >= MAX_ZOOM_SERIES);
const picks = computed(() => extra.value ? [extra.value, ...pickedCores.value] : pickedCores.value);
// Range and window belong to one device: another one starts with its own default.
watch(
  [() => props.project.id, () => props.node.id],
  ([, id]) => {
    if (state.selectedNode[props.project.id] !== id) actions.selectNode(props.project.id, id);
    asked.value = null;
    extra.value = '';
    pickedCores.value = [];
  },
  { immediate: true },
);
const presets = computed(() => devicePresets(props.project.metric_ranges ?? BASE_METRIC_RANGES, props.onRelay));
/** The chosen range, or the device's default one, as far as the project's plan allows it; else a day. */
const preset = computed<PresetId>(() => [state.range, props.node.default_range].find((r): r is PresetId => presets.value.some((p) => p.id === r)) ?? '24h');
const metricsQuery = keepPrevious(useNodeMetrics(() => props.project.id, () => props.node.id, asked), () => `${props.project.id}:${props.node.id}`);
const metrics = computed(() => metricsQuery.value.data ?? null);
const cores = computed(() => (metrics.value?.series ?? []).flatMap((s) => {
  const number = coreNumber(s.metric_name);
  return number === null ? [] : [{ id: s.metric, label: s.name, number }];
}).sort((a, b) => a.number - b.number));
watch(metrics, (answer) => {
  if (!answer) return;
  const present = (id: string) => answer.series.some((s) => s.metric === id);
  if (!present(extra.value)) extra.value = '';
  pickedCores.value = pickedCores.value.filter(present);
});
const charted = computed(() => (metrics.value ? chartedMetrics(metrics.value, picks.value) : []));
// Only resample cores that will be drawn. The table keeps every other metric.
const table = computed(() => {
  const m = metrics.value;
  if (!m) return [];
  return deviceSeries({ ...m, series: m.series.filter((s) => coreNumber(s.metric_name) === null || charted.value.includes(s.metric)) });
});
const series = computed(() => charted.value.flatMap((id) => table.value.filter((s) => s.id === id)));
const choices = computed(() => (metrics.value?.series ?? [])
  .filter((s) => s.metric === extra.value || (!charted.value.includes(s.metric) && coreNumber(s.metric_name) === null))
  .sort((a, b) => Number(b.metric_name === 'memory_used_bytes') - Number(a.metric_name === 'memory_used_bytes')));
const remaining = computed(() => choices.value.length - (extra.value ? 1 : 0));
const hasCustom = computed(() => !!metrics.value?.series.some((s) => s.group === 'custom'));
/** With open issues: the time since a metric crossed its threshold, if the data reaches until now. */
const breach = computed(() => {
  const s = props.issues.length ? table.value.find((x) => x.threshold) : undefined;
  const threshold = metrics.value?.series.find((x) => x.metric === s?.id)?.threshold;
  if (!s || !threshold || s.startMs + s.values.length * s.stepMs < props.now) return [];
  const start = breachWindowStart(s.values, threshold);
  if (start === null) return [];
  const label = `Open issue window · ${s.label} ${threshold.direction === 'below' ? '<' : '>'} ${threshold.at} ${s.suffix}`.trim();
  return [{ from: s.startMs + start * s.stepMs, to: props.now, label }];
});
const shares = computed(() => folderShares(props.node.folders));
/* ───────── What "Pin to Dashboard" takes: the chart as it is on screen ───────── */
const layout = ref<ChartLayout>('stacked');
const hidden = ref<readonly string[]>([]);
watch([() => props.project.id, () => props.node.id], () => (hidden.value = []));
watch(charted, (ids) => {
  // A failed request empties the chart. Keep what is hidden until the next answer.
  if (!metrics.value) return;
  hidden.value = hidden.value.filter((id) => ids.includes(id));
});
const pinSeed = computed(() => {
  const shown = charted.value.flatMap((id) => (metrics.value?.series ?? []).filter((s) => s.metric === id)).map((s) => ({
    id: s.metric,
    spec: { source: 'device' as const, device_id: props.node.id, source_id: s.source_id, metric: s.metric_name, agg: 'avg' as const },
  }));
  return chartSeed(shown, hidden.value, layout.value, asked.value ? windowOfView(asked.value, props.now, presets.value) : windowOfPreset(preset.value));
});
defineExpose({ pinSeed });

/** The 7-day column only when some folder has history (the read API has none). */
const hasFolderDeltas = computed(() => props.node.folders.some((f) => f.delta_7d_bytes !== null));
</script>

<template>
  <section class="card">
    <div class="chart-h">
      <div class="min-w-[200px] flex-1">
        <h3>Metrics</h3>
        <p>{{ hasCustom ? 'System and custom JSON metrics' : 'System metrics' }} on one time axis<template v-if="onRelay"> · raw samples, 48 h</template> · click a series to show or hide it</p>
      </div>
      <label v-if="choices.length" class="zc-more">
        <span>{{ remaining ? plural(remaining, 'more metric', 'more metrics') : 'Selected metric' }}</span>
        <select v-model="extra" class="in" data-testid="more-metrics" :disabled="coresFill" :title="coresFill ? `The chart is full: ${MAX_ZOOM_SERIES} CPU cores are picked` : undefined">
          <option value="">Put one into the chart…</option>
          <option v-for="s in choices" :key="s.metric" :value="s.metric">{{ s.name }}</option>
        </select>
      </label>
      <CorePicker v-if="cores.length" :key="`${project.id}:${node.id}`" v-model="pickedCores" :cores="cores" :full="picks.length >= MAX_ZOOM_SERIES" />
      <div class="seg icons" role="group" aria-label="Chart or table">
        <SegButton :on="state.chartMode === 'chart'" title="Chart" aria-label="Chart view" @click="actions.setChartMode('chart')"><Icon name="chart" /></SegButton>
        <SegButton :on="state.chartMode === 'table'" title="Table" aria-label="Table view" @click="actions.setChartMode('table')"><Icon name="table" /></SegButton>
      </div>
    </div>
    <QueryError v-if="metricsQuery.error" title="Couldn’t load metrics" :error="metricsQuery.error" :framed="false" />
    <div class="zc-pad">
      <ZoomableChart
        :key="`${project.id}:${node.id}`"
        v-model:layout="layout"
        v-model:hidden-series="hidden"
        :label="`Metrics of ${node.name}`"
        :series="series"
        :table-series="table"
        :presets="presets"
        :preset="preset"
        :now="now"
        :resolution="metrics?.resolution ?? null"
        :loading="metricsQuery.loading"
        :view="state.chartMode"
        :bands="breach"
        :note="onRelay ? 'kept 48 h' : ''"
        :empty-text="metricsQuery.error ? '' : 'No metrics in this window yet.'"
        @window="asked = $event"
        @update:preset="actions.setRange($event)"
      />
    </div>
  </section>

  <div class="grid3">
    <section class="card">
      <div class="card-h"><Icon name="disk" /><h3>Disks</h3></div>
      <div class="card-b">
        <p v-if="!node.disks.length" class="dim" data-testid="no-disks">No disk metrics reported yet.</p>
        <ul v-else class="rows">
          <li v-for="d in node.disks" :key="d.key">
            <div class="row-top"><b class="mono">{{ d.mount }}</b><span class="r">{{ formatBytesPair(d.used_bytes, d.total_bytes) }} · {{ diskPercent(d) }}%</span></div>
            <div class="meter" :class="{ warn: diskWarning(d) }" role="img" :aria-label="`${diskPercent(d)}% used`"><i :style="{ width: `${diskPercent(d)}%` }" /></div>
            <div v-if="diskWarning(d)" class="row-sub warn"><Icon name="warn" size="sm" />{{ diskWarning(d) }}</div>
          </li>
        </ul>
      </div>
    </section>
    <section class="card">
      <div class="card-h"><Icon name="folder" /><h3>Folder sizes</h3><span v-if="hasFolderDeltas" class="dim ml-auto">7-day change</span></div>
      <div class="card-b">
        <p v-if="!node.folders.length" class="dim">No folder sizes reported yet.</p>
        <ul v-else class="rows">
          <li v-for="(f, i) in node.folders" :key="f.path">
            <div class="row-top"><b class="mono">{{ f.path }}</b><span class="r">{{ formatBytes(f.size_bytes) }} <span v-if="f.delta_7d_bytes !== null" class="dim">{{ formatDelta(f.delta_7d_bytes) }}</span></span></div>
            <div class="meter"><i :style="{ width: `${shares[i]}%` }" /></div>
          </li>
        </ul>
      </div>
    </section>
    <section class="card">
      <div class="card-h"><Icon name="heartbeat" /><h3>Heartbeat &amp; Dead-Man’s-Switch</h3></div>
      <div class="card-b">
        <ul class="rows">
          <li v-for="hb in node.heartbeats" :key="hb.name">
            <div class="row-top"><b>{{ hb.name }}</b><span class="r"><span class="st" :class="heartbeatStateClass(hb)">{{ heartbeatLast(hb, now) }}</span></span></div>
            <div class="row-sub">{{ hb.rule }}<template v-if="heartbeatNext(hb, now)"> · {{ heartbeatNext(hb, now) }}</template></div>
            <div v-if="hb.history" class="beats" role="img" :aria-label="`Recent beats: ${missedBeats(hb)} missed or late of ${hb.history.length}`">
              <i v-for="(b, j) in hb.history" :key="j" :class="b" />
            </div>
          </li>
        </ul>
      </div>
    </section>
  </div>

  <template v-if="sources">
    <div class="sec-t">
      <h2>Collected sources on this device</h2>
      <span>{{ plural(sources.length, 'source', 'sources') }} · declared in <span class="mono">{{ onRelay ? 'relay.json' : 'agent.yaml' }}</span>, read-only here</span>
    </div>
    <SourceList v-if="sources.length" :sources="sources" :open="open" data-testid="device-sources" />
    <p v-else class="cap-line" data-testid="no-device-sources">No source of this device has reported yet.</p>
  </template>
</template>
