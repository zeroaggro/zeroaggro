<script setup lang="ts">
/**
 * Add / Edit stat (approved mockup docs/mockups/zeroaggro-analytics-board.html): pick a
 * post-processor, its source and how the card shows it, with a live preview of the card. A saved
 * stat's source is locked, because its saved totals belong to it; only the display changes.
 *
 * The view runs the save (`busy`, `error`) and closes the drawer once it succeeded.
 */
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue';
import type { AnalyticsStatInput } from '../../api/analytics';
import type { AnalyticsBoard, AnalyticsBoardEntry, AnalyticsStat, StatProcessor } from '../../api/analyticsWire';
import { useModalFocus } from '../../composables/useModalFocus';
import {
  DEFAULT_STAT_CAP,
  draftInput,
  draftOf,
  filterText,
  FORMATS,
  HEROES,
  MAX_STAT_TITLE,
  MAX_STAT_UNIT,
  newDraft,
  PROCESSOR_IDS,
  PROCESSORS,
  sourceLabel,
  statInputProblem,
  suggestedFormat,
  suggestTitle,
  type BoardScope,
  type StatDraft,
  type StatDrawerMode,
} from '../../domain/analyticsBoard';
import type { AnalyticsQuery } from '../../domain/analyticsQuery';
import { useStatPreview } from '../../queries/statPreview';
import Icon from '../Icon.vue';
import StatCard from './StatCard.vue';
import StatSourceFields from './StatSourceFields.vue';

const props = defineProps<{
  mode: StatDrawerMode;
  projectId: string;
  appId: string;
  appName: string;
  /** The view's range and filters: what the preview reads. */
  query: AnalyticsQuery;
  scope: BoardScope;
  /** Null while it loads (a pin from the Explorer can be faster). */
  board: AnalyticsBoard | null;
  now: number;
  busy: boolean;
  error: string | null;
}>();
const emit = defineEmits<{ close: []; save: [input: AnalyticsStatInput] }>();

const ids = { title: useId(), name: useId(), unit: useId(), format: useId(), hero: useId() };
const panel = ref<HTMLElement | null>(null);
const editing = computed(() => (props.mode.kind === 'edit' ? props.mode.entry : null));
const head = computed(() => {
  if (props.mode.kind === 'edit') return { icon: 'edit' as const, title: 'Edit stat', sub: `${props.mode.entry.stat.title} · ${props.appName}` };
  return props.mode.pinned
    ? { icon: 'pin' as const, title: 'Pin to Board', sub: `From the Explorer · ${props.appName}` }
    : { icon: 'plus' as const, title: 'Add stat', sub: `${props.appName} · Board` };
});

/* ── Draft ── */
const draft = ref<StatDraft>(props.mode.kind === 'edit' ? draftOf(props.mode.entry.stat) : newDraft(props.mode.seed));
const input = computed(() => draftInput(draft.value));
const spec = computed(() => PROCESSORS[draft.value.processor]);
const suggestion = computed(() => suggestTitle(draft.value));

// The title and the format follow the source until the user sets them.
const titleTouched = ref(props.mode.kind === 'edit');
const formatTouched = ref(props.mode.kind === 'edit');
const titleText = computed(() => (titleTouched.value ? draft.value.title : suggestion.value));
function setTitle(e: Event) {
  titleTouched.value = true;
  draft.value.title = (e.target as HTMLInputElement).value;
}
function takeSuggestion() {
  titleTouched.value = false;
  draft.value.title = '';
}
watch(
  () => input.value.prop_key,
  (key) => {
    if (!formatTouched.value) draft.value.format = suggestedFormat(key);
  },
);

/* ── Post-processor: a radio group with one tab stop ── */
const boardStats = computed(() => props.board?.stats.map((e) => e.stat) ?? []);
const cap = computed(() => props.board?.cap ?? DEFAULT_STAT_CAP);
const hasLive = computed(() => boardStats.value.some((s) => s.processor === 'live_sessions'));
const taken = (p: StatProcessor) => p === 'live_sessions' && hasLive.value;
const procs = ref<HTMLElement | null>(null);
async function stepProcessor(dir: -1 | 1) {
  const free = PROCESSOR_IDS.filter((p) => !taken(p));
  draft.value.processor = free[(free.indexOf(draft.value.processor) + dir + free.length) % free.length]!;
  await nextTick();
  procs.value?.querySelector<HTMLElement>('[aria-checked="true"]')?.focus();
}

