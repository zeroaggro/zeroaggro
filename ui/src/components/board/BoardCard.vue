<script setup lang="ts">
/** One card of the project board: it loads its own values and offers editors to move, edit and remove it. */
import { computed } from 'vue';
import type { BoardCard, FleetHealth } from '../../api/boardWire';
import { metricName, type BoardCatalog } from '../../domain/projectBoard';
import { useCardData } from '../../queries/projectBoard';
import Icon from '../Icon.vue';
import CardData from './CardData.vue';
import CardShell from './CardShell.vue';
import FleetBody from './FleetBody.vue';

const props = defineProps<{
  projectId: string;
  card: BoardCard;
  fleet: FleetHealth;
  allowed: readonly string[];
  catalog: BoardCatalog;
  now: number;
  /** Counts up when the values should be read again. */
  tick: number;
  canEdit: boolean;
  first: boolean;
  last: boolean;
}>();
const emit = defineEmits<{ move: [dir: -1 | 1]; edit: []; remove: [] }>();

const { data, error, loading, show, retry } = useCardData(() => props.projectId, () => props.card, () => props.tick);
/** By index: its device, app or stat is gone. The values may know it before the board does. */
const missing = computed(() => props.card.series.flatMap((s, i) => (s.missing || data.value?.series.some((d) => d.index === i && d.missing) ? [i] : [])));
const lost = computed(() => missing.value.length > 0 && missing.value.length === props.card.series.length);
const lostWhat = computed(() => (props.card.series.every((s) => s.source === 'app') ? 'app or stat' : props.card.series.every((s) => s.source === 'device') ? 'device or metric source' : 'device or app'));
const lostNames = computed(() => missing.value.map((i) => props.card.series[i]!).map((s) => s.label || metricName(s, props.card.kind, props.catalog)).join(', '));
</script>

<template>
  <CardShell
    :title="card.title"
    :kind="card.kind"
    :series="card.series"
    :catalog="catalog"
    :project-id="projectId"
    :icon="lost ? 'warn' : undefined"
    :class="{ lost }"
    :data-card="card.id"
    :data-kind="card.kind"
    data-testid="board-card"
  >
    <template v-if="canEdit" #actions>
      <span class="sc-acts">
        <button type="button" class="mv" data-dir="-1" :disabled="first" title="Move earlier" :aria-label="`Move earlier: ${card.title}`" @click="emit('move', -1)"><Icon name="left" /></button>
        <button type="button" class="mv" data-dir="1" :disabled="last" title="Move later" :aria-label="`Move later: ${card.title}`" @click="emit('move', 1)"><Icon name="chev" /></button>
        <button type="button" title="Edit card" :aria-label="`Edit ${card.title}`" data-testid="card-edit" @click="emit('edit')"><Icon name="edit" /></button>
        <button type="button" class="del" title="Remove card" :aria-label="`Remove ${card.title}`" data-testid="card-remove" @click="emit('remove')"><Icon name="trash" /></button>
      </span>
    </template>

    <FleetBody v-if="card.kind === 'fleet_health'" :fleet="fleet" :project-id="projectId" />
    <p v-else-if="lost" class="sc-sub sc-lead" data-testid="card-lost">
      The {{ lostWhat }} behind this card was deleted. {{ canEdit ? 'Pick a new source or remove the card.' : 'An owner or editor can pick a new source.' }}
    </p>
    <template v-else>
      <div v-if="missing.length" class="sc-miss" role="note" data-testid="card-source-missing">
        <Icon name="warn" size="sm" />
        <span><b>{{ lostNames }}</b> has no source any more: its {{ lostWhat }} was deleted.</span>
        <button v-if="canEdit" type="button" class="linkish" data-testid="card-replace" @click="emit('edit')">Replace or remove it</button>
      </div>
      <CardData
        :label="card.title"
        :kind="card.kind"
        :layout="card.layout"
        :window="card.window"
        :series="card.series"
        :allowed="allowed"
        :catalog="catalog"
        :now="now"
        :data="data"
        :error="error"
        :loading="loading"
        @show="show"
        @retry="retry"
      />
    </template>
    <template v-if="lost && canEdit" #footer>
      <button type="button" class="btn sm" data-testid="card-choose" @click="emit('edit')"><Icon name="edit" />Choose source</button>
      <button type="button" class="btn sm ghost" @click="emit('remove')">Remove</button>
    </template>
  </CardShell>
</template>
