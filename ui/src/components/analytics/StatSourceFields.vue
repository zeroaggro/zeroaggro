<script setup lang="ts">
/**
 * Step 2 of the Add stat drawer: which event, property, grouping and filters the stat reads. The
 * choices come from what the app sent in the last 30 days, whatever the view's range and filters
 * are: a stat outlives both. Live Online reads the automatic heartbeats and has nothing to pick.
 */
import { computed, ref, useId, watch } from 'vue';
import type { AnalyticsPropKey, AnalyticsStat } from '../../api/analyticsWire';
import { formatCount, formatPct, ratio } from '../../domain/analytics';
import {
  draftInput,
  fitDraft,
  groupableKeys,
  LIVE_EVENT,
  MAX_STAT_FILTERS,
  numericKeys,
  PROCESSORS,
  sameSource,
  type StatDraft,
  type StatProblem,
} from '../../domain/analyticsBoard';
import { lastDaysWindow, type AnalyticsEventQuery, type PropFilter } from '../../domain/analyticsQuery';
import { useAnalyticsEvents, useAnalyticsProp } from '../../queries/analytics';
import Icon from '../Icon.vue';
import QueryError from '../QueryError.vue';
import PropFilterEditor from './PropFilterEditor.vue';

const SOURCE_DAYS = 30;

const props = defineProps<{
  projectId: string;
  appId: string;
  draft: StatDraft;
  /** The board's stats, to point out one that reads the same. */
  stats: readonly AnalyticsStat[];
  /** Explorer filters that didn't fit into the stat. */
  skippedFilters: number;
  now: number;
  /** What a save would refuse, once the user tried. */
  problem: StatProblem | null;
}>();
const emit = defineEmits<{ 'update:draft': [draft: StatDraft] }>();

const ids = { event: useId(), prop: useId(), group: useId(), measure: useId(), filters: useId() };
const spec = computed(() => PROCESSORS[props.draft.processor]);
const update = (patch: Partial<StatDraft>) => emit('update:draft', { ...props.draft, ...patch });

/* ── What the app sent ── */
const query = (name: string | undefined, filters: readonly PropFilter[]): AnalyticsEventQuery | null =>
  spec.value.event ? { window: lastDaysWindow(SOURCE_DAYS, props.now), versions: [], osFamilies: [], name, props: filters } : null;
const eventsOf = (q: () => AnalyticsEventQuery | null) => useAnalyticsEvents(() => props.projectId, () => props.appId, q);

const listQ = eventsOf(() => query(undefined, []));
const events = computed(() => (listQ.value.data?.events ?? []).filter((e) => e.name !== LIVE_EVENT));
const listed = computed(() => events.value.some((e) => e.name === props.draft.eventName));
const total = computed(() => events.value.find((e) => e.name === props.draft.eventName)?.events ?? 0);

const eventQ = eventsOf(() => (props.draft.eventName ? query(props.draft.eventName, []) : null));
const keys = computed<AnalyticsPropKey[]>(() => eventQ.value.data?.prop_keys ?? []);
const numeric = computed(() => numericKeys(keys.value));
const groupable = computed(() => groupableKeys(keys.value));

const matchQ = eventsOf(() => (props.draft.eventName && props.draft.filters.length ? query(props.draft.eventName, props.draft.filters) : null));
const matched = computed(() => (props.draft.filters.length ? (matchQ.value.data && (matchQ.value.data.events[0]?.events ?? 0)) : total.value));

// Start on the most frequent event.
watch(
  [events, () => props.draft.eventName, spec],
  ([list, name, s]) => {
    if (s.event && !name && list.length) update({ eventName: list[0]!.name });
  },
  { immediate: true },
);
// Once the event's props are known, only what it carries stays picked. An event that wasn't sent
// in this window says nothing about its props, so a pick from an older range is left alone.
watch(
  [() => eventQ.value.data, () => props.draft],
  ([data, draft]) => {
    if (!data || !data.events.some((e) => e.name === draft.eventName)) return;
    const fitted = fitDraft(draft, data.prop_keys);
    if (JSON.stringify(fitted) !== JSON.stringify(draft)) emit('update:draft', fitted);
  },
  { immediate: true },
);