/* ── Preview ── */
const preview = useStatPreview(
  () => props.projectId,
  () => props.appId,
  () => (editing.value ? null : input.value),
  () => props.query,
);
const previewEntry = computed<AnalyticsBoardEntry>(() => {
  const saved = editing.value;
  if (!saved) {
    const stat: AnalyticsStat = { ...input.value, id: 'preview', position: 0, created_at: '', updated_at: '' };
    return { ...preview.result.value, stat };
  }
  // The board keeps refreshing behind the drawer: show its latest values.
  const latest = props.board?.stats.find((e) => e.stat.id === saved.stat.id) ?? saved;
  const { title, unit, format, hero } = input.value;
  return { ...latest, stat: { ...latest.stat, title, unit, format, hero } };
});
const evaluatedAt = computed(() => (editing.value && props.board ? Date.parse(props.board.evaluated_at) : props.now));

/* ── Save ── */
const tried = ref(false);
const problem = computed(() => (tried.value ? statInputProblem(input.value) : null));
const problemOf = (field: keyof AnalyticsStatInput) => (problem.value?.field === field ? problem.value.message : null);
const full = computed(() => !editing.value && boardStats.value.length >= cap.value);
function save() {
  if (props.busy || full.value) return;
  tried.value = true;
  if (problem.value) {
    void nextTick(() => panel.value?.querySelector('.ferr')?.scrollIntoView?.({ block: 'center' }));
    return;
  }
  emit('save', input.value);
}

const note = computed(() => {
  if (spec.value.totals) {
    return editing.value
      ? { icon: 'info' as const, title: 'Editing changes the display only.', text: 'Saved All-Time, Yearly and daily totals stay as they are.' }
      : {
          icon: 'rotate' as const,
          title: 'Backfill & retention.',
          text: 'New Sum/Count stats backfill from your retained raw events automatically, then keep All-Time & Yearly totals forever.',
        };
  }
  if (draft.value.processor === 'live_sessions') return { icon: 'info' as const, title: 'Always current.', text: 'Counts sessions that sent an event or heartbeat in the last 3 minutes.' };
  return {
    icon: 'info' as const,
    title: 'Computed on demand.',
    text: 'Distribution and Breakdown read raw events for the selected range, so they follow the range and the Version / OS filters, as far back as your plan keeps raw events.',
  };
});

/* ── Drawer chrome ── */
function close() {
  if (!props.busy) emit('close');
}
useModalFocus(panel, close);
let lastFocus: HTMLElement | null = null;
onMounted(() => {
  lastFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
  document.body.style.overflow = 'hidden';
  const first = editing.value ? document.getElementById(ids.name) : procs.value?.querySelector<HTMLElement>('[aria-checked="true"]');
  first?.focus({ preventScroll: true });
});
onBeforeUnmount(() => {
  document.body.style.overflow = '';
  lastFocus?.focus();
});
</script>

