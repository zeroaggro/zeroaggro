<script setup lang="ts">
/**
 * One time-series chart for devices and apps (issue #278, approved mockup
 * docs/mockups/zeroaggro-project-workspace.html): 1–4 series on one time axis that zooms (wheel,
 * pinch, + −), pans (drag, ← →) and brushes (Shift-drag or "Select").
 *
 * The chart owns the window; the layout and the hidden series too, unless they are bound with
 * `v-model:layout` and `v-model:hidden-series`. It says which window to load
 * (`window`: at once when mounted, then debounced) and draws whatever `series` hold, so the old
 * data stretches and shifts under the cursor until the new data is there. While the window ends
 * at now it follows the clock. All maths is in domain/zoomChart.ts.
 */
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue';
import type { Resolution } from '../../api/types';
import type { TimeWindow } from '../../domain/analyticsQuery';
import {
  axisLabels,
  axisOf,
  brushWindow,
  bucketText,
  chartKey,
  clampWindow,
  historyStart,
  inViewCaption,
  inViewValue,
  isLive,
  MAX_ZOOM_SERIES,
  panWindow,
  PLOT_H,
  PLOT_W,
  planLayout,
  presetOf,
  rangeText,
  requestWindow,
  resolutionLabel,
  seriesPaths,
  spanLabel,
  stepLabel,
  timeTicks,
  tipPosition,
  valueAt,
  valueText,
  visibleBuckets,
  wheelFactor,
  yAxis,
  yOf,
  zoomWindow,
  type ChartLayout,
  type PresetId,
  type SeriesPaths,
  type WindowLimits,
  type YAxis,
  type ZoomPreset,
  type ZoomSeries,
} from '../../domain/zoomChart';
import Icon from '../Icon.vue';
import SegButton from '../SegButton.vue';
import ZoomTable from './ZoomTable.vue';

const props = withDefaults(
  defineProps<{
    /** Names the chart for assistive technology. */
    label: string;
    /** At most four are drawn. A series keeps its place's colour and dash, also while others are hidden. */
    series: readonly ZoomSeries[];
    presets: readonly ZoomPreset[];
    /** The preset to start with. Setting another one shows it; the user's own choice comes back as `update:preset`. */
    preset: PresetId;
    now: number;
    /** How far back the data goes, also the longest window; default: the longest preset. */
    maxSpanMs?: number;
    minSpanMs?: number;
    /** What the data on screen is made of, from the API's answer. */
    resolution?: Resolution | null;
    /** A window is being loaded. */
    loading?: boolean;
    /** `direct`: the wheel zooms. `modifier`: only with Ctrl/⌘ or while the chart has the focus, so a page of cards scrolls. */
    wheelMode?: 'direct' | 'modifier';
    /** The size for a dashboard card. */
    compact?: boolean;
    /** The same data as a table instead of plots. */
    view?: 'chart' | 'table';
    /** What the table lists, if not the visible series. */
    tableSeries?: readonly ZoomSeries[];
    /** Marked stretches of time, such as an open issue. */
    bands?: readonly { from: number; to: number; label: string }[];
    /** A few words next to the resolution. */
    note?: string;
    /** Shown when there is no series to draw. */
    emptyText?: string;
  }>(),
  {
    minSpanMs: 10 * 60_000,
    resolution: null,
    wheelMode: 'direct',
    view: 'chart',
    bands: () => [],
    note: '',
    emptyText: 'No data yet.',
  },
);
const emit = defineEmits<{ window: [w: TimeWindow]; 'update:preset': [id: PresetId] }>();
/** The layout the user wants. More than two units in view are stacked all the same. */
const layout = defineModel<ChartLayout>('layout', { default: 'stacked' });
/** IDs of the series switched off; when that is every one, all are shown. */
const hidden = defineModel<readonly string[]>('hiddenSeries', { default: () => [] });

/** Between the last wheel, drag or key event and the request. */
const SETTLE_MS = 200;
/** How long the resolution pill stands out after a change. */
const FLASH_MS = 900;
/** A brush shorter than this many pixels is a click. */
const MIN_BRUSH_PX = 6;
/** Pinch maths breaks down when the fingers almost touch. */
const MIN_PINCH_PX = 24;

