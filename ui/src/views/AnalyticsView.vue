<script setup lang="ts">
/**
 * One app (approved mockups docs/mockups/zeroaggro-analytics.html, issue #220,
 * zeroaggro-analytics-board.html, issue #258, and zeroaggro-project-workspace.html, issue #278):
 * its anonymous sessions, custom board, level progression and custom events, and its SDK and key.
 * Cloud only: the route exists only with `capabilities.analytics` (App.vue redirects otherwise),
 * and every query hook is gated on it as well.
 *
 * The app is in the address; state here: range, version and OS filters and the sub-tab. Owners and
 * editors manage apps; viewers read.
 */
import { computed, onBeforeUnmount, ref, watch } from 'vue';
import { RouterLink, useRouter } from 'vue-router';
import type { AnalyticsStatInput } from '../api/analytics';
import type { AnalyticsApp, AnalyticsStat } from '../api/analyticsWire';
import { ApiError } from '../api/errors';
import BoardTab from '../components/analytics/BoardTab.vue';
import EventsTab from '../components/analytics/EventsTab.vue';
import LevelsTab from '../components/analytics/LevelsTab.vue';
import OverviewTab from '../components/analytics/OverviewTab.vue';
import AnalyticsHeader from '../components/analytics/AnalyticsHeader.vue';
import AppManager from '../components/analytics/AppManager.vue';
import PinDrawer from '../components/board/PinDrawer.vue';
import NoticeToast from '../components/analytics/NoticeToast.vue';
import PrivacyPill from '../components/analytics/PrivacyPill.vue';
import StatDeleteDialog from '../components/analytics/StatDeleteDialog.vue';
import StatDrawer from '../components/analytics/StatDrawer.vue';
import WaitingCard from '../components/analytics/WaitingCard.vue';
import Icon from '../components/Icon.vue';
import type { IconName } from '../components/icons';
import QueryError from '../components/QueryError.vue';
import { useNow } from '../composables/live';
import { useApiContext } from '../composables/useApi';
import { useAppInventory } from '../composables/useAppInventory';
import { useNotice } from '../composables/useNotice';
import { useProjectBoardAccess } from '../composables/useProjectBoardAccess';
import {
  appInitials,
  changeOutcomeUnknown,
  describeAppError,
  dropNotes,
  formatCount,
  formatCountdown,
  formatDayShort,
  isEmptyOverview,
  msUntilUtcMidnight,
  quotaState,
  trendHasData,
  utcDayKey,
  versionLabel,
} from '../domain/analytics';
import { describeStatError, draftInput, fromStatFilters, newDraft, sameSource, statPatch, type BoardScope, type StatDrawerMode, type StatSeed } from '../domain/analyticsBoard';
import { lastDaysWindow, rangeWindow, type AnalyticsQuery, type AnalyticsRange, type ExplorerPreset, type OsFamily } from '../domain/analyticsQuery';
import { formatDate, toMs } from '../domain/format';
import { statSeed, windowOfPreset } from '../domain/projectBoard';
import { keepPrevious, useAnalyticsOverview, useAnalyticsTrend } from '../queries/analytics';
import { useAnalyticsBoard } from '../queries/analyticsBoard';
import { invalidateQueries } from '../queries/cache';
import { APP_ROUTE } from '../router/views';
import { useAppState } from '../state/appState';

type Tab = 'overview' | 'board' | 'levels' | 'events';
const TABS: readonly { id: Tab; label: string; icon: IconName }[] = [
  { id: 'overview', label: 'Overview', icon: 'chart' },
  { id: 'board', label: 'Board', icon: 'board' },
  { id: 'levels', label: 'Levels & Progression', icon: 'flag' },
  { id: 'events', label: 'Events & KV Explorer', icon: 'braces' },
];
const RANGE_LABEL: Record<AnalyticsRange, string> = { '24h': 'Last 24 hours', '7d': 'Last 7 days', '30d': 'Last 30 days', '90d': 'Last 90 days' };

const props = defineProps<{ appId: string }>();

const { analytics } = useApiContext();
const router = useRouter();
const now = useNow();
const { actions } = useAppState();
const { projectId, project, relayDemo, canEdit, appsQ, apps, add, remove } = useAppInventory();
const { notice, notify, runNotice } = useNotice();