<template>
  <div class="dr-scrim" @click="close" />
  <aside ref="panel" class="drawer" role="dialog" aria-modal="true" :aria-labelledby="ids.title" :aria-busy="busy" tabindex="-1" data-testid="stat-drawer">
    <div class="dr-h">
      <span class="s-ic"><Icon :name="head.icon" /></span>
      <div class="dr-t"><b :id="ids.title">{{ head.title }}</b><span>{{ head.sub }}</span></div>
      <button type="button" class="icon-btn" title="Close (Esc)" aria-label="Close" data-testid="stat-drawer-close" @click="close"><Icon name="x" /></button>
    </div>

    <div class="dr-b flow">
      <section class="pv" aria-label="Live preview" data-testid="stat-preview">
        <div class="pv-l">Live preview<span>{{ editing ? 'the saved values' : `real values from ${appName}` }}</span></div>
        <StatCard :entry="previewEntry" :evaluated-at="evaluatedAt" :scope="scope" :sample="!editing" :computing="!editing && preview.loading.value" />
        <p v-if="preview.failed.value" class="hint" role="status" data-testid="stat-preview-failed">Couldn’t load the preview. You can still save the stat.</p>
      </section>

      <section v-if="editing" class="step">
        <div class="note" data-testid="stat-locked">
          <Icon name="lock" />
          <div>
            <b>{{ spec.name }}</b> · <span class="mono">{{ sourceLabel(editing.stat) }}</span>
            <template v-for="f in editing.stat.filters" :key="f.key"> · <span class="mono">{{ filterText(f) }}</span></template>
            <p>Source and post-processor are locked after creation, because the saved totals belong to them. To change them, add a new stat.</p>
          </div>
        </div>
      </section>
      <template v-else>
        <section class="step">
          <h3 class="step-h"><i>1</i>Post-processor<span>what the card computes</span></h3>
          <div
            ref="procs"
            class="procs"
            role="radiogroup"
            aria-label="Post-processor"
            @keydown.down.prevent="stepProcessor(1)"
            @keydown.right.prevent="stepProcessor(1)"
            @keydown.up.prevent="stepProcessor(-1)"
            @keydown.left.prevent="stepProcessor(-1)"
          >
            <button
              v-for="p in PROCESSOR_IDS"
              :key="p"
              type="button"
              class="proc"
              role="radio"
              :aria-checked="draft.processor === p"
              :tabindex="draft.processor === p ? 0 : -1"
              :disabled="taken(p)"
              :data-testid="`proc-${p}`"
              @click="draft.processor = p"
            >
              <span class="sc-ic"><Icon :name="PROCESSORS[p].icon" /></span><b>{{ PROCESSORS[p].name }}</b>
              <span class="d">{{ taken(p) ? 'Already on this board. One Live Online card per app.' : PROCESSORS[p].description }}</span><span class="rd" />
            </button>
          </div>
        </section>
        <section class="step" data-testid="stat-source-step">
          <h3 class="step-h"><i>2</i>Source &amp; filters<span>{{ spec.event ? 'from events your app already sends' : 'automatic' }}</span></h3>
          <StatSourceFields
            v-model:draft="draft"
            :project-id="projectId"
            :app-id="appId"
            :stats="boardStats"
            :skipped-filters="mode.kind === 'add' ? (mode.seed.skippedFilters ?? 0) : 0"
            :now="now"
            :problem="problem"
          />
        </section>
      </template>

      <section class="step">
        <h3 class="step-h"><i v-if="!editing">3</i>Display{{ spec.totals ? ' & hero metric' : '' }}</h3>
        <div class="fl">
          <label :for="ids.name">Title</label>
          <input
            :id="ids.name"
            class="in"
            :class="{ err: problemOf('title') }"
            :value="titleText"
            :placeholder="suggestion"
            :maxlength="MAX_STAT_TITLE"
            autocomplete="off"
            data-testid="stat-title"
            @input="setTitle"
            @keydown.enter.prevent="save"
          />
          <span v-if="problemOf('title')" class="ferr" role="alert"><Icon name="crit" size="sm" />{{ problemOf('title') }}</span>
          <span v-else-if="titleTouched && draft.title.trim() !== suggestion" class="hint">
            Suggested: “{{ suggestion }}”. <button type="button" class="linkish" data-testid="stat-suggest" @click="takeSuggestion">Use suggestion</button>
          </span>
          <span v-else-if="!editing" class="hint">Suggested from the source. Change it to whatever your team calls this number.</span>
        </div>
        <div class="grid2">
          <div class="fl half">
            <label :for="ids.unit">Unit / suffix<i>optional</i></label>
            <input
              :id="ids.unit"
              v-model="draft.unit"
              class="in"
              :class="{ err: problemOf('unit') }"
              :maxlength="MAX_STAT_UNIT"
              placeholder="e.g. pts, coins, x"
              autocomplete="off"
              data-testid="stat-unit"
              @keydown.enter.prevent="save"
            />
            <span v-if="problemOf('unit')" class="ferr" role="alert"><Icon name="crit" size="sm" />{{ problemOf('unit') }}</span>
          </div>
          <div class="fl half">
            <label :for="ids.format">Number format</label>
            <select :id="ids.format" v-model="draft.format" class="in" data-testid="stat-format" @change="formatTouched = true">
              <option v-for="f in FORMATS" :key="f.id" :value="f.id">{{ f.label }}</option>
            </select>
          </div>
        </div>
        <div v-if="spec.totals" class="fl">
          <span :id="ids.hero" class="lb">Hero metric</span>
          <div class="seg wrap" role="group" :aria-labelledby="ids.hero">
            <button
              v-for="h in HEROES"
              :key="h.id"
              type="button"
              :class="{ on: draft.hero === h.id }"
              :aria-pressed="draft.hero === h.id"
              :data-testid="`hero-${h.id}`"
              @click="draft.hero = h.id"
            >
              {{ h.label }}
            </button>
          </div>
          <p class="hint">The big number on the card. The strip below it always shows Today, Rate, This Year and All-Time.</p>
        </div>
      </section>
      <div class="note" data-testid="stat-note"><Icon :name="note.icon" /><div><b>{{ note.title }}</b> {{ note.text }}</div></div>
    </div>

    <div class="dr-f">
      <p v-if="error" class="ferr" role="alert" data-testid="stat-error"><Icon name="crit" size="sm" />{{ error }}</p>
      <div class="dr-f-row">
        <span class="hint" data-testid="stat-count">
          <template v-if="full">Board is full. Delete a stat to add another.</template>
          <template v-else-if="board">{{ boardStats.length }} of {{ cap }} stats {{ editing ? 'on this board' : '· this adds one' }}</template>
        </span>
        <button type="button" class="btn ghost" :disabled="busy" data-testid="stat-cancel" @click="close">Cancel</button>
        <button type="button" class="btn primary" :disabled="busy || full" data-testid="stat-save" @click="save">
          <span v-if="busy" class="spin" aria-hidden="true" /><Icon v-else :name="editing ? 'check' : 'plus'" />{{ editing ? 'Save changes' : 'Add to board' }}
        </button>
      </div>
    </div>
  </aside>
</template>