/* ───────── Window ───────── */
const limits = computed<WindowLimits>(() => ({
  now: props.now,
  minSpan: props.minSpanMs,
  maxSpan: props.maxSpanMs ?? Math.max(...props.presets.map((p) => p.ms)),
}));
const presetById = (id: PresetId) => props.presets.find((p) => p.id === id) ?? props.presets[props.presets.length - 1]!;
/** The preset Reset goes back to: the last one chosen. */
const home = ref<ZoomPreset>(presetById(props.preset));
/** `to: null` follows the clock. */
const shown = ref<{ span: number; to: number | null }>({ span: home.value.ms, to: null });
const win = computed<TimeWindow>(() => {
  const to = shown.value.to ?? props.now;
  return clampWindow({ from: to - shown.value.span, to }, limits.value);
});
const span = computed(() => win.value.to - win.value.from);
const activePreset = computed(() => presetOf(win.value, props.now, props.presets));

/** The window to read out: set once the user's change settled, so neither a drag's steps, a refresh nor the clock are. */
const spoken = ref('');
let speakTimer: ReturnType<typeof setTimeout> | undefined;
function announce() {
  spoken.value = '';
  clearTimeout(speakTimer);
  speakTimer = setTimeout(() => (spoken.value = rangeText(win.value)), SETTLE_MS);
}
function show(w: TimeWindow) {
  announce();
  shown.value = { span: w.to - w.from, to: isLive(w, props.now) ? null : w.to };
}
function showPreset(p: ZoomPreset) {
  announce();
  home.value = p;
  shown.value = { span: p.ms, to: null };
}
function choosePreset(p: ZoomPreset) {
  showPreset(p);
  emit('update:preset', p.id);
}
const reset = () => showPreset(home.value);
const zoom = (factor: number, at = 0.5) => show(zoomWindow(win.value, factor, at, limits.value));
watch(
  () => props.preset,
  (id) => {
    if (id !== home.value.id) showPreset(presetById(id));
  },
);

const wanted = computed(() => requestWindow(win.value));
const settling = ref(false);
let settleTimer: ReturnType<typeof setTimeout> | undefined;
let asked: TimeWindow | null = null;
function ask() {
  settling.value = false;
  const w = wanted.value;
  if (asked && asked.from === w.from && asked.to === w.to) return;
  asked = w;
  emit('window', w);
}
watch(
  () => `${wanted.value.from}-${wanted.value.to}`,
  () => {
    clearTimeout(settleTimer);
    settling.value = true;
    settleTimer = setTimeout(ask, SETTLE_MS);
  },
);
onMounted(ask);
const busy = computed(() => !!props.loading || settling.value);

/* ───────── Series and layout ───────── */
const all = computed(() => props.series.slice(0, MAX_ZOOM_SERIES).map((s, slot) => ({ s, slot })));
const multi = computed(() => all.value.length > 1);
const visible = computed(() => {
  const on = all.value.filter(({ s }) => !hidden.value.includes(s.id));
  return on.length ? on : all.value;
});
const isVisible = (id: string) => visible.value.some(({ s }) => s.id === id);
const isLast = (id: string) => visible.value.length === 1 && isVisible(id);
function toggle(id: string) {
  if (isLast(id)) return;
  hidden.value = isVisible(id) ? [...hidden.value, id] : hidden.value.filter((h) => h !== id);
}
const chipTitle = (s: ZoomSeries) => (isLast(s.id) ? 'At least one series stays visible' : `${isVisible(s.id) ? 'Hide' : 'Show'} ${s.label}`);

const plan = computed(() => planLayout(visible.value.map(({ s }) => s), layout.value));
const overlay = computed(() => multi.value && plan.value.layout === 'overlay');

/* ───────── Plots ───────── */
/** Pixel width of the plots; the default only matters where nothing is laid out (tests). */
const width = ref(640);
const area = ref<HTMLElement | null>(null);
let observer: ResizeObserver | null = null;
function measure() {
  const w = area.value?.clientWidth;
  if (w) width.value = w;
}
onMounted(() => {
  measure();
  if (typeof ResizeObserver === 'undefined' || !area.value) return;
  observer = new ResizeObserver(measure);
  observer.observe(area.value);
});

