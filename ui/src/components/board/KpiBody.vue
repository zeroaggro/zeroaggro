<script setup lang="ts">
import { computed } from 'vue';
import type { BoardCardData, BoardDataSeries, BoardSeriesInput, BoardWindow } from '../../api/boardWire';
import { sparkPaths } from '../../domain/analytics';
import { barHeights } from '../../domain/analyticsBoard';
import { kpiFace, squeeze } from '../../domain/projectBoard';

const props = defineProps<{ data: BoardCardData; series: BoardDataSeries; spec: BoardSeriesInput; window: BoardWindow }>();
const face = computed(() => kpiFace(props.series, props.spec, props.data, props.window));
const bars = computed(() => (face.value.bars && face.value.trend.length > 1 ? barHeights(squeeze(face.value.trend, 30, true)) : []));
const spark = computed(() => (face.value.bars ? null : sparkPaths(squeeze(face.value.trend, 90, false))));
</script>

<template>
  <div class="sc-hero">
    <span v-if="face.live" class="live-dot" title="Live" /><b data-testid="kpi-value">{{ face.value }}</b><small v-if="face.suffix">{{ face.suffix }}</small>
  </div>
  <p class="sc-sub">{{ face.sub }}</p>
  <div class="sc-body">
    <div v-if="face.cells.length" class="sc-strip" :class="['one', 'two', 'three'][face.cells.length - 1]">
      <div v-for="c in face.cells" :key="c.label" class="sc-c" data-testid="kpi-cell"><span>{{ c.label }}</span><b :title="c.value">{{ c.value }}</b></div>
    </div>
    <div v-if="bars.length || spark" class="sc-days">
      <div v-if="bars.length" class="sc-bars" :class="{ dense: bars.length > 14 }" aria-hidden="true"><i v-for="(h, i) in bars" :key="i" :style="{ height: `${Math.max(4, h).toFixed(1)}%` }" /></div>
      <svg v-else-if="spark" class="spk" viewBox="0 0 100 30" preserveAspectRatio="none" aria-hidden="true">
        <path class="spk-a" :d="spark.area" /><path class="spk-l" :d="spark.line" vector-effect="non-scaling-stroke" />
      </svg>
      <div class="sc-ax"><span>{{ face.from }}</span><span>{{ face.to }}</span></div>
    </div>
  </div>
</template>
