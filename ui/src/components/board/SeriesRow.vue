<script setup lang="ts">
/** One series of a card: device or app, which one, its metric, what to do with the values, and a label. */
import { computed } from 'vue';
import { coreNumber } from '../../api/map';
import type { BoardAgg, BoardKind, BoardSource } from '../../api/boardWire';
import {
  aggChoices,
  AGGS,
  chooseEntity,
  chooseMetric,
  chosenMetric,
  entityName,
  MAX_SERIES_LABEL,
  metricChoices,
  metricName,
  type BoardCatalog,
  type SeriesDraft,
} from '../../domain/projectBoard';
import Icon from '../Icon.vue';

const props = defineProps<{
  modelValue: SeriesDraft;
  /** Its place, which gives a chart line its colour. */
  index: number;
  kind: BoardKind;
  catalog: BoardCatalog;
  /** "Left axis" and "%", on a chart. */
  axis?: { place: string; unit: string } | null;
  removable: boolean;
  /** Why the server refuses this row, and which field it means. */
  problem: { text: string; part: string } | null;
}>();
const emit = defineEmits<{ 'update:modelValue': [row: SeriesDraft]; remove: [] }>();

const row = computed(() => props.modelValue);
const name = computed(() => `Series ${props.index + 1}`);
const isDevice = computed(() => row.value.source === 'device');
const entityId = computed(() => (isDevice.value ? row.value.device_id : row.value.app_id) ?? '');
const known = computed(() => entityName(row.value, props.catalog) !== null);

/** Devices and apps with something this kind of card can show, and the chosen one. */
function entities(source: BoardSource) {
  const list = source === 'device' ? props.catalog.devices.map((d) => ({ id: d.id, name: d.name })) : props.catalog.apps.map((a) => ({ id: a.id, name: a.name }));
  return list.filter((e) => e.id === entityId.value || metricChoices(source === 'device' ? { source, device_id: e.id, metric: '' } : { source, app_id: e.id, metric: '' }, props.kind, props.catalog).length > 0);
}
const options = computed(() => entities(row.value.source));
const sources = computed(() =>
  ([['device', 'Device'], ['app', 'App']] as const).filter(([id]) => id === row.value.source || entities(id).length > 0),
);
const metrics = computed(() => metricChoices(row.value, props.kind, props.catalog));
const cores = computed(() => metrics.value.filter((m) => coreNumber(m.metric) !== null));
const otherMetrics = computed(() => metrics.value.filter((m) => coreNumber(m.metric) === null));
const metric = computed(() => (row.value.metric ? chosenMetric(row.value) : ''));
const metricKnown = computed(() => metrics.value.some((m) => m.id === metric.value));
const aggs = computed(() => aggChoices(row.value, props.kind, props.catalog));
const suggested = computed(() => [entityName(row.value, props.catalog), metricName(row.value, props.kind, props.catalog)].filter(Boolean).join(' · '));

const picked = (e: Event) => (e.target as HTMLSelectElement | HTMLInputElement).value;
const bad = (...parts: string[]) => !!props.problem && parts.includes(props.problem.part);
function setSource(source: BoardSource) {
  const first = entities(source)[0];
  if (first) emit('update:modelValue', chooseEntity(row.value, source, first.id, props.kind, props.catalog));
}
</script>

<template>
  <div class="srow" :class="{ one: kind !== 'chart', gone: row.missing }" role="group" :aria-label="name" data-testid="series-row">
    <span v-if="kind === 'chart'" class="srow-n">
      <svg class="zsw" :class="`k${index}`" viewBox="0 0 22 8" aria-hidden="true"><path d="M1 4H21" /></svg><b>{{ index + 1 }}</b>
    </span>
    <div class="srow-f">
      <select class="in" :value="row.source" :aria-label="`${name}: source`" :class="{ err: bad('source') }" data-testid="series-source" @change="setSource(picked($event) as BoardSource)">
        <option v-for="[id, label] in sources" :key="id" :value="id">{{ label }}</option>
      </select>
      <select
        class="in"
        :value="known ? entityId : ''"
        :aria-label="`${name}: ${isDevice ? 'device' : 'app'}`"
        :class="{ err: !known || bad('device_id', 'app_id') }"
        data-testid="series-entity"
        @change="emit('update:modelValue', chooseEntity(row, row.source, picked($event), kind, catalog))"
      >
        <option v-if="!known" value="" disabled>{{ isDevice ? 'Deleted device' : 'Deleted app' }}</option>
        <option v-for="e in options" :key="e.id" :value="e.id">{{ e.name }}</option>
      </select>
      <select
        class="in"
        :value="metric"
        :aria-label="`${name}: metric`"
        :class="{ err: (known && row.missing) || bad('metric', 'source_id') }"
        :disabled="!known"
        data-testid="series-metric"
        @change="emit('update:modelValue', chooseMetric(row, picked($event), kind, catalog))"
      >
        <option v-if="!metric" value="" disabled>{{ metrics.length ? 'Pick a metric…' : 'Nothing to show here' }}</option>
        <option v-else-if="!metricKnown" :value="metric" disabled>{{ row.missing && known ? 'Deleted: ' : '' }}{{ metricName(row, kind, catalog) }}</option>
        <option v-for="m in otherMetrics" :key="m.id" :value="m.id">{{ m.label }}</option>
        <optgroup v-if="cores.length" label="CPU cores">
          <option v-for="m in cores" :key="m.id" :value="m.id">{{ m.label }}</option>
        </optgroup>
      </select>
      <select class="in" :value="row.agg ?? ''" :aria-label="`${name}: aggregation`" :class="{ err: bad('agg') }" :disabled="row.missing" data-testid="series-agg" @change="emit('update:modelValue', { ...row, agg: picked($event) as BoardAgg })">
        <option v-for="a in aggs" :key="a" :value="a">{{ AGGS[a].label }}</option>
      </select>
      <input
        v-if="!row.missing"
        class="in srow-l"
        :value="row.label ?? ''"
        :maxlength="MAX_SERIES_LABEL"
        :placeholder="suggested"
        :aria-label="`${name}: label, optional`"
        :class="{ err: bad('label') }"
        autocomplete="off"
        data-testid="series-label"
        @input="emit('update:modelValue', { ...row, label: picked($event).trim() ? picked($event) : undefined })"
      />
    </div>
    <button v-if="removable" type="button" class="icon-btn" :title="`Remove series ${index + 1}`" :aria-label="`Remove series ${index + 1}`" data-testid="series-remove" @click="emit('remove')"><Icon name="x" /></button>
    <span v-else />
    <span v-if="problem" class="srow-ax ferr" role="alert" data-testid="series-problem"><Icon name="crit" size="sm" />{{ problem.text }}</span>
    <span v-else-if="row.missing" class="srow-ax ferr" data-testid="series-missing"><Icon name="warn" size="sm" />Missing source — replace or remove</span>
    <span v-else-if="axis" class="srow-ax" data-testid="series-axis"><b>{{ axis.place }}</b><span>· {{ axis.unit }}</span></span>
    <span v-else-if="row.agg" class="srow-ax">{{ AGGS[row.agg].label }}: {{ AGGS[row.agg].help }}</span>
  </div>
</template>
