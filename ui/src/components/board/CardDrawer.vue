<script setup lang="ts">
/**
 * "Add dashboard card" and "Edit dashboard card" (approved mockup
 * docs/mockups/zeroaggro-project-workspace.html, issue #278). It starts from a saved card, from
 * something pinned elsewhere (`seed`) or from the project's first app or device, draws the real
 * values while the user chooses, and saves the card itself.
 */
import { computed, ref, useId, watch } from 'vue';
import { BASE_METRIC_RANGES, type Project } from '../../api/types';
import { BOARD_LAYOUTS, BOARD_WINDOWS, type BoardCard, type BoardKind, type BoardLayout, type BoardWindow } from '../../api/boardWire';
import { toSeriesInput, type BoardPreviewInput } from '../../api/board';
import { useBoardCatalog } from '../../composables/useBoardCatalog';
import { useNow } from '../../composables/live';
import type { TimeWindow } from '../../domain/analyticsQuery';
import {
  cardPatch,
  cardPresets,
  DEFAULT_MAX_CARDS,
  defaultDraft,
  describeBoardError,
  draftAxes,
  draftInput,
  draftOfCard,
  draftOfSeed,
  draftProblem,
  errorPlace,
  kindAvailable,
  KIND_ORDER,
  KINDS,
  layoutAdvice,
  MAX_CARD_TITLE,
  nextSeries,
  planCeiling,
  suggestCardTitle,
  titleProblem,
  windowAllowed,
  windowLabel,
  withKind,
  type CardDraft,
  type CardSeed,
  type SeriesDraft,
} from '../../domain/projectBoard';
import { MAX_ZOOM_SERIES, presetOf, type PresetId } from '../../domain/zoomChart';
import { useCardPreview, useProjectBoard } from '../../queries/projectBoard';
import Icon from '../Icon.vue';
import RadioRow from '../RadioRow.vue';
import SideDrawer from '../SideDrawer.vue';
import CardData from './CardData.vue';
import CardShell from './CardShell.vue';
import FleetBody from './FleetBody.vue';
import SeriesRow from './SeriesRow.vue';

const props = defineProps<{ project: Project; card?: BoardCard | null; seed?: CardSeed | null }>();
const emit = defineEmits<{ close: []; /** A new card is on its way to the server. */ adding: [request: Promise<BoardCard>]; saved: [card: BoardCard] }>();

const id = useId();
const now = useNow();
const { query, create, update } = useProjectBoard(() => props.project.id);
const board = computed(() => query.value.data ?? null);
const allowed = computed(() => board.value?.allowed_metric_ranges ?? props.project.metric_ranges ?? BASE_METRIC_RANGES);

/* ───────── The draft ───────── */
const draft = ref<CardDraft | null>(props.card ? draftOfCard(props.card) : props.seed ? draftOfSeed(props.seed) : null);
const { catalog, ready } = useBoardCatalog(
  () => props.project.id,
  () => (draft.value?.series ?? []).flatMap((s) => (s.app_id ? [s.app_id] : [])),
);
// A new card starts with what the project has.
watch(
  ready,
  (is) => {
    if (is && !draft.value) draft.value = defaultDraft(catalog.value);
  },
  { immediate: true },
);
const spec = computed(() => (draft.value ? KINDS[draft.value.kind] : null));
const advice = computed(() => (draft.value ? layoutAdvice(draft.value, catalog.value) : null));
const suggestion = computed(() => (draft.value ? suggestCardTitle(draft.value, catalog.value) : ''));

