<script setup lang="ts">
/**
 * Events & KV Explorer sub-tab: the event names of the range (searchable), and for the picked
 * event typed `prop = value` filters, the prop keys and a breakdown of one key: top values for
 * strings and bools, stats and a histogram for numbers. Owners and editors can pin the breakdown to
 * the custom board; the view opens the Add stat drawer for it.
 */
import { computed, ref, watch } from 'vue';
import type { AnalyticsPropQuery } from '../../api/analytics';
import type { AnalyticsEventStat, AnalyticsPropKey } from '../../api/analyticsWire';
import {
  dominantKind,
  formatCount,
  formatDuration,
  formatNumber,
  formatPct,
  isMillisKey,
  isStandardEvent,
  KIND_SHORT,
  MAX_EVENT_NAMES,
  ratio,
  type ChartBar,
} from '../../domain/analytics';
import { formatStatNumber, pinSeed, type StatSeed } from '../../domain/analyticsBoard';
import {
  parsePropFilter,
  propFilterValueText,
  type AnalyticsEventQuery,
  type AnalyticsQuery,
  type ExplorerPreset,
  type PropFilter,
  type PropFilterKind,
} from '../../domain/analyticsQuery';
import { keepPrevious, useAnalyticsEvents, useAnalyticsProp } from '../../queries/analytics';
import QueryError from '../QueryError.vue';
import Icon from '../Icon.vue';
import BarChart from './BarChart.vue';
import PropFilterEditor from './PropFilterEditor.vue';

/** Values listed before the rest folds into "Other". */
const TOP_VALUES = 8;

const props = defineProps<{
  projectId: string;
  appId: string;
  query: AnalyticsQuery;
  /** Where the explorer starts: an event, filters and a prop (from the overview, the levels or a board card). */
  initial: ExplorerPreset | null;
  /** Owners and editors can pin; on a full board the button says why it can't. */
  canPin: boolean;
  pinBlocked: string | null;
  /** The project's dashboard can take it as a card. */
  canPinDashboard?: boolean;
}>();
const emit = defineEmits<{ pin: [seed: StatSeed]; dashboard: [seed: StatSeed] }>();

const scope = () => `${props.projectId}:${props.appId}`;
const search = ref('');
const showAll = ref(false);
const selected = ref<string | null>(props.initial?.name ?? null);
const filters = ref<PropFilter[]>([...(props.initial?.filters ?? [])]);
const propKey = ref<string | null>(props.initial?.prop ?? null);

/* ── The event list: every name of the range, not narrowed by the filters ── */
const listQuery = computed<AnalyticsEventQuery>(() => ({ ...props.query, props: [] }));
const listQ = keepPrevious(
  useAnalyticsEvents(
    () => props.projectId,
    () => props.appId,
    listQuery,
  ),
  scope,
);
const allEvents = computed(() => listQ.value.data?.events ?? []);
const visibleEvents = computed(() => {
  const q = search.value.trim().toLowerCase();
  return allEvents.value.filter((e) => !q || e.name.includes(q));
});
const shown = computed(() => {
  const top = visibleEvents.value.slice(0, 5);
  const sel = visibleEvents.value.find((e) => e.name === selected.value);
  return new Set([...top, ...(sel ? [sel] : [])].map((e) => e.name));
});

// Start on the most frequent event that isn't a heartbeat, and keep a pick that is still listed.
watch(
  allEvents,
  (list) => {
    if (!list.length) return;
    if (selected.value && list.some((e) => e.name === selected.value)) return;
    if (selected.value && listQ.value.stale) return;
    pick((list.find((e) => e.name !== 'session.heartbeat') ?? list[0]!).name);
  },
  { immediate: true },
);

const current = computed<AnalyticsEventStat | null>(() => allEvents.value.find((e) => e.name === selected.value) ?? null);

// A new event starts clean, picked by hand or not: the old event's filters and key mean nothing
// for it (nor does an unfinished filter: the filter editor is keyed by the event).
function pick(name: string) {
  if (name === selected.value) return;
  selected.value = name;
  filters.value = [];
  propKey.value = null;
}

