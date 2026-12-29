<script setup lang="ts">
/**
 * A home relay's page: its cloud heartbeat and its collectors. The cloud knows one count per
 * collector kind and nothing else; only the relay's own dashboard names its local sources.
 */
import { computed } from 'vue';
import type { Issue, Node, Source } from '../../api/types';
import { collectorKind, collectorTotals, MISSED_HEARTBEATS } from '../../domain/devices';
import { heartbeatLast, heartbeatNext, heartbeatStateClass, missedBeats } from '../../domain/nodes';
import { plural } from '../../domain/project';
import Icon from '../Icon.vue';
import SourceList from './SourceList.vue';

const props = defineProps<{ node: Node; /** The project's open issues; null while unknown. */ open: Issue[] | null; /** The relay's local sources; null unless the relay itself serves the dashboard. */ localSources: Source[] | null; now: number }>();
const totals = computed(() => collectorTotals(props.node.collectors));
</script>

<template>
  <div class="kpis" data-testid="relay-kpis">
    <div class="kp"><span>Collectors</span><b>{{ totals.total }}</b><small>{{ plural(node.collectors.length, 'kind', 'kinds') }}</small></div>
    <div class="kp"><span>OK</span><b>{{ totals.ok }}</b><small>reporting</small></div>
    <div class="kp"><span>Failing</span><b>{{ totals.failing }}</b><small>{{ totals.failing ? 'details on the relay' : 'none' }}</small></div>
    <div class="kp"><span>Cloud heartbeat</span><b>{{ node.interval_sec === null ? '—' : `${node.interval_sec} s` }}</b><small>pages after {{ MISSED_HEARTBEATS }} missed</small></div>
  </div>
  <section class="card" data-testid="relay-heartbeat">
    <div class="card-h"><Icon name="heartbeat" /><h3>Cloud heartbeat</h3></div>
    <div class="card-b">
      <ul class="rows">
        <li v-for="hb in node.heartbeats" :key="hb.name">
          <div class="row-top"><b>{{ hb.name }}</b><span class="r"><span class="st" :class="heartbeatStateClass(hb)">{{ heartbeatLast(hb, now) }}</span></span></div>
          <div class="row-sub">{{ hb.rule }}<template v-if="heartbeatNext(hb, now)"> · {{ heartbeatNext(hb, now) }}</template></div>
          <div v-if="hb.history" class="beats" role="img" :aria-label="`Recent beats: ${missedBeats(hb)} missed or late of ${hb.history.length}`"><i v-for="(b, j) in hb.history" :key="j" :class="b" /></div>
        </li>
      </ul>
    </div>
  </section>
  <div class="sec-t">
    <h2>Local-only sources</h2>
    <span v-if="localSources">configured in <span class="mono">relay.json</span> on this relay</span>
    <span v-else>Cloud sees counts per kind, nothing else</span>
  </div>
  <SourceList v-if="localSources?.length" :sources="localSources" :open="open" local data-testid="relay-local-sources" />
  <div v-else-if="node.collectors.length" class="srcs local kinds" data-testid="relay-collectors">
    <div class="srcs-h" aria-hidden="true"><span>Kind</span><span>Collectors</span><span>Details</span><span>Status</span></div>
    <ul>
      <li v-for="c in node.collectors" :key="c.kind" :data-testid="`collector-${c.kind}`">
        <span class="s-name">
          <span class="s-ic"><Icon :name="collectorKind(c.kind).icon" /></span>
          <span class="s-txt"><b>{{ collectorKind(c.kind).label }}</b><span class="mono">{{ c.kind }}</span></span>
        </span>
        <span class="num">{{ c.total }} total · {{ c.ok }} ok · {{ c.failing }} failing</span>
        <span class="s-int"><Icon name="lock" size="sm" />&nbsp;local</span>
        <span class="s-st"><i class="sdot" :class="{ crit: c.failing }" />{{ c.failing ? 'failing' : 'ok' }}</span>
      </li>
    </ul>
  </div>
  <p v-else class="cap-line">This relay reported no collectors.</p>
  <div class="note shield" data-testid="relay-privacy">
    <Icon name="shield" />
    <span>
      <b>Stays on the relay.</b> IMAP passwords and Home Assistant tokens live only on <span class="mono">{{ node.name }}</span>.
      <template v-if="localSources">Names, hosts and accounts are shown here because you are on the relay itself; the Cloud heartbeat carries counts per kind only.</template>
      <template v-else>With each heartbeat the relay reports its version, host, OS and one count per collector kind (total, ok, failing). Names, hosts, accounts and message contents never reach the Cloud.</template>
    </span>
  </div>
</template>
