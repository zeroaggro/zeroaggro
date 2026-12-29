<script setup lang="ts">
import type { Issue } from '../../api/types';
import type { SourceTypeOf } from '../../domain/issues';
import { formatDuration, formatResolvedAt, isFresh, toMs } from '../../domain/format';
import { occurrenceKey, primaryRoute } from '../../domain/issues';
import Icon from '../Icon.vue';
import SourceChip from '../SourceChip.vue';

const props = defineProps<{ issues: Issue[]; open: boolean; now: number; sourceTypeOf: SourceTypeOf }>();
const emit = defineEmits<{ toggle: [] }>();

function when(i: Issue): string {
  const r = toMs(i.resolved_at) ?? props.now;
  const f = toMs(i.first_seen_at) ?? r;
  const at = formatResolvedAt(r, props.now);
  const note = i.ui_meta?.resolution_note;
  return `${at} · open ${formatDuration(r - f)}${note ? ` · ${note}` : ''}`;
}
const fresh = (i: Issue) => {
  const r = toMs(i.resolved_at);
  return r !== null && isFresh(r, props.now);
};
</script>

<template>
  <section class="hist" :class="{ open }" data-testid="resolved-history">
    <button type="button" class="hist-head" :aria-expanded="open" @click="emit('toggle')">
      <Icon name="chev" class="chev" />Recently resolved <i>{{ issues.length }}</i><span class="r">kept 7 days · Telegram messages were deleted on resolve</span>
    </button>
    <ul v-if="open">
      <li v-for="i in issues" :key="occurrenceKey(i)">
        <Icon name="check" />
        <span class="hist-t" :class="{ fresh: fresh(i) }">{{ i.title }}</span>
        <SourceChip :type="sourceTypeOf(i)" />
        <span class="tag">{{ primaryRoute(i) ?? '—' }}</span>
        <span class="hist-w">{{ when(i) }}</span>
      </li>
    </ul>
  </section>
</template>