/* ── The app ── */
const app = computed<AnalyticsApp | null>(() => apps.value.find((a) => a.id === props.appId) ?? null);
const appId = computed(() => app.value?.id ?? null);
const since = computed(() => {
  const ms = toMs(app.value?.created_at);
  return ms === null ? null : formatDate(ms);
});
const scope = () => `${projectId.value}:${appId.value}`;

/* ── Range and filters ── */
const range = ref<AnalyticsRange>('7d');
const version = ref<string | null>(null);
const os = ref<OsFamily | null>(null);
const tab = ref<Tab>('overview');
const query = computed<AnalyticsQuery>(() => ({
  window: rangeWindow(range.value, now.value),
  versions: version.value === null ? [] : [version.value],
  osFamilies: os.value === null ? [] : [os.value],
}));
const filtered = computed(() => version.value !== null || os.value !== null);
function clearFilters() {
  version.value = null;
  os.value = null;
}

const overviewQ = keepPrevious(useAnalyticsOverview(projectId, appId, query), scope);
const overview = computed(() => overviewQ.value.data ?? null);
// The query the overview on screen answers: the Overview tab reads its trend for the same one,
// so a stale overview is never paired with the next selection's rollups.
const shownQuery = ref<AnalyticsQuery>(query.value);
watch(
  () => [overviewQ.value.data, overviewQ.value.stale, query.value] as const,
  ([data, stale, q]) => {
    if (data && !stale) shownQuery.value = q;
  },
  { immediate: true },
);
const drops = computed(() => (overview.value ? dropNotes(overview.value.drops) : []));

// The overview reads raw events, which a plan keeps shorter than the daily rollups. An empty
// range may still have rolled-up days (the chart shows them); without any, has the app ever
// received anything? An unfiltered range looks back a whole year, in raw events and rollups.
const emptyRange = computed(() => !!overview.value && !overviewQ.value.stale && isEmptyOverview(overview.value));
const rangeTrendQ = useAnalyticsTrend(projectId, appId, () => (emptyRange.value ? query.value : null));
const probeQuery = computed<AnalyticsQuery | null>(() =>
  emptyRange.value && !filtered.value && rangeTrendQ.value.data && !trendHasData(rangeTrendQ.value.data)
    ? { window: lastDaysWindow(366, now.value), versions: [], osFamilies: [] }
    : null,
);
const probeQ = useAnalyticsOverview(projectId, appId, probeQuery);
const probeTrendQ = useAnalyticsTrend(projectId, appId, probeQuery);

type Body = 'loading' | 'error' | 'waiting' | 'no-match' | 'no-range' | 'data';
// A read the body depends on failed: nothing is claimed about the app's history then.
const bodyError = computed(() => {
  if (overviewQ.value.error && !overview.value) return overviewQ.value.error;
  if (!emptyRange.value) return null;
  return rangeTrendQ.value.error ?? probeQ.value.error ?? probeTrendQ.value.error ?? null;
});
const body = computed<Body>(() => {
  if (bodyError.value) return 'error';
  const o = overview.value;
  if (!o) return 'loading';
  if (!emptyRange.value) return 'data';
  const rt = rangeTrendQ.value.data;
  if (!rt) return 'loading';
  // Only days the range holds whole: a rollup of a day the 24 h window cuts may lie before it.
  if (trendHasData(rt, query.value.window)) return 'data';
  if (filtered.value) return 'no-match';
  const p = probeQ.value.data;
  const pt = probeTrendQ.value.data;
  if (!p || !pt) return 'loading';
  return isEmptyOverview(p) && !trendHasData(pt) ? 'waiting' : 'no-range';
});
const hasData = computed(() => body.value === 'data' || body.value === 'no-match' || body.value === 'no-range');

const quota = computed(() => (overview.value ? quotaState(overview.value) : null));
const versions = computed(() => {
  const list = (overview.value?.versions ?? []).map((f) => f.value);
  return version.value !== null && !list.includes(version.value) ? [version.value, ...list] : list;
});
const caption = computed(() => {
  const w = query.value.window;
  if (range.value === '24h') return RANGE_LABEL['24h'];
  return `${RANGE_LABEL[range.value]} · ${formatDayShort(utcDayKey(w.from))} – ${formatDayShort(utcDayKey(w.to - 1))}`;
});