// Another event has other props: nothing of the old source stays.
const pickEvent = (eventName: string) => update({ eventName, propKey: '', groupBy: '', filters: [] });
const valueOf = (e: Event) => (e.target as HTMLSelectElement).value;

/* ── Filters ── */
const filterKey = ref<string | null>(null);
const valuesQ = useAnalyticsProp(
  () => props.projectId,
  () => props.appId,
  filterKey,
  () => {
    const q = filterKey.value ? query(props.draft.eventName, []) : null;
    return q && { ...q, name: props.draft.eventName };
  },
);
const suggestions = computed(() => (valuesQ.value.data?.values ?? []).filter((v) => v.kind === 'string').map((v) => v.value));

const twin = computed(() => {
  const input = draftInput(props.draft);
  return props.stats.find((s) => s.processor !== 'live_sessions' && sameSource(s, input)) ?? null;
});
const problemOf = (field: StatProblem['field']) => (props.problem?.field === field ? props.problem.message : null);
</script>

<template>
  <div v-if="!spec.event" class="note" data-testid="source-live">
    <Icon name="pulse" />
    <div><b>Nothing to configure.</b> Powered by automatic <span class="mono">{{ LIVE_EVENT }}</span> — anonymous, zero player IDs.</div>
  </div>
  <QueryError v-else-if="listQ.error" title="Couldn’t load the events" :error="listQ.error" :framed="false" />
  <p v-else-if="!listQ.data" class="dim" role="status">Loading events…</p>
  <div v-else-if="!events.length && !draft.eventName" class="note" data-testid="source-empty">
    <Icon name="info" />
    <div><b>No events in the last {{ SOURCE_DAYS }} days.</b> Once this app sends events, you can build stats from them.</div>
  </div>
  <template v-else>
    <div class="fl">
      <label :for="ids.event">Event</label>
      <select :id="ids.event" class="in" :value="draft.eventName" data-testid="source-event" @change="pickEvent(valueOf($event))">
        <option v-if="draft.eventName && !listed" :value="draft.eventName">{{ draft.eventName }}</option>
        <option v-for="e in events" :key="e.name" :value="e.name">{{ e.name }} · {{ formatCount(e.events) }} in the last {{ SOURCE_DAYS }} days</option>
      </select>
      <span v-if="problemOf('event_name')" class="ferr" role="alert"><Icon name="crit" size="sm" />{{ problemOf('event_name') }}</span>
    </div>
    <QueryError v-if="eventQ.error" title="Couldn’t load this event’s properties" :error="eventQ.error" :framed="false" />

    <div v-if="spec.prop === 'required'" class="fl">
      <label :for="ids.prop">Numeric property</label>
      <select :id="ids.prop" class="in" :value="draft.propKey" :disabled="!numeric.length && !draft.propKey" data-testid="source-prop" @change="update({ propKey: valueOf($event) })">
        <option v-if="!draft.propKey" value="" disabled>{{ eventQ.loading && !eventQ.data ? 'Loading…' : 'No numeric property' }}</option>
        <option v-if="draft.propKey && !numeric.some((k) => k.key === draft.propKey)" :value="draft.propKey">{{ draft.propKey }}</option>
        <option v-for="k in numeric" :key="k.key" :value="k.key">{{ k.key }}</option>
        <optgroup v-if="keys.length > numeric.length" label="Not numeric">
          <option v-for="k in keys.filter((x) => !numeric.includes(x))" :key="k.key" :value="k.key" disabled>{{ k.key }}</option>
        </optgroup>
      </select>
      <span v-if="problemOf('prop_key')" class="ferr" role="alert"><Icon name="crit" size="sm" />{{ problemOf('prop_key') }}</span>
      <span v-else-if="eventQ.data && !numeric.length && !draft.propKey" class="hint" data-testid="source-no-numeric">This event carries no numeric property. Pick another event.</span>
    </div>

    <div v-if="spec.group" class="grid2">
      <div class="fl half">
        <label :for="ids.group">Group by</label>
        <select :id="ids.group" class="in" :value="draft.groupBy" :disabled="!groupable.length && !draft.groupBy" data-testid="source-group" @change="update({ groupBy: valueOf($event) })">
          <option v-if="!draft.groupBy" value="" disabled>{{ eventQ.loading && !eventQ.data ? 'Loading…' : 'No text or bool property' }}</option>
          <option v-if="draft.groupBy && !groupable.some((k) => k.key === draft.groupBy)" :value="draft.groupBy">{{ draft.groupBy }}</option>
          <option v-for="k in groupable" :key="k.key" :value="k.key">{{ k.key }}</option>
          <optgroup v-if="keys.length > groupable.length" label="Only numbers">
            <option v-for="k in keys.filter((x) => !groupable.includes(x))" :key="k.key" :value="k.key" disabled>{{ k.key }}</option>
          </optgroup>
        </select>
        <span v-if="problemOf('group_by')" class="ferr" role="alert"><Icon name="crit" size="sm" />{{ problemOf('group_by') }}</span>
      </div>
      <div class="fl half">
        <label :for="ids.measure">Measure</label>
        <select :id="ids.measure" class="in" :value="draft.propKey" data-testid="source-measure" @change="update({ propKey: valueOf($event) })">
          <option value="">Count events</option>
          <option v-if="draft.propKey && !numeric.some((k) => k.key === draft.propKey)" :value="draft.propKey">Sum of {{ draft.propKey }}</option>
          <option v-for="k in numeric" :key="k.key" :value="k.key">Sum of {{ k.key }}</option>
        </select>
      </div>
    </div>

    <div class="fl" role="group" :aria-labelledby="ids.filters">
      <span :id="ids.filters" class="lb">Filters<i>optional, up to {{ MAX_STAT_FILTERS }}, exact match</i></span>
      <PropFilterEditor
        :key="draft.eventName"
        :filters="draft.filters"
        :keys="keys"
        :max="MAX_STAT_FILTERS"
        :suggestions="suggestions"
        @update:filters="(filters) => update({ filters })"
        @key="(k) => (filterKey = k)"
      >
        <template #hint>{{ keys.length ? 'None: every event of this name counts.' : eventQ.data ? 'This event has no properties to filter by.' : '' }}</template>
      </PropFilterEditor>
      <span v-if="problemOf('filters')" class="ferr" role="alert"><Icon name="crit" size="sm" />{{ problemOf('filters') }}</span>
      <p v-if="skippedFilters" class="hint" data-testid="source-skipped">
        A stat takes up to {{ MAX_STAT_FILTERS }} filters, so {{ skippedFilters }} of the Explorer’s {{ skippedFilters === 1 ? 'was' : 'were' }} left out.
      </p>
      <p v-if="listed" class="match" data-testid="source-match">
        <template v-if="matched === undefined">Counting matching events…</template>
        <template v-else>
          Matches <b>{{ formatCount(matched) }}</b> of {{ formatCount(total) }} <span class="mono">{{ draft.eventName }}</span> events in the last {{ SOURCE_DAYS }} days<template
            v-if="draft.filters.length"
          > ({{ formatPct(ratio(matched, total), 1) }})</template>
        </template>
      </p>
      <p v-else class="match">Not sent in the last {{ SOURCE_DAYS }} days.</p>
    </div>
    <p v-if="twin" class="hint" data-testid="source-twin">Already on the board as <b>{{ twin.title }}</b>. You can still add it again, for example with another hero metric.</p>
  </template>
</template>
