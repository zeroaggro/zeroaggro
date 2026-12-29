<script setup lang="ts">
import { computed, ref } from 'vue';
import { useRouter } from 'vue-router';
import type { Issue, Source } from '../api/types';
import AllClear from '../components/overview/AllClear.vue';
import InvitationStrip from '../components/overview/InvitationStrip.vue';
import IssueRow from '../components/overview/IssueRow.vue';
import ProjectOnboarding from '../components/overview/ProjectOnboarding.vue';
import ResolvedHistory from '../components/overview/ResolvedHistory.vue';
import DeviceManager from '../components/devices/DeviceManager.vue';
import ProjectBoard from '../components/board/ProjectBoard.vue';
import RelayFleet from '../components/board/RelayFleet.vue';
import DemoSwitch from '../components/DemoSwitch.vue';
import Icon from '../components/Icon.vue';
import QueryError from '../components/QueryError.vue';
import SegButton from '../components/SegButton.vue';
import { useApiContext } from '../composables/useApi';
import { useCurrentProject } from '../composables/useCurrentProject';
import { useDeviceAccess } from '../composables/useDeviceAccess';
import { useEmptyProject } from '../composables/useEmptyProject';
import { useProjectBoardAccess } from '../composables/useProjectBoardAccess';
import { useNow } from '../composables/live';
import { useNodes, useResolvedIssues, useSources } from '../queries';
import { invalidateQueries } from '../queries/cache';
import { useProjectBoard } from '../queries/projectBoard';
import { formatResolvedAt, toMs } from '../domain/format';
import {
  countByRoute,
  countBySourceType,
  filterIssues,
  nodeForIssue,
  occurrenceKey,
  routeOptions,
  sortResolved,
  sourceTypeResolver,
} from '../domain/issues';
import { countBySeverity, SEVERITY_ORDER, severityKey } from '../domain/severity';
import { FILTERABLE_SOURCE_KINDS, SOURCE_KINDS } from '../domain/sourceKinds';
import { DEVICE_ROUTE } from '../router/views';
import { useAppState } from '../state/appState';

const ctx = useApiContext();
const router = useRouter();
const { state, actions } = useAppState();
const { projectId, project, openQuery, open } = useCurrentProject();
const sourcesQuery = useSources(projectId);
const resolvedQuery = useResolvedIssues(projectId);
const nodesQuery = useNodes(projectId);

const { canManage } = useDeviceAccess();
const empty = useEmptyProject(projectId);
/* ───────── Project board (cloud) or the LAN's summary (relay) ───────── */
const { onRelay, boardProject, canEdit: canEditBoard } = useProjectBoardAccess();
const board = useProjectBoard(boardProject);
const boardData = computed(() => board.query.value.data ?? null);
const cardCount = computed(() => board.cards.value.length);
const boardSettled = computed(() => !boardProject.value || !!boardData.value || !!board.query.value.error);
const boardFull = computed(() => !!boardData.value && cardCount.value >= boardData.value.max_cards);
const boardEl = ref<InstanceType<typeof ProjectBoard> | null>(null);

/** Nothing reports yet, the board is empty and the person may change that: the two ways to start take the page. */
const onboarding = computed(() => empty.value && canManage.value && boardSettled.value && !cardCount.value);
const showBoard = computed(() => !!boardProject.value && (!empty.value || cardCount.value > 0));
const manager = ref<InstanceType<typeof DeviceManager> | null>(null);

const now = useNow();
const sources = computed<Source[]>(() => sourcesQuery.value.data ?? []);
const sourceById = computed(() => new Map(sources.value.map((s) => [s.id, s])));
const sourceTypeOf = computed(() => sourceTypeResolver(sources.value));

const loaded = computed(() => openQuery.value.data !== undefined);
const shown = computed(() => filterIssues(open.value, state.filter, sourceTypeOf.value));
const routes = computed(() => routeOptions(open.value));
const sevCounts = computed(() => countBySeverity(open.value));
const resolved = computed(() => sortResolved(resolvedQuery.value.data ?? []));
const historyOpen = computed(() => state.historyOpen ?? (loaded.value && open.value.length === 0 && !cardCount.value));
const lastResolve = computed(() => {
  const ms = toMs(resolved.value[0]?.resolved_at);
  if (ms === null) return null;
  return formatResolvedAt(ms, now.value, { ago: true });
});

const allClearDemo = ref(ctx.demo?.isAllClear() ?? false);
function toggleAllClear() {
  if (!ctx.demo) return;
  allClearDemo.value = !allClearDemo.value;
  ctx.demo.setAllClear(allClearDemo.value);
  actions.resetIssueExpansion();
  invalidateQueries();
}

const nodeIdOf = (i: Issue) => nodeForIssue(i, nodesQuery.value.data ?? [])?.id ?? null;

function gotoNode(deviceId: string) {
  if (!projectId.value) return;
  actions.setChartMode('chart');
  void router.push({ name: DEVICE_ROUTE, params: { projectId: projectId.value, deviceId } });
}
</script>