type Shown = { s: ZoomSeries; slot: number };
interface Plot {
  key: string;
  shown: (Shown & SeriesPaths & { axis: YAxis })[];
  thresholdY: number | null;
  labels: { text: string; at: string }[];
}
const draw = ({ s, slot }: Shown, axis: YAxis, bars: boolean) => ({ s, slot, axis, ...seriesPaths(s, win.value, axis, bars) });
const plots = computed<Plot[]>(() => {
  if (overlay.value) {
    const axes = plan.value.units.map((unit) => {
      const group = visible.value.filter(({ s }) => s.unit === unit).map(({ s }) => s);
      const axis = yAxis(group, win.value);
      return { unit, axis, labels: axisLabels(group[0]!, axis) };
    });
    return [{
      key: 'overlay',
      shown: visible.value.map((v) => draw(v, axes.find((a) => a.unit === v.s.unit)!.axis, false)),
      thresholdY: null,
      labels: axes.flatMap(({ labels }, i) => [{ text: labels.top, at: i ? 'r' : '' }, { text: labels.bottom, at: i ? 'r b' : 'b' }]).filter((l) => l.text),
    }];
  }
  return visible.value.map((v) => {
    const axis = yAxis([v.s], win.value);
    const labels = axisLabels(v.s, axis);
    const at = v.s.threshold?.at;
    return {
      key: v.s.id,
      shown: [draw(v, axis, true)],
      thresholdY: at !== undefined && at > axis.lo && at < axis.hi ? yOf(at, axis) : null,
      labels: [{ text: labels.top, at: '' }, { text: labels.bottom, at: 'b' }].filter((l) => l.text),
    };
  });
});

const percent = (t: number) => Math.min(100, Math.max(0, ((t - win.value.from) / span.value) * 100));
const bandsShown = computed(() =>
  props.bands.filter((b) => b.to > win.value.from && b.from < win.value.to).map((b) => ({ ...b, left: percent(b.from), width: percent(b.to) - percent(b.from) })),
);
const ticks = computed(() => timeTicks(win.value, width.value));

const axisSeries = computed(() => axisOf(visible.value.map(({ s }) => s)));
const stepMs = computed(() => axisSeries.value?.stepMs ?? 0);
const points = computed(() => {
  if (!axisSeries.value) return 0;
  const { first, last } = visibleBuckets(axisSeries.value, win.value);
  return Math.max(0, last - first + 1);
});
const pointWidth = computed(() => stepLabel(stepMs.value) + (props.resolution === 'raw' && stepMs.value > 30_000 ? ' (from raw samples)' : ''));

const flash = ref(false);
let flashTimer: ReturnType<typeof setTimeout> | undefined;
watch(
  () => props.resolution,
  (r, before) => {
    if (!r || !before) return;
    flash.value = true;
    clearTimeout(flashTimer);
    flashTimer = setTimeout(() => (flash.value = false), FLASH_MS);
  },
);

/* ───────── Hover ───────── */
/** The pointer inside the plots: x from their left edge, y from the top of the area. */
const pointer = ref<{ x: number; y: number } | null>(null);
/** Start of the bucket under the pointer. */
const hoverAt = computed(() => {
  const s = axisSeries.value;
  if (!pointer.value || !s?.values.length) return null;
  const t = win.value.from + (pointer.value.x / width.value) * span.value;
  const { first, last } = visibleBuckets(s, win.value);
  if (last < first) return null;
  return s.startMs + Math.min(last, Math.max(first, Math.floor((t - s.startMs) / s.stepMs))) * s.stepMs;
});
const crossX = computed(() => (hoverAt.value === null ? 0 : (percent(hoverAt.value + stepMs.value / 2) / 100) * width.value));
const hoverText = computed(() => (hoverAt.value === null ? '' : bucketText(hoverAt.value, stepMs.value)));
/** The value at the crosshair, looked up by the middle of its bucket. */
const hoverValue = (s: ZoomSeries) => (hoverAt.value === null ? null : valueAt(s, hoverAt.value + stepMs.value / 2));

