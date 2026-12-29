<script setup lang="ts">
/**
 * Levels & Progression sub-tab: one row per `level` value with attempts, the outcome split, the
 * pass time and the session time to pass; a row expands to the tries until the first pass.
 */
import { computed, ref } from 'vue';
import type { AnalyticsLevel } from '../../api/analyticsWire';
import {
  formatCount,
  formatDuration,
  formatPct,
  LEVEL_SORTS,
  levelEnds,
  passTries,
  ratio,
  sortLevels,
  type LevelSort,
} from '../../domain/analytics';
import type { AnalyticsQuery } from '../../domain/analyticsQuery';
import { keepPrevious, useAnalyticsLevels } from '../../queries/analytics';
import QueryError from '../QueryError.vue';
import Icon from '../Icon.vue';

const props = defineProps<{ projectId: string; appId: string; query: AnalyticsQuery }>();
const emit = defineEmits<{ explore: [level: string] }>();

const levelsQ = keepPrevious(
  useAnalyticsLevels(
    () => props.projectId,
    () => props.appId,
    () => props.query,
  ),
  () => `${props.projectId}:${props.appId}`,
);
const sort = ref<LevelSort>('order');
const openLevel = ref<string | null>(null);
const rows = computed(() => sortLevels(levelsQ.value.data ?? [], sort.value));

function toggle(level: string) {
  openLevel.value = openLevel.value === level ? null : level;
}
const share = (l: AnalyticsLevel, n: number) => formatPct(ratio(n, levelEnds(l)));
const tryWidth = (l: AnalyticsLevel) => {
  const t = passTries(l);
  const max = Math.max(...t.map((x) => x.sessions), 1);
  return t.map((x) => ({ ...x, width: `${((x.sessions / max) * 100).toFixed(1)}%` }));
};
</script>