<template>
  <InvitationStrip v-if="ctx.capabilities.account" />
  <div class="vh">
    <div class="vh-t">
      <h1>Dashboard</h1>
      <p v-if="onboarding && !open.length">Nothing reports to <b class="font-semibold text-[var(--fg)]">{{ project?.name }}</b> yet. Start with a device{{ ctx.capabilities.analytics ? ', an app, or both' : '' }}.</p>
      <p v-else>Only what needs eyes right now. When something resolves it disappears — here and in Telegram.</p>
    </div>
    <DemoSwitch
      v-if="ctx.demo && !onboarding"
      :checked="allClearDemo"
      label="Simulate All Clear (Zero Aggro)"
      title="Demo control: resolve everything to preview the empty state"
      @toggle="toggleAllClear"
    />
    <button
      v-if="showBoard && canEditBoard"
      type="button"
      class="btn primary"
      :disabled="!boardData || boardFull"
      :title="boardFull ? `The board already has ${cardCount} of ${boardData?.max_cards} cards. Remove one to add another.` : undefined"
      data-testid="add-card"
      @click="boardEl?.add()"
    >
      <Icon name="plus" />Add card
    </button>
  </div>

  <ProjectOnboarding v-if="onboarding && project" :project="project" @device="(role) => manager?.add(role)" />
  <QueryError v-if="openQuery.error" title="Couldn’t load standing issues" :error="openQuery.error" />
  <template v-else-if="loaded">
    <template v-if="onboarding && !open.length" />
    <AllClear v-else-if="!open.length && project" :project="project" :last-resolve="lastResolve" :fresh="empty" :slim="cardCount > 0" />
    <template v-else>
      <div class="toolbar">
        <div class="seg" role="group" aria-label="Filter by route" data-testid="route-filter">
          <SegButton
            v-for="r in ['all', ...routes]"
            :key="r"
            :on="state.filter.route === r"
            :empty="countByRoute(open, r) === 0"
            :data-route="r"
            @click="actions.setRouteFilter(r)"
          >
            <template v-if="r === 'all'">All</template><span v-else class="mono">{{ r }}</span><i>{{ countByRoute(open, r) }}</i>
          </SegButton>
        </div>
        <div class="seg icons" role="group" aria-label="Filter by source" data-testid="source-filter">
          <SegButton
            v-for="k in FILTERABLE_SOURCE_KINDS"
            :key="k"
            :on="state.filter.source === k"
            :empty="countBySourceType(open, k, sourceTypeOf) === 0"
            :data-source="k"
            :title="`${SOURCE_KINDS[k].label} · ${countBySourceType(open, k, sourceTypeOf)} open`"
            :aria-label="`${SOURCE_KINDS[k].label}, ${countBySourceType(open, k, sourceTypeOf)} open`"
            @click="actions.toggleSourceFilter(k)"
          >
            <Icon :name="SOURCE_KINDS[k].icon" /><i v-if="countBySourceType(open, k, sourceTypeOf)">{{ countBySourceType(open, k, sourceTypeOf) }}</i>
          </SegButton>
        </div>
        <div class="sum">
          <template v-for="s in SEVERITY_ORDER" :key="s">
            <span v-if="sevCounts[s]" :class="`sev-${severityKey(s)}`"><Icon :name="severityKey(s)" /><span class="text-[var(--fg-2)]">{{ sevCounts[s] }} {{ s }}</span></span>
          </template>
        </div>
      </div>
      <ul class="list" data-testid="issue-list">
        <IssueRow
          v-for="i in shown"
          :key="occurrenceKey(i)"
          :issue="i"
          :source="sourceById.get(i.source_id) ?? null"
          :node-id="nodeIdOf(i)"
          :now="now"
          :expanded="state.expandedIssue === i.id"
          @toggle="actions.toggleIssue(i.id)"
          @goto-node="gotoNode"
        />
        <li v-if="!shown.length" class="none" data-testid="empty-filter">
          <b>No open issues match this filter</b>
          <template v-if="state.filter.route !== 'all'">Nothing standing on the <span class="mono">{{ state.filter.route }}</span> route in this project.</template>
          <template v-else>Nothing standing from this source.</template>
        </li>
      </ul>
    </template>
  </template>

  <ResolvedHistory
    v-if="loaded && (!empty || resolved.length)"
    :issues="resolved"
    :open="historyOpen"
    :now="now"
    :source-type-of="sourceTypeOf"
    @toggle="actions.setHistoryOpen(!historyOpen)"
  />
  <ProjectBoard v-if="showBoard && project" :key="project.id" ref="boardEl" :project="project" :board="board" :can-edit="canEditBoard" :now="now" />
  <RelayFleet v-else-if="onRelay && project && nodesQuery.data && loaded" :project-id="project.id" :nodes="nodesQuery.data" :open="open" />
  <!-- Here and not in the onboarding cards: they go away with the first device, its token must not. -->
  <DeviceManager v-if="project" ref="manager" :project="project" />
</template>
