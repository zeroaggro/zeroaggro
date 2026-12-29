<script setup lang="ts">
/**
 * The Dashboard's project board (issue #278, docs/adr/0018-project-board.md): cards of any device
 * and app side by side, shared by everyone in the project. The view owns the board's data; this
 * draws it and lets editors add, change, move and remove cards.
 */
import { computed, nextTick, ref } from 'vue';
import type { Project } from '../../api/types';
import type { BoardCard } from '../../api/boardWire';
import { useBoardCatalog } from '../../composables/useBoardCatalog';
import { useNotice } from '../../composables/useNotice';
import { describeBoardError, type CardSeed } from '../../domain/projectBoard';
import { toSeriesInput } from '../../api/board';
import { useBoardTick, type ProjectBoardHandle } from '../../queries/projectBoard';
import NoticeToast from '../analytics/NoticeToast.vue';
import Icon from '../Icon.vue';
import QueryError from '../QueryError.vue';
import BoardCardView from './BoardCard.vue';
import CardDrawer from './CardDrawer.vue';

const props = defineProps<{ project: Project; board: ProjectBoardHandle; canEdit: boolean; now: number }>();

const query = computed(() => props.board.query.value);
const board = computed(() => query.value.data ?? null);
const cards = computed(() => props.board.cards.value);
const full = computed(() => !!board.value && cards.value.length >= board.value.max_cards);
const { catalog } = useBoardCatalog(() => props.project.id, () => []);
const tick = useBoardTick();
const { notice, notify, runNotice } = useNotice();
/** Why the last change on the board itself failed. */
const problem = ref<string | null>(null);

/* ───────── Add and edit ───────── */
const drawer = ref<{ card: BoardCard | null; seed: CardSeed | null } | null>(null);
function add(seed: CardSeed | null = null) {
  if (props.canEdit && !full.value) drawer.value = { card: null, seed };
}
function saved() {
  notify(drawer.value?.card ? 'Card saved.' : 'Card added to the dashboard.');
  drawer.value = null;
}
defineExpose({ add });

/* ───────── Move ───────── */
const root = ref<HTMLElement | null>(null);
const announced = ref('');
const cardEl = (id: string) => root.value?.querySelector<HTMLElement>(`[data-card="${CSS.escape(id)}"]`);
async function move(card: BoardCard, dir: -1 | 1) {
  problem.value = null;
  const done = props.board.move(card.id, dir).catch((err: unknown) => {
    problem.value = describeBoardError(err, 'reorder');
  });
  await nextTick();
  announced.value = `${card.title} is now ${cards.value.findIndex((c) => c.id === card.id) + 1} of ${cards.value.length}`;
  // The pressed arrow keeps the focus, so it can be pressed again.
  const arrow = (d: number) => cardEl(card.id)?.querySelector<HTMLButtonElement>(`.mv[data-dir="${d}"]:not(:disabled)`);
  (arrow(dir) ?? arrow(-dir))?.focus();
  await done;
}

/* ───────── Remove, with Undo ───────── */
const removing = ref<ReadonlySet<string>>(new Set());
async function remove(card: BoardCard) {
  if (removing.value.has(card.id)) return;
  problem.value = null;
  removing.value = new Set([...removing.value, card.id]);
  const position = cards.value.findIndex((c) => c.id === card.id);
  const next = cards.value[position + 1] ?? cards.value[position - 1];
  try {
    await props.board.remove(card.id);
    // A gone series can't be added again: Undo brings back the others.
    const series = card.series.filter((s) => !s.missing).map(toSeriesInput);
    const undo = card.kind === 'fleet_health' || series.length > 0;
    notify(`Removed “${card.title}”.`, undo ? { label: 'Undo', run: () => void restore(card, series, position) } : undefined);
    await nextTick();
    (next ? cardEl(next.id)?.querySelector<HTMLElement>('[data-testid="card-remove"]') : root.value)?.focus();
  } catch (err) {
    problem.value = describeBoardError(err, 'delete');
  } finally {
    removing.value = new Set([...removing.value].filter((id) => id !== card.id));
  }
}
async function restore(card: BoardCard, series: ReturnType<typeof toSeriesInput>[], position: number) {
  try {
    await props.board.create({ title: card.title, kind: card.kind, layout: card.layout, window: card.window, series, position: Math.min(position, cards.value.length) });
  } catch (err) {
    problem.value = describeBoardError(err, 'create');
  }
}
</script>

<template>
  <section ref="root" class="an ws pb" aria-label="Project board" tabindex="-1" data-testid="project-board">
    <QueryError v-if="query.error && !board" title="Couldn’t load the project board" :error="query.error" />
    <p v-else-if="!board" class="dim" role="status">Loading the board…</p>
    <template v-else>
      <div v-if="cards.length" class="bb">
        <div class="bb-t">
          <b>Project board</b>
          <span data-testid="board-count">{{ cards.length }} of {{ board.max_cards }} cards · shared with everyone in {{ project.name }}</span>
          <span v-if="full && canEdit" class="bb-hint" data-testid="board-full"><Icon name="info" />Board is full. Remove a card to add another.</span>
          <span v-else-if="cards.some((c) => c.kind === 'chart')" class="bb-hint fine">Charts: drag pans, Ctrl + wheel or pinch zooms, double-click resets</span>
        </div>
        <span v-if="!canEdit" class="badge" data-testid="board-read-only"><Icon name="eye" />Read-only</span>
      </div>
      <div v-if="problem" class="iwarn mb-3.5" role="alert" data-testid="board-problem"><Icon name="warn" /><span>{{ problem }}</span></div>

      <div v-if="!cards.length" class="empty" data-testid="project-board-empty">
        <div class="empty-ic"><Icon name="board" /></div>
        <h2>No cards yet</h2>
        <template v-if="canEdit">
          <p>Pin a device metric or an app stat, or start with Fleet Health.</p>
          <div class="empty-acts">
            <button type="button" class="btn primary" data-testid="empty-add-card" @click="add()"><Icon name="plus" />Add card</button>
            <button type="button" class="btn" data-testid="empty-add-fleet" @click="add({ kind: 'fleet_health' })"><Icon name="heartbeat" />Start with Fleet Health</button>
          </div>
        </template>
        <p v-else>Owners and editors of this project can put devices and apps here.</p>
      </div>
      <div v-else class="board" data-testid="board-cards">
        <BoardCardView
          v-for="(c, i) in cards"
          :key="c.id"
          :project-id="project.id"
          :card="c"
          :fleet="board.fleet_health"
          :allowed="board.allowed_metric_ranges"
          :catalog="catalog"
          :now="now"
          :tick="tick"
          :can-edit="canEdit"
          :first="i === 0"
          :last="i === cards.length - 1"
          :class="{ stale: removing.has(c.id) }"
          @move="(dir) => move(c, dir)"
          @edit="drawer = { card: c, seed: null }"
          @remove="remove(c)"
        />
      </div>
      <p class="sr-only" role="status">{{ announced }}</p>
    </template>
    <CardDrawer v-if="drawer" :project="project" :card="drawer.card" :seed="drawer.seed" @close="drawer = null" @saved="saved" />
    <NoticeToast v-if="notice" :notice="notice" @action="runNotice" />
  </section>
</template>