/* ── The picked event, narrowed by the filters: its count and prop keys ── */
const detailQuery = computed<AnalyticsEventQuery | null>(() => (selected.value ? { ...props.query, name: selected.value, props: filters.value } : null));
const detailQ = keepPrevious(
  useAnalyticsEvents(
    () => props.projectId,
    () => props.appId,
    detailQuery,
  ),
  () => `${scope()}:${selected.value}`,
);
const matched = computed(() => detailQ.value.data?.events.find((e) => e.name === selected.value)?.events ?? 0);
const keys = computed<AnalyticsPropKey[]>(() => detailQ.value.data?.prop_keys ?? []);
// The broken-down key: the user's pick while the event has it, else its most frequent key.
watch(
  keys,
  (list) => {
    if (detailQ.value.stale || !detailQ.value.data) return;
    if (!propKey.value || !list.some((k) => k.key === propKey.value)) propKey.value = list[0]?.key ?? null;
  },
  { immediate: true },
);
const keyInfo = computed(() => keys.value.find((k) => k.key === propKey.value) ?? null);

/* ── The breakdown of one key ── */
const propQuery = computed<AnalyticsPropQuery | null>(() => (selected.value && propKey.value ? { ...props.query, name: selected.value, props: filters.value } : null));
const propQ = keepPrevious(useAnalyticsProp(() => props.projectId, () => props.appId, propKey, propQuery), () => `${scope()}:${selected.value}:${propKey.value}`);
const breakdown = computed(() => propQ.value.data ?? null);
const cover = computed(() => {
  const b = breakdown.value;
  if (!b || !b.events) return '';
  const have = b.events - b.missing;
  return `in ${formatPct(ratio(have, b.events), have === b.events ? 0 : 1)} of ${filters.value.length ? 'matching ' : ''}events`;
});
const categorical = computed(() => {
  const b = breakdown.value;
  if (!b || !b.values.length) return null;
  const top = b.values.slice(0, TOP_VALUES);
  const restValues = b.values.slice(TOP_VALUES);
  const other = restValues.reduce((n, v) => n + v.events, 0) + b.other_events;
  const total = b.values.reduce((n, v) => n + v.events, 0) + b.other_events;
  const max = Math.max(...top.map((v) => v.events), other, 1);
  return {
    total,
    rows: top.map((v) => ({ ...v, width: `${((v.events / max) * 100).toFixed(1)}%`, share: formatPct(ratio(v.events, total), 1) })),
    other: other ? { events: other, width: `${((other / max) * 100).toFixed(1)}%`, share: formatPct(ratio(other, total), 1), values: restValues.length } : null,
  };
});
const millis = computed(() => !!propKey.value && isMillisKey(propKey.value));
const fmtNum = (v: number) => formatNumber(v);
const stats = computed(() => {
  const n = breakdown.value?.numeric;
  if (!n) return null;
  return (
    [
      ['min', n.min],
      ['p50', n.p50],
      ['p90', n.p90],
      ['p95', n.p95],
      ['max', n.max],
      ['avg', n.avg],
      // An older cloud doesn't send the sum.
      ...(n.sum === undefined ? [] : ([['sum', n.sum]] as const)),
    ] as const
  ).map(([label, v]) => ({
    label,
    // A sum grows far past the other figures: whole numbers, shortened from a million on.
    value: label === 'sum' ? formatStatNumber(v, 'compact') : fmtNum(v),
    title: label === 'sum' ? `Sum of ${propKey.value} over the matching events: ${fmtNum(v)}` : undefined,
    dur: millis.value ? formatDuration(v) : null,
  }));
});
const histBars = computed<ChartBar[]>(() => {
  const n = breakdown.value?.numeric;
  if (!n) return [];
  const f = (v: number) => (millis.value ? formatDuration(v) : fmtNum(v));
  const last = n.histogram.length - 1;
  return n.histogram.map((b, i) => ({
    label: f(b.from),
    value: b.count,
    tipTitle: `${propKey.value} ${f(b.from)} – ${f(b.to)}${i === last ? ' (incl.)' : ''}`,
    tipRows: [
      ['Events', formatCount(b.count)],
      ['Share', formatPct(ratio(b.count, n.count), 1)],
    ],
  }));
});

/* ── Filters ── */
const editor = ref<InstanceType<typeof PropFilterEditor> | null>(null);
const addKey = ref<string | null>(null);
/** Known values of the key being added, when its breakdown is on screen. */
const suggestions = computed(() => (addKey.value === propKey.value ? (breakdown.value?.values ?? []).filter((v) => v.kind === 'string').map((v) => v.value) : []));
function filterByValue(kind: 'string' | 'bool', value: string) {
  if (!propKey.value) return;
  const parsed = parsePropFilter(propKey.value, kind, value);
  if (parsed.ok) editor.value?.add(parsed.value);
}
const hasFilter = (kind: 'string' | 'bool', value: string) => filters.value.some((f) => f.key === propKey.value && f.kind === kind && propFilterValueText(f) === value);

