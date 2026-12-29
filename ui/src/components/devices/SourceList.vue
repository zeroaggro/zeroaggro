<script setup lang="ts">
/** Sources as a read-only table: what they watch, where they run, how often, their route and their open issues. */
import type { Issue, Source } from '../../api/types';
import { formatInterval } from '../../domain/format';
import { sourceKindInfo } from '../../domain/sourceKinds';
import Icon from '../Icon.vue';
import LocalBadge from '../LocalBadge.vue';

const props = defineProps<{ sources: readonly Source[]; /** The project's open issues; null while unknown. */ open: readonly Issue[] | null; /** Relay-local collectors. */ local?: boolean }>();
const standing = (s: Source) => props.open?.filter((i) => i.source_id === s.id).length ?? 0;
</script>

<template>
  <div class="srcs" :class="{ local }">
    <div class="srcs-h" aria-hidden="true"><span>Source</span><span>Runs on</span><span>Interval</span><span>Route</span><span>Standing</span></div>
    <ul>
      <li v-for="s in sources" :key="s.id" :data-testid="`source-${s.id}`">
        <span class="s-name">
          <span class="s-ic"><Icon :name="sourceKindInfo(s.type).icon" /></span>
          <span class="s-txt"><b :class="{ mono: s.name === s.id }">{{ s.name }}</b><span v-if="s.description">{{ s.description }}</span></span>
        </span>
        <span class="s-on">
          <LocalBadge v-if="local" />
          <span v-if="s.runs_on" :class="{ mono: local }">{{ s.runs_on }}</span>
          <span v-if="!s.enabled" class="badge">disabled</span>
          <span v-if="s.loopback_allowlist" class="badge" title="Only allowlisted loopback URLs from the agent's local config are read"><Icon name="lock" />127.0.0.1 allowlist</span>
        </span>
        <span class="s-meta">
          <span class="s-int num" title="Interval"><template v-if="s.interval !== null"><Icon name="clock" size="sm" class="dim" />&nbsp;{{ formatInterval(s.interval) }}</template></span>
          <span class="s-route"><span v-for="r in s.route_tags" :key="r" class="tag">{{ r }}</span></span>
          <span class="s-open"><template v-if="standing(s)"><b>{{ standing(s) }}</b> open</template><span v-else-if="open" class="dim">clear</span></span>
        </span>
      </li>
    </ul>
  </div>
</template>
