<script setup lang="ts">
/**
 * Board sub-tab (approved mockup docs/mockups/zeroaggro-analytics-board.html, issue #258): the
 * app's stat cards, with onboarding for an empty board. It only shows and asks: the view owns the
 * board's data (queries/analyticsBoard.ts), the drawer and the delete dialog.
 */
import { computed, nextTick, ref } from 'vue';
import type { AnalyticsBoardEntry, AnalyticsStat } from '../../api/analyticsWire';
import { formatUtcTime } from '../../domain/analytics';
import { boardKinds, isScoped, PROCESSORS, STAT_TEMPLATES, type BoardScope, type StatSeed } from '../../domain/analyticsBoard';
import type { BoardState } from '../../queries/analyticsBoard';
import Icon from '../Icon.vue';
import QueryError from '../QueryError.vue';
import StatCard from './StatCard.vue';

const props = defineProps<{
  state: BoardState;
  /** Stats just added whose values are on their way. */
  computing: ReadonlySet<string>;
  scope: BoardScope;
  appName: string;
  canEdit: boolean;
  /** The project's dashboard can take a stat as a card. */
  canPin?: boolean;
  /** Why the last change on the board itself (the order) failed. */
  error: string | null;
}>();
const emit = defineEmits<{
  /** Open the drawer, on a template's processor or the default one. */
  add: [seed: StatSeed | null];
  edit: [entry: AnalyticsBoardEntry];
  delete: [stat: AnalyticsStat];
  move: [stat: AnalyticsStat, dir: -1 | 1];
  explore: [stat: AnalyticsStat];
  pin: [stat: AnalyticsStat];
  retry: [];
}>();

const board = computed(() => props.state.board);
const stats = computed(() => board.value?.stats ?? []);
const full = computed(() => !!board.value && stats.value.length >= board.value.cap);
const count = computed(() => (full.value ? `${stats.value.length} / ${board.value!.cap} stats` : `${stats.value.length} stat${stats.value.length === 1 ? '' : 's'}`));
const evaluatedAt = computed(() => (board.value ? Date.parse(board.value.evaluated_at) : 0));

/* ── Order: the pressed arrow keeps focus on its card, so it can be pressed again ── */
const grid = ref<HTMLElement | null>(null);
const announced = ref('');
async function move(stat: AnalyticsStat, dir: -1 | 1) {
  emit('move', stat, dir);
  await nextTick();
  const at = stats.value.findIndex((e) => e.stat.id === stat.id);
  announced.value = `${stat.title} is now ${at + 1} of ${stats.value.length}`;
  const card = grid.value?.querySelector(`[data-stat="${CSS.escape(stat.id)}"]`);
  const arrow = (d: number) => card?.querySelector<HTMLButtonElement>(`.mv[data-dir="${d}"]:not(:disabled)`);
  (arrow(dir) ?? arrow(-dir))?.focus();
}
</script>

<template>
  <div data-testid="board-tab">
    <template v-if="!board">
      <template v-if="state.error">
        <QueryError title="Couldn’t load the board" :error="state.error" />
        <div class="bb-err">
          <button type="button" class="btn" data-testid="board-retry" @click="emit('retry')"><Icon name="rotate" />Try again</button>
          <span class="hint">Your stats and their saved totals are not affected.</span>
        </div>
      </template>
      <div v-else class="board" role="status" aria-busy="true" aria-label="Loading the board" data-testid="board-loading">
        <div v-for="i in 6" :key="i" class="card sc" aria-hidden="true">
          <span class="skel" style="width: 55%; height: 18px" /><span class="skel" style="width: 42%; height: 32px; margin-top: 16px" />
          <span class="skel" style="width: 68%; height: 12px; margin-top: 10px" /><span class="skel" style="height: 96px; margin-top: 16px" />
        </div>
      </div>
    </template>

    <div v-else-if="!stats.length" class="empty" data-testid="board-empty">
      <div class="empty-ic"><Icon name="board" /></div>
      <template v-if="canEdit">
        <h2>Build your board</h2>
        <p>Pin the numbers you care about: who is online right now, all-time totals, counters and breakdowns, all from the events {{ appName }} already sends.</p>
        <div class="tpls">
          <button v-for="t in STAT_TEMPLATES" :key="t.processor" type="button" class="tpl" :data-testid="`tpl-${t.processor}`" @click="emit('add', { processor: t.processor })">
            <span class="sc-ic"><Icon :name="PROCESSORS[t.processor].icon" /></span><b>{{ t.title }}</b><span>{{ t.text }}</span><span class="mono">{{ t.source }}</span>
          </button>
        </div>
        <button type="button" class="btn primary" data-testid="board-add" @click="emit('add', null)"><Icon name="plus" />Add stat</button>
      </template>
      <template v-else>
        <h2>No stats on this board yet</h2>
        <p>Ask an owner or editor of this project to add stats to it.</p>
      </template>
    </div>

    <template v-else>
      <div class="bb">
        <div class="bb-t" data-testid="board-summary">
          <b>{{ count }}</b><span>{{ boardKinds(stats.map((e) => e.stat)) }}</span>
          <span v-if="full && canEdit" class="bb-hint"><Icon name="info" />Board is full. Delete a stat to add another.</span>
          <span v-if="isScoped(scope)" class="bb-hint" data-testid="board-scope-hint"><Icon name="info" />All-time &amp; yearly stats ignore Version/OS filters</span>
          <span v-if="state.refreshError" class="bb-hint warn" role="status" data-testid="board-refresh-error">
            <Icon name="warn" />Couldn’t refresh · values from {{ formatUtcTime(board.evaluated_at) }}
          </span>
        </div>
        <button
          v-if="canEdit"
          type="button"
          class="btn primary"
          :disabled="full"
          :title="full ? `This app already has ${stats.length} of ${board.cap} stats. Delete one to add another.` : undefined"
          data-testid="board-add"
          @click="emit('add', null)"
        >
          <Icon name="plus" />Add stat
        </button>
        <span v-else class="badge" data-testid="board-read-only"><Icon name="eye" />Read-only</span>
      </div>
      <div v-if="error" class="iwarn mb-3.5" role="alert" data-testid="board-error"><Icon name="warn" /><span>{{ error }}</span></div>
      <div ref="grid" class="board" :class="{ stale: state.stale }" :aria-busy="state.stale" data-testid="board-grid">
        <StatCard
          v-for="(e, i) in stats"
          :key="e.stat.id"
          :entry="e"
          :evaluated-at="evaluatedAt"
          :scope="scope"
          :computing="computing.has(e.stat.id)"
          :actions="canEdit"
          :pinnable="canPin"
          :first="i === 0"
          :last="i === stats.length - 1"
          link
          @move="(dir) => move(e.stat, dir)"
          @edit="emit('edit', e)"
          @delete="emit('delete', e.stat)"
          @pin="emit('pin', e.stat)"
          @explore="emit('explore', e.stat)"
        />
      </div>
      <p class="sr-only" role="status">{{ announced }}</p>
    </template>
  </div>
</template>
