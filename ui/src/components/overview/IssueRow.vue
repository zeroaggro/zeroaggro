<script setup lang="ts">
import { computed } from 'vue';
import type { Issue, Source } from '../../api/types';
import { formatAge, formatClock, formatWhen, safeHttpUrl, toMs } from '../../domain/format';
import { primaryRoute } from '../../domain/issues';
import { severityKey } from '../../domain/severity';
import { sourceKindInfo } from '../../domain/sourceKinds';
import Icon from '../Icon.vue';
import LocalBadge from '../LocalBadge.vue';
import SevBadge from '../SevBadge.vue';
import SourceChip from '../SourceChip.vue';

const props = withDefaults(
  defineProps<{ issue: Issue; source: Source | null; now: number; expanded: boolean; /** Node whose metrics explain this issue. */ nodeId?: string | null }>(),
  { nodeId: null },
);
const emit = defineEmits<{ toggle: []; gotoNode: [nodeId: string] }>();

const meta = computed(() => props.issue.ui_meta ?? {});
const kind = computed(() => sourceKindInfo(props.source?.type));
const local = computed(() => !!props.source?.local_only);
const firstMs = computed(() => toMs(props.issue.first_seen_at) ?? props.now);
const lastMs = computed(() => toMs(props.issue.last_seen_at) ?? props.now);
const firstSeen = computed(() => formatWhen(firstMs.value, props.now));
const lastSeen = computed(() => {
  const n = meta.value.update_count;
  const tail = n === undefined ? '' : n === 0 ? ' · unchanged' : ` · ${n} ${n === 1 ? 'update' : 'updates'}`;
  return formatClock(lastMs.value) + tail;
});
const sourceLine = computed(() => {
  const label = meta.value.source_label;
  return label && label !== kind.value.label ? `${kind.value.label} · ${label}` : kind.value.label;
});
const route = computed(() => primaryRoute(props.issue));
const href = computed(() => safeHttpUrl(props.issue.url));
</script>

<template>
  <li class="issue" :class="[`sev-${severityKey(issue.severity)}`, { open: expanded }]" data-testid="issue">
    <button type="button" class="issue-row" :aria-expanded="expanded" @click="emit('toggle')">
      <SevBadge :severity="issue.severity" />
      <span class="issue-main"><span class="issue-title">{{ issue.title }}</span><span v-if="issue.detail" class="issue-detail">{{ issue.detail }}</span></span>
      <span class="issue-meta">
        <SourceChip :type="source?.type ?? null" :label="meta.source_label"><LocalBadge v-if="local" /></SourceChip>
        <span><span v-if="route" class="tag">{{ route }}</span></span>
        <span class="age" :title="`First seen ${firstSeen}`">{{ formatAge(firstMs, now) }}</span>
      </span>
      <Icon name="chev" class="chev" />
    </button>
    <div v-if="expanded" class="issue-x">
      <dl class="kv">
        <dt>Stable key</dt><dd class="mono">{{ issue.stable_key }}</dd>
        <dt>First seen</dt><dd>{{ firstSeen }}</dd>
        <dt>Last seen</dt><dd>{{ lastSeen }}</dd>
        <dt>Source</dt>
        <dd>{{ sourceLine }}<template v-if="local"> · runs on <b>zeroaggro-relay</b>, credentials stay local</template></dd>
        <template v-if="meta.sink_channel">
          <dt>Telegram</dt>
          <dd>
            <b class="mono">{{ meta.sink_channel }}</b> · {{ meta.loud ? 'notified loudly' : 'posted silently' }}<template v-if="meta.rotations"> · rotated silently {{ meta.rotations }}×</template> · message is deleted on resolve
          </dd>
        </template>
      </dl>
      <div class="x-acts">
        <button v-if="nodeId" type="button" class="btn" @click="emit('gotoNode', nodeId)"><Icon name="chart" />{{ meta.link_label ?? `View ${nodeId} metrics` }}</button>
        <a v-if="href" class="btn" :href="href" target="_blank" rel="noopener noreferrer"><Icon name="ext" />{{ nodeId ? 'Open' : (meta.link_label ?? 'Open') }}</a>
        <button type="button" class="btn ghost" aria-disabled="true" title="Muting arrives with the Cloud API"><Icon name="bell-off" />Mute 1h</button>
      </div>
    </div>
  </li>
</template>
