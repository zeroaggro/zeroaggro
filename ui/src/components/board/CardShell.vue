<script setup lang="ts">
/** The frame of a dashboard card: icon, title, what it reads and where that lives. The drawer's preview uses it without actions and link. */
import { computed } from 'vue';
import { RouterLink, type RouteLocationRaw } from 'vue-router';
import type { BoardKind, BoardSeriesInput } from '../../api/boardWire';
import { AGGS, entityName, KINDS, type BoardCatalog } from '../../domain/projectBoard';
import { plural } from '../../domain/project';
import { APP_ROUTE, DEVICE_ROUTE } from '../../router/views';
import Icon from '../Icon.vue';
import type { IconName } from '../icons';

const props = defineProps<{
  title: string;
  kind: BoardKind;
  series: readonly BoardSeriesInput[];
  catalog: BoardCatalog;
  /** Links to the card's source; null in a preview. */
  projectId: string | null;
  icon?: IconName;
  /** Replaces the tags of the footer. */
  tag?: string;
}>();

const count = (source: BoardSeriesInput['source'], one: string) => {
  const n = new Set(props.series.filter((s) => s.source === source).map((s) => s.device_id ?? s.app_id)).size;
  return n ? plural(n, one, `${one}s`) : '';
};
const tags = computed(() => {
  if (props.tag) return [props.tag];
  if (props.kind === 'fleet_health') return ['fleet'];
  const s = props.series[0];
  if (!s) return [];
  if (props.series.length > 1) return [`${props.series.length} series`, [count('device', 'device'), count('app', 'app')].filter(Boolean).join(' + ')];
  return [entityName(s, props.catalog), s.agg && AGGS[s.agg].short].filter((t): t is string => !!t);
});
const link = computed<{ text: string; to: RouteLocationRaw } | null>(() => {
  const projectId = props.projectId;
  if (!projectId) return null;
  if (props.kind === 'fleet_health') return { text: 'All devices', to: { name: 'devices', params: { projectId } } };
  // Several sources have no single home.
  if (!props.series.length || new Set(props.series.map((s) => s.device_id ?? s.app_id)).size > 1) return null;
  const s = props.series[0]!;
  if (!entityName(s, props.catalog)) return null;
  return s.source === 'device'
    ? { text: 'Open device', to: { name: DEVICE_ROUTE, params: { projectId, deviceId: s.device_id ?? '' } } }
    : { text: 'Open app', to: { name: APP_ROUTE, params: { projectId, appId: s.app_id ?? '' } } };
});
</script>

<template>
  <article class="card sc" :class="{ w2: kind === 'chart', fleet: kind === 'fleet_health' }" :aria-label="title">
    <header class="sc-h">
      <span class="sc-ic" :title="KINDS[kind].name"><Icon :name="icon ?? KINDS[kind].icon" /></span>
      <h3 :title="title">{{ title }}</h3>
      <slot name="actions" />
    </header>
    <slot />
    <footer class="sc-f">
      <slot name="footer">
        <span v-for="t in tags" :key="t" class="tag">{{ t }}</span>
        <RouterLink v-if="link" class="linkish" :to="link.to" data-testid="card-link">{{ link.text }}<Icon name="arrow" /></RouterLink>
      </slot>
    </footer>
  </article>
</template>
