<script setup lang="ts">
/** The buckets of a chart's window as a table, newest first: the accessible form of ZoomableChart's plots. */
import { computed } from 'vue';
import type { TimeWindow } from '../../domain/analyticsQuery';
import { axisOf, bucketText, valueAt, valueText, visibleBuckets, type ZoomSeries } from '../../domain/zoomChart';

const props = defineProps<{ series: readonly ZoomSeries[]; window: TimeWindow }>();

const rows = computed(() => {
  const axis = axisOf(props.series);
  if (!axis) return [];
  const { first, last } = visibleBuckets(axis, props.window);
  const out: { at: number; time: string; cells: string[] }[] = [];
  for (let i = last; i >= first; i--) {
    const at = axis.startMs + i * axis.stepMs;
    out.push({ at, time: bucketText(at, axis.stepMs), cells: props.series.map((s) => valueText(s, valueAt(s, at + axis.stepMs / 2))) });
  }
  return out;
});
</script>

<template>
  <div class="tbl-wrap zc-table" tabindex="0" role="region" aria-label="Chart data">
    <table class="tbl" data-testid="zoom-table">
      <thead>
        <tr><th>Time (UTC)</th><th v-for="s in series" :key="s.id">{{ s.label }}</th></tr>
      </thead>
      <tbody>
        <tr v-for="r in rows" :key="r.at"><td class="whitespace-nowrap">{{ r.time }}</td><td v-for="(c, k) in r.cells" :key="k">{{ c }}</td></tr>
      </tbody>
    </table>
  </div>
</template>
