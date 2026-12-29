<script setup lang="ts">
/** One device in the list: liveness, CPU / RAM / disk (an agent) or its collectors (a relay), and its open issues. */
import { computed } from 'vue';
import { RouterLink } from 'vue-router';
import type { Issue, Node } from '../../api/types';
import { BAR_WARN_PCT, collectorLine, DEVICE_ROLE, deviceLiveness, deviceVitals } from '../../domain/devices';
import { missedBeats } from '../../domain/nodes';
import { plural } from '../../domain/project';
import { DEVICE_ROUTE } from '../../router/views';
import Icon from '../Icon.vue';
import VersionBadge from '../nodes/VersionBadge.vue';

/** openIssues: the device's open issues, or null while they are loading or failed to load. */
const props = defineProps<{ node: Node; openIssues: Issue[] | null; now: number }>();

const live = computed(() => deviceLiveness(props.node, props.now));
const isNew = computed(() => live.value.tone === 'pend');
const critical = computed(() => live.value.tone === 'crit' || !!props.openIssues?.some((i) => i.severity === 'critical'));
const beats = computed(() => props.node.heartbeats.find((h) => h.history)?.history ?? null);
const missed = computed(() => props.node.heartbeats.reduce((n, h) => n + (h.history === beats.value ? missedBeats(h) : 0), 0));
const bars = computed(() => {
  const v = deviceVitals(props.node);
  return [
    { id: 'cpu', label: 'CPU', pct: v.cpu },
    { id: 'ram', label: 'RAM', pct: v.ram },
    { id: 'disk', label: 'Disk', pct: v.disk },
  ];
});
</script>

<template>
  <RouterLink class="dv" :class="{ crit: critical }" :to="{ name: DEVICE_ROUTE, params: { projectId: node.project_id, deviceId: node.id } }" :data-testid="`device-${node.id}`">
    <span class="dv-n">
      <span class="s-ic"><Icon :name="DEVICE_ROLE[node.role].icon" /></span>
      <span class="dv-txt">
        <span class="dv-top">
          <b>{{ node.name }}</b>
          <span class="badge" :class="node.role" data-testid="role-badge">{{ DEVICE_ROLE[node.role].label }}</span>
          <span v-if="openIssues?.length" class="badge" :class="{ crit: critical }" data-testid="device-issues">{{ plural(openIssues.length, 'open issue', 'open issues') }}</span>
          <span v-if="isNew" class="badge new">new</span>
        </span>
        <span class="dv-sub">
          <template v-if="isNew">No samples yet · install it with the config you copied</template>
          <template v-else>{{ node.kind }}<template v-if="node.kind && node.agent_version"> · </template><VersionBadge :node="node" :open-issues="openIssues" /></template>
        </span>
      </span>
    </span>
    <span class="dv-hb">
      <span :data-tone="live.tone"><i class="sdot" :class="live.tone" />{{ live.tone === 'ok' && live.ago ? live.ago : live.label }}<template v-if="live.tone !== 'ok' && live.ago"> · {{ live.ago }}</template><span v-if="live.tone === 'ok'" class="sr-only">{{ live.label }}</span></span>
      <span v-if="beats" class="beats" role="img" :aria-label="`Last ${beats.length} intervals: ${missed} missed or late`"><i v-for="(b, i) in beats" :key="i" :class="b" /></span>
    </span>
    <span v-if="node.role === 'relay' && !isNew" class="dv-na" data-testid="collector-line">{{ collectorLine(node.collectors) }}</span>
    <span v-else-if="isNew" class="dv-na">Waiting for its first samples</span>
    <template v-else>
      <span v-for="b in bars" :key="b.id" class="mt" :class="`mt-${b.id}`">
        <span><em>{{ `${b.label} ` }}</em><b>{{ b.pct === null ? '—' : `${b.pct}%` }}</b></span>
        <span v-if="b.pct !== null" class="meter" :class="{ warn: b.pct >= BAR_WARN_PCT }" role="img" :aria-label="`${b.label} ${b.pct}%`"><i :style="{ width: `${b.pct}%` }" /></span>
      </span>
    </template>
    <Icon name="chev" class="chev" />
  </RouterLink>
</template>