/** What each kind was last set to, so trying another one loses nothing. */
const rowsOf = new Map<BoardKind, readonly SeriesDraft[]>();
function setKind(kind: BoardKind) {
  const d = draft.value;
  if (!d || d.kind === kind) return;
  rowsOf.set(d.kind, d.series);
  zoomed.value = null;
  change(withKind({ ...d, series: rowsOf.get(kind) ?? d.series }, kind, catalog.value));
}
/** The next draft, in a window its series can have. */
function change(d: CardDraft) {
  const window = windowAllowed(d.window, d.series, allowed.value) ? d.window : (planCeiling(allowed.value) ?? d.window);
  draft.value = { ...d, window };
}
const setSeries = (series: readonly SeriesDraft[]) => draft.value && change({ ...draft.value, series });
const setRow = (i: number, row: SeriesDraft) => setSeries(draft.value!.series.map((s, j) => (j === i ? row : s)));
const dropRow = (i: number) => setSeries(draft.value!.series.filter((_, j) => j !== i));
const another = computed(() => (draft.value ? nextSeries(draft.value, catalog.value) : null));
function addRow() {
  if (another.value) setSeries([...draft.value!.series, another.value]);
}
const setWindow = (window: BoardWindow) => draft.value && (draft.value = { ...draft.value, window });
const setLayout = (layout: BoardLayout) => draft.value && (draft.value = { ...draft.value, layout });

const kinds = computed(() => KIND_ORDER.map((k) => ({ id: k, disabled: k !== draft.value?.kind && !kindAvailable(k, catalog.value) })));
const layouts = computed(() => BOARD_LAYOUTS.map((l) => ({ id: l, disabled: (draft.value?.series.length ?? 0) < 2 || (l === 'overlay' && !advice.value?.overlayAllowed) })));
const windows = computed(() => BOARD_WINDOWS.map((w) => ({ id: w, disabled: !windowAllowed(w, draft.value?.series ?? [], allowed.value) })));
const ceiling = computed(() => planCeiling(allowed.value));
const locked = computed(() => windows.value.some((w) => w.disabled));
const axes = computed(() => {
  const d = draft.value;
  if (!d || d.kind !== 'chart') return [];
  const units = draftAxes(d.series, catalog.value);
  const distinct = [...new Set(units.filter((u) => u !== null))];
  return units.map((unit) => {
    if (unit === null) return null;
    const place = d.series.length < 2 ? 'Y-axis' : advice.value?.layout === 'stacked' ? 'Own strip' : distinct.indexOf(unit) ? 'Right axis' : 'Left axis';
    return { place, unit };
  });
});

/* ───────── Preview ───────── */
/** Where the preview's chart was zoomed to; null for the card's own window. */
const zoomed = ref<TimeWindow | null>(null);
const previewInput = computed<BoardPreviewInput | null>(() => {
  const d = draft.value;
  if (!d || d.kind === 'fleet_health' || !d.series.length || d.series.some((s) => !s.metric)) return null;
  return { kind: d.kind, series: d.series.map(toSeriesInput), window: d.kind === 'chart' && zoomed.value ? { ...zoomed.value } : { range: d.window } };
});
const { data, error: previewError, loading, retry } = useCardPreview(() => props.project.id, previewInput);
function onShow(w: TimeWindow) {
  const d = draft.value;
  if (d) zoomed.value = presetOf(w, now.value, cardPresets(d.series, allowed.value))?.id === d.window ? null : w;
}
function onPreset(p: PresetId) {
  if ((BOARD_WINDOWS as readonly string[]).includes(p)) setWindow(p as BoardWindow);
}

/* ───────── Refusals ───────── */
const saveError = ref<unknown>(null);
/** Shown after the first attempt to save. */
const tried = ref(false);
watch(draft, () => (saveError.value = null));
const refusal = computed(() => {
  const err = saveError.value ?? previewError.value;
  return err ? { place: errorPlace(err), text: describeBoardError(err, saveError.value ? (props.card ? 'update' : 'create') : 'preview') } : null;
});
function rowProblem(i: number) {
  const r = refusal.value;
  return r && typeof r.place === 'object' && r.place.row === i ? { text: r.text, part: r.place.part } : null;
}
const titleText = computed(() => (draft.value && titleProblem(draft.value.title)) ?? (refusal.value?.place === 'title' ? refusal.value.text : null));
const windowText = computed(() => (refusal.value?.place === 'window' ? refusal.value.text : null));
const formText = computed(() => {
  if (tried.value && draft.value && !titleText.value) {
    const problem = draftProblem(draft.value);
    if (problem) return problem;
  }
  return saveError.value && refusal.value?.place === 'form' ? refusal.value.text : null;
});
/** The preview failed on a field that says so itself. */
const marked = computed(() => !!previewError.value && refusal.value?.place !== 'form');