/** The big number of a strip: the value under the pointer, else the total or average in view. */
function headline(s: ZoomSeries): { value: string; unit: string } {
  const v = hoverAt.value === null ? inViewValue(s, win.value) : hoverValue(s);
  const value = v === null ? valueText(s, null) : s.format(v);
  if (hoverAt.value === null) return { value, unit: inViewCaption(s) };
  return { value, unit: valueText({ ...s, format: () => '' }, 0, s.stepMs).trim() };
}
const chipValue = (s: ZoomSeries) => (hoverAt.value === null ? valueText(s, inViewValue(s, win.value)) : valueText(s, hoverValue(s), s.stepMs));

const tip = ref<HTMLElement | null>(null);
const crossLabel = ref<HTMLElement | null>(null);
const tipStyle = ref({ left: '0px', top: '0px' });
const crossLabelLeft = ref(0);
watch([pointer, hoverAt, width], async () => {
  if (hoverAt.value === null) return;
  // Both labels are measured with their new text, then kept inside the chart.
  await nextTick();
  const p = pointer.value;
  if (!p || !tip.value || !area.value) return;
  const at = tipPosition(crossX.value, p.y, { w: tip.value.offsetWidth, h: tip.value.offsetHeight }, { w: width.value, h: area.value.clientHeight });
  tipStyle.value = { left: `${at.left}px`, top: `${at.top}px` };
  const half = (crossLabel.value?.offsetWidth ?? 0) / 2;
  crossLabelLeft.value = Math.min(Math.max(crossX.value, half), Math.max(half, width.value - half));
});

/* ───────── Pointer, wheel and keys ───────── */
const mode = ref<'pan' | 'select'>('pan');
const shift = ref(false);
type Gesture =
  | { kind: 'pan'; x0: number; view: TimeWindow }
  | { kind: 'brush'; x0: number; x: number }
  | { kind: 'pinch'; distance: number; at: number; view: TimeWindow };
const gesture = ref<Gesture | null>(null);
const pointers = new Map<number, number>();
const root = ref<HTMLElement | null>(null);

const plotOf = (e: Event) => (e.target as Element | null)?.closest?.('.plot') ?? null;
const offsetX = (clientX: number) => clientX - (area.value?.getBoundingClientRect().left ?? 0);
const fraction = (x: number) => Math.min(1, Math.max(0, x / width.value));
function hoverFrom(e: MouseEvent) {
  pointer.value = { x: offsetX(e.clientX), y: e.clientY - (area.value?.getBoundingClientRect().top ?? 0) };
}
function spread(): { distance: number; middle: number } {
  const [a = 0, b = 0] = [...pointers.values()];
  return { distance: Math.max(MIN_PINCH_PX, Math.abs(a - b)), middle: (a + b) / 2 };
}