/* ── Pin to the app's Board or the project's Dashboard ── */
function pin(kind: PropFilterKind, to: 'pin' | 'dashboard' = 'pin') {
  if (!selected.value || !propKey.value) return;
  const seed = pinSeed(selected.value, propKey.value, kind, filters.value);
  if (to === 'pin') emit('pin', seed);
  else emit('dashboard', seed);
}
</script>

<template>
  <div data-testid="events-tab">
    <QueryError v-if="listQ.error" title="Couldn’t load the events" :error="listQ.error" />
    <p v-else-if="!listQ.data" class="dim" role="status">Loading events…</p>
    <div v-else-if="!allEvents.length" class="empty" data-testid="events-empty">
      <div class="empty-ic"><Icon name="braces" /></div>
      <h2>No events in this range</h2>
      <p>Pick a longer range or clear the filters above.</p>
    </div>
    <div v-else class="ex" :class="{ stale: listQ.stale }">
      <div class="card ev-list" :class="{ all: showAll }">
        <label class="ev-search">
          <Icon name="search" />
          <input v-model="search" type="search" placeholder="Filter event names" aria-label="Filter event names" autocomplete="off" data-testid="ev-search" />
        </label>
        <div>
          <button
            v-for="e in visibleEvents"
            :key="e.name"
            type="button"
            class="ev-i"
            :class="{ on: selected === e.name, extra: !shown.has(e.name) }"
            :aria-pressed="selected === e.name"
            :data-testid="`ev-${e.name}`"
            @click="pick(e.name)"
          >
            <span class="mono">{{ e.name }}</span><b>{{ formatCount(e.events) }}</b>
            <span class="ev-sh"><i><u :style="{ width: `${((e.session_share ?? 0) * 100).toFixed(0)}%` }" /></i>{{ formatPct(e.session_share ?? 0) }} of sessions</span>
          </button>
          <div v-if="!visibleEvents.length" class="ev-foot">No event name contains “{{ search }}”.</div>
          <button v-if="visibleEvents.length > shown.size" type="button" class="ev-more" @click="showAll = !showAll">
            {{ showAll ? 'Show fewer' : `All ${visibleEvents.length} events` }}
          </button>
          <div class="ev-foot">{{ allEvents.length }} {{ allEvents.length === 1 ? 'name' : 'names' }} in this range · an app keeps at most {{ MAX_EVENT_NAMES }}</div>
        </div>
      </div>

      <div v-if="current" class="card" data-testid="ev-detail">
        <div class="ex-h">
          <h3>{{ current.name }}</h3>
          <span class="badge plain">{{ isStandardEvent(current.name) ? 'standard convention' : 'custom event' }}</span>
          <p>
            <b>{{ formatCount(current.events) }}</b> events · <b>{{ formatPct(current.session_share ?? 0) }}</b> of sessions ·
            <b>{{ ratio(current.events, current.sessions).toFixed(1) }}</b> per session
          </p>
        </div>

        <div class="ex-s">
          <div class="ex-l">Filters</div>
          <PropFilterEditor
            ref="editor"
            :key="current.name"
            v-model:filters="filters"
            :keys="keys"
            :default-key="propKey"
            :suggestions="suggestions"
            @key="(k) => (addKey = k)"
          >
            <template #hint>
              <template v-if="keys.length">Filter by <span class="mono">prop = value</span>, or use the filter button on a value below.</template>
              <template v-else>This event carries no props.</template>
            </template>
          </PropFilterEditor>
          <QueryError v-if="detailQ.error" title="Couldn’t load this event’s details" :error="detailQ.error" :framed="false" />
          <template v-else-if="filters.length">
            <p v-if="!detailQ.data || detailQ.stale" class="match dim" role="status" data-testid="filter-counting">Counting matching events…</p>
            <p v-else class="match" data-testid="filter-match">
              <b>{{ formatCount(matched) }}</b> of {{ formatCount(current.events) }} events match · {{ formatPct(ratio(matched, current.events), 1) }}
            </p>
          </template>
        </div>

        <div v-if="keys.length" class="ex-s" :class="{ stale: detailQ.stale || propQ.stale }">
          <div class="ex-l">Break down by property</div>
          <div class="chips" role="group" aria-label="Property">
            <button v-for="k in keys" :key="k.key" type="button" class="chip" :aria-pressed="propKey === k.key" :data-testid="`prop-${k.key}`" @click="propKey = k.key">
              {{ k.key }}<em>{{ KIND_SHORT[dominantKind(k)] }}</em>
            </button>
          </div>

          <QueryError v-if="propQ.error" title="Couldn’t load the breakdown" :error="propQ.error" :framed="false" />
          <p v-else-if="!breakdown" class="dim" role="status" style="margin-top: 14px">Loading…</p>
          <p v-else-if="breakdown.events === breakdown.missing" class="hint" style="margin-top: 14px; font-size: 12.5px">
            No {{ filters.length ? 'matching ' : '' }}event has <span class="mono">{{ propKey }}</span>.
          </p>
          <template v-else>
            <div v-if="categorical" data-testid="breakdown-values">
              <div class="sub-h" style="margin-top: 14px">
                <span class="mono" style="color: var(--fg); font-weight: 600">{{ propKey }}</span>
                <span>{{ keyInfo && keyInfo.bools > keyInfo.strings ? 'bool' : 'string' }} · {{ cover }}</span>
                <button
                  v-if="canPin"
                  type="button"
                  class="btn sm"
                  :disabled="!!pinBlocked"
                  :title="pinBlocked ?? 'Add this breakdown to the Board as a stat'"
                  data-testid="pin-values"
                  @click="pin('string')"
                >
                  <Icon name="pin" size="sm" />Pin to Board
                </button>
                <button v-if="canPinDashboard" type="button" class="btn sm" title="Put it on the project's dashboard as a card" data-testid="pin-values-dashboard" @click="pin('string', 'dashboard')">
                  <Icon name="pin" size="sm" />Pin to Dashboard
                </button>
              </div>
              <div class="bd">
                <div v-for="v in categorical.rows" :key="`${v.kind}:${v.value}`" class="bd-row act hoverable">
                  <span class="bd-l mono" :title="v.value">{{ v.value }}</span><span class="bd-bar"><i :style="{ width: v.width }" /></span
                  ><span class="bd-n">{{ formatCount(v.events) }}</span><span class="bd-p">{{ v.share }}</span>
                  <span v-if="hasFilter(v.kind, v.value)" />
                  <button
                    v-else
                    type="button"
                    class="bd-add"
                    :title="`Filter by ${propKey} = ${v.value}`"
                    :aria-label="`Filter by ${propKey} = ${v.value}`"
                    :data-testid="`filter-by-${v.value}`"
                    @click="filterByValue(v.kind, v.value)"
                  >
                    <Icon name="filter" size="sm" />
                  </button>
                </div>
                <div v-if="categorical.other" class="bd-row act bd-other">
                  <span class="bd-l">Other<template v-if="categorical.other.values"> · {{ categorical.other.values }}+ values</template></span
                  ><span class="bd-bar"><i class="mute" :style="{ width: categorical.other.width }" /></span><span class="bd-n">{{ formatCount(categorical.other.events) }}</span
                  ><span class="bd-p">{{ categorical.other.share }}</span><span />
                </div>
              </div>
            </div>
            <div v-if="breakdown.numeric && stats" data-testid="breakdown-numeric">
              <div class="sub-h" style="margin-top: 14px">
                <span class="mono" style="color: var(--fg); font-weight: 600">{{ propKey }}</span>
                <span>number · {{ cover }} · {{ formatCount(breakdown.numeric.count) }} values<template v-if="millis"> · milliseconds</template></span>
                <button
                  v-if="canPin"
                  type="button"
                  class="btn sm"
                  :disabled="!!pinBlocked"
                  :title="pinBlocked ?? 'Add the sum to the Board as a stat'"
                  data-testid="pin-numeric"
                  @click="pin('number')"
                >
                  <Icon name="pin" size="sm" />Pin to Board
                </button>
                <button v-if="canPinDashboard" type="button" class="btn sm" title="Put it on the project's dashboard as a card" data-testid="pin-numeric-dashboard" @click="pin('number', 'dashboard')">
                  <Icon name="pin" size="sm" />Pin to Dashboard
                </button>
              </div>
              <div class="stats" :class="{ s7: stats.length === 7 }">
                <div v-for="s in stats" :key="s.label" class="stat" :class="{ 'stat-sum': s.label === 'sum' }" :title="s.title" :data-testid="`num-${s.label}`">
                  <span>{{ s.label }}</span><b class="num">{{ s.value }}</b><small v-if="s.dur">{{ s.dur }}</small>
                </div>
              </div>
              <BarChart :bars="histBars" hist :max-bar="44" :label-width="millis ? 62 : 46" :label="`Distribution of ${propKey}. Use the arrow keys to read single buckets.`" />
            </div>
          </template>
        </div>
      </div>
    </div>
  </div>
</template>
