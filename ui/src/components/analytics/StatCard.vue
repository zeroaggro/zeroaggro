<script setup lang="ts">
/**
 * One card of the custom board (approved mockup docs/mockups/zeroaggro-analytics-board.html): one
 * hero number, a detail block per post-processor and the source it reads. The drawer's live
 * preview draws the same card, without actions and links.
 */
import { computed } from 'vue';
import type { AnalyticsBoardEntry } from '../../api/analyticsWire';
import { dayKeyMs, formatCount, formatDayShort, sparkPaths } from '../../domain/analytics';
import {
  barHeights,
  breakdownBars,
  counterHero,
  distFigures,
  filterText,
  formatStatNumber,
  isScoped,
  peakNote,
  PROCESSORS,
  scopeLabel,
  sourceLabel,
  sparkStart,
  unfilteredNote,
  type BoardScope,
} from '../../domain/analyticsBoard';
import Icon from '../Icon.vue';

const props = withDefaults(
  defineProps<{
    entry: AnalyticsBoardEntry;
    /** When the values were computed (epoch ms). */
    evaluatedAt: number;
    scope: BoardScope;
    /** Just added: its values are still on their way. */
    computing?: boolean;
    /** Not saved yet: the totals cover the selected range only. */
    sample?: boolean;
    /** Move, edit and delete (owners and editors). */
    actions?: boolean;
    /** "Pin to Dashboard" next to them. */
    pinnable?: boolean;
    first?: boolean;
    last?: boolean;
    /** The "Explorer" link of a breakdown. */
    link?: boolean;
  }>(),
  { computing: false, sample: false, actions: false, pinnable: false, first: false, last: false, link: false },
);
const emit = defineEmits<{ move: [dir: -1 | 1]; edit: []; delete: []; explore: []; pin: [] }>();

const stat = computed(() => props.entry.stat);
const spec = computed(() => PROCESSORS[stat.value.processor]);
const source = computed(() => sourceLabel(stat.value));
const range = computed(() => props.scope.rangeLabel.toLowerCase());
const cell = (v: number) => formatStatNumber(v, stat.value.format);

const live = computed(() => props.entry.live ?? null);
const spark = computed(() => (live.value ? sparkPaths(live.value.spark_24h) : null));

const counter = computed(() => props.entry.counter ?? null);
const year = computed(() => new Date(props.evaluatedAt).getUTCFullYear());
const hero = computed(() => {
  if (!counter.value) return null;
  const h = counterHero(stat.value, counter.value, props.scope, year.value);
  const saved = stat.value.hero === 'all_time' || stat.value.hero === 'this_year';
  return props.sample && saved ? { ...h, sub: `${stat.value.hero === 'all_time' ? 'All-time total' : `This year · ${year.value}`} · preview counts the ${range.value} only` } : h;
});
const unfiltered = computed(() => (props.sample ? null : unfilteredNote(props.scope)));
const cells = computed(() => {
  const c = counter.value;
  if (!c) return [];
  const saved = props.sample ? `${range.value} only` : unfiltered.value;
  return [
    { id: 'today', label: 'Today', value: cell(c.today), note: 'since 00:00 UTC' },
    { id: 'rate_min', label: 'Rate', value: formatStatNumber(c.rate_per_min, stat.value.format, 'rate'), per: '/min', note: 'last 10 min' },
    { id: 'this_year', label: 'This Year', value: cell(c.this_year), note: saved ?? String(year.value) },
    { id: 'all_time', label: 'All-Time', value: cell(c.all_time), note: saved ?? 'saved total' },
  ];
});
const days = computed(() => {
  const list = counter.value?.daily_7d ?? [];
  const heights = barHeights(list.map((d) => d.value));
  return list.map((d, i) => ({ ...d, height: `${Math.max(4, heights[i]!).toFixed(1)}%`, tip: `${formatDayShort(d.day)} · ${cell(d.value)}${stat.value.unit ? ` ${stat.value.unit}` : ''}` }));
});
const today = computed(() => new Date(props.evaluatedAt).toISOString().slice(0, 10));
const dayName = (day: string) => (dayKeyMs(day) === dayKeyMs(today.value) ? 'today' : formatDayShort(day));