/** The waiting card's check: one small read; once it finds an event, everything refetches. */
async function checkFirstEvent() {
  const p = projectId.value;
  const a = appId.value;
  if (!p || !a) return;
  const o = await analytics.overview(p, a, query.value);
  if (!isEmptyOverview(o)) invalidateQueries();
}

/* ── App switch and explorer presets ── */
function openApp(id: string) {
  void router.push({ name: APP_ROUTE, params: { projectId: projectId.value ?? '', appId: id } });
}
// Another app starts unfiltered; range and tab stay, so two apps compare at a glance.
watch(
  () => props.appId,
  () => {
    clearFilters();
    preset.value = null;
    tabKey.value++;
    pageError.value = null;
  },
);
const preset = ref<ExplorerPreset | null>(null);
const tabKey = ref(0);
function explore(to: ExplorerPreset | null) {
  preset.value = to;
  tabKey.value++;
  tab.value = 'events';
}

/* ── Custom board: its data, the Add / Edit stat drawer and the delete dialog ── */
const onBoard = computed(() => tab.value === 'board' && hasData.value);
const board = useAnalyticsBoard({
  projectId,
  appId,
  query,
  // The Explorer's Pin to Board needs to know what is on the board already.
  wanted: () => onBoard.value || (tab.value === 'events' && hasData.value && canEdit.value),
  onScreen: () => onBoard.value,
});
const boardState = board.state;
const boardScope = computed<BoardScope>(() => ({ rangeLabel: RANGE_LABEL[range.value], version: version.value, os: os.value }));
const pinBlocked = computed(() => {
  const b = boardState.value.board;
  return b && b.stats.length >= b.cap ? `This app already has ${b.stats.length} of ${b.cap} stats` : null;
});

const statDrawer = ref<StatDrawerMode | null>(null);
const statDelete = ref<AnalyticsStat | null>(null);
const statBusy = ref(false);
/** The failure of the open drawer or dialog. */
const statError = ref<string | null>(null);
const orderError = ref<string | null>(null);
function openStat(mode: StatDrawerMode) {
  if (!canEdit.value) return;
  statError.value = null;
  statDrawer.value = mode;
}
const addStat = (seed: StatSeed | null, pinned = false) => openStat({ kind: 'add', seed: seed ?? { processor: 'sum' }, pinned });
function askDelete(stat: AnalyticsStat) {
  if (!canEdit.value) return;
  statError.value = null;
  statDelete.value = stat;
}
async function saveStat(input: AnalyticsStatInput) {
  const mode = statDrawer.value;
  if (!mode || statBusy.value) return;
  statBusy.value = true;
  statError.value = null;
  try {
    if (mode.kind === 'edit') {
      const patch = statPatch(mode.entry.stat, input);
      if (Object.keys(patch).length) {
        const stat = await board.update(mode.entry.stat.id, patch);
        notify(`Saved “${stat.title}”`);
      }
    } else {
      const stat = await board.create(input);
      if (mode.pinned) notify(`Pinned “${stat.title}” to the Board`, { label: 'Open Board', run: () => (tab.value = 'board') });
      else notify(`Added “${stat.title}” to the board`);
    }
    if (statDrawer.value === mode) statDrawer.value = null;
  } catch (err) {
    if (statDrawer.value === mode) statError.value = describeStatError(err, mode.kind === 'edit' ? 'update' : 'create');
  } finally {
    statBusy.value = false;
  }
}
async function deleteStat() {
  const stat = statDelete.value;
  if (!stat || statBusy.value) return;
  statBusy.value = true;
  statError.value = null;
  try {
    await board.remove(stat.id);
    notify(`Deleted “${stat.title}”`);
    statDelete.value = null;
  } catch (err) {
    statError.value = describeStatError(err, 'delete');
  } finally {
    statBusy.value = false;
  }
}
async function moveStat(stat: AnalyticsStat, dir: -1 | 1) {
  orderError.value = null;
  try {
    await board.move(stat.id, dir);
  } catch (err) {
    orderError.value = describeStatError(err, 'reorder');
  }
}
// An app that vanished or was switched takes its open drawer and dialog with it.
watch(appId, () => {
  statDrawer.value = null;
  statDelete.value = null;
  orderError.value = null;
});

