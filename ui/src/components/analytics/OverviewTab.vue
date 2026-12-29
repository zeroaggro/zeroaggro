<script setup lang="ts">
/**
 * Overview sub-tab: KPI tiles, the zoomable sessions chart, the version and OS facets
 * (click to filter) and the top events. `query` is the one `overview` answers.
 */
import { computed } from 'vue';
import type { AnalyticsFacet, AnalyticsOverview } from '../../api/analyticsWire';
import {
  bucketsBeyondRaw,
  formatCount,
  formatDuration,
  formatPct,
  quotaState,
  ratio,
  sessionBuckets,
  sessionDelta,
  sessionsWithoutEnd,
  sparkPaths,
  versionLabel,
} from '../../domain/analytics';
import type { AnalyticsQuery, AnalyticsRange, OsFamily } from '../../domain/analyticsQuery';
import type { CardSeed } from '../../domain/projectBoard';
import { useAnalyticsTrend } from '../../queries/analytics';
import Icon from '../Icon.vue';
import SessionsChart from './SessionsChart.vue';

const props = defineProps<{
  projectId: string;
  appId: string;
  query: AnalyticsQuery;
  overview: AnalyticsOverview;
  range: AnalyticsRange;
  now: number;
  version: string | null;
  os: OsFamily | null;
  canPin?: boolean;
}>();
const emit = defineEmits<{ version: [v: string | null]; os: [v: OsFamily | null]; event: [name: string]; explorer: []; pin: [seed: CardSeed] }>();

const trendQ = useAnalyticsTrend(
  () => props.projectId,
  () => props.appId,
  () => props.query,
);

const o = computed(() => props.overview);
const delta = computed(() => sessionDelta(o.value));
const noEnd = computed(() => sessionsWithoutEnd(o.value));
const quota = computed(() => quotaState(o.value));
const buckets = computed(() => sessionBuckets(o.value.daily, trendQ.value.data ?? [], props.query.window, props.now));
const fromRollups = computed(() => bucketsBeyondRaw(o.value.daily, buckets.value));
const spark = computed(() => sparkPaths(buckets.value.filter((b) => !b.partial).map((b) => b.sessions)));

interface FacetRow {
  value: string;
  label: string;
  sessions: number;
  width: string;
  share: string;
}
function facetRows(list: readonly AnalyticsFacet[], label: (v: string) => string): FacetRow[] {
  const tot = list.reduce((a, f) => a + f.sessions, 0);
  const max = Math.max(...list.map((f) => f.sessions), 1);
  return list.map((f) => ({
    value: f.value,
    label: label(f.value),
    sessions: f.sessions,
    width: `${((f.sessions / max) * 100).toFixed(1)}%`,
    share: formatPct(ratio(f.sessions, tot), 1),
  }));
}
const versionRows = computed(() => facetRows(o.value.versions, versionLabel));
const osRows = computed(() => facetRows(o.value.os_families, (v) => v));
const tops = computed(() => o.value.top_events.slice(0, 6));
const facets = computed(() => [
  { title: 'Version', dim: 'version', rows: versionRows.value, cur: props.version },
  { title: 'OS', dim: 'os', rows: osRows.value, cur: props.os },
]);

function toggleVersion(v: string) {
  emit('version', props.version === v ? null : v);
}
function toggleOs(v: string) {
  emit('os', props.os === v ? null : (v as OsFamily));
}
</script>