<template>
  <div data-testid="levels-tab">
    <div class="toolbar">
      <div class="seg" role="group" aria-label="Sort levels">
        <button v-for="s in LEVEL_SORTS" :key="s.id" type="button" :class="{ on: sort === s.id }" :aria-pressed="sort === s.id" :data-testid="`lv-sort-${s.id}`" @click="sort = s.id">
          {{ s.label }}
        </button>
      </div>
      <div class="legend2">
        <span><span class="sw-k pass" />Pass</span><span><span class="sw-k fail" />Fail</span><span><span class="sw-k ab" />Abandon</span>
      </div>
    </div>

    <QueryError v-if="levelsQ.error" title="Couldn’t load the levels" :error="levelsQ.error" />
    <p v-else-if="!levelsQ.data" class="dim" role="status">Loading levels…</p>
    <div v-else-if="!rows.length" class="empty" data-testid="levels-empty">
      <div class="empty-ic"><Icon name="flag" /></div>
      <h2>No levels in this range</h2>
      <p>
        Levels come from <span class="mono">level.start</span> and <span class="mono">level.end</span> events with a string <span class="mono">level</span> prop.
        None arrived in this range.
      </p>
    </div>
    <div v-else class="card lv" :class="{ stale: levelsQ.stale }">
      <div class="lv-h">
        <span>Level</span><span>Attempts<small>sessions reaching it</small></span><span>Outcome per attempt</span><span>Pass time<small>one attempt · p50</small></span
        ><span>Time to pass<small>whole session · p50</small></span><span />
      </div>
      <ul>
        <li v-for="l in rows" :key="l.level" class="lv-i" :class="{ open: openLevel === l.level }" :data-testid="`level-${l.level}`">
          <button type="button" class="lv-row" :aria-expanded="openLevel === l.level" @click="toggle(l.level)">
            <span class="lv-n"><b>{{ l.level }}</b></span>
            <span class="lv-cell lv-a"><b>{{ formatCount(l.starts) }}</b><span>{{ formatCount(l.sessions) }} sessions</span></span>
            <span class="lv-o">
              <span v-if="!levelEnds(l)" class="dim">no ended attempts in this range</span>
              <template v-else>
                <span class="ob" role="img" :aria-label="`Pass ${share(l, l.passes)}, fail ${share(l, l.fails)}, abandon ${share(l, l.abandons)}`">
                  <i v-if="l.passes" class="pass" :style="{ flex: l.passes }" /><i v-if="l.fails" class="fail" :style="{ flex: l.fails }" /><i
                    v-if="l.abandons"
                    class="ab"
                    :style="{ flex: l.abandons }"
                  />
                </span>
                <span class="lv-pct">
                  <span><span class="sw-k pass" /><b>{{ formatPct(l.pass_rate) }}</b> pass</span>
                  <span><span class="sw-k fail" /><b>{{ formatPct(l.fail_rate) }}</b> fail</span>
                  <span><span class="sw-k ab" /><b>{{ formatPct(l.abandon_rate) }}</b> abandon</span>
                </span>
              </template>
            </span>
            <span class="lv-cell lv-t1" data-l="Pass time">
              <b>{{ formatDuration(l.pass_time_p50_ms) }}</b><span v-if="l.pass_time_p90_ms !== null">p90 {{ formatDuration(l.pass_time_p90_ms) }}</span>
            </span>
            <span class="lv-cell lv-t2" data-l="Time to pass">
              <b>{{ formatDuration(l.time_to_pass_p50_ms) }}</b><span v-if="l.time_to_pass_p90_ms !== null">p90 {{ formatDuration(l.time_to_pass_p90_ms) }}</span>
            </span>
            <Icon name="chev" class="chev" />
          </button>
          <div v-if="openLevel === l.level" class="lv-x" data-testid="level-detail">
            <div class="lv-x-g">
              <div>
                <div class="sub-h">Tries until the first pass <span>of {{ formatCount(l.sessions) }} sessions that reached this level</span></div>
                <div class="bd">
                  <div v-for="t in tryWidth(l)" :key="t.label" class="bd-row">
                    <span class="bd-l">{{ t.label }}</span><span class="bd-bar"><i :class="{ mute: t.muted }" :style="{ width: t.width }" /></span
                    ><span class="bd-n">{{ formatCount(t.sessions) }}</span><span class="bd-p">{{ formatPct(t.share) }}</span>
                  </div>
                </div>
              </div>
              <dl class="kv">
                <dt>Attempts per session</dt>
                <dd><b>{{ ratio(l.starts, l.sessions).toFixed(2) }}</b></dd>
                <dt>Passed in the session</dt>
                <dd><b>{{ formatPct(ratio(l.sessions_passed, l.sessions)) }}</b> of sessions that reached it</dd>
                <dt>Outcomes</dt>
                <dd><b>{{ formatCount(l.passes) }}</b> pass · <b>{{ formatCount(l.fails) }}</b> fail · <b>{{ formatCount(l.abandons) }}</b> abandon</dd>
                <dt>Unfinished</dt>
                <dd><b>{{ formatCount(l.unfinished) }}</b> starts without a <span class="mono">level.end</span></dd>
                <dt>Session time at first pass</dt>
                <dd>
                  <b>{{ formatDuration(l.elapsed_at_pass_p50_ms) }}</b> median<template v-if="l.elapsed_at_pass_p90_ms !== null">
                    · p90 {{ formatDuration(l.elapsed_at_pass_p90_ms) }}</template
                  >
                </dd>
              </dl>
            </div>
            <div class="x-acts">
              <button type="button" class="btn" :data-testid="`explore-${l.level}`" @click="emit('explore', l.level)">
                <Icon name="braces" />Explore <span class="mono">level.end</span> where <span class="mono">level = {{ l.level }}</span><Icon name="arrow" size="sm" />
              </button>
            </div>
          </div>
        </li>
      </ul>
    </div>
    <p class="hint" style="margin-top: 10px">
      Built from <span class="mono">level.start</span> and <span class="mono">level.end</span> (<span class="mono">level</span>, <span class="mono">outcome</span>,
      <span class="mono">duration_ms</span>, <span class="mono">attempt</span>). A level is the <span class="mono">level</span> value your game sends; “Level order”
      sorts those values naturally.
    </p>
  </div>
</template>