/* ── Pin to the project's dashboard ── */
const { canEdit: canPin } = useProjectBoardAccess();
const pinner = ref<InstanceType<typeof PinDrawer> | null>(null);
const pinStat = (stat: AnalyticsStat) => pinner.value?.open(statSeed(props.appId, stat, windowOfPreset(range.value)));
/** A stat made for the card being pinned, with its own app: the page may show another one by the time it goes. */
interface MadeStat {
  projectId: string;
  appId: string;
  stat: AnalyticsStat;
}
/** It goes again if the card isn't added. */
let madeForPin: MadeStat | null = null;
/** Counts how often the page turned to another app or was left: a stat still being made then is not wanted any more. */
let pinRun = 0;
/** A card reads events through a stat of this app: the one that is there already, or a new one. */
async function pinEvents(seed: StatSeed) {
  const at = { projectId: projectId.value, appId: appId.value };
  if (statBusy.value || !boardState.value.board || !at.projectId || !at.appId) return;
  const input = draftInput(newDraft(seed));
  const same = boardState.value.board.stats.find((e) => sameSource(e.stat, input));
  if (same) return pinStat(same.stat);
  if (pinBlocked.value) return notify(`${pinBlocked.value}, and a card needs one for these events. Delete one first.`);
  const run = pinRun;
  statBusy.value = true;
  pageError.value = null;
  try {
    const made: MadeStat = { projectId: at.projectId, appId: at.appId, stat: await board.create(input) };
    if (run !== pinRun) return void takeBack(made);
    madeForPin = made;
    pinStat(made.stat);
  } catch (err) {
    if (run === pinRun) pageError.value = describeStatError(err, 'create');
  } finally {
    statBusy.value = false;
  }
}
async function pinClosed(saved: boolean, mayExist: Promise<boolean>) {
  const made = madeForPin;
  madeForPin = null;
  if (saved || !made) return;
  // Without its stat, a card that was added after all would show nothing.
  if (await mayExist) stays(made, ', as a dashboard card may use it.');
  else await takeBack(made);
}
async function takeBack(made: MadeStat) {
  try {
    await board.remove(made.stat.id, made);
  } catch (err) {
    if (!(err instanceof ApiError && err.code === 'not_found')) stays(made, ': it couldn’t be removed.');
  }
}
/** The user may be on another page by now, so the app's own toast says it. */
const stays = (made: MadeStat, why: string) => actions.showToast({ before: '', name: made.stat.title, after: ` stays on its app’s board${why}` });
function leavePin() {
  pinRun++;
  pinner.value?.close();
}
watch(appId, leavePin);
onBeforeUnmount(leavePin);

/* ── SDK & Key: the Apps & Keys drawer with its dialogs ── */
const manager = ref<InstanceType<typeof AppManager> | null>(null);
/** Deleted here: nothing to show until the list opens. */
const gone = ref(false);
const pageError = ref<string | null>(null);
const enabling = ref(false);

function onCreated(a: AnalyticsApp) {
  add(a);
  openApp(a.id);
}
function onDeleted(a: AnalyticsApp) {
  remove(a.id);
  if (a.id !== props.appId) return notify(`${a.name} deleted`);
  gone.value = true;
  actions.showToast({ before: '', name: a.name, after: ' was deleted.' });
  void router.replace({ name: 'apps', params: { projectId: projectId.value ?? '' } });
}
async function enable(a: AnalyticsApp) {
  const p = projectId.value;
  if (!p || !canEdit.value || enabling.value) return;
  enabling.value = true;
  pageError.value = null;
  try {
    await analytics.updateApp(p, a.id, { disabled: false });
    notify(`${a.name} accepts events again`);
    invalidateQueries();
  } catch (err) {
    pageError.value = describeAppError(err, 'toggle');
    if (changeOutcomeUnknown(err)) invalidateQueries();
  } finally {
    enabling.value = false;
  }
}
</script>