/* ───────── Save ───────── */
const count = computed(() => board.value?.cards.length ?? null);
const max = computed(() => board.value?.max_cards ?? DEFAULT_MAX_CARDS);
const full = computed(() => !props.card && count.value !== null && count.value >= max.value);
const busy = ref(false);
async function save() {
  const d = draft.value;
  if (!d || busy.value || full.value) return;
  tried.value = true;
  if (draftProblem(d)) return;
  busy.value = true;
  saveError.value = null;
  try {
    const input = draftInput(d, catalog.value);
    if (props.card) {
      const patch = cardPatch(props.card, input);
      emit('saved', Object.keys(patch).length ? await update(props.card.id, patch) : props.card);
    } else {
      const request = create(input);
      emit('adding', request);
      emit('saved', await request);
    }
  } catch (err) {
    saveError.value = err;
  } finally {
    busy.value = false;
  }
}
const step = computed(() => (draft.value?.kind === 'fleet_health' ? { title: 2 } : draft.value?.kind === 'chart' ? { layout: 3, window: 4, title: 5 } : { window: 3, title: 4 }) as { layout?: number; window?: number; title: number });
</script>

<template>
  <SideDrawer
    class="an pb"
    icon="board"
    :title="card ? 'Edit dashboard card' : 'Add dashboard card'"
    :sub="`${project.name} · project board`"
    :busy="busy"
    data-testid="card-drawer"
    @close="emit('close')"
  >
    <p v-if="!draft" class="dim" role="status">Loading…</p>
    <template v-else>
      <section class="pv" aria-label="Live preview" data-testid="card-preview">
        <div class="pv-l">Live preview<span>updates as you choose</span></div>
        <CardShell :title="draft.title.trim() || suggestion" :kind="draft.kind" :series="draft.series" :catalog="catalog" :project-id="null">
          <template v-if="draft.kind === 'fleet_health'">
            <FleetBody v-if="board" :fleet="board.fleet_health" :project-id="project.id" />
            <p v-else class="sc-sub sc-lead">Shows every device of {{ project.name }}.</p>
          </template>
          <p v-else-if="!previewInput" class="sc-sub sc-lead">Pick a metric to see it here.</p>
          <p v-else-if="marked && draft.kind !== 'chart'" class="sc-sub sc-lead" data-testid="preview-marked">The preview comes back once the marked field below is fixed.</p>
          <CardData
            v-else
            :label="draft.title.trim() || suggestion"
            :kind="draft.kind"
            :window="draft.window"
            :series="draft.series"
            :allowed="allowed"
            :catalog="catalog"
            :now="now"
            :data="data"
            :error="marked ? null : previewError"
            :loading="loading"
            :layout="advice!.layout"
            action="preview"
            @show="onShow"
            @preset="onPreset"
            @update:layout="setLayout"
            @retry="retry"
          />
        </CardShell>
      </section>

      <section class="step">
        <h3 class="step-h"><i>1</i>Card<span>what it looks like</span></h3>
        <RadioRow class="procs two" label="Kind of card" :options="kinds" :model-value="draft.kind" button-class="proc" testid="kind" @update:model-value="setKind">
          <template #default="{ id: k, disabled }">
            <span class="sc-ic"><Icon :name="KINDS[k].icon" /></span><b>{{ KINDS[k].name }}</b>
            <span class="d">{{ disabled ? 'Nothing in this project reports data for it yet.' : KINDS[k].description }}</span><span class="rd" />
          </template>
        </RadioRow>
      </section>

      <section v-if="spec!.series" class="step" data-testid="series-step">
        <h3 class="step-h">
          <i>2</i>{{ draft.kind === 'chart' ? 'Data series (1–4)' : 'Data' }}<span>{{ draft.kind === 'chart' ? 'any devices and apps of this project, on one time axis' : 'one metric of a device or an app' }}</span>
        </h3>
        <div class="srows">
          <SeriesRow
            v-for="(row, i) in draft.series"
            :key="row.key"
            :model-value="row"
            :index="i"
            :kind="draft.kind"
            :catalog="catalog"
            :axis="axes[i]"
            :removable="draft.kind === 'chart' && draft.series.length > 1"
            :problem="rowProblem(i)"
            @update:model-value="setRow(i, $event)"
            @remove="dropRow(i)"
          />
        </div>
        <div v-if="draft.kind === 'chart'" class="srow-add">
          <button type="button" class="btn sm" :disabled="draft.series.length >= MAX_ZOOM_SERIES || !another" data-testid="add-series" @click="addRow"><Icon name="plus" />Add series</button>
          <span class="hint" data-testid="series-count">{{ draft.series.length }} of {{ MAX_ZOOM_SERIES }} series{{ draft.series.length >= MAX_ZOOM_SERIES ? ' · remove one to add another' : '' }}</span>
        </div>
      </section>

      <section v-if="step.layout" class="step">
        <h3 class="step-h"><i>{{ step.layout }}</i>Layout<span>everyone starts with it and can switch their own view</span></h3>
        <RadioRow class="seg wrap" label="Layout" :options="layouts" :model-value="advice!.layout" testid="layout" @update:model-value="setLayout">
          <template #default="{ id: l }"><Icon :name="l === 'overlay' ? 'line' : 'bars'" size="sm" />{{ l === 'overlay' ? 'Overlay (dual axis)' : 'Stacked strips' }}</template>
        </RadioRow>
        <p class="hint" data-testid="layout-hint">{{ advice!.text }}</p>
      </section>

      <section v-if="step.window" class="step">
        <h3 class="step-h"><i>{{ step.window }}</i>Default window</h3>
        <RadioRow class="seg wrap" label="Default window" :options="windows" :model-value="draft.window" testid="window" @update:model-value="setWindow">
          <template #default="{ id: w, disabled }">{{ windowLabel(w) }}<Icon v-if="disabled" name="lock" size="sm" /></template>
        </RadioRow>
        <p v-if="windowText" class="ferr" role="alert" data-testid="window-problem"><Icon name="crit" size="sm" />{{ windowText }}</p>
        <p v-else class="hint" data-testid="window-hint">
          <template v-if="locked && ceiling"><b>Your plan keeps device history for {{ windowLabel(ceiling) }}.</b> Longer windows need a bigger plan. </template>
          {{ draft.kind === 'chart' ? 'The chart starts here; zooming stays inside the same limit.' : 'The card counts over this window.' }}
        </p>
      </section>

      <section class="step">
        <h3 class="step-h"><i>{{ step.title }}</i><label :for="`${id}-title`">Title</label><span>optional</span></h3>
        <input
          :id="`${id}-title`"
          class="in"
          :class="{ err: titleText }"
          :value="draft.title"
          :placeholder="suggestion"
          :maxlength="MAX_CARD_TITLE"
          :aria-describedby="titleText ? `${id}-title-err` : undefined"
          autocomplete="off"
          data-testid="card-title"
          @input="draft = { ...draft, title: ($event.target as HTMLInputElement).value }"
          @keydown.enter.prevent="save"
        />
        <p v-if="titleText" :id="`${id}-title-err`" class="ferr" role="alert" data-testid="title-problem"><Icon name="crit" size="sm" />{{ titleText }}</p>
      </section>
    </template>

    <template #footer>
      <p v-if="formText" class="ferr dr-err" role="alert" data-testid="card-problem"><Icon name="crit" size="sm" />{{ formText }}</p>
      <span class="hint" data-testid="card-count"><template v-if="count !== null">{{ count }} of {{ max }} cards on this board{{ full ? ' · remove one first' : '' }}</template></span>
      <button type="button" class="btn ghost" :disabled="busy" data-testid="card-cancel" @click="emit('close')">Cancel</button>
      <button type="button" class="btn primary" :disabled="busy || full || !draft" data-testid="card-save" @click="save">
        <span v-if="busy" class="spin" aria-hidden="true" /><Icon v-else :name="card ? 'check' : 'plus'" />{{ card ? 'Save card' : 'Add to dashboard' }}
      </button>
    </template>
  </SideDrawer>
</template>