const dist = computed(() => props.entry.distribution ?? null);
const breakdown = computed(() => props.entry.breakdown ?? null);
const bars = computed(() => (breakdown.value ? breakdownBars(breakdown.value, stat.value.format) : []));

// The server leaves out a distribution without values, so only that one can be missing for good.
const missing = computed(() => !live.value && !counter.value && !breakdown.value && !dist.value);
const noValues = computed(() => missing.value && stat.value.processor === 'stats' && !props.computing);
</script>

<template>
  <article class="card sc" :aria-label="stat.title" :data-stat="stat.id" :data-testid="`stat-${stat.id}`">
    <header class="sc-h">
      <span class="sc-ic" :title="spec.name"><Icon :name="spec.icon" /></span>
      <h3 :title="stat.title">{{ stat.title }}</h3>
      <span v-if="computing && !sample && spec.totals" class="badge info plain" title="Totals fill in from your retained raw events">Backfilling</span>
      <span v-if="actions" class="sc-acts">
        <button type="button" class="mv" data-dir="-1" :disabled="first" title="Move earlier" :aria-label="`Move earlier: ${stat.title}`" @click="emit('move', -1)"><Icon name="left" /></button>
        <button type="button" class="mv" data-dir="1" :disabled="last" title="Move later" :aria-label="`Move later: ${stat.title}`" @click="emit('move', 1)"><Icon name="chev" /></button>
        <button v-if="pinnable" type="button" title="Pin to Dashboard" :aria-label="`Pin ${stat.title} to the dashboard`" data-testid="stat-pin" @click="emit('pin')"><Icon name="pin" /></button>
        <button type="button" title="Edit" :aria-label="`Edit ${stat.title}`" data-testid="stat-edit" @click="emit('edit')"><Icon name="edit" /></button>
        <button type="button" class="del" title="Delete" :aria-label="`Delete ${stat.title}`" data-testid="stat-delete" @click="emit('delete')"><Icon name="trash" /></button>
      </span>
    </header>

    <template v-if="noValues">
      <div class="sc-hero"><b>–</b></div>
      <p class="sc-sub" data-testid="stat-no-values">No values · {{ range }}</p>
      <div class="sc-body" />
    </template>
    <template v-else-if="missing">
      <div class="sc-hero" aria-busy="true"><span class="skel" style="width: 42%; height: 32px" /></div>
      <p class="sc-sub">{{ computing || sample ? 'Computing…' : 'No value yet' }}</p>
      <div class="sc-body"><span class="skel" style="height: 72px" /></div>
    </template>

    <template v-else-if="live">
      <div class="sc-hero">
        <span class="live-dot" title="Live" /><b data-testid="stat-hero">{{ formatCount(live.active_sessions) }}</b><small v-if="stat.unit">{{ stat.unit }}</small>
      </div>
      <p class="sc-sub">active sessions (last 3 min)</p>
      <div class="sc-body">
        <div class="sc-strip" :class="live.active_runs === null ? 'one' : 'two'">
          <div class="sc-c" data-testid="live-peak"><span>24h peak</span><b>{{ formatCount(live.peak_24h) }}</b><small>{{ peakNote(live, evaluatedAt) }}</small></div>
          <div v-if="live.active_runs !== null" class="sc-c" data-testid="live-runs"><span>Active runs</span><b>{{ formatCount(live.active_runs) }}</b><small>in a level now</small></div>
        </div>
        <div v-if="spark" class="sc-days" title="Sessions active in each UTC hour">
          <svg class="spk" viewBox="0 0 100 30" preserveAspectRatio="none" aria-hidden="true">
            <path class="spk-a" :d="spark.area" /><path class="spk-l" :d="spark.line" vector-effect="non-scaling-stroke" />
          </svg>
          <div class="sc-ax"><span>{{ sparkStart(live, evaluatedAt) }}</span><span>Sessions per hour · last 24 h</span><span>now</span></div>
        </div>
      </div>
    </template>

    <template v-else-if="hero">
      <div class="sc-hero"><b data-testid="stat-hero">{{ hero.value }}</b><small v-if="hero.suffix">{{ hero.suffix }}</small></div>
      <p class="sc-sub" data-testid="stat-sub">{{ hero.sub }}</p>
      <div class="sc-body">
        <div class="sc-strip">
          <div v-for="c in cells" :key="c.id" class="sc-c" :class="{ on: stat.hero === c.id }" :data-testid="`cell-${c.id}`">
            <span>{{ c.label }}</span><b>{{ c.value }}<i v-if="c.per">{{ c.per }}</i></b><small :title="c.note">{{ c.note }}</small>
          </div>
        </div>
        <div v-if="days.length" class="sc-days" data-testid="stat-days">
          <div class="sc-bars" role="img" :aria-label="`Daily totals${unfiltered ? ` (${unfiltered})` : ''}: ${days.map((d) => d.tip).join(', ')}`"><i v-for="d in days" :key="d.day" :style="{ height: d.height }" :title="d.tip" /></div>
          <div class="sc-ax"><span>{{ dayName(days[0]!.day) }}</span><span>Daily totals · UTC<template v-if="unfiltered"> · {{ unfiltered }}</template></span><span>{{ dayName(days[days.length - 1]!.day) }}</span></div>
        </div>
        <p v-else-if="sample" class="sc-sub">Daily totals fill in once the stat is saved.</p>
      </div>
    </template>

    <template v-else-if="dist">
      <div class="sc-hero"><b data-testid="stat-hero">{{ formatStatNumber(dist.avg, stat.format, 'dist') }}</b><small v-if="stat.unit">{{ stat.unit }}</small></div>
      <p class="sc-sub">average · {{ range }} · not summable</p>
      <div class="sc-body">
        <div class="stats" data-testid="stat-dist">
          <div v-for="f in distFigures(dist, stat.format)" :key="f.label" class="stat"><span>{{ f.label }}</span><b class="num">{{ f.value }}</b></div>
        </div>
      </div>
    </template>

    <template v-else-if="breakdown">
      <div class="sc-hero"><b data-testid="stat-hero">{{ formatStatNumber(breakdown.total, stat.format, 'hero') }}</b><small v-if="stat.unit">{{ stat.unit }}</small></div>
      <p class="sc-sub">{{ breakdown.mode === 'sum' ? `sum of ${stat.prop_key}` : 'events' }} by {{ stat.group_by }} · {{ range }}</p>
      <div class="sc-body">
        <div v-if="bars.length" class="bd" data-testid="stat-bars">
          <div v-for="r in bars" :key="r.id" class="bd-row" :class="{ 'bd-other': r.other }">
            <span class="bd-l" :class="{ mono: !r.other }" :title="r.label">{{ r.label }}</span>
            <span class="bd-bar"><i :class="{ mute: r.other }" :style="{ width: `${r.width.toFixed(1)}%` }" /></span>
            <span class="bd-n">{{ r.value }}</span><span class="bd-p">{{ r.share }}</span>
          </div>
        </div>
        <p v-else class="hint">No matching events in this range.</p>
      </div>
    </template>

    <footer class="sc-f">
      <span class="tag src" :title="source" data-testid="stat-source">{{ source }}</span>
      <span v-for="f in stat.filters" :key="f.key" class="tag" data-testid="stat-filter">{{ filterText(f) }}</span>
      <span v-if="isScoped(scope)" class="tag scoped" title="Reflects the Version / OS filter"><Icon name="filter" />{{ scopeLabel(scope) }}</span>
      <button v-if="link && stat.processor === 'breakdown'" type="button" class="linkish" :title="`Open ${stat.event_name} · ${stat.group_by} in the Explorer`" data-testid="stat-explore" @click="emit('explore')">
        Explorer<Icon name="arrow" />
      </button>
    </footer>
  </article>
</template>