<template>
  <div data-testid="overview-tab">
    <div class="kpis">
      <div class="card kpi" data-testid="kpi-sessions">
        <div class="kpi-l">Sessions</div>
        <div class="kpi-v">{{ formatCount(o.sessions) }}</div>
        <div class="kpi-s">
          <template v-if="delta === null">No earlier data to compare</template>
          <template v-else>
            <span class="delta" :class="delta >= 0 ? 'up' : 'dn'"><Icon :name="delta >= 0 ? 'up' : 'dn'" size="sm" />{{ formatPct(Math.abs(delta), 1) }}</span>
            vs previous {{ range }}
          </template>
        </div>
        <div class="kpi-foot" title="Sessions per day, without today">
          <svg v-if="spark" class="spk" viewBox="0 0 100 30" preserveAspectRatio="none" aria-hidden="true">
            <path class="spk-a" :d="spark.area" /><path class="spk-l" :d="spark.line" vector-effect="non-scaling-stroke" />
          </svg>
        </div>
      </div>
      <div class="card kpi" data-testid="kpi-duration">
        <div class="kpi-l">Session duration</div>
        <div class="kpi-v">{{ formatDuration(o.duration_p50_ms) }}<small>median</small></div>
        <div class="kpi-s">p90 <b>{{ formatDuration(o.duration_p90_ms) }}</b></div>
        <div class="kpi-s kpi-foot">From <span class="mono">session.end</span>, else the last event.</div>
      </div>
      <div class="card kpi" data-testid="kpi-events">
        <div class="kpi-l">Total events</div>
        <div class="kpi-v">{{ formatCount(o.events) }}</div>
        <div class="kpi-s"><b>{{ ratio(o.events, o.sessions).toFixed(1) }}</b> per session</div>
        <div class="kpi-foot">
          <div class="meter" :class="{ warn: quota.reached }" role="img" :aria-label="`Daily quota: ${formatCount(quota.used)} of ${formatCount(quota.limit)} events today`">
            <i :style="{ width: `${Math.max(1.5, quota.fill * 100).toFixed(1)}%` }" />
          </div>
          <div class="kpi-s" style="margin-top: 5px">
            <b>{{ formatCount(quota.used) }}</b> / {{ formatCount(quota.limit) }} today ·
            <b v-if="quota.reached" style="color: var(--warn-text)">quota reached</b><template v-else>daily quota</template>
          </div>
        </div>
      </div>
      <div class="card kpi" data-testid="kpi-unfinished">
        <div class="kpi-l">Crash / unfinished</div>
        <div class="kpi-v">{{ formatPct(ratio(noEnd, o.sessions), 1) }}<small>of sessions</small></div>
        <div class="kpi-s">No <span class="mono">session.end</span>: crash, kill or lost network.</div>
        <div class="kpi-foot">
          <div class="ob" role="img" :aria-label="`${formatCount(o.ended)} ended cleanly, ${formatCount(noEnd)} without session.end`">
            <i v-if="o.ended" class="clean" :style="{ flex: o.ended }" /><i v-if="noEnd" class="unf" :style="{ flex: noEnd }" />
          </div>
          <div class="kpi-s" style="margin-top: 6px">
            <span class="sw-k clean" /><b>{{ formatCount(o.ended) }}</b> ended cleanly · <span class="sw-k unf" /><b>{{ formatCount(noEnd) }}</b> no
            <span class="mono">session.end</span>
            <template v-if="o.heartbeat_only"> ({{ formatCount(o.heartbeat_only) }} heartbeat-only)</template>
          </div>
        </div>
      </div>
    </div>

    <SessionsChart :project-id="projectId" :app-id="appId" :version="version" :os="os" :range="range" :now="now" :can-pin="canPin" @pin="(seed) => emit('pin', seed)">
      <template v-if="fromRollups" #hint>
        <p class="hint" data-testid="rollup-hint">
          Older days come from daily rollups: the plan keeps their raw events no longer, so the tiles at the top of the page leave them out.
        </p>
      </template>
    </SessionsChart>

    <div class="grid2" style="margin-top: 12px">
      <div v-for="f in facets" :key="f.dim" class="card" :data-testid="`facet-${f.dim}`">
        <div class="card-h"><h3>{{ f.title }}</h3><span class="dim">sessions · click to filter</span></div>
        <div class="card-b">
          <div class="bd" :class="{ faceted: f.cur !== null }">
            <p v-if="!f.rows.length" class="hint">No sessions in this range.</p>
            <button
              v-for="r in f.rows"
              :key="r.value"
              type="button"
              class="bd-row"
              :class="{ sel: f.cur === r.value }"
              :aria-pressed="f.cur === r.value"
              :title="f.cur === r.value ? 'Clear this filter' : `Filter by ${r.label}`"
              @click="f.dim === 'version' ? toggleVersion(r.value) : toggleOs(r.value)"
            >
              <span class="bd-l mono">{{ r.label }}</span><span class="bd-bar"><i :style="{ width: r.width }" /></span><span class="bd-n">{{ formatCount(r.sessions) }}</span
              ><span class="bd-p">{{ r.share }}</span>
            </button>
          </div>
        </div>
      </div>
    </div>

    <div class="card" style="margin-top: 12px">
      <div class="card-h" style="padding-bottom: 12px">
        <h3>Top events</h3>
        <span class="dim">without heartbeats</span><span class="spacer" />
        <button type="button" class="btn sm ghost" @click="emit('explorer')">Open explorer<Icon name="arrow" size="sm" /></button>
      </div>
      <div v-if="tops.length" class="tops">
        <button v-for="e in tops" :key="e.name" type="button" class="top-i" :title="`Inspect ${e.name} in the explorer`" :data-testid="`top-${e.name}`" @click="emit('event', e.name)">
          <span class="mono">{{ e.name }}</span><b class="num">{{ formatCount(e.events) }}</b><span>{{ formatPct(Math.min(1, ratio(e.sessions, o.sessions))) }} of sessions</span>
        </button>
      </div>
      <p v-else class="hint" style="padding: 0 16px 14px">No events in this range.</p>
    </div>
  </div>
</template>