<template>
  <div class="an ws">
    <RouterLink v-if="project" class="back" :to="{ name: 'apps', params: { projectId: project.id } }" data-testid="back-to-apps"><Icon name="left" />Apps</RouterLink>
    <div v-if="relayDemo" class="note" data-testid="an-relay">
      <Icon name="cloud" />
      <div>
        <b>Apps live in ZeroAggro Cloud.</b> The Local Relay collects no analytics and has no copy of it, so this view is hidden in LAN Mode.
      </div>
    </div>
    <QueryError v-else-if="appsQ.error && !appsQ.data" title="Couldn’t load the app" :error="appsQ.error" />
    <p v-else-if="!appsQ.data || gone" class="dim" role="status">Loading…</p>
    <div v-else-if="!app" class="empty" data-testid="app-missing">
      <div class="empty-ic"><Icon name="gamepad" /></div>
      <h2>This app is not in {{ project?.name }}</h2>
      <p>It may live in another project, or it was deleted.</p>
      <RouterLink v-if="project" class="btn" :to="{ name: 'apps', params: { projectId: project.id } }">Back to Apps</RouterLink>
    </div>
    <template v-else>
      <div class="dh">
        <span class="dh-ic av" aria-hidden="true">{{ appInitials(app.name) }}</span>
        <div class="dh-t">
          <h1>{{ app.name }}<span v-if="!canEdit" class="badge" title="You’re a viewer in this project" data-testid="read-only"><Icon name="eye" />Read-only</span></h1>
          <div class="dh-m"><PrivacyPill /><span v-if="since">since {{ since }}</span></div>
        </div>
        <div class="dh-acts"><button type="button" class="btn" data-testid="open-keys" @click="manager?.open()"><Icon name="code" />SDK &amp; Key</button></div>
      </div>
      <AnalyticsHeader
        :apps="apps"
        :app="app"
        :filters="hasData"
        :range="range"
        :version="version"
        :os="os"
        :versions="versions"
        @app="openApp"
        @keys="manager?.open()"
        @range="(r) => (range = r)"
        @version="(v) => (version = v)"
        @os="(v) => (os = v)"
      />
      <div v-if="pageError" class="iwarn mb-3.5" role="alert"><Icon name="warn" /><span>{{ pageError }}</span></div>
      <div v-if="app.disabled" class="qbar off" role="status" data-testid="disabled-bar">
        <Icon name="info" />
        <div>
          <b>{{ app.name }} is disabled.</b> Ingest answers <span class="mono">401</span> and games stop sending for the rest of their session. Data received
          earlier stays.
        </div>
        <button v-if="canEdit" type="button" class="btn" :disabled="enabling" data-testid="enable-app" @click="enable(app)">
          <span v-if="enabling" class="spin" aria-hidden="true" />Enable
        </button>
      </div>

      <QueryError v-if="body === 'error'" title="Couldn’t load the analytics" :error="bodyError" />
      <p v-else-if="body === 'loading'" class="dim" role="status">Loading…</p>
      <WaitingCard v-else-if="body === 'waiting'" :key="app.id" :app="app" :check="checkFirstEvent" @keys="manager?.open()" />
      <template v-else>
        <div v-if="quota?.reached" class="qbar" role="status" data-testid="quota-bar">
          <Icon name="warn" />
          <div>
            <b>Daily event quota reached.</b> {{ app.name }} stored {{ formatCount(quota.used) }} of {{ formatCount(quota.limit) }} events today. Until 00:00
            UTC (in {{ formatCountdown(msUntilUtcMidnight(now)) }}) ingest answers <span class="mono">429</span> and games drop new events without queueing them.
            Everything received so far is kept and shown below.
          </div>
        </div>
        <div v-if="drops.length" class="iwarn mb-3.5" role="note" data-testid="drops">
          <Icon name="warn" />
          <div>
            <b>Some data was dropped at the ingest caps on these UTC days</b> (whole app, all versions and OS). Games still got
            <span class="mono">204</span>, so they didn’t notice.
            <template v-for="t in drops" :key="t"> {{ t }}</template>
          </div>
        </div>
        <div class="subtabs" role="tablist" aria-label="Analytics views">
          <button
            v-for="t in TABS"
            :key="t.id"
            type="button"
            class="subtab"
            :class="{ on: tab === t.id }"
            role="tab"
            :aria-selected="tab === t.id"
            :data-testid="`tab-${t.id}`"
            @click="tab = t.id"
          >
            <Icon :name="t.icon" />{{ t.label }}
          </button>
        </div>
        <div class="cap-line" :class="{ stale: overviewQ.stale }">
          <span><b>{{ caption }}</b> · UTC</span>
          <template v-if="filtered">
            <span>
              <template v-if="version !== null">version <b>{{ versionLabel(version) }}</b></template>
              <template v-if="version !== null && os !== null"> · </template>
              <template v-if="os !== null">OS <b>{{ os }}</b></template>
            </span>
            <button type="button" class="linkish" data-testid="clear-filters" @click="clearFilters">Clear filters</button>
          </template>
          <span v-if="range === '24h'" class="hint">Sessions are counted per UTC day.</span>
        </div>

        <div v-if="body === 'no-match' && tab !== 'board'" class="empty" data-testid="no-match">
          <div class="empty-ic"><Icon name="filter" /></div>
          <h2>No sessions match these filters</h2>
          <p>Nothing was received for these filters in this range.</p>
          <button type="button" class="btn" @click="clearFilters">Clear filters</button>
        </div>
        <div v-else-if="body === 'no-range' && tab !== 'board'" class="empty" data-testid="no-range">
          <div class="empty-ic"><Icon name="clock" /></div>
          <h2>No sessions in this range</h2>
          <p>{{ app.name }} has received events before, but none in this range. Pick a longer one.</p>
          <button v-if="range !== '90d'" type="button" class="btn" @click="range = '90d'">Show the last 90 days</button>
        </div>
        <div v-else-if="overview && projectId" :class="{ stale: overviewQ.stale && tab !== 'board' }" :aria-busy="overviewQ.stale && tab !== 'board'" data-testid="an-body">
          <KeepAlive :max="4">
            <OverviewTab
              v-if="tab === 'overview'"
              :key="`overview:${app.id}:${tabKey}`"
              :project-id="projectId"
              :app-id="app.id"
              :query="shownQuery"
              :overview="overview"
              :range="range"
              :now="now"
              :version="version"
              :os="os"
              @version="(v) => (version = v)"
              @os="(v) => (os = v)"
              :can-pin="canPin"
              @pin="(seed) => pinner?.open(seed)"
              @event="(name) => explore({ name, filters: [] })"
              @explorer="explore(null)"
            />
            <BoardTab
              v-else-if="tab === 'board'"
              :key="`board:${app.id}`"
              :state="boardState"
              :computing="board.computing.value"
              :scope="boardScope"
              :app-name="app.name"
              :can-edit="canEdit"
              :error="orderError"
              @add="(seed) => addStat(seed)"
              @edit="(entry) => openStat({ kind: 'edit', entry })"
              @delete="askDelete"
              :can-pin="canPin"
              @pin="pinStat"
              @move="moveStat"
              @explore="(s) => explore({ name: s.event_name, filters: fromStatFilters(s.filters), prop: s.group_by })"
              @retry="board.reload"
            />
            <LevelsTab
              v-else-if="tab === 'levels'"
              :key="`levels:${app.id}:${tabKey}`"
              :project-id="projectId"
              :app-id="app.id"
              :query="query"
              @explore="(level) => explore({ name: 'level.end', filters: [{ key: 'level', kind: 'string', value: level }] })"
            />
            <EventsTab
              v-else
              :key="`events:${app.id}:${tabKey}`"
              :project-id="projectId"
              :app-id="app.id"
              :query="query"
              :initial="preset"
              :can-pin="canEdit"
              :pin-blocked="pinBlocked"
              :can-pin-dashboard="canPin && !!boardState.board"
              @pin="(seed) => addStat(seed, true)"
              @dashboard="pinEvents"
            />
          </KeepAlive>
        </div>
      </template>
    </template>

    <AppManager
      v-if="project"
      ref="manager"
      :project="project"
      :apps="apps"
      :current-id="appId"
      :can-edit="canEdit"
      :quota="quota?.limit ?? null"
      @created="onCreated"
      @deleted="onDeleted"
      @toast="notify"
    />
    <StatDrawer
      v-if="statDrawer && app && projectId"
      :mode="statDrawer"
      :project-id="projectId"
      :app-id="app.id"
      :app-name="app.name"
      :query="query"
      :scope="boardScope"
      :board="boardState.board"
      :now="now"
      :busy="statBusy"
      :error="statError"
      @close="statDrawer = null"
      @save="saveStat"
    />
    <PinDrawer v-if="project" ref="pinner" :project="project" @close="pinClosed" />
    <StatDeleteDialog v-if="statDelete" :stat="statDelete" :busy="statBusy" :error="statError" @cancel="statDelete = null" @confirm="deleteStat" />
    <NoticeToast v-if="notice" :notice="notice" @action="runNotice" />
  </div>
</template>
