<script setup lang="ts">
/**
 * A bar chart as inline SVG, sized to its container: four grid lines with compact labels, thinned
 * x labels, and a tooltip on hover or on the arrow keys (the chart is focusable). The table view
 * next to it carries the same numbers for screen readers.
 */
import { computed, onBeforeUnmount, onMounted, ref } from 'vue';
import { formatCompact, type ChartBar } from '../../domain/analytics';


const props = withDefaults(defineProps<{ bars: readonly ChartBar[]; label: string; labelWidth?: number; maxBar?: number; hist?: boolean }>(), {
  labelWidth: 50,
  maxBar: 24,
  hist: false,
});

const el = ref<HTMLElement | null>(null);
const size = ref({ w: 0, h: 0 });
const active = ref(-1);
const tipPos = ref<{ left: number; top: number } | null>(null);
let ro: ResizeObserver | null = null;

function measure() {
  const e = el.value;
  if (!e) return;
  // jsdom and hidden tabs report 0: draw at a sensible default width instead of nothing.
  size.value = { w: e.clientWidth || 640, h: e.clientHeight || (props.hist ? 190 : 232) };
}
onMounted(() => {
  measure();
  if (typeof ResizeObserver !== 'undefined' && el.value) {
    ro = new ResizeObserver(measure);
    ro.observe(el.value);
  }
});
onBeforeUnmount(() => ro?.disconnect());

/** A round axis top in 4 steps of 1, 2, 2.5 or 5 × 10^n. */
function niceTop(max: number): number {
  const raw = max / 4;
  const mag = Math.pow(10, Math.floor(Math.log10(raw)));
  const step = Math.max(1, [1, 2, 2.5, 5, 10].map((x) => x * mag).find((x) => x * 4 >= max) ?? mag * 10);
  return Math.ceil(step) * 4;
}

const PL = 40;
const PR = 4;
const PT = 8;
const PB = 22;

const geo = computed(() => {
  const { w: W, h: H } = size.value;
  const n = props.bars.length;
  if (W < 60 || !n) return null;
  const iw = W - PL - PR;
  const ih = H - PT - PB;
  const slot = iw / n;
  const top = niceTop(Math.max(...props.bars.map((b) => b.value), 1));
  const bw = Math.max(1, Math.min(props.maxBar, slot - (slot >= 8 ? 2 : slot >= 4 ? 1 : 0.6)));
  const base = PT + ih;
  const y = (v: number) => PT + ih - (v / top) * ih;
  const grid = [0, 1, 2, 3, 4].map((k) => ({ y: Math.round(y((top / 4) * k)) + 0.5, label: formatCompact((top / 4) * k) }));
  const every = Math.max(1, Math.ceil(n / Math.max(2, Math.floor(iw / props.labelWidth))));
  const bars = props.bars.map((b, i) => {
    const x = PL + slot * i + (slot - bw) / 2;
    const h = (b.value / top) * ih;
    const r = Math.min(4, bw / 2, h);
    const yt = base - h;
    const d =
      h > 0
        ? `M${x.toFixed(2)},${base} V${(yt + r).toFixed(2)} Q${x.toFixed(2)},${yt.toFixed(2)} ${(x + r).toFixed(2)},${yt.toFixed(2)} H${(x + bw - r).toFixed(2)} Q${(x + bw).toFixed(2)},${yt.toFixed(2)} ${(x + bw).toFixed(2)},${(yt + r).toFixed(2)} V${base} Z`
        : null;
    const showLabel = (n - 1 - i) % every === 0;
    return { d, partial: !!b.partial, labelX: PL + slot * (i + 0.5), showLabel, anchor: i === n - 1 && slot < 40 ? 'end' : 'middle', label: b.label };
  });
  return { W, H, slot, grid, bars };
});

function indexAt(clientX: number): number {
  const g = geo.value;
  const e = el.value;
  if (!g || !e) return -1;
  const i = Math.floor((clientX - e.getBoundingClientRect().left - PL) / g.slot);
  return i >= 0 && i < props.bars.length ? i : -1;
}

function show(i: number, cx?: number, cy?: number) {
  active.value = i;
  const e = el.value;
  const g = geo.value;
  if (i < 0 || !e || !g) {
    tipPos.value = null;
    return;
  }
  const r = e.getBoundingClientRect();
  const x = cx ?? r.left + PL + g.slot * (i + 0.5);
  const y = cy ?? r.top + 30;
  const vw = document.documentElement.clientWidth || window.innerWidth;
  const tw = 220;
  tipPos.value = { left: Math.max(8, Math.min(x + 14 + tw > vw - 8 ? x - tw - 14 : x + 14, vw - tw - 8)), top: Math.max(8, y - 90) };
}

function onMove(e: PointerEvent) {
  show(indexAt(e.clientX), e.clientX, e.clientY);
}

function onKey(e: KeyboardEvent) {
  const n = props.bars.length;
  if (!n) return;
  if (e.key === 'ArrowRight' || e.key === 'ArrowLeft') {
    e.preventDefault();
    const next = active.value < 0 ? (e.key === 'ArrowRight' ? 0 : n - 1) : active.value + (e.key === 'ArrowRight' ? 1 : -1);
    show(Math.max(0, Math.min(n - 1, next)));
  } else if (e.key === 'Home' || e.key === 'End') {
    e.preventDefault();
    show(e.key === 'Home' ? 0 : n - 1);
  } else if (e.key === 'Escape') {
    show(-1);
  }
}

const tip = computed(() => (active.value >= 0 ? props.bars[active.value] ?? null : null));
</script>

<template>
  <div
    ref="el"
    class="plot2"
    :class="{ hist }"
    tabindex="0"
    role="img"
    :aria-label="label"
    data-testid="bar-chart"
    @pointermove="onMove"
    @pointerleave="show(-1)"
    @keydown="onKey"
    @blur="show(-1)"
  >
    <svg v-if="geo" :width="geo.W" :height="geo.H" :viewBox="`0 0 ${geo.W} ${geo.H}`" :class="{ hov: active >= 0 }" aria-hidden="true">
      <template v-for="(g, k) in geo.grid" :key="`g${k}`">
        <line class="gridl" :x1="PL" :x2="geo.W - PR" :y1="g.y" :y2="g.y" />
        <text class="tick" :x="PL - 8" :y="g.y + 3.5" text-anchor="end">{{ g.label }}</text>
      </template>
      <template v-for="(b, i) in geo.bars" :key="`b${i}`">
        <path v-if="b.d" class="bar" :class="{ part: b.partial, on: i === active }" :d="b.d" :data-i="i" />
        <text v-if="b.showLabel" class="tick" :x="b.labelX.toFixed(1)" :y="geo.H - 5" :text-anchor="b.anchor">{{ b.label }}</text>
      </template>
    </svg>
    <div v-if="tip && tipPos" class="tip" role="status" :style="{ left: `${tipPos.left}px`, top: `${tipPos.top}px` }" data-testid="chart-tip">
      <b>{{ tip.tipTitle }}</b>
      <div v-for="([k, v], j) in tip.tipRows" :key="j"><span>{{ k }}</span><span>{{ v }}</span></div>
    </div>
  </div>
</template>