function onPointerDown(e: PointerEvent) {
  // A third finger would turn a pinch into a pan.
  if (!plotOf(e) || e.button > 0 || pointers.size === 2) return;
  pointers.set(e.pointerId, offsetX(e.clientX));
  pointer.value = null;
  if (pointers.size === 2) {
    const { distance, middle } = spread();
    gesture.value = { kind: 'pinch', distance, at: fraction(middle), view: win.value };
    return;
  }
  const x0 = offsetX(e.clientX);
  gesture.value = mode.value === 'select' || e.shiftKey ? { kind: 'brush', x0, x: x0 } : { kind: 'pan', x0, view: win.value };
  try {
    area.value?.setPointerCapture(e.pointerId);
  } catch {
    // The pointer is already gone: the gesture ends with the next event.
  }
  if (e.pointerType === 'mouse') {
    e.preventDefault(); // no text selection; the focus is set by hand
    root.value?.focus({ preventScroll: true });
  }
}
function onPointerMove(e: PointerEvent) {
  const x = offsetX(e.clientX);
  if (pointers.has(e.pointerId)) pointers.set(e.pointerId, x);
  const g = gesture.value;
  if (!g) {
    if (plotOf(e) && e.pointerType !== 'touch') hoverFrom(e);
    else pointer.value = null;
  } else if (g.kind === 'pan') {
    show(panWindow(g.view, (-(x - g.x0) / width.value) * (g.view.to - g.view.from), limits.value));
  } else if (g.kind === 'brush') {
    gesture.value = { ...g, x };
  } else if (pointers.size >= 2) {
    show(zoomWindow(g.view, g.distance / spread().distance, g.at, limits.value));
  }
}
function onPointerEnd(e: PointerEvent) {
  pointers.delete(e.pointerId);
  const g = gesture.value;
  if (g?.kind === 'brush' && e.type === 'pointerup') {
    const [a, b] = [fraction(g.x0), fraction(offsetX(e.clientX))];
    if (Math.abs(b - a) * width.value > MIN_BRUSH_PX) {
      show(brushWindow(win.value, a, b, limits.value));
      mode.value = 'pan';
    }
  }
  if (g?.kind !== 'pinch' || !pointers.size) gesture.value = null;
}
const brush = computed(() => {
  if (gesture.value?.kind !== 'brush') return null;
  const [a, b] = [fraction(gesture.value.x0), fraction(gesture.value.x)];
  return { left: `${Math.min(a, b) * 100}%`, width: `${Math.abs(b - a) * 100}%` };
});

/** A captured pointer sends its clicks to the area, so the position decides, not the target. */
function onDoubleClick(e: MouseEvent) {
  const inside = [...(area.value?.querySelectorAll('.plot') ?? [])].some((p) => {
    const r = p.getBoundingClientRect();
    return e.clientX >= r.left && e.clientX <= r.right && e.clientY >= r.top && e.clientY <= r.bottom;
  });
  if (inside) reset();
}
function onWheel(e: WheelEvent) {
  if (!plotOf(e)) return;
  if (props.wheelMode === 'modifier' && !(e.ctrlKey || e.metaKey || root.value?.contains(document.activeElement))) return;
  e.preventDefault();
  if (Math.abs(e.deltaX) > Math.abs(e.deltaY)) {
    const px = e.deltaX * (e.deltaMode === 1 ? 32 : 1);
    show(panWindow(win.value, (px / width.value) * span.value, limits.value));
  } else {
    zoom(wheelFactor(e.deltaY, e.deltaMode), fraction(offsetX(e.clientX)));
  }
  hoverFrom(e);
}
function onKeyDown(e: KeyboardEvent) {
  shift.value = e.shiftKey;
  if (e.ctrlKey || e.metaKey || e.altKey || (e.target as Element).closest('input, select, textarea, .zc-table')) return;
  const act = chartKey(e.key, e.shiftKey, win.value, limits.value);
  if (!act) return;
  e.preventDefault();
  if (act.do === 'reset') reset();
  else show(act.window);
}
function onHistoryClick(e: MouseEvent) {
  const r = (e.currentTarget as Element).getBoundingClientRect();
  if (!r.width) return;
  const middle = props.now - limits.value.maxSpan * (1 - (e.clientX - r.left) / r.width);
  show(clampWindow({ from: middle - span.value / 2, to: middle + span.value / 2 }, limits.value));
}
const history = computed(() => {
  const { now, maxSpan } = limits.value;
  return { left: `${((win.value.from - now + maxSpan) / maxSpan) * 100}%`, width: `${(span.value / maxSpan) * 100}%` };
});

onBeforeUnmount(() => {
  clearTimeout(settleTimer);
  clearTimeout(speakTimer);
  clearTimeout(flashTimer);
  observer?.disconnect();
});
</script>

<template>
  <div
    ref="root"
    class="zc"
    :class="{ compact, loading: busy, hover: hoverAt !== null, sel: mode === 'select', shift, drag: gesture?.kind === 'pan', brushing: !!brush }"
    role="group"
    tabindex="0"
    :aria-label="`${label}. Interactive chart: arrow keys pan, plus and minus zoom, 0 resets.`"
    data-testid="zoom-chart"
    @keydown="onKeyDown"
    @keyup="shift = $event.shiftKey"
    @blur="shift = false"
  >
    <div class="zc-bar">
      <div class="seg sm" role="group" aria-label="Time range" data-testid="zoom-presets">
        <SegButton v-for="p in presets" :key="p.id" :on="p.id === activePreset?.id" @click="choosePreset(p)">{{ p.label }}</SegButton>
      </div>
      <span v-if="stepMs" class="respill" :class="{ new: flash }" title="The resolution follows the zoom level" data-testid="zoom-resolution"><i /><span>{{ resolutionLabel(resolution, stepMs) }}</span><small v-if="note">{{ note }}</small></span>
      <span class="spacer" />
      <template v-if="!compact">
        <div class="seg sm" role="group" aria-label="Drag mode">
          <SegButton :on="mode === 'pan'" title="Dragging pans" @click="mode = 'pan'"><Icon name="move" size="sm" />Pan</SegButton>
          <SegButton :on="mode === 'select'" title="Dragging selects a range to zoom into" data-testid="zoom-select" @click="mode = 'select'"><Icon name="select" size="sm" />Select</SegButton>
        </div>
        <button type="button" class="btn sm" aria-label="Zoom out" title="Zoom out" :disabled="span >= limits.maxSpan - 1" @click="zoom(2)"><Icon name="minus" /></button>
        <button type="button" class="btn sm" aria-label="Zoom in" title="Zoom in" :disabled="span <= limits.minSpan + 1" @click="zoom(0.5)"><Icon name="plus" /></button>
      </template>
      <button type="button" class="btn sm" data-testid="zoom-reset" :disabled="activePreset?.id === home.id" @click="reset">{{ compact ? 'Reset' : 'Reset zoom' }}</button>
    </div>

    <div v-if="multi" class="zlg">
      <div class="zlg-c" role="group" aria-label="Series: click to show or hide">
        <button
          v-for="{ s, slot } in all"
          :key="s.id"
          type="button"
          class="zchip"
          :class="{ off: !isVisible(s.id) }"
          :aria-pressed="isVisible(s.id)"
          :aria-disabled="isLast(s.id)"
          :title="chipTitle(s)"
          :data-testid="`chip-${s.id}`"
          @click="toggle(s.id)"
        >
          <svg class="zsw" :class="`k${slot}`" viewBox="0 0 22 8" aria-hidden="true"><path d="M1 4H21" /></svg><span>{{ s.label }}</span><b v-if="overlay && isVisible(s.id)">{{ chipValue(s) }}</b>
        </button>
      </div>
      <div class="seg sm" role="group" aria-label="Layout" data-testid="zoom-layout">
        <SegButton :on="overlay" :disabled="!plan.overlayAllowed" :title="plan.overlayAllowed ? 'One plot, up to 2 Y-axes' : 'Overlay draws at most 2 Y-axes'" @click="layout = 'overlay'"><Icon name="line" size="sm" />Overlay</SegButton>
        <SegButton :on="!overlay" title="One strip per series" @click="layout = 'stacked'"><Icon name="bars" size="sm" />Stacked</SegButton>
      </div>
      <p v-if="plan.note" class="zlg-n" data-testid="zoom-note">{{ plan.note }}</p>
    </div>

    <div class="zc-cap">
      <b data-testid="zoom-range">{{ rangeText(win) }}</b><span>{{ spanLabel(span) }}<template v-if="stepMs"> · {{ points }} {{ points === 1 ? 'point' : 'points' }} · 1 point = {{ pointWidth }}</template></span>
      <span v-for="b in bandsShown" :key="b.label" class="zc-band"><i class="lg-band" />{{ b.label }}</span>
    </div>
    <p class="sr-only" role="status">{{ spoken }}</p>

    <div
      ref="area"
      class="zc-area"
      @pointerdown="onPointerDown"
      @pointermove="onPointerMove"
      @pointerup="onPointerEnd"
      @pointercancel="onPointerEnd"
      @pointerleave="pointer = null"
      @dblclick="onDoubleClick"
      @wheel="onWheel"
    >
      <div class="zc-load" />
      <p v-if="!all.length" class="zc-empty">{{ busy ? 'Loading…' : emptyText }}</p>
      <ZoomTable v-else-if="view === 'table'" :series="tableSeries ?? visible.map((v) => v.s)" :window="win" />
      <template v-else>
        <div v-for="p in plots" :key="p.key" class="zs">
          <div v-if="!overlay" class="zs-h">
            <template v-for="{ s, slot } in p.shown" :key="s.id">
              <svg v-if="multi" class="zsw" :class="`k${slot}`" viewBox="0 0 22 8" aria-hidden="true"><path d="M1 4H21" /></svg><b>{{ s.label }}</b>
              <span v-if="s.tag && !compact" class="tag">{{ s.tag }}</span>
              <span v-if="s.threshold && !compact" class="tag">{{ s.threshold.label }}</span>
              <span class="zs-v" :data-testid="`val-${s.id}`"><b>{{ headline(s).value }}</b><i>{{ headline(s).unit }}</i></span>
            </template>
          </div>
          <div class="plot" :class="{ ovl: overlay }">
            <span v-for="b in bandsShown" :key="b.label" class="pband" :style="{ left: `${b.left}%`, width: `${b.width}%` }" />
            <svg :viewBox="`0 0 ${PLOT_W} ${PLOT_H}`" preserveAspectRatio="none" aria-hidden="true">
              <path class="gridl" d="M0 25H1000M0 50H1000M0 75H1000" />
              <path v-if="p.thresholdY !== null" class="thr" :d="`M0 ${p.thresholdY}H1000`" />
              <g v-for="l in p.shown" :key="l.s.id" :class="`k${l.slot}`">
                <path v-if="l.area && !overlay" class="ar" :d="l.area" />
                <path v-if="l.bars" class="br" :d="l.bars" />
                <path v-if="l.line" class="ln" :d="l.line" />
                <path v-if="l.lone" class="lone" :d="l.lone" />
              </g>
            </svg>
            <span v-for="l in p.labels" :key="l.at" class="yt" :class="l.at">{{ l.text }}</span>
            <template v-if="hoverAt !== null">
              <i class="xline" :style="{ left: `${crossX}px` }" />
              <template v-for="l in p.shown" :key="l.s.id"><i v-if="hoverValue(l.s) !== null" class="xdot" :class="`k${l.slot}`" :style="{ left: `${crossX}px`, top: `${yOf(hoverValue(l.s)!, l.axis)}%` }" /></template>
            </template>
            <i v-if="brush" class="zb" :style="brush" />
          </div>
        </div>
        <div class="xaxis">
          <span v-for="t in ticks" :key="t.px" :style="{ left: `${t.px}px` }">{{ t.label }}</span>
          <span v-if="hoverAt !== null" ref="crossLabel" class="xt" :style="{ left: `${crossLabelLeft}px` }">{{ hoverText }}</span>
        </div>
        <div v-if="hoverAt !== null" ref="tip" class="ztip" :style="tipStyle" aria-hidden="true" data-testid="zoom-tip">
          <b>{{ hoverText }}</b>
          <span v-for="{ s, slot } in visible" :key="s.id"><svg class="zsw" :class="`k${slot}`" viewBox="0 0 22 8"><path d="M1 4H21" /></svg><em>{{ s.label }}</em><strong>{{ valueText(s, hoverValue(s), s.stepMs) }}</strong></span>
        </div>
      </template>
    </div>

    <template v-if="!compact">
      <button type="button" class="zc-nav" aria-label="Jump within the retained history" data-testid="zoom-history" @click="onHistoryClick"><i :style="history" /></button>
      <div class="zc-nav-l"><span>{{ historyStart(limits) }}</span><span>now · {{ spanLabel(limits.maxSpan) }} kept</span></div>
      <div v-if="view === 'chart'" class="zc-hint">
        <span>{{ wheelMode === 'direct' ? 'Wheel' : 'Ctrl + wheel' }} zooms at the cursor</span><span>Drag pans</span><span>Shift-drag or Select zooms into a range</span><span>Double-click resets</span>
        <span><kbd>←</kbd> <kbd>→</kbd> pan · <kbd>+</kbd> <kbd>−</kbd> zoom · <kbd>0</kbd> reset</span>
      </div>
    </template>
  </div>
</template>
